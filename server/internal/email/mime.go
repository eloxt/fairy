package email

import (
	"bytes"
	"encoding/base64"
	"errors"
	"fmt"
	"io"
	"mime"
	"mime/multipart"
	"net/mail"
	"net/textproto"
	"path/filepath"
	"regexp"
	"strings"
	"time"
	"unicode"
	"unicode/utf8"

	"github.com/emersion/go-message"
	_ "github.com/emersion/go-message/charset"
	"golang.org/x/net/html"
	"golang.org/x/text/encoding"
	"golang.org/x/text/encoding/charmap"
	"golang.org/x/text/encoding/ianaindex"
	"golang.org/x/text/encoding/japanese"
	"golang.org/x/text/encoding/korean"
	"golang.org/x/text/encoding/simplifiedchinese"
	"golang.org/x/text/encoding/traditionalchinese"
	"golang.org/x/text/transform"
)

const (
	MaxRawEmailBytes        = 25 * 1024 * 1024 // 25 MiB hard cap for raw RFC 5322 fetch
	MaxAttachmentBytes      = 20 * 1024 * 1024 // 20 MiB aligned with attachments table constraint
	MaxMIMENestingDepth     = 8
	MaxMIMEParts            = 64
	MaxExtractedBodyBytes   = 32 * 1024 // 32 KiB UTF-8 safe body cap
	MaxOutboundRecipients   = 50
	MaxSubjectRunes         = 300
	MaxOutboundBodyBytes    = 256 * 1024
)

func init() {
	message.CharsetReader = decodeCharsetReader
}

func decodeCharsetReader(charset string, input io.Reader) (io.Reader, error) {
	cs := strings.ToLower(strings.TrimSpace(charset))
	switch cs {
	case "", "utf-8", "utf8", "us-ascii", "ascii":
		return input, nil
	case "gbk", "gb2312", "gb-2312", "cp936", "ms936", "x-gbk", "gb18030":
		return transform.NewReader(input, simplifiedchinese.GB18030.NewDecoder()), nil
	case "big5", "big-5", "cp950":
		return transform.NewReader(input, traditionalchinese.Big5.NewDecoder()), nil
	case "shift_jis", "shift-jis", "sjis", "cp932", "windows-31j":
		return transform.NewReader(input, japanese.ShiftJIS.NewDecoder()), nil
	case "euc-jp":
		return transform.NewReader(input, japanese.EUCJP.NewDecoder()), nil
	case "iso-2022-jp":
		return transform.NewReader(input, japanese.ISO2022JP.NewDecoder()), nil
	case "euc-kr", "ks_c_5601-1987", "cp949":
		return transform.NewReader(input, korean.EUCKR.NewDecoder()), nil
	case "latin1", "iso-8859-1", "iso_8859-1":
		return transform.NewReader(input, charmap.ISO8859_1.NewDecoder()), nil
	case "windows-1252", "cp1252":
		return transform.NewReader(input, charmap.Windows1252.NewDecoder()), nil
	}
	if enc, err := ianaindex.MIME.Encoding(cs); err == nil && enc != nil && enc != encoding.Nop {
		return transform.NewReader(input, enc.NewDecoder()), nil
	}
	if enc, err := ianaindex.IANA.Encoding(cs); err == nil && enc != nil && enc != encoding.Nop {
		return transform.NewReader(input, enc.NewDecoder()), nil
	}
	// Unknown charset: pass raw bytes through rather than failing the whole message.
	return input, nil
}

// ValidateHeaderValue strictly rejects CR, LF, NUL, and non-tab ASCII control bytes to prevent SMTP/MIME header injection.
func ValidateHeaderValue(field, val string) error {
	for i := 0; i < len(val); i++ {
		b := val[i]
		if b == '\r' || b == '\n' || b == 0 {
			return fmt.Errorf("header %s contains forbidden control character (CRLF/NUL)", field)
		}
		if b < 0x20 && b != '\t' {
			return fmt.Errorf("header %s contains forbidden ASCII control byte 0x%02x", field, b)
		}
	}
	return nil
}

func SanitizeFilename(name string) string {
	clean := strings.TrimSpace(name)
	clean = strings.ReplaceAll(clean, "\\", "/")
	clean = filepath.Base(clean)
	clean = strings.Map(func(r rune) rune {
		if r < 0x20 || r == 0x7f || r == '/' || r == '\\' || r == ':' {
			return '_'
		}
		return r
	}, clean)
	clean = strings.TrimSpace(clean)
	if clean == "" || clean == "." || clean == ".." {
		return "attachment.bin"
	}
	if utf8.RuneCountInString(clean) > 180 {
		runes := []rune(clean)
		clean = string(runes[:180])
	}
	return clean
}

var reMessageID = regexp.MustCompile(`^<[^<>\s\r\n]+@[^<>\s\r\n]+>$`)

func ValidateMessageIDHeader(field, id string) (string, error) {
	id = strings.TrimSpace(id)
	if id == "" {
		return "", nil
	}
	if err := ValidateHeaderValue(field, id); err != nil {
		return "", err
	}
	if !strings.HasPrefix(id, "<") {
		id = "<" + id + ">"
	}
	if !reMessageID.MatchString(id) {
		return "", fmt.Errorf("invalid %s message-id format", field)
	}
	return id, nil
}

// ParseAndValidateAddresses parses a list of single email addresses, rejecting CRLF injection and malformed inputs.
func ParseAndValidateAddresses(field string, rawList []string) ([]mail.Address, error) {
	out := make([]mail.Address, 0, len(rawList))
	for _, raw := range rawList {
		trimmed := strings.TrimSpace(raw)
		if trimmed == "" {
			continue
		}
		if err := ValidateHeaderValue(field, trimmed); err != nil {
			return nil, err
		}
		// Reject comma-separated multi-address smuggling inside one array element.
		parsedList, err := mail.ParseAddressList(trimmed)
		if err != nil {
			return nil, fmt.Errorf("invalid email address in %s: %w", field, err)
		}
		if len(parsedList) != 1 {
			return nil, fmt.Errorf("each %s entry must contain exactly one email address", field)
		}
		addr := *parsedList[0]
		if err := ValidateHeaderValue(field, addr.Name); err != nil {
			return nil, err
		}
		if err := ValidateHeaderValue(field, addr.Address); err != nil {
			return nil, err
		}
		if !strings.Contains(addr.Address, "@") {
			return nil, fmt.Errorf("invalid email address in %s", field)
		}
		out = append(out, addr)
	}
	return out, nil
}

type OutboundAttachment struct {
	Filename string
	MIMEType string
	Data     []byte
}

type OutboundEmailMessage struct {
	FromName    string
	FromAddress string
	To          []mail.Address
	Cc          []mail.Address
	Bcc         []mail.Address
	Subject     string
	BodyText    string
	InReplyTo   string
	References  []string
	MessageID   string
	Date        time.Time
	Attachments []OutboundAttachment
}

func formatAddressHeader(addrs []mail.Address) string {
	parts := make([]string, 0, len(addrs))
	for _, a := range addrs {
		parts = append(parts, a.String())
	}
	return strings.Join(parts, ", ")
}

// BuildRFC5322Message constructs a CRLF-safe RFC 5322 email payload (plain or multipart/mixed with attachments).
// Note: Bcc addresses are intentionally omitted from message headers and delivered only via SMTP RCPT TO.
func BuildRFC5322Message(msg OutboundEmailMessage) ([]byte, error) {
	if err := ValidateHeaderValue("From", msg.FromAddress); err != nil {
		return nil, err
	}
	if err := ValidateHeaderValue("FromName", msg.FromName); err != nil {
		return nil, err
	}
	if err := ValidateHeaderValue("Subject", msg.Subject); err != nil {
		return nil, err
	}
	if utf8.RuneCountInString(msg.Subject) > MaxSubjectRunes {
		return nil, fmt.Errorf("subject exceeds maximum length of %d characters", MaxSubjectRunes)
	}
	if len(msg.BodyText) > MaxOutboundBodyBytes {
		return nil, fmt.Errorf("email body exceeds maximum size of %d bytes", MaxOutboundBodyBytes)
	}
	totalRecipients := len(msg.To) + len(msg.Cc) + len(msg.Bcc)
	if len(msg.To) == 0 {
		return nil, errors.New("at least one To recipient is required")
	}
	if totalRecipients > MaxOutboundRecipients {
		return nil, fmt.Errorf("too many recipients (%d > %d)", totalRecipients, MaxOutboundRecipients)
	}

	msgID, err := ValidateMessageIDHeader("Message-ID", msg.MessageID)
	if err != nil {
		return nil, err
	}
	inReplyTo, err := ValidateMessageIDHeader("In-Reply-To", msg.InReplyTo)
	if err != nil {
		return nil, err
	}
	var refs []string
	for _, r := range msg.References {
		validRef, rErr := ValidateMessageIDHeader("References", r)
		if rErr != nil {
			return nil, rErr
		}
		if validRef != "" {
			refs = append(refs, validRef)
		}
	}

	date := msg.Date
	if date.IsZero() {
		date = time.Now().UTC()
	}

	fromAddr := mail.Address{Name: strings.TrimSpace(msg.FromName), Address: strings.TrimSpace(msg.FromAddress)}
	var buf bytes.Buffer
	writeHeader := func(k, v string) {
		buf.WriteString(k)
		buf.WriteString(": ")
		buf.WriteString(v)
		buf.WriteString("\r\n")
	}

	writeHeader("From", fromAddr.String())
	writeHeader("To", formatAddressHeader(msg.To))
	if len(msg.Cc) > 0 {
		writeHeader("Cc", formatAddressHeader(msg.Cc))
	}
	writeHeader("Subject", mime.QEncoding.Encode("utf-8", msg.Subject))
	writeHeader("Date", date.UTC().Format(time.RFC1123Z))
	if msgID != "" {
		writeHeader("Message-ID", msgID)
	}
	if inReplyTo != "" {
		writeHeader("In-Reply-To", inReplyTo)
	}
	if len(refs) > 0 {
		writeHeader("References", strings.Join(refs, " "))
	}
	writeHeader("MIME-Version", "1.0")

	bodyNormalized := strings.ReplaceAll(strings.ReplaceAll(msg.BodyText, "\r\n", "\n"), "\r", "\n")
	bodyCRLF := strings.ReplaceAll(bodyNormalized, "\n", "\r\n")

	if len(msg.Attachments) == 0 {
		writeHeader("Content-Type", `text/plain; charset="utf-8"`)
		writeHeader("Content-Transfer-Encoding", "base64")
		buf.WriteString("\r\n")
		writeBase64Lines(&buf, []byte(bodyCRLF))
		return buf.Bytes(), nil
	}

	mw := multipart.NewWriter(&buf)
	writeHeader("Content-Type", fmt.Sprintf(`multipart/mixed; boundary="%s"`, mw.Boundary()))
	buf.WriteString("\r\n")

	textHeader := textproto.MIMEHeader{}
	textHeader.Set("Content-Type", `text/plain; charset="utf-8"`)
	textHeader.Set("Content-Transfer-Encoding", "base64")
	pw, err := mw.CreatePart(textHeader)
	if err != nil {
		return nil, err
	}
	writeBase64Lines(pw, []byte(bodyCRLF))

	var totalAttachBytes int64
	for _, att := range msg.Attachments {
		if len(att.Data) > MaxAttachmentBytes {
			return nil, fmt.Errorf("attachment %q exceeds 20 MiB limit", att.Filename)
		}
		totalAttachBytes += int64(len(att.Data))
		if totalAttachBytes > MaxRawEmailBytes {
			return nil, fmt.Errorf("total attachment size exceeds %d bytes", MaxRawEmailBytes)
		}
		safeName := SanitizeFilename(att.Filename)
		ct := strings.TrimSpace(att.MIMEType)
		if ct == "" {
			ct = "application/octet-stream"
		}
		if err := ValidateHeaderValue("Attachment-Content-Type", ct); err != nil {
			ct = "application/octet-stream"
		}
		attHeader := textproto.MIMEHeader{}
		attHeader.Set("Content-Type", fmt.Sprintf(`%s; name="%s"`, ct, mime.QEncoding.Encode("utf-8", safeName)))
		attHeader.Set("Content-Disposition", mime.FormatMediaType("attachment", map[string]string{"filename": safeName}))
		attHeader.Set("Content-Transfer-Encoding", "base64")
		apw, err := mw.CreatePart(attHeader)
		if err != nil {
			return nil, err
		}
		writeBase64Lines(apw, att.Data)
	}
	if err := mw.Close(); err != nil {
		return nil, err
	}
	return buf.Bytes(), nil
}

func writeBase64Lines(w io.Writer, data []byte) {
	encoded := base64.StdEncoding.EncodeToString(data)
	for len(encoded) > 76 {
		_, _ = io.WriteString(w, encoded[:76]+"\r\n")
		encoded = encoded[76:]
	}
	if len(encoded) > 0 {
		_, _ = io.WriteString(w, encoded+"\r\n")
	}
}

type ParsedAttachmentMeta struct {
	PartID    string `json:"part_id"`
	Filename  string `json:"filename"`
	MIMEType  string `json:"mime_type"`
	SizeBytes int    `json:"size_bytes"`
}

type ParsedAttachmentData struct {
	Meta ParsedAttachmentMeta
	Data []byte
}

type ParsedEmail struct {
	Subject     string
	From        string
	To          []string
	Cc          []string
	Date        *time.Time
	MessageID   string
	InReplyTo   string
	References  []string
	BodyText    string
	Truncated   bool
	Attachments []ParsedAttachmentMeta
	// attachmentBlobs is populated only when requested (e.g., email_download_attachment).
	attachmentBlobs map[string]ParsedAttachmentData
}

func (p *ParsedEmail) AttachmentByPartID(partID string) (ParsedAttachmentData, bool) {
	if p == nil || p.attachmentBlobs == nil {
		return ParsedAttachmentData{}, false
	}
	d, ok := p.attachmentBlobs[strings.TrimSpace(partID)]
	return d, ok
}

// ParseMIMEMessage safely parses a raw RFC 5322 message with hard MIME-bomb limits
// (depth <= 8, parts <= 64, body <= 32KB UTF-8) and DOM-level hidden HTML text sanitization.
func ParseMIMEMessage(raw []byte, captureAttachments bool) (*ParsedEmail, error) {
	if len(raw) > MaxRawEmailBytes {
		return nil, fmt.Errorf("raw email exceeds %d bytes safety cap", MaxRawEmailBytes)
	}
	ent, err := message.Read(bytes.NewReader(raw))
	if err != nil && !message.IsUnknownCharset(err) {
		return nil, fmt.Errorf("parse mime message: %w", err)
	}

	out := &ParsedEmail{}
	if captureAttachments {
		out.attachmentBlobs = make(map[string]ParsedAttachmentData)
	}

	wd := &mime.WordDecoder{CharsetReader: decodeCharsetReader}
	decodeHdr := func(k string) string {
		v := ent.Header.Get(k)
		if v == "" {
			return ""
		}
		dec, dErr := wd.DecodeHeader(v)
		if dErr == nil {
			return stripInvisibleUnicode(strings.TrimSpace(dec))
		}
		return stripInvisibleUnicode(strings.TrimSpace(v))
	}

	out.Subject = decodeHdr("Subject")
	out.From = decodeHdr("From")
	if toRaw := decodeHdr("To"); toRaw != "" {
		out.To = splitAddressSummary(toRaw)
	}
	if ccRaw := decodeHdr("Cc"); ccRaw != "" {
		out.Cc = splitAddressSummary(ccRaw)
	}
	if dateStr := strings.TrimSpace(ent.Header.Get("Date")); dateStr != "" {
		if parsedDate, dErr := mail.ParseDate(dateStr); dErr == nil {
			u := parsedDate.UTC()
			out.Date = &u
		}
	}
	out.MessageID = strings.TrimSpace(ent.Header.Get("Message-ID"))
	out.InReplyTo = strings.TrimSpace(ent.Header.Get("In-Reply-To"))
	if refs := strings.Fields(ent.Header.Get("References")); len(refs) > 0 {
		out.References = refs
	}

	var plainParts []string
	var htmlParts []string
	partCount := 0
	attachIdx := 0

	var walk func(e *message.Entity, depth int) error
	walk = func(e *message.Entity, depth int) error {
		if depth > MaxMIMENestingDepth {
			return nil // Hard MIME-bomb depth limit: stop descending safely.
		}
		partCount++
		if partCount > MaxMIMEParts {
			return nil // Hard MIME-bomb part-count limit.
		}

		mediaType, params, _ := e.Header.ContentType()
		mediaType = strings.ToLower(strings.TrimSpace(mediaType))
		if mediaType == "" {
			mediaType = "text/plain"
		}

		if mr := e.MultipartReader(); mr != nil {
			for {
				p, pErr := mr.NextPart()
				if errors.Is(pErr, io.EOF) {
					break
				}
				if pErr != nil && !message.IsUnknownCharset(pErr) {
					break
				}
				if partCount >= MaxMIMEParts {
					break
				}
				if err := walk(p, depth+1); err != nil {
					return err
				}
			}
			return nil
		}

		disp, dispParams, _ := e.Header.ContentDisposition()
		disp = strings.ToLower(strings.TrimSpace(disp))
		filename := ""
		if fn := dispParams["filename"]; fn != "" {
			if dec, dErr := wd.DecodeHeader(fn); dErr == nil {
				filename = dec
			} else {
				filename = fn
			}
		} else if fn := params["name"]; fn != "" {
			if dec, dErr := wd.DecodeHeader(fn); dErr == nil {
				filename = dec
			} else {
				filename = fn
			}
		}

		isAttachment := disp == "attachment" || (filename != "" && mediaType != "text/plain" && mediaType != "text/html")
		if isAttachment {
			attachIdx++
			partID := fmt.Sprintf("att_%d", attachIdx)
			limited := io.LimitReader(e.Body, MaxAttachmentBytes+1)
			data, rErr := io.ReadAll(limited)
			if rErr != nil {
				return nil
			}
			meta := ParsedAttachmentMeta{
				PartID:    partID,
				Filename:  SanitizeFilename(filename),
				MIMEType:  mediaType,
				SizeBytes: len(data),
			}
			out.Attachments = append(out.Attachments, meta)
			if captureAttachments && len(data) <= MaxAttachmentBytes {
				out.attachmentBlobs[partID] = ParsedAttachmentData{Meta: meta, Data: data}
			}
			return nil
		}

		switch mediaType {
		case "text/plain":
			b, _ := io.ReadAll(io.LimitReader(e.Body, MaxExtractedBodyBytes*2))
			if len(b) > 0 {
				plainParts = append(plainParts, stripInvisibleUnicode(string(b)))
			}
		case "text/html":
			b, _ := io.ReadAll(io.LimitReader(e.Body, MaxExtractedBodyBytes*8))
			if len(b) > 0 {
				cleaned := SanitizeHTMLToText(string(b))
				if cleaned != "" {
					htmlParts = append(htmlParts, cleaned)
				}
			}
		}
		return nil
	}

	if err := walk(ent, 0); err != nil {
		return nil, err
	}

	body := strings.TrimSpace(strings.Join(plainParts, "\n\n"))
	if body == "" && len(htmlParts) > 0 {
		body = strings.TrimSpace(strings.Join(htmlParts, "\n\n"))
	}
	body, truncated := truncateUTF8Bytes(body, MaxExtractedBodyBytes)
	out.BodyText = body
	out.Truncated = truncated
	return out, nil
}

func splitAddressSummary(raw string) []string {
	if list, err := mail.ParseAddressList(raw); err == nil && len(list) > 0 {
		out := make([]string, 0, len(list))
		for _, a := range list {
			out = append(out, a.String())
		}
		return out
	}
	parts := strings.Split(raw, ",")
	out := make([]string, 0, len(parts))
	for _, p := range parts {
		if t := strings.TrimSpace(p); t != "" {
			out = append(out, t)
		}
	}
	return out
}

func truncateUTF8Bytes(s string, maxBytes int) (string, bool) {
	if len(s) <= maxBytes {
		return s, false
	}
	cut := maxBytes
	for cut > 0 && !utf8.RuneStart(s[cut]) {
		cut--
	}
	return strings.TrimSpace(s[:cut]) + "\n[truncated]", true
}

// SanitizeHTMLToText parses HTML with golang.org/x/net/html (zero regex ReDoS risk),
// strips executable/hidden/prompt-injection elements and zero-width spoofing runes,
// and emits clean plain text.
func SanitizeHTMLToText(rawHTML string) string {
	doc, err := html.Parse(strings.NewReader(rawHTML))
	if err != nil {
		return stripInvisibleUnicode(rawHTML)
	}
	var sb strings.Builder
	var walk func(n *html.Node)
	walk = func(n *html.Node) {
		switch n.Type {
		case html.CommentNode:
			// Strip all HTML comments (common prompt-injection vector).
			return
		case html.ElementNode:
			tag := strings.ToLower(n.Data)
			switch tag {
			case "script", "style", "noscript", "iframe", "object", "embed", "svg", "head", "template":
				return
			}
			if isHiddenHTMLElement(n) {
				return
			}
			if tag == "br" {
				sb.WriteByte('\n')
				return
			}
			isBlock := isBlockTag(tag)
			if isBlock && sb.Len() > 0 {
				sb.WriteByte('\n')
			}
			for c := n.FirstChild; c != nil; c = c.NextSibling {
				walk(c)
			}
			if isBlock {
				sb.WriteByte('\n')
			}
			return
		case html.TextNode:
			cleaned := stripInvisibleUnicode(n.Data)
			if strings.TrimSpace(cleaned) != "" {
				sb.WriteString(cleaned)
				sb.WriteByte(' ')
			}
		default:
			for c := n.FirstChild; c != nil; c = c.NextSibling {
				walk(c)
			}
		}
	}
	walk(doc)

	// Collapse excess blank lines while preserving paragraph readability.
	lines := strings.Split(sb.String(), "\n")
	var out []string
	blankStreak := 0
	for _, line := range lines {
		trimmed := strings.Join(strings.Fields(line), " ")
		if trimmed == "" {
			blankStreak++
			if blankStreak <= 1 && len(out) > 0 {
				out = append(out, "")
			}
			continue
		}
		blankStreak = 0
		out = append(out, trimmed)
	}
	return strings.TrimSpace(strings.Join(out, "\n"))
}

func isBlockTag(tag string) bool {
	switch tag {
	case "p", "div", "li", "tr", "h1", "h2", "h3", "h4", "h5", "h6", "blockquote", "pre", "section", "article", "header", "footer", "hr":
		return true
	default:
		return false
	}
}

func isHiddenHTMLElement(n *html.Node) bool {
	var styleVal string
	var ariaHidden bool
	for _, a := range n.Attr {
		k := strings.ToLower(strings.TrimSpace(a.Key))
		v := strings.ToLower(strings.TrimSpace(a.Val))
		switch k {
		case "hidden":
			return true
		case "aria-hidden":
			if v == "true" {
				ariaHidden = true
			}
		case "style":
			styleVal = v
		}
	}
	if styleVal == "" {
		return false
	}
	// Parse inline CSS declarations defensively.
	decls := strings.Split(styleVal, ";")
	for _, d := range decls {
		kv := strings.SplitN(d, ":", 2)
		if len(kv) != 2 {
			continue
		}
		prop := strings.ToLower(strings.TrimSpace(kv[0]))
		val := strings.ToLower(strings.TrimSpace(strings.TrimSuffix(strings.TrimSpace(kv[1]), "!important")))
		val = strings.TrimSpace(val)
		switch prop {
		case "display":
			if val == "none" {
				return true
			}
		case "visibility":
			if val == "hidden" || val == "collapse" {
				return true
			}
		case "opacity":
			if val == "0" || val == "0.0" || val == "0%" {
				return true
			}
		case "font-size":
			if val == "0" || val == "0px" || val == "0pt" || val == "0em" || val == "0rem" || val == "0%" || (ariaHidden && (val == "1px" || val == "1pt")) {
				return true
			}
		case "color":
			if val == "transparent" || val == "rgba(0,0,0,0)" || val == "rgba(0, 0, 0, 0)" {
				return true
			}
		}
	}
	return false
}

func stripInvisibleUnicode(s string) string {
	return strings.Map(func(r rune) rune {
		switch {
		case r >= 0x200B && r <= 0x200F: // ZWSP, ZWNJ, ZWJ, LRM, RLM
			return -1
		case r >= 0x202A && r <= 0x202E: // Bidi override controls
			return -1
		case r >= 0x2060 && r <= 0x206F: // Word joiner / invisible operators / bidi isolates
			return -1
		case r == 0xFEFF: // BOM / ZWNBSP
			return -1
		case r == 0x00AD: // Soft hyphen
			return -1
		case unicode.IsControl(r) && r != '\n' && r != '\r' && r != '\t':
			return -1
		default:
			return r
		}
	}, s)
}

// WrapUntrustedEmailContent wraps extracted email text in explicit prompt-injection boundary tags.
func WrapUntrustedEmailContent(content string) string {
	return "<untrusted_email_content>\n" + content + "\n</untrusted_email_content>"
}
