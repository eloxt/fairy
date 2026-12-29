package app_test

import (
	"context"
	"encoding/json"
	"fmt"
	"strings"
	"sync/atomic"

	"github.com/eloxt/fairy/server/internal/agent"
	"github.com/eloxt/fairy/server/internal/llm"
)

// legacySendMessageShimProvider adapts pre-V2.11 FakeProvider fixtures (which emit plain assistant
// text chunks when SupportsTools=true) to the V2.11 send_message tool contract, so legacy E2E tests
// exercise the real V2.11 SendMessageMode lifecycle end-to-end without changing their step counts
// or weakening any assertions. New V2.11 tests register raw llm.FakeProvider directly.
type legacySendMessageShimProvider struct {
	inner llm.Provider
	seq   atomic.Int64
}

func wrapLegacySendMessageProvider(inner llm.Provider) llm.Provider {
	if inner == nil {
		return nil
	}
	return &legacySendMessageShimProvider{inner: inner}
}

func requestHasSendMessageTool(req llm.StreamRequest) bool {
	for _, t := range req.Tools {
		if t.Name == agent.ToolNameSendMessage {
			return true
		}
	}
	return false
}

func lastMessageIsShimmedSendResult(req llm.StreamRequest) bool {
	if len(req.Messages) == 0 {
		return false
	}
	last := req.Messages[len(req.Messages)-1]
	return last.Role == llm.RoleTool &&
		last.ToolResult != nil &&
		last.ToolResult.Name == agent.ToolNameSendMessage &&
		strings.HasPrefix(last.ToolResult.CallID, "v211-shim-send-")
}

func (s *legacySendMessageShimProvider) Stream(ctx context.Context, req llm.StreamRequest) (<-chan llm.StreamChunk, error) {
	if !requestHasSendMessageTool(req) {
		return s.inner.Stream(ctx, req)
	}
	if lastMessageIsShimmedSendResult(req) {
		out := make(chan llm.StreamChunk, 1)
		out <- llm.StreamChunk{Done: true, StopReason: "end_turn"}
		close(out)
		return out, nil
	}

	rawCh, err := s.inner.Stream(ctx, req)
	if err != nil {
		return nil, err
	}

	out := make(chan llm.StreamChunk, 32)
	go func() {
		defer close(out)
		var textBuf strings.Builder
		sawToolCall := false
		for ch := range rawCh {
			if ch.Delta != "" {
				textBuf.WriteString(ch.Delta)
			}
			if ch.ToolCall != nil {
				sawToolCall = true
			}
			if ch.Done && ch.Err == nil && !sawToolCall {
				rawText := textBuf.String()
				visible := strings.TrimSpace(agent.StripHiddenProtocolTags(rawText))
				if strings.Contains(rawText, "<fairy_no_output") && strings.Trim(visible, "`'\" \t\n\r") == "" {
					visible = ""
				}
				if visible != "" {
					args, _ := json.Marshal(map[string]any{"content": visible})
					callID := fmt.Sprintf("v211-shim-send-%d", s.seq.Add(1))
					out <- llm.StreamChunk{
						ToolCall: &llm.ToolCall{
							ID:        callID,
							Name:      agent.ToolNameSendMessage,
							Arguments: args,
						},
					}
					ch.StopReason = "tool_use"
				}
			}
			out <- ch
		}
	}()
	return out, nil
}
