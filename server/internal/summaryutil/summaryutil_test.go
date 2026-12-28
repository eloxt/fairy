package summaryutil

import (
	"fmt"
	"strings"
	"testing"
)

func TestExtractIdentifiersAndFormatAndEnsure(t *testing.T) {
	if got := ExtractIdentifiers("   \n\t  "); got != nil {
		t.Fatalf("expected nil for blank input, got %v", got)
	}

	sample := `
Checked https://docs.example.com/api/v2/spec?mode=1，edited /srv/app/internal/worker/worker.go
and server/internal/context/assembler.go for PR-421, JIRA-88, issue #987.
Overflow ovf_a1b2c3d4e5f6 and UUID 550e8400-e29b-41d4-a716-446655440000 at commit 9f8e7d6c5b4a (v2.9.0-rc1).
Contact dev@example.com. Pure digits 1234567890 and pure letters abcdefgh should be ignored as hex hashes.
`
	ids := ExtractIdentifiers(sample)
	wantPresent := []string{
		"https://docs.example.com/api/v2/spec?mode=1",
		"/srv/app/internal/worker/worker.go",
		"server/internal/context/assembler.go",
		"PR-421",
		"JIRA-88",
		"#987",
		"ovf_a1b2c3d4e5f6",
		"550e8400-e29b-41d4-a716-446655440000",
		"v2.9.0-rc1",
		"9f8e7d6c5b4a",
		"dev@example.com",
	}
	joined := strings.Join(ids, "\n")
	for _, want := range wantPresent {
		if !strings.Contains(joined, want) {
			t.Fatalf("expected identifier %q in %v", want, ids)
		}
	}
	for _, unwanted := range []string{"1234567890", "abcdefgh"} {
		for _, got := range ids {
			if got == unwanted {
				t.Fatalf("unexpected non-mixed hex token %q in %v", unwanted, ids)
			}
		}
	}

	block := FormatIdentifiersBlock(ids[:2])
	if !strings.HasPrefix(block, "<identifiers>\n") || !strings.HasSuffix(block, "</identifiers>") {
		t.Fatalf("unexpected identifiers block: %s", block)
	}
	if FormatIdentifiersBlock(nil) != "" {
		t.Fatalf("expected empty block for nil ids")
	}

	ensured := EnsureIdentifiersInSummary("Discussed API migration for PR-421.", ids)
	if !strings.Contains(ensured, "<identifiers>") || !strings.Contains(ensured, "ovf_a1b2c3d4e5f6") {
		t.Fatalf("expected missing handles appended, got: %s", ensured)
	}
	if strings.Count(ensured, "PR-421") != 1 {
		t.Fatalf("expected already-present PR-421 not duplicated, got: %s", ensured)
	}

	// Empty summary should produce clean tail without leading newline.
	onlyTail := EnsureIdentifiersInSummary("", []string{"PR-1", "PR-2"})
	if onlyTail != "<identifiers>PR-1, PR-2</identifiers>" {
		t.Fatalf("unexpected empty-summary tail: %q", onlyTail)
	}

	// Cap at MaxAppendedSummaryHandles.
	many := make([]string, 0, MaxAppendedSummaryHandles+10)
	for i := 0; i < MaxAppendedSummaryHandles+10; i++ {
		many = append(many, fmt.Sprintf("PR-%d", i+1))
	}
	capped := EnsureIdentifiersInSummary("summary", many)
	if strings.Contains(capped, fmt.Sprintf("PR-%d", MaxAppendedSummaryHandles+1)) {
		t.Fatalf("expected appended handles capped at %d, got: %s", MaxAppendedSummaryHandles, capped)
	}
}

func TestActiveTodosFormatAndEnsure(t *testing.T) {
	todos := []TodoItem{
		{Status: TodoStatusCompleted, Title: "已完成初始化"},
		{Status: "in_progress", Title: "验证数据库连接池"},
		{Status: "pending", Title: "补充灰度发布文档"},
		{Status: "pending", Title: "   "},
	}

	block := FormatActiveTodosBlock(todos)
	if strings.Contains(block, "已完成初始化") {
		t.Fatalf("completed todo must be excluded, got: %s", block)
	}
	if !strings.Contains(block, "- [in_progress] 验证数据库连接池") || !strings.Contains(block, "- [pending] 补充灰度发布文档") {
		t.Fatalf("unexpected active todos block: %s", block)
	}

	if FormatActiveTodosBlock([]TodoItem{{Status: TodoStatusCompleted, Title: "done"}}) != "" {
		t.Fatalf("expected empty block when all todos completed")
	}

	ensured := EnsureActiveTodosInSummary("已推进到验证数据库连接池阶段。", todos)
	if strings.Contains(ensured, "已完成初始化") {
		t.Fatalf("completed todo must not be appended")
	}
	if strings.Contains(ensured, "[in_progress] 验证数据库连接池") {
		t.Fatalf("already mentioned todo must not be duplicated, got: %s", ensured)
	}
	if !strings.Contains(ensured, "<active_todos>[pending] 补充灰度发布文档</active_todos>") {
		t.Fatalf("expected missing active todo appended, got: %s", ensured)
	}

	emptySummary := EnsureActiveTodosInSummary("", []TodoItem{{Status: "pending", Title: "发布检查"}})
	if emptySummary != "<active_todos>[pending] 发布检查</active_todos>" {
		t.Fatalf("unexpected empty-summary todos tail: %q", emptySummary)
	}
}
