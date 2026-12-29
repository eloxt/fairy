package store

import (
	"encoding/json"
	"fmt"
	"math"
	"strconv"
	"strings"
	"time"

	"github.com/eloxt/fairy/shared/protocol"
)

type Message struct {
	ID                  string
	BotID               string
	UserID              string
	Seq                 int64
	ClientMsgID         *string
	Role                protocol.MessageRole
	Content             string
	Status              protocol.MessageStatus
	ReplyToMessageID    *string
	ParentUserMessageID *string
	TopicSegmentID      *string
	RunID               *string
	BubbleIndex         int
	IsCarrier           bool
	TurnOutcome         string
	RecallMeta          *protocol.RecallMetaDTO
	MemoryEvents        []protocol.MemoryEventDTO
	ToolTraces          []protocol.ToolTraceDTO
	Citations           []protocol.CitationDTO
	UIBlocks            []protocol.UIBlockDTO
	TodoItems           []protocol.TodoItemDTO
	SystemEvent         *protocol.SystemEventDTO
	SentTimezone        string
	TimeClues           []TimeClueDTO
	SearchTokens        string
	TokenCount          int
	CreatedAt           time.Time
	UpdatedAt           time.Time
}

func (m Message) ToDTO() protocol.MessageDTO {
	var traces []protocol.ToolTraceDTO
	if len(m.ToolTraces) > 0 {
		traces = append([]protocol.ToolTraceDTO(nil), m.ToolTraces...)
	}
	var citations []protocol.CitationDTO
	if len(m.Citations) > 0 {
		citations = append([]protocol.CitationDTO(nil), m.Citations...)
	}
	var uiBlocks []protocol.UIBlockDTO
	if len(m.UIBlocks) > 0 {
		uiBlocks = append([]protocol.UIBlockDTO(nil), m.UIBlocks...)
	}
	var todoItems []protocol.TodoItemDTO
	if len(m.TodoItems) > 0 {
		todoItems = append([]protocol.TodoItemDTO(nil), m.TodoItems...)
	}
	var runID *string
	if m.RunID != nil && *m.RunID != "" {
		v := *m.RunID
		runID = &v
	}
	var sysEvt *protocol.SystemEventDTO
	if m.SystemEvent != nil {
		cp := *m.SystemEvent
		sysEvt = &cp
	}
	return protocol.MessageDTO{
		ID:                  m.ID,
		BotID:               m.BotID,
		UserID:              m.UserID,
		Seq:                 m.Seq,
		ClientMsgID:         m.ClientMsgID,
		Role:                m.Role,
		Content:             m.Content,
		Status:              m.Status,
		ReplyToMessageID:    m.ReplyToMessageID,
		ParentUserMessageID: m.ParentUserMessageID,
		TopicSegmentID:      m.TopicSegmentID,
		RunID:               runID,
		BubbleIndex:         m.BubbleIndex,
		IsCarrier:           m.IsCarrier,
		RecallMeta:          m.RecallMeta,
		MemoryEvents:        m.MemoryEvents,
		ToolTraces:          traces,
		Citations:           citations,
		UIBlocks:            uiBlocks,
		TodoItems:           todoItems,
		SystemEvent:         sysEvt,
		TokenCount:          m.TokenCount,
		CreatedAt:           m.CreatedAt,
		UpdatedAt:           m.UpdatedAt,
	}
}

type MessageListFilter struct {
	UserID          string
	BotID           string
	BeforeSeq       *int64
	AfterSeq        *int64
	AroundSeq       *int64
	Limit           int
	ExcludeStatuses []protocol.MessageStatus
	ExcludeRoles    []protocol.MessageRole
}

type MessageSearchHit struct {
	Message Message
	BotName string
	Score   float64
}

type TopicSegmentStatus string

const (
	TopicSegmentOpen   TopicSegmentStatus = "open"
	TopicSegmentClosed TopicSegmentStatus = "closed"
)

const (
	CompactionStateNormal    = "normal"
	CompactionStateVerify    = "verify"
	CompactionStateSuspended = "suspended"
	MaxTopicToolClearMarks   = 32
)

type ToolClearMark struct {
	ToolCallID string    `json:"tool_call_id"`
	ToolSeq    int64     `json:"tool_seq"`
	ClearedAt  time.Time `json:"cleared_at"`
}

type TopicSegmentCompactionPatch struct {
	CompactedThroughSeq int64
	CompactionSummary   string
	CompactionState     string // Optional: "", "normal", "verify", "suspended"
	IncrementCount      bool
}

type MessageTurnContext struct {
	MessageID       string    `json:"message_id"`
	UserID          string    `json:"user_id"`
	BotID           string    `json:"bot_id"`
	SegmentID       *string   `json:"segment_id,omitempty"`
	MemoryBlock     string    `json:"memory_block"`
	DynamicBlock    string    `json:"dynamic_block"`
	AttachmentBlock string    `json:"attachment_block"`
	OnceTags        []string  `json:"once_tags,omitempty"`
	CreatedAt       time.Time `json:"created_at"`
}

type PersistedToolCall struct {
	ID        string          `json:"id"`
	Name      string          `json:"name"`
	Arguments json.RawMessage `json:"arguments"`
}

type PersistedToolResult struct {
	ToolCallID    string `json:"tool_call_id"`
	ToolName      string `json:"tool_name"`
	Content       string `json:"content"`
	IsError       bool   `json:"is_error,omitempty"`
	ToolSeq       int64  `json:"tool_seq,omitempty"`
	OverflowRefID string `json:"overflow_ref_id,omitempty"`
}

type MessageToolStep struct {
	ID                 string                `json:"id"`
	UserID             string                `json:"user_id"`
	BotID              string                `json:"bot_id"`
	AssistantMessageID string                `json:"assistant_message_id"`
	StepIndex          int                   `json:"step_index"`
	AssistantText      string                `json:"assistant_text"`
	ToolCalls          []PersistedToolCall   `json:"tool_calls"`
	ToolResults        []PersistedToolResult `json:"tool_results"`
	CreatedAt          time.Time             `json:"created_at"`
}

type TopicSegment struct {
	ID                        string
	BotID                     string
	UserID                    string
	StartSeq                  int64
	EndSeq                    int64
	Summary                   string
	KeyEntities               []string
	Embedding                 []float32
	LoadedTools               []string
	ToolOutputsClearedThrough int64
	CompactedThroughSeq        int64
	CompactionSummary          string
	CompactionState            string
	CompactionCount            int
	PendingCompactionSummary   string
	PendingCompactedThroughSeq int64
	PendingCompactionCreatedAt *time.Time
	LastPromptInputTokens     int64
	LastPromptEstTokens       int64
	LastPromptWasCompacted    bool
	ToolClearMarks            []ToolClearMark
	ProceduralSnapshot        string
	SearchTokens              string
	EndedAt                   *time.Time
	LastUserInteractionAt     *time.Time
	PreheatedSummary          string
	PreheatedThroughSeq       int64
	PreheatedAt               *time.Time
	CarryoverSummary          string
	RoutingMeta               json.RawMessage
	SystemPromptVersion       int64
	SystemPromptSnapshot      string
	SystemPromptHash          string
	Status                    TopicSegmentStatus
	CreatedAt                 time.Time
	UpdatedAt                 time.Time
}

type ScoredTopicSegment struct {
	Segment TopicSegment
	Score   float64
}

type Memory struct {
	ID              string
	UserID          string
	BotID           *string
	Tier            protocol.MemoryTier
	Status          protocol.MemoryStatus
	Content         string
	Source          protocol.MemorySource
	SourceMessageID *string
	SourceQuote     string
	IsPinned        bool
	ExpiresAt       *time.Time
	Version         int
	ContentHash     string
	TokenEstimate   int
	Embedding       []float32
	ArchivedReason  string
	MergedIntoID    *string
	SleepRunID      *string
	MemoryKind      MemoryKind
	AccessCount     int
	LastAccessedAt  *time.Time
	ValidFrom       time.Time
	ValidUntil      *time.Time
	SupersededBy    *string
	FactGroupID     string
	SearchTokens    string
	CreatedAt       time.Time
	UpdatedAt       time.Time
}

func (m Memory) Scope() protocol.MemoryScope {
	if m.BotID == nil || *m.BotID == "" {
		return protocol.MemoryScopeGlobal
	}
	return protocol.MemoryScopeBot
}

func (m Memory) ToDTO() protocol.MemoryDTO {
	return protocol.MemoryDTO{
		ID:              m.ID,
		UserID:          m.UserID,
		BotID:           m.BotID,
		Scope:           m.Scope(),
		Tier:            m.Tier,
		Status:          m.Status,
		Content:         m.Content,
		Source:          m.Source,
		SourceMessageID: m.SourceMessageID,
		SourceQuote:     m.SourceQuote,
		IsPinned:        m.IsPinned,
		ExpiresAt:       m.ExpiresAt,
		Version:         m.Version,
		ContentHash:     m.ContentHash,
		TokenEstimate:   m.TokenEstimate,
		CreatedAt:       m.CreatedAt,
		UpdatedAt:       m.UpdatedAt,
	}
}

type MemoryFilter struct {
	UserID         string
	Scope          protocol.MemoryScope
	BotID          *string
	Tier           *protocol.MemoryTier
	Statuses       []protocol.MemoryStatus
	MemoryKinds    []MemoryKind
	ExcludeKinds   []MemoryKind
	IncludeExpired bool
	IncludeHistory bool
	Now            time.Time
}

type ScoredMemory struct {
	Memory Memory
	Score  float64
}

type MemoryRevision struct {
	ID                   string
	MemoryID             *string
	UserID               string
	BotID                *string
	Action               protocol.MemoryRevisionAction
	BeforeSnapshot       json.RawMessage
	AfterSnapshot        json.RawMessage
	BlocklistIDs         []string
	Actor                protocol.MemoryRevisionActor
	TriggerMessageID     *string
	RevertedByRevisionID *string
	BatchID              *string
	CreatedAt            time.Time
}

func (r MemoryRevision) ToDTO() protocol.MemoryRevisionDTO {
	return protocol.MemoryRevisionDTO{
		ID:                   r.ID,
		MemoryID:             r.MemoryID,
		UserID:               r.UserID,
		BotID:                r.BotID,
		Action:               r.Action,
		BeforeSnapshot:       sanitizeRevisionSnapshotForDTO(r.BeforeSnapshot),
		AfterSnapshot:        sanitizeRevisionSnapshotForDTO(r.AfterSnapshot),
		BlocklistIDs:         r.BlocklistIDs,
		Actor:                r.Actor,
		TriggerMessageID:     r.TriggerMessageID,
		RevertedByRevisionID: r.RevertedByRevisionID,
		CreatedAt:            r.CreatedAt,
	}
}

// allowedRevisionSnapshotKeys is a strict normalized (lowercase, underscore-stripped) allowlist
// of public fields permitted in MemoryRevisionDTO snapshots returned to ordinary users.
// All 8 V2.8 internal fields (memory_kind, fact_group_id, superseded_by, valid_from, valid_until,
// search_tokens, access_count, last_accessed_at) and raw embedding vectors are strictly stripped,
// while the database memory_revisions snapshots remain lossless for RevertRevision.
var allowedRevisionSnapshotKeys = map[string]struct{}{
	"id":                 {},
	"userid":             {},
	"botid":              {},
	"scope":              {},
	"tier":               {},
	"status":             {},
	"content":            {},
	"source":             {},
	"sourcemessageid":    {},
	"sourcequote":        {},
	"ispinned":           {},
	"expiresat":          {},
	"version":            {},
	"contenthash":        {},
	"tokenestimate":      {},
	"archivedreason":     {},
	"mergedintoid":       {},
	"sleeprunid":         {},
	"createdat":          {},
	"updatedat":          {},
	"intenttext":         {},
	"normalizedkeywords": {},
	"isactive":           {},
	"summary":            {},
	"memories":           {},
	"items":              {},
	"deleted":            {},
	"superseded":         {},
}

func normalizeSnapshotKey(k string) string {
	return strings.ToLower(strings.ReplaceAll(strings.TrimSpace(k), "_", ""))
}

func sanitizeRevisionSnapshotForDTO(raw json.RawMessage) any {
	if len(raw) == 0 || string(raw) == "null" {
		return nil
	}
	var decoded any
	if err := json.Unmarshal(raw, &decoded); err != nil {
		return nil
	}
	return projectPublicSnapshotValue(decoded)
}

func projectPublicSnapshotValue(v any) any {
	switch cur := v.(type) {
	case map[string]any:
		out := make(map[string]any, len(cur))
		for k, val := range cur {
			if _, ok := allowedRevisionSnapshotKeys[normalizeSnapshotKey(k)]; !ok {
				continue
			}
			out[k] = projectPublicSnapshotValue(val)
		}
		return out
	case []any:
		out := make([]any, len(cur))
		for i, elem := range cur {
			out[i] = projectPublicSnapshotValue(elem)
		}
		return out
	default:
		return cur
	}
}

type MemoryBlocklistItem struct {
	ID                 string
	UserID             string
	BotID              *string
	IntentText         string
	NormalizedKeywords []string
	Embedding          []float32
	SourceMessageID    *string
	IsActive           bool
	CreatedAt          time.Time
	UpdatedAt          time.Time
}

func (b MemoryBlocklistItem) Scope() protocol.MemoryScope {
	if b.BotID == nil || *b.BotID == "" {
		return protocol.MemoryScopeGlobal
	}
	return protocol.MemoryScopeBot
}

func (b MemoryBlocklistItem) ToDTO() protocol.MemoryBlocklistDTO {
	return protocol.MemoryBlocklistDTO{
		ID:                 b.ID,
		UserID:             b.UserID,
		BotID:              b.BotID,
		Scope:              b.Scope(),
		IntentText:         b.IntentText,
		NormalizedKeywords: b.NormalizedKeywords,
		SourceMessageID:    b.SourceMessageID,
		IsActive:           b.IsActive,
		CreatedAt:          b.CreatedAt,
		UpdatedAt:          b.UpdatedAt,
	}
}

type BGJobKind string

const (
	JobKindMemoryExtract  BGJobKind = "memory_extract"
	JobKindTopicCompact   BGJobKind = "topic_compact"
	JobKindMemoryEmbed    BGJobKind = "memory_embed"
	JobKindTTLSweep       BGJobKind = "ttl_sweep"
	JobKindAttachmentGC   BGJobKind = "attachment_gc"
	JobKindApprovalExpire   BGJobKind = "approval_expire"
	JobKindOverflowGC       BGJobKind = "overflow_gc"
	JobKindMemorySleepSweep BGJobKind = "memory_sleep_sweep"
	JobKindMemorySleepUser  BGJobKind = "memory_sleep_user"
)

// Attachment represents a user-uploaded multimodal image or document stored in V2.1.
type Attachment struct {
	ID                  string
	UserID              string
	BotID               string
	MessageID           *string
	SortOrder           int
	Kind                protocol.AttachmentKind
	Filename            string
	MIMEType            string
	SizeBytes           int64
	SHA256              string
	StorageDriver       string
	StorageBucket       string
	StorageKey          string
	Width               *int
	Height              *int
	PageCount           *int
	IsEncrypted         bool
	EXIFOriented        bool
	TextEncoding        string
	ThumbMIMEType       *string
	ThumbData           []byte
	ExtractedText       string
	ExtractedTruncated  bool
	ExtractedTokenCount int
	SummaryPlaceholder  string
	IsScannedPDF        bool
	ScannedPageKeys     []string
	ParseWarning        string
	Status              protocol.AttachmentStatus
	ExpiresAt           *time.Time
	CreatedAt           time.Time
	UpdatedAt           time.Time
}

func (a Attachment) ToDTO() protocol.AttachmentDTO {
	dto := protocol.AttachmentDTO{
		ID:                 a.ID,
		BotID:              a.BotID,
		MessageID:          a.MessageID,
		Kind:               a.Kind,
		Filename:           a.Filename,
		MIMEType:           a.MIMEType,
		SizeBytes:          a.SizeBytes,
		Width:              a.Width,
		Height:             a.Height,
		PageCount:          a.PageCount,
		ContentURL:         fmt.Sprintf("/v1/attachments/%s/content", a.ID),
		SummaryPlaceholder: a.SummaryPlaceholder,
		ExtractedTruncated: a.ExtractedTruncated,
		IsScannedPDF:       a.IsScannedPDF,
		ParseWarning:       a.ParseWarning,
		Status:             a.Status,
		CreatedAt:          a.CreatedAt,
	}
	if a.SHA256 != "" {
		dto.ETag = fmt.Sprintf(`"%s"`, a.SHA256)
	}
	if a.Kind == protocol.AttachmentKindImage && ((a.ThumbMIMEType != nil && *a.ThumbMIMEType != "") || len(a.ThumbData) > 0) {
		dto.ThumbnailURL = fmt.Sprintf("/v1/attachments/%s/thumbnail", a.ID)
	}
	return dto
}

// AllStorageKeys returns the primary blob key followed by any scanned PDF page image keys.
func (a Attachment) AllStorageKeys() []string {
	keys := make([]string, 0, 1+len(a.ScannedPageKeys))
	if strings.TrimSpace(a.StorageKey) != "" {
		keys = append(keys, a.StorageKey)
	}
	for _, k := range a.ScannedPageKeys {
		if strings.TrimSpace(k) != "" {
			keys = append(keys, k)
		}
	}
	return keys
}

// AttachmentBlobGC tracks physical attachment storage keys awaiting asynchronous deletion.
type AttachmentBlobGC struct {
	ID            string
	StorageDriver string
	StorageBucket string
	StorageKey    string
	DeleteAfter   time.Time
	Attempts      int
	CreatedAt     time.Time
}

type BGJobStatus string

const (
	JobStatusPending BGJobStatus = "pending"
	JobStatusRunning BGJobStatus = "running"
	JobStatusDone    BGJobStatus = "done"
	JobStatusFailed  BGJobStatus = "failed"
)

type BGJob struct {
	ID          string
	Kind        BGJobKind
	DedupeKey   string
	Payload     json.RawMessage
	Status      BGJobStatus
	RunAfter    time.Time
	Attempts    int
	MaxAttempts int
	LastError   string
	LockedAt    *time.Time
	CreatedAt   time.Time
}

// CosineSimilarity computes cosine similarity between two equal-length float32 vectors.
func CosineSimilarity(a, b []float32) float64 {
	if len(a) == 0 || len(a) != len(b) {
		return 0
	}
	var dot, normA, normB float64
	for i := range a {
		av := float64(a[i])
		bv := float64(b[i])
		dot += av * bv
		normA += av * av
		normB += bv * bv
	}
	if normA == 0 || normB == 0 {
		return 0
	}
	return dot / (math.Sqrt(normA) * math.Sqrt(normB))
}

// FormatVectorLiteral encodes a float32 slice as a pgvector literal string "[v1,v2,...]".
func FormatVectorLiteral(v []float32) *string {
	if len(v) == 0 {
		return nil
	}
	var sb strings.Builder
	sb.Grow(len(v) * 8)
	sb.WriteByte('[')
	for i, x := range v {
		if i > 0 {
			sb.WriteByte(',')
		}
		sb.WriteString(strconv.FormatFloat(float64(x), 'f', -1, 32))
	}
	sb.WriteByte(']')
	s := sb.String()
	return &s
}

// ParseVectorLiteral parses a pgvector text representation "[v1,v2,...]" back into []float32.
func ParseVectorLiteral(raw *string) []float32 {
	if raw == nil {
		return nil
	}
	s := strings.TrimSpace(*raw)
	s = strings.TrimPrefix(s, "[")
	s = strings.TrimSuffix(s, "]")
	if s == "" {
		return nil
	}
	parts := strings.Split(s, ",")
	out := make([]float32, 0, len(parts))
	for _, p := range parts {
		f, err := strconv.ParseFloat(strings.TrimSpace(p), 32)
		if err != nil {
			return nil
		}
		out = append(out, float32(f))
	}
	return out
}

// EstimateTokens provides a fast, deterministic CJK + Latin token count estimate.
func EstimateTokens(text string) int {
	if text == "" {
		return 0
	}
	var cjk, asciiChars int
	for _, r := range text {
		if r >= 0x4E00 && r <= 0x9FFF || r >= 0x3400 && r <= 0x4DBF || r >= 0x3000 && r <= 0x303F || r >= 0xFF00 && r <= 0xFFEF {
			cjk++
		} else {
			asciiChars++
		}
	}
	// ~1 token per CJK char, ~1 token per 4 non-CJK chars.
	est := cjk + (asciiChars+3)/4
	if est <= 0 {
		return 1
	}
	return est
}

func scopeLockKey(userID string, botID *string) string {
	if botID == nil || *botID == "" {
		return fmt.Sprintf("fairy:mem:%s:global", userID)
	}
	return fmt.Sprintf("fairy:mem:%s:bot:%s", userID, *botID)
}
