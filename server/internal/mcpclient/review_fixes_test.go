package mcpclient

import (
	"bytes"
	"strings"
	"testing"
	"time"
	"unicode/utf8"
)

// [B-P1-1] Verify TruncateToolOutput is O(1) on UTF-8 boundary trim (no O(N^2) utf8.Valid scan),
// preserves content after an early invalid UTF-8 byte, and never splits a multi-byte rune at the cut.
func TestReviewFix_B_P1_1_TruncateToolOutputLinearUTF8(t *testing.T) {
	// 1. 600 KiB payload with an early invalid UTF-8 byte 0xff at offset 64:
	// an O(N^2) utf8.Valid rollback loop would either take seconds or discard almost the whole payload.
	var buf bytes.Buffer
	buf.WriteString(strings.Repeat("a", 64))
	buf.WriteByte(0xff)
	buf.WriteString("MARKER_AFTER_INVALID_BYTE:")
	buf.WriteString(strings.Repeat("b", MaxToolOutputBytes+64*1024))

	start := time.Now()
	out := TruncateToolOutput(buf.String())
	elapsed := time.Since(start)

	if elapsed > 500*time.Millisecond {
		t.Fatalf("TruncateToolOutput took %v on >512KiB payload with early 0xff; expected O(1) tail trim", elapsed)
	}
	if !strings.Contains(out, "MARKER_AFTER_INVALID_BYTE:") {
		t.Fatalf("expected content after early 0xff to be preserved, got len=%d", len(out))
	}
	if !strings.Contains(out, "[MCP 响应超过 512 KiB 传输安全上限，已截断]") {
		t.Fatalf("expected truncation footer in output, got tail=%q", out[max(0, len(out)-80):])
	}

	// 2. Multi-byte CJK runes crossing exact MaxToolOutputBytes boundary must trim cleanly to valid UTF-8.
	// "汉" is 3 bytes; prefix with 1 ASCII byte so MaxToolOutputBytes falls mid-rune.
	cjkPayload := "x" + strings.Repeat("汉", (MaxToolOutputBytes/3)+100)
	truncCJK := TruncateToolOutput(cjkPayload)
	idx := strings.Index(truncCJK, "\n... [MCP 响应超过 512 KiB 传输安全上限，已截断]")
	if idx <= 0 {
		t.Fatalf("expected truncation marker in CJK output")
	}
	prefix := truncCJK[:idx]
	if !utf8.ValidString(prefix) {
		t.Fatalf("expected valid UTF-8 prefix after multi-byte boundary trim")
	}
	if len(prefix) > MaxToolOutputBytes {
		t.Fatalf("prefix len %d exceeds MaxToolOutputBytes %d", len(prefix), MaxToolOutputBytes)
	}
}
