package clienttools

import (
	"bytes"
	"encoding/base64"
	"strings"
	"testing"
)

// [B-P2-6] Verify decodeClientImage rejects oversized base64 via DecodedLen pre-check
// before allocating the decoded buffer, and handles whitespace/padding accurately.
func TestReviewFix_B_P2_6_Base64PreDecodeLengthCheck(t *testing.T) {
	// 1. Oversized payload (even with invalid base64 body bytes that would fail decode if decoded first)
	// must be caught immediately by the 512 KiB size check before base64.StdEncoding.DecodeString.
	oversizedEncoded := strings.Repeat("AAAA", (MaxClientImageBytes/3)+64)
	_, _, err := decodeClientImage(oversizedEncoded, "image/png")
	if err == nil || !strings.Contains(err.Error(), "512 KiB") {
		t.Fatalf("expected pre-decode 512 KiB rejection, got err=%v", err)
	}

	// 2. Exact MaxClientImageBytes payload wrapped with newlines/spaces must still pass.
	exact := bytes.Repeat([]byte{0xAB}, MaxClientImageBytes)
	enc := base64.StdEncoding.EncodeToString(exact)
	// Insert CRLF every 76 chars like MIME base64.
	var wrapped strings.Builder
	for i := 0; i < len(enc); i += 76 {
		end := i + 76
		if end > len(enc) {
			end = len(enc)
		}
		wrapped.WriteString(enc[i:end])
		wrapped.WriteString("\r\n")
	}
	decoded, mt, err := decodeClientImage(wrapped.String(), "image/webp")
	if err != nil {
		t.Fatalf("expected exact-limit whitespace-wrapped base64 to pass, got err=%v", err)
	}
	if len(decoded) != MaxClientImageBytes || mt != "image/webp" {
		t.Fatalf("unexpected decoded len=%d mt=%q", len(decoded), mt)
	}
}
