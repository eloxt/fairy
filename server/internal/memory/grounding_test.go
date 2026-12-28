package memory

import (
	"testing"

	"github.com/eloxt/fairy/server/internal/store"
	"github.com/eloxt/fairy/shared/protocol"
)

func TestVerifyGrounding_V28CompleteCancelAndSupersede(t *testing.T) {
	msgs := []store.Message{
		{
			ID:      "msg-u1",
			Role:    protocol.MessageRoleUser,
			Content: "东京的机票已经订好了，另外这周五和客户吃饭取消了。我现在搬到上海工作，预算 8000 元。",
		},
		{
			ID:      "msg-a1",
			Role:    protocol.MessageRoleAssistant,
			Content: "好的，已记录你的变更。",
		},
	}

	targetID := "mem-tmp-1"

	// 1. Valid complete action with empty content passes grounding.
	res := VerifyGrounding(ExtractionCandidate{
		Action:          "complete",
		TargetMemoryID:  &targetID,
		Content:         "",
		SourceMessageID: "msg-u1",
		SourceQuote:     "东京的机票已经订好了",
	}, msgs)
	if !res.Passed {
		t.Fatalf("expected valid complete candidate to pass grounding, got %+v", res)
	}

	// 2. Valid cancel action with empty content passes grounding.
	res = VerifyGrounding(ExtractionCandidate{
		Action:          "cancel",
		TargetMemoryID:  &targetID,
		Content:         "",
		SourceMessageID: "msg-u1",
		SourceQuote:     "这周五和客户吃饭取消了",
	}, msgs)
	if !res.Passed {
		t.Fatalf("expected valid cancel candidate to pass grounding, got %+v", res)
	}

	// 3. Complete without target_memory_id is rejected.
	res = VerifyGrounding(ExtractionCandidate{
		Action:          "complete",
		Content:         "",
		SourceMessageID: "msg-u1",
		SourceQuote:     "东京的机票已经订好了",
	}, msgs)
	if res.Passed {
		t.Fatalf("expected complete without target_memory_id to fail grounding")
	}

	// 4. Cancel citing assistant message is rejected.
	res = VerifyGrounding(ExtractionCandidate{
		Action:          "cancel",
		TargetMemoryID:  &targetID,
		SourceMessageID: "msg-a1",
		SourceQuote:     "好的，已记录你的变更。",
	}, msgs)
	if res.Passed {
		t.Fatalf("expected assistant-sourced cancel to fail grounding")
	}

	// 5. Supersede with grounded number passes; ungrounded number fails.
	profID := "mem-prof-1"
	res = VerifyGrounding(ExtractionCandidate{
		Action:          "supersede",
		MemoryKind:      store.MemoryKindProfile,
		TargetMemoryID:  &profID,
		Content:         "用户现在搬到上海工作，预算 8000 元",
		SourceMessageID: "msg-u1",
		SourceQuote:     "我现在搬到上海工作，预算 8000 元。",
	}, msgs)
	if !res.Passed {
		t.Fatalf("expected grounded supersede to pass, got %+v", res)
	}

	res = VerifyGrounding(ExtractionCandidate{
		Action:          "supersede",
		MemoryKind:      store.MemoryKindProfile,
		TargetMemoryID:  &profID,
		Content:         "用户现在搬到上海工作，预算 99999 元",
		SourceMessageID: "msg-u1",
		SourceQuote:     "我现在搬到上海工作，预算 8000 元。",
	}, msgs)
	if res.Passed {
		t.Fatalf("expected ungrounded number in supersede to fail grounding")
	}
}
