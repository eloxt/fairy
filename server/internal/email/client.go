package email

import (
	"bytes"
	"context"
	"crypto/tls"
	"errors"
	"fmt"
	"io"
	"net"
	"net/mail"
	"sort"
	"strings"
	"time"

	"github.com/emersion/go-imap/v2"
	"github.com/emersion/go-imap/v2/imapclient"
	"github.com/emersion/go-sasl"
	"github.com/emersion/go-smtp"

	"github.com/eloxt/fairy/server/internal/ssrfguard"
	"github.com/eloxt/fairy/shared/protocol"
)

// DialerHooks allows tests to inject local mock transports / TLS roots while keeping
// production strictly locked to ssrfguard.DialSafeTCP + TLS 1.2+ verification.
type DialerHooks struct {
	DialTCP   func(ctx context.Context, host string, port int, opts ssrfguard.TCPDialOptions) (net.Conn, string, error)
	TLSConfig *tls.Config
}

type MailCredentials struct {
	ProviderPreset string
	EmailAddress   string
	Username       string
	Password       string
	IMAPHost       string
	IMAPPort       int
	IMAPTLSMode    protocol.EmailTLSMode
	SendEnabled    bool
	SMTPHost       string
	SMTPPort       int
	SMTPTLSMode    protocol.EmailTLSMode
	SMTPUsername   string
	SMTPPassword   string
	AllowPrivateIP bool
}

func (c MailCredentials) EffectiveSMTPUsername() string {
	if strings.TrimSpace(c.SMTPUsername) != "" {
		return strings.TrimSpace(c.SMTPUsername)
	}
	return c.Username
}

func (c MailCredentials) EffectiveSMTPPassword() string {
	if c.SMTPPassword != "" {
		return c.SMTPPassword
	}
	return c.Password
}

// ErrUncertainSendDelivery indicates SMTP failed during or after DATA transmission,
// where the remote server may have already queued the message.
var ErrUncertainSendDelivery = errors.New("smtp delivery status uncertain after DATA")

type FolderInfo struct {
	Name       string   `json:"name"`
	Attributes []string `json:"attributes,omitempty"`
}

type SearchMessageSummary struct {
	UID            uint32     `json:"uid"`
	Folder         string     `json:"folder"`
	Subject        string     `json:"subject"`
	From           string     `json:"from"`
	To             []string   `json:"to,omitempty"`
	Date           *time.Time `json:"date,omitempty"`
	MessageID      string     `json:"message_id,omitempty"`
	Flags          []string   `json:"flags,omitempty"`
	Size           int64      `json:"size,omitempty"`
	HasAttachments bool       `json:"has_attachments,omitempty"`
}

type SearchQuery struct {
	Folder     string
	Query      string
	From       string
	To         string
	Subject    string
	UnreadOnly bool
	Since      *time.Time
	Before     *time.Time
	Limit      int
}

type ReadEmailResult struct {
	UID           uint32                 `json:"uid"`
	Folder        string                 `json:"folder"`
	Subject       string                 `json:"subject"`
	From          string                 `json:"from"`
	To            []string               `json:"to,omitempty"`
	Cc            []string               `json:"cc,omitempty"`
	Date          *time.Time             `json:"date,omitempty"`
	MessageID     string                 `json:"message_id,omitempty"`
	InReplyTo     string                 `json:"in_reply_to,omitempty"`
	References    []string               `json:"references,omitempty"`
	BodyText      string                 `json:"body_text"`
	FreshBody     string                 `json:"fresh_body,omitempty"`
	QuotedHistory string                 `json:"quoted_history,omitempty"`
	Truncated     bool                   `json:"truncated,omitempty"`
	Attachments   []ParsedAttachmentMeta `json:"attachments,omitempty"`
}

type MailClient struct {
	hooks   DialerHooks
	timeout time.Duration
}

func NewMailClient(hooks DialerHooks) *MailClient {
	return &MailClient{
		hooks:   hooks,
		timeout: 15 * time.Second,
	}
}

func (c *MailClient) dialTCP(ctx context.Context, host string, port int, proto ssrfguard.MailProtocol, allowPrivate bool) (net.Conn, string, error) {
	opts := ssrfguard.TCPDialOptions{
		Protocol:       proto,
		AllowPrivateIP: allowPrivate,
		Timeout:        c.timeout,
		TLSConfig:      c.hooks.TLSConfig,
	}
	if c.hooks.DialTCP != nil {
		return c.hooks.DialTCP(ctx, host, port, opts)
	}
	return ssrfguard.DialSafeTCP(ctx, host, port, opts)
}

func (c *MailClient) sessionDeadline(ctx context.Context) time.Time {
	timeout := c.timeout
	if timeout <= 0 {
		timeout = 15 * time.Second
	}
	deadline := time.Now().Add(timeout)
	if ctxDeadline, ok := ctx.Deadline(); ok && ctxDeadline.Before(deadline) {
		deadline = ctxDeadline
	}
	return deadline
}

func (c *MailClient) openIMAP(ctx context.Context, creds MailCredentials) (*imapclient.Client, func(), error) {
	tlsMode := creds.IMAPTLSMode
	if tlsMode == "" {
		tlsMode = protocol.EmailTLSModeTLS
	}

	rawConn, canonHost, err := c.dialTCP(ctx, creds.IMAPHost, creds.IMAPPort, ssrfguard.MailProtocolIMAP, creds.AllowPrivateIP)
	if err != nil {
		return nil, nil, err
	}

	// Enforce socket deadline and ctx cancellation watcher immediately after DialSafeTCP,
	// BEFORE any TLS/STARTTLS handshake or server greeting read, and keep watcher alive
	// until the full IMAP session closes.
	_ = rawConn.SetDeadline(c.sessionDeadline(ctx))
	stopWatch := context.AfterFunc(ctx, func() { _ = rawConn.Close() })
	abortRaw := func() {
		stopWatch()
		_ = rawConn.Close()
	}

	tlsCfg := ssrfguard.BuildMailTLSConfig(canonHost, c.hooks.TLSConfig)
	var client *imapclient.Client
	if tlsMode == protocol.EmailTLSModeTLS {
		tlsConn := tls.Client(rawConn, tlsCfg)
		hsCtx, cancel := context.WithTimeout(ctx, c.timeout)
		hsErr := tlsConn.HandshakeContext(hsCtx)
		cancel()
		if hsErr != nil {
			abortRaw()
			return nil, nil, fmt.Errorf("imap tls handshake failed: %w", hsErr)
		}
		client = imapclient.New(tlsConn, nil)
	} else if tlsMode == protocol.EmailTLSModeStartTLS {
		// Mandatory STARTTLS upgrade: NEVER fall back to plaintext LOGIN.
		var sErr error
		client, sErr = imapclient.NewStartTLS(rawConn, &imapclient.Options{TLSConfig: tlsCfg})
		if sErr != nil {
			abortRaw()
			return nil, nil, fmt.Errorf("imap starttls upgrade required and failed: %w", sErr)
		}
	} else {
		abortRaw()
		return nil, nil, fmt.Errorf("unsupported imap tls mode %q", tlsMode)
	}

	cleanup := func() {
		_ = client.Close()
		stopWatch()
	}

	if tlsMode == protocol.EmailTLSModeTLS {
		if err := client.WaitGreeting(); err != nil {
			cleanup()
			return nil, nil, fmt.Errorf("imap greeting failed: %w", err)
		}
	}

	if err := client.Login(creds.Username, creds.Password).Wait(); err != nil {
		cleanup()
		return nil, nil, fmt.Errorf("imap login failed: %w", err)
	}

	// RFC 2971 ID command for NetEase 163/126/yeah.net/qiye.163.com ("NO Unsafe Login") and ID-capable servers.
	caps := client.Caps()
	if (caps != nil && caps.Has(imap.CapID)) || RequiresIMAPID(creds.ProviderPreset, creds.IMAPHost) {
		_, _ = client.ID(&imap.IDData{
			Name:    "Fairy",
			Version: "4.3",
			Vendor:  "Fairy",
		}).Wait()
	}

	return client, cleanup, nil
}

// TestIMAP connects, logs in, and lists folders to verify IMAP health.
func (c *MailClient) TestIMAP(ctx context.Context, creds MailCredentials) (int, int64, error) {
	start := time.Now()
	client, cleanup, err := c.openIMAP(ctx, creds)
	if err != nil {
		return 0, time.Since(start).Milliseconds(), err
	}
	defer func() {
		_ = client.Logout().Wait()
		cleanup()
	}()

	mailboxes, err := client.List("", "*", nil).Collect()
	if err != nil {
		return 0, time.Since(start).Milliseconds(), fmt.Errorf("imap list folders failed: %w", err)
	}
	return len(mailboxes), time.Since(start).Milliseconds(), nil
}

// TestSMTP connects via TLS or mandatory STARTTLS and authenticates to verify SMTP health.
func (c *MailClient) TestSMTP(ctx context.Context, creds MailCredentials) (int64, error) {
	start := time.Now()
	client, cleanup, err := c.openSMTP(ctx, creds)
	if err != nil {
		return time.Since(start).Milliseconds(), err
	}
	defer cleanup()
	_ = client.Quit()
	return time.Since(start).Milliseconds(), nil
}

func (c *MailClient) openSMTP(ctx context.Context, creds MailCredentials) (*smtp.Client, func(), error) {
	tlsMode := creds.SMTPTLSMode
	if tlsMode == "" {
		tlsMode = protocol.EmailTLSModeTLS
	}

	rawConn, canonHost, err := c.dialTCP(ctx, creds.SMTPHost, creds.SMTPPort, ssrfguard.MailProtocolSMTP, creds.AllowPrivateIP)
	if err != nil {
		return nil, nil, err
	}

	_ = rawConn.SetDeadline(c.sessionDeadline(ctx))
	stopWatch := context.AfterFunc(ctx, func() { _ = rawConn.Close() })
	abortRaw := func() {
		stopWatch()
		_ = rawConn.Close()
	}

	tlsCfg := ssrfguard.BuildMailTLSConfig(canonHost, c.hooks.TLSConfig)
	var client *smtp.Client
	if tlsMode == protocol.EmailTLSModeTLS {
		tlsConn := tls.Client(rawConn, tlsCfg)
		hsCtx, cancel := context.WithTimeout(ctx, c.timeout)
		hsErr := tlsConn.HandshakeContext(hsCtx)
		cancel()
		if hsErr != nil {
			abortRaw()
			return nil, nil, fmt.Errorf("smtp tls handshake failed: %w", hsErr)
		}
		client = smtp.NewClient(tlsConn)
	} else if tlsMode == protocol.EmailTLSModeStartTLS {
		var sErr error
		client, sErr = smtp.NewClientStartTLS(rawConn, tlsCfg)
		if sErr != nil {
			abortRaw()
			return nil, nil, fmt.Errorf("smtp starttls upgrade failed: %w", sErr)
		}
	} else {
		abortRaw()
		return nil, nil, fmt.Errorf("unsupported smtp tls mode %q", tlsMode)
	}

	cleanup := func() {
		_ = client.Close()
		stopWatch()
	}

	smtpUser := creds.EffectiveSMTPUsername()
	smtpPass := creds.EffectiveSMTPPassword()
	auth := sasl.NewPlainClient("", smtpUser, smtpPass)
	if err := client.Auth(auth); err != nil {
		// Fallback to LOGIN SASL if server does not advertise PLAIN.
		if ok, params := client.Extension("AUTH"); ok && strings.Contains(strings.ToUpper(params), "LOGIN") {
			if lErr := client.Auth(newLoginSASLClient(smtpUser, smtpPass)); lErr == nil {
				return client, cleanup, nil
			}
		}
		cleanup()
		return nil, nil, fmt.Errorf("smtp auth failed: %w", err)
	}
	return client, cleanup, nil
}

// loginSASLClient implements RFC 4954 / legacy AUTH LOGIN for servers (e.g. Outlook/Enterprise) that prefer LOGIN over PLAIN.
type loginSASLClient struct {
	username string
	password string
	step     int
}

func newLoginSASLClient(user, pass string) sasl.Client {
	return &loginSASLClient{username: user, password: pass}
}

func (l *loginSASLClient) Start() (string, []byte, error) {
	return "LOGIN", nil, nil
}

func (l *loginSASLClient) Next(challenge []byte) ([]byte, error) {
	switch l.step {
	case 0:
		l.step++
		return []byte(l.username), nil
	case 1:
		l.step++
		return []byte(l.password), nil
	default:
		return nil, errors.New("unexpected LOGIN challenge")
	}
}

func (c *MailClient) ListFolders(ctx context.Context, creds MailCredentials) ([]FolderInfo, error) {
	client, cleanup, err := c.openIMAP(ctx, creds)
	if err != nil {
		return nil, err
	}
	defer func() {
		_ = client.Logout().Wait()
		cleanup()
	}()

	mailboxes, err := client.List("", "*", nil).Collect()
	if err != nil {
		return nil, fmt.Errorf("imap list folders: %w", err)
	}
	out := make([]FolderInfo, 0, len(mailboxes))
	for _, mb := range mailboxes {
		attrs := make([]string, 0, len(mb.Attrs))
		for _, a := range mb.Attrs {
			attrs = append(attrs, string(a))
		}
		out = append(out, FolderInfo{Name: mb.Mailbox, Attributes: attrs})
	}
	sort.Slice(out, func(i, j int) bool {
		if strings.EqualFold(out[i].Name, "INBOX") != strings.EqualFold(out[j].Name, "INBOX") {
			return strings.EqualFold(out[i].Name, "INBOX")
		}
		return out[i].Name < out[j].Name
	})
	return out, nil
}

func (c *MailClient) SearchEmails(ctx context.Context, creds MailCredentials, q SearchQuery) ([]SearchMessageSummary, error) {
	folder := strings.TrimSpace(q.Folder)
	if folder == "" {
		folder = "INBOX"
	}
	limit := q.Limit
	if limit <= 0 {
		limit = 20
	}
	if limit > 50 {
		limit = 50
	}

	client, cleanup, err := c.openIMAP(ctx, creds)
	if err != nil {
		return nil, err
	}
	defer func() {
		_ = client.Logout().Wait()
		cleanup()
	}()

	if _, err := client.Select(folder, &imap.SelectOptions{ReadOnly: true}).Wait(); err != nil {
		return nil, fmt.Errorf("imap select %q: %w", folder, err)
	}

	criteria := &imap.SearchCriteria{}
	if q.UnreadOnly {
		criteria.NotFlag = append(criteria.NotFlag, imap.FlagSeen)
	}
	if q.Since != nil {
		criteria.Since = q.Since.UTC()
	}
	if q.Before != nil {
		criteria.Before = q.Before.UTC()
	}
	if s := strings.TrimSpace(q.From); s != "" {
		criteria.Header = append(criteria.Header, imap.SearchCriteriaHeaderField{Key: "From", Value: s})
	}
	if s := strings.TrimSpace(q.To); s != "" {
		criteria.Header = append(criteria.Header, imap.SearchCriteriaHeaderField{Key: "To", Value: s})
	}
	if s := strings.TrimSpace(q.Subject); s != "" {
		criteria.Header = append(criteria.Header, imap.SearchCriteriaHeaderField{Key: "Subject", Value: s})
	}
	if s := strings.TrimSpace(q.Query); s != "" {
		criteria.Text = append(criteria.Text, s)
	}

	searchData, err := client.UIDSearch(criteria, nil).Wait()
	if err != nil {
		return nil, fmt.Errorf("imap uid search: %w", err)
	}
	uids := searchData.AllUIDs()
	if len(uids) == 0 {
		return []SearchMessageSummary{}, nil
	}
	// Take newest UIDs first.
	sort.Slice(uids, func(i, j int) bool { return uids[i] > uids[j] })
	if len(uids) > limit {
		uids = uids[:limit]
	}

	var uidSet imap.UIDSet
	for _, u := range uids {
		uidSet.AddNum(u)
	}

	fetchOpts := &imap.FetchOptions{
		UID:           true,
		Envelope:      true,
		Flags:         true,
		RFC822Size:    true,
		BodyStructure: &imap.FetchItemBodyStructure{Extended: false},
	}
	msgs, err := client.Fetch(uidSet, fetchOpts).Collect()
	if err != nil {
		return nil, fmt.Errorf("imap fetch summaries: %w", err)
	}

	out := make([]SearchMessageSummary, 0, len(msgs))
	for _, m := range msgs {
		item := SearchMessageSummary{
			UID:    uint32(m.UID),
			Folder: folder,
			Size:   m.RFC822Size,
		}
		if m.Envelope != nil {
			item.Subject = stripInvisibleUnicode(m.Envelope.Subject)
			item.MessageID = strings.TrimSpace(m.Envelope.MessageID)
			if !m.Envelope.Date.IsZero() {
				d := m.Envelope.Date.UTC()
				item.Date = &d
			}
			if len(m.Envelope.From) > 0 {
				item.From = formatIMAPAddress(m.Envelope.From[0])
			}
			for _, to := range m.Envelope.To {
				item.To = append(item.To, formatIMAPAddress(to))
			}
		}
		for _, fl := range m.Flags {
			item.Flags = append(item.Flags, string(fl))
		}
		if m.BodyStructure != nil {
			item.HasAttachments = bodyStructureHasAttachment(m.BodyStructure)
		}
		out = append(out, item)
	}
	sort.Slice(out, func(i, j int) bool { return out[i].UID > out[j].UID })
	return out, nil
}

func formatIMAPAddress(a imap.Address) string {
	addr := a.Addr()
	if strings.TrimSpace(a.Name) != "" {
		return fmt.Sprintf("%s <%s>", stripInvisibleUnicode(strings.TrimSpace(a.Name)), addr)
	}
	return addr
}

func bodyStructureHasAttachment(bs imap.BodyStructure) bool {
	if bs == nil {
		return false
	}
	switch v := bs.(type) {
	case *imap.BodyStructureSinglePart:
		if v.Disposition() != nil && strings.EqualFold(v.Disposition().Value, "attachment") {
			return true
		}
		if v.Params != nil && v.Params["name"] != "" && !strings.EqualFold(v.Type, "text") {
			return true
		}
		return false
	case *imap.BodyStructureMultiPart:
		for _, child := range v.Children {
			if bodyStructureHasAttachment(child) {
				return true
			}
		}
	}
	return false
}

func (c *MailClient) FetchRawEmail(ctx context.Context, creds MailCredentials, folder string, uid uint32) ([]byte, error) {
	folder = strings.TrimSpace(folder)
	if folder == "" {
		folder = "INBOX"
	}
	if uid == 0 {
		return nil, errors.New("uid must be positive")
	}

	client, cleanup, err := c.openIMAP(ctx, creds)
	if err != nil {
		return nil, err
	}
	defer func() {
		_ = client.Logout().Wait()
		cleanup()
	}()

	if _, err := client.Select(folder, &imap.SelectOptions{ReadOnly: true}).Wait(); err != nil {
		return nil, fmt.Errorf("imap select %q: %w", folder, err)
	}

	var uidSet imap.UIDSet
	uidSet.AddNum(imap.UID(uid))

	// Check RFC822 size first to avoid unbounded memory fetch on oversized messages.
	sizeMsgs, err := client.Fetch(uidSet, &imap.FetchOptions{UID: true, RFC822Size: true}).Collect()
	if err != nil {
		return nil, fmt.Errorf("imap fetch size: %w", err)
	}
	if len(sizeMsgs) == 0 {
		return nil, ErrEmailNotFound
	}
	if sizeMsgs[0].RFC822Size > MaxRawEmailBytes {
		return nil, fmt.Errorf("email size (%d bytes) exceeds safety limit (%d bytes)", sizeMsgs[0].RFC822Size, MaxRawEmailBytes)
	}

	bodySection := &imap.FetchItemBodySection{Peek: true}
	fetchCmd := client.Fetch(uidSet, &imap.FetchOptions{
		UID:         true,
		BodySection: []*imap.FetchItemBodySection{bodySection},
	})
	defer fetchCmd.Close()

	msg := fetchCmd.Next()
	if msg == nil {
		return nil, ErrEmailNotFound
	}
	var raw []byte
	for {
		item := msg.Next()
		if item == nil {
			break
		}
		if bd, ok := item.(imapclient.FetchItemDataBodySection); ok {
			b, rErr := io.ReadAll(io.LimitReader(bd.Literal, MaxRawEmailBytes+1))
			if rErr != nil {
				return nil, fmt.Errorf("read email body literal: %w", rErr)
			}
			if len(b) > MaxRawEmailBytes {
				return nil, fmt.Errorf("email body exceeded %d bytes safety cap", MaxRawEmailBytes)
			}
			raw = b
		}
	}
	if err := fetchCmd.Close(); err != nil {
		return nil, fmt.Errorf("imap fetch close: %w", err)
	}
	if len(raw) == 0 {
		return nil, ErrEmailNotFound
	}
	return raw, nil
}

func (c *MailClient) ReadEmail(ctx context.Context, creds MailCredentials, folder string, uid uint32) (ReadEmailResult, error) {
	raw, err := c.FetchRawEmail(ctx, creds, folder, uid)
	if err != nil {
		return ReadEmailResult{}, err
	}
	parsed, err := ParseMIMEMessage(raw, false)
	if err != nil {
		return ReadEmailResult{}, err
	}
	if strings.TrimSpace(folder) == "" {
		folder = "INBOX"
	}
	return ReadEmailResult{
		UID:           uid,
		Folder:        folder,
		Subject:       parsed.Subject,
		From:          parsed.From,
		To:            parsed.To,
		Cc:            parsed.Cc,
		Date:          parsed.Date,
		MessageID:     parsed.MessageID,
		InReplyTo:     parsed.InReplyTo,
		References:    parsed.References,
		BodyText:      parsed.BodyText,
		FreshBody:     parsed.FreshBody,
		QuotedHistory: parsed.QuotedHistory,
		Truncated:     parsed.Truncated,
		Attachments:   parsed.Attachments,
	}, nil
}

func (c *MailClient) DownloadAttachment(ctx context.Context, creds MailCredentials, folder string, uid uint32, partID string) (ParsedAttachmentData, error) {
	raw, err := c.FetchRawEmail(ctx, creds, folder, uid)
	if err != nil {
		return ParsedAttachmentData{}, err
	}
	parsed, err := ParseMIMEMessage(raw, true)
	if err != nil {
		return ParsedAttachmentData{}, err
	}
	att, ok := parsed.AttachmentByPartID(partID)
	if !ok {
		return ParsedAttachmentData{}, fmt.Errorf("attachment part %q not found", partID)
	}
	if len(att.Data) > MaxAttachmentBytes {
		return ParsedAttachmentData{}, fmt.Errorf("attachment exceeds 20 MiB limit")
	}
	return att, nil
}

// SendEmail transmits a validated RFC 5322 message via SMTP TLS/STARTTLS.
func (c *MailClient) SendEmail(ctx context.Context, creds MailCredentials, msg OutboundEmailMessage) error {
	raw, err := BuildRFC5322Message(msg)
	if err != nil {
		return err
	}
	recipients := make([]string, 0, len(msg.To)+len(msg.Cc)+len(msg.Bcc))
	for _, a := range msg.To {
		recipients = append(recipients, a.Address)
	}
	for _, a := range msg.Cc {
		recipients = append(recipients, a.Address)
	}
	for _, a := range msg.Bcc {
		recipients = append(recipients, a.Address)
	}

	client, cleanup, err := c.openSMTP(ctx, creds)
	if err != nil {
		return err
	}
	defer cleanup()

	if err := client.Mail(msg.FromAddress, nil); err != nil {
		return fmt.Errorf("smtp MAIL FROM failed: %w", err)
	}
	for _, rcpt := range recipients {
		if err := client.Rcpt(rcpt, nil); err != nil {
			return fmt.Errorf("smtp RCPT TO failed: %w", err)
		}
	}
	w, err := client.Data()
	if err != nil {
		return fmt.Errorf("smtp DATA failed: %w", err)
	}
	if _, err := io.Copy(w, bytes.NewReader(raw)); err != nil {
		_ = w.Close()
		return fmt.Errorf("%w: smtp write message failed: %v", ErrUncertainSendDelivery, err)
	}
	if err := w.Close(); err != nil {
		// Distinguish deterministic SMTP 4xx/5xx rejection from network/timeout uncertainty after DATA.
		var smtpErr *smtp.SMTPError
		if errors.As(err, &smtpErr) {
			return fmt.Errorf("smtp commit message rejected: %w", err)
		}
		return fmt.Errorf("%w: smtp commit message failed: %v", ErrUncertainSendDelivery, err)
	}
	_ = client.Quit()
	return nil
}

var ErrEmailNotFound = errors.New("email message not found")

// PolledEmailMessage is a newly arrived email fetched during incremental IMAP polling.
type PolledEmailMessage struct {
	UID           uint32                 `json:"uid"`
	Folder        string                 `json:"folder"`
	Subject       string                 `json:"subject"`
	From          string                 `json:"from"`
	FromAddress   string                 `json:"from_address"`
	To            []string               `json:"to,omitempty"`
	Cc            []string               `json:"cc,omitempty"`
	Date          *time.Time             `json:"date,omitempty"`
	MessageID     string                 `json:"message_id,omitempty"`
	AutoSubmitted string                 `json:"auto_submitted,omitempty"`
	Precedence    string                 `json:"precedence,omitempty"`
	BodyText      string                 `json:"body_text"`
	FreshBody     string                 `json:"fresh_body,omitempty"`
	Truncated     bool                   `json:"truncated,omitempty"`
	Attachments   []ParsedAttachmentMeta `json:"attachments,omitempty"`
}

// FolderPollSnapshot captures the IMAP folder state and any newly arrived messages after lastSeenUID.
type FolderPollSnapshot struct {
	UIDValidity        uint32
	UIDNext            uint32
	BaselineUID        int64
	BaselineReset      bool
	HighestObservedUID int64
	HasMore            bool
	Messages           []PolledEmailMessage
}

// PollFolder implements UIDNEXT-1 baseline initialization and incremental UID fetching.
// When initialized == false or UIDVALIDITY has changed, it establishes a fresh baseline at
// UIDNEXT-1 (never replaying historical messages) and returns zero messages.
func (c *MailClient) PollFolder(
	ctx context.Context,
	creds MailCredentials,
	folder string,
	initialized bool,
	prevUIDValidity int64,
	lastSeenUID int64,
	maxBatch int,
) (FolderPollSnapshot, error) {
	cleanFolder := strings.TrimSpace(folder)
	if cleanFolder == "" {
		cleanFolder = "INBOX"
	}
	if maxBatch <= 0 {
		maxBatch = 25
	}

	client, cleanup, err := c.openIMAP(ctx, creds)
	if err != nil {
		return FolderPollSnapshot{}, err
	}
	defer func() {
		_ = client.Logout().Wait()
		cleanup()
	}()

	sel, err := client.Select(cleanFolder, &imap.SelectOptions{ReadOnly: true}).Wait()
	if err != nil {
		return FolderPollSnapshot{}, fmt.Errorf("imap select %q: %w", cleanFolder, err)
	}

	uidValidity := sel.UIDValidity
	uidNext := uint32(sel.UIDNext)
	computeBaseline := func() (int64, error) {
		if uidNext > 0 {
			return int64(uidNext) - 1, nil
		}
		// Fallback when server omits UIDNEXT: find max existing UID without fetching bodies.
		sd, sErr := client.UIDSearch(&imap.SearchCriteria{}, nil).Wait()
		if sErr != nil {
			return 0, fmt.Errorf("imap uid search baseline: %w", sErr)
		}
		var maxU imap.UID
		for _, u := range sd.AllUIDs() {
			if u > maxU {
				maxU = u
			}
		}
		return int64(maxU), nil
	}

	// First sync or UIDVALIDITY changed: anchor strictly at UIDNEXT-1, zero historical replay.
	if !initialized || (prevUIDValidity > 0 && uint32(prevUIDValidity) != uidValidity) {
		base, bErr := computeBaseline()
		if bErr != nil {
			return FolderPollSnapshot{}, bErr
		}
		return FolderPollSnapshot{
			UIDValidity:        uidValidity,
			UIDNext:            uidNext,
			BaselineUID:        base,
			BaselineReset:      true,
			HighestObservedUID: base,
		}, nil
	}

	// Fast path: UIDNEXT did not advance beyond lastSeenUID.
	if uidNext > 0 && int64(uidNext)-1 <= lastSeenUID {
		return FolderPollSnapshot{
			UIDValidity:        uidValidity,
			UIDNext:            uidNext,
			BaselineUID:        lastSeenUID,
			HighestObservedUID: lastSeenUID,
		}, nil
	}

	// Search for UIDs strictly greater than lastSeenUID.
	var rangeSet imap.UIDSet
	startUID := imap.UID(1)
	if lastSeenUID >= 0 {
		startUID = imap.UID(lastSeenUID + 1)
	}
	rangeSet.AddRange(startUID, 0)
	searchData, err := client.UIDSearch(&imap.SearchCriteria{
		UID: []imap.UIDSet{rangeSet},
	}, nil).Wait()
	if err != nil {
		return FolderPollSnapshot{}, fmt.Errorf("imap poll uid search: %w", err)
	}

	rawUIDs := searchData.AllUIDs()
	newUIDs := make([]imap.UID, 0, len(rawUIDs))
	for _, u := range rawUIDs {
		if int64(u) > lastSeenUID {
			newUIDs = append(newUIDs, u)
		}
	}
	if len(newUIDs) == 0 {
		hi := lastSeenUID
		if uidNext > 0 && int64(uidNext)-1 > hi {
			hi = int64(uidNext) - 1
		}
		return FolderPollSnapshot{
			UIDValidity:        uidValidity,
			UIDNext:            uidNext,
			BaselineUID:        lastSeenUID,
			HighestObservedUID: hi,
		}, nil
	}

	sort.Slice(newUIDs, func(i, j int) bool { return newUIDs[i] < newUIDs[j] })
	hasMore := false
	if len(newUIDs) > maxBatch {
		newUIDs = newUIDs[:maxBatch]
		hasMore = true
	}

	// First check sizes to enforce MaxRawEmailBytes before pulling literals.
	var uidSet imap.UIDSet
	for _, u := range newUIDs {
		uidSet.AddNum(u)
	}
	sizeMsgs, err := client.Fetch(uidSet, &imap.FetchOptions{UID: true, RFC822Size: true}).Collect()
	if err != nil {
		return FolderPollSnapshot{}, fmt.Errorf("imap poll fetch sizes: %w", err)
	}
	oversized := make(map[imap.UID]bool)
	for _, sm := range sizeMsgs {
		if sm.RFC822Size > MaxRawEmailBytes {
			oversized[sm.UID] = true
		}
	}

	var fetchSet imap.UIDSet
	fetchCount := 0
	for _, u := range newUIDs {
		if !oversized[u] {
			fetchSet.AddNum(u)
			fetchCount++
		}
	}

	highestUID := lastSeenUID
	for _, u := range newUIDs {
		if int64(u) > highestUID {
			highestUID = int64(u)
		}
	}
	if !hasMore && uidNext > 0 && int64(uidNext)-1 > highestUID {
		highestUID = int64(uidNext) - 1
	}

	messages := make([]PolledEmailMessage, 0, fetchCount)
	if fetchCount > 0 {
		bodySection := &imap.FetchItemBodySection{Peek: true}
		fetchCmd := client.Fetch(fetchSet, &imap.FetchOptions{
			UID:         true,
			BodySection: []*imap.FetchItemBodySection{bodySection},
		})
		for {
			msg := fetchCmd.Next()
			if msg == nil {
				break
			}
			var (
				msgUID uint32
				raw    []byte
			)
			for {
				item := msg.Next()
				if item == nil {
					break
				}
				switch v := item.(type) {
				case imapclient.FetchItemDataUID:
					msgUID = uint32(v.UID)
				case imapclient.FetchItemDataBodySection:
					b, rErr := io.ReadAll(io.LimitReader(v.Literal, MaxRawEmailBytes+1))
					if rErr == nil && len(b) <= MaxRawEmailBytes {
						raw = b
					}
				}
			}
			if msgUID == 0 || int64(msgUID) <= lastSeenUID || len(raw) == 0 {
				continue
			}
			parsed, pErr := ParseMIMEMessage(raw, false)
			if pErr != nil {
				continue
			}
			fromAddr := extractBareEmailAddress(parsed.From)
			messages = append(messages, PolledEmailMessage{
				UID:           msgUID,
				Folder:        cleanFolder,
				Subject:       parsed.Subject,
				From:          parsed.From,
				FromAddress:   fromAddr,
				To:            parsed.To,
				Cc:            parsed.Cc,
				Date:          parsed.Date,
				MessageID:     parsed.MessageID,
				AutoSubmitted: parsed.AutoSubmitted,
				Precedence:    parsed.Precedence,
				BodyText:      parsed.BodyText,
				FreshBody:     parsed.FreshBody,
				Truncated:     parsed.Truncated,
				Attachments:   parsed.Attachments,
			})
		}
		if err := fetchCmd.Close(); err != nil {
			return FolderPollSnapshot{}, fmt.Errorf("imap poll fetch close: %w", err)
		}
	}

	sort.Slice(messages, func(i, j int) bool { return messages[i].UID < messages[j].UID })
	return FolderPollSnapshot{
		UIDValidity:        uidValidity,
		UIDNext:            uidNext,
		BaselineUID:        lastSeenUID,
		HighestObservedUID: highestUID,
		HasMore:            hasMore,
		Messages:           messages,
	}, nil
}

func extractBareEmailAddress(raw string) string {
	trimmed := strings.TrimSpace(raw)
	if trimmed == "" {
		return ""
	}
	if parsed, err := mail.ParseAddress(trimmed); err == nil && parsed != nil {
		return strings.ToLower(strings.TrimSpace(parsed.Address))
	}
	if start := strings.LastIndex(trimmed, "<"); start >= 0 {
		if end := strings.Index(trimmed[start:], ">"); end > 1 {
			return strings.ToLower(strings.TrimSpace(trimmed[start+1 : start+end]))
		}
	}
	return strings.ToLower(trimmed)
}
