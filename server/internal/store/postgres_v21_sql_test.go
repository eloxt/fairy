package store

import (
	"os"
	"strings"
	"testing"
)

func TestPostgresV21_LockingSQLInvariants(t *testing.T) {
	raw, err := os.ReadFile("postgres_v21.go")
	if err != nil {
		t.Fatalf("read postgres_v21.go: %v", err)
	}
	src := string(raw)

	// P1-7: BindAttachmentsToMessage must lock rows in deterministic primary-key order to prevent deadlocks.
	bindIdx := strings.Index(src, "func (s *PostgresStore) BindAttachmentsToMessage(")
	if bindIdx < 0 {
		t.Fatalf("BindAttachmentsToMessage not found in postgres_v21.go")
	}
	bindEnd := strings.Index(src[bindIdx:], "\nfunc (s *PostgresStore)")
	if bindEnd < 0 {
		bindEnd = len(src) - bindIdx
	}
	bindBody := src[bindIdx : bindIdx+bindEnd]
	if !strings.Contains(bindBody, "ORDER BY id ASC") || !strings.Contains(bindBody, "FOR UPDATE") {
		t.Fatalf("BindAttachmentsToMessage must include ORDER BY id ASC and FOR UPDATE:\n%s", bindBody)
	}

	// P2-10: ListDueAttachmentBlobGC must claim due rows with FOR UPDATE SKIP LOCKED inside caller transaction.
	gcIdx := strings.Index(src, "func (s *PostgresStore) ListDueAttachmentBlobGC(")
	if gcIdx < 0 {
		t.Fatalf("ListDueAttachmentBlobGC not found in postgres_v21.go")
	}
	gcEnd := strings.Index(src[gcIdx:], "\nfunc (s *PostgresStore)")
	if gcEnd < 0 {
		gcEnd = len(src) - gcIdx
	}
	gcBody := src[gcIdx : gcIdx+gcEnd]
	if !strings.Contains(gcBody, "FOR UPDATE SKIP LOCKED") {
		t.Fatalf("ListDueAttachmentBlobGC must include FOR UPDATE SKIP LOCKED:\n%s", gcBody)
	}
}
