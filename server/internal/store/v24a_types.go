package store

import (
	"crypto/sha256"
	"encoding/hex"
	"time"
	"unicode/utf8"
)

const (
	// ToolOverflowMaxSingleBytes caps each overflow blob at 2 MiB (UTF-8 rune-safe truncated on write).
	ToolOverflowMaxSingleBytes = 2 * 1024 * 1024
	// ToolOverflowMaxUserBytes caps total stored overflow blobs per user at 20 MiB via LRU eviction.
	ToolOverflowMaxUserBytes = 20 * 1024 * 1024
	// ToolOverflowMaxUserCount caps total stored overflow blobs per user at 100 entries via LRU eviction.
	ToolOverflowMaxUserCount = 100
	// ToolOverflowDefaultTTL is the default retention window for overflow blobs before GC.
	ToolOverflowDefaultTTL = 24 * time.Hour
)

type ToolOverflowBlob struct {
	UserID         string
	RefID          string
	Content        string
	CharCount      int
	ByteSize       int
	ToolName       string
	CreatedAt      time.Time
	LastAccessedAt time.Time
	ExpiresAt      time.Time
}

type ToolOverflowStats struct {
	BlobCount  int64
	TotalBytes int64
}

type ToolApprovalDecisionAudit struct {
	SessionID          *string
	DecidedVia         string // "button" | "verbal" | "timeout" | "system"
	DecidedByMessageID *string
	CancelReason       string // "" | "user_canceled" | "superseded_by_verbal_edit" | "expired"
}

// ComputeOverflowRefID returns a deterministic content-addressed reference ID ("ovf_" + 16 hex chars).
func ComputeOverflowRefID(content string) string {
	sum := sha256.Sum256([]byte(content))
	return "ovf_" + hex.EncodeToString(sum[:])[:16]
}

// TruncateUTF8Bytes caps s to at most maxBytes without splitting a multi-byte UTF-8 rune.
func TruncateUTF8Bytes(s string, maxBytes int) (string, bool) {
	if maxBytes <= 0 || len(s) <= maxBytes {
		return s, false
	}
	n := maxBytes
	for n > 0 && !utf8.RuneStart(s[n]) {
		n--
	}
	return s[:n], true
}
