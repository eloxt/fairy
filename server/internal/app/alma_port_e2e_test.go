package app_test

import (
	"context"
	"encoding/json"
	"strings"
	"sync/atomic"
	"testing"
	"time"

	"github.com/eloxt/fairy/server/internal/llm"
	"github.com/eloxt/fairy/server/internal/scheduler"
	"github.com/eloxt/fairy/server/internal/store"
	"github.com/eloxt/fairy/shared/protocol"
)

func TestP1_3_ScheduledTurnCanExpandDeferredToolsViaToolSearch(t *testing.T) {
	up := newV22MockUpstream(t)
	fp := llm.NewFakeProvider()

	var (
		step         atomic.Int32
		sawCalendar  atomic.Bool
		sawSysDyn    atomic.Bool
		sawPrefixCap atomic.Bool
	)

	var oauthApps mockOAuthApps
	fp.Handler = func(_ context.Context, req llm.StreamRequest, _ int) llm.FakeStreamStep {
		// Auxiliary tool_search LLM router call
		if req.DisableThinking && len(req.Tools) == 0 && strings.Contains(req.SystemPrefix, "fast tool router") {
			return llm.FakeStreamStep{
				Chunks: []string{`{"tool_ids":["` + oauthApps.CalListTool + `"]}`},
				Usage:  llm.TokenUsage{InputTokens: 60, OutputTokens: 10},
			}
		}

		cur := step.Add(1)
		switch cur {
		case 1:
			if req.SystemDynamic == "" && len(req.Messages) > 0 && strings.Contains(req.Messages[0].Content, "[Available Capabilities]") {
				sawSysDyn.Store(true)
			}
			if strings.Contains(req.SystemPrefix, "[Available Capabilities]") {
				sawPrefixCap.Store(true)
			}
			return llm.FakeStreamStep{
				ToolCalls: []llm.ToolCall{{
					ID:        "sched-ts-1",
					Name:      "tool_search",
					Arguments: json.RawMessage(`{"query":"查看谷歌日历","scope":"connectors"}`),
				}},
				Usage: llm.TokenUsage{InputTokens: 120, OutputTokens: 25},
			}
		case 2:
			for _, td := range req.Tools {
				if td.Name == oauthApps.CalListTool {
					sawCalendar.Store(true)
				}
			}
			return llm.FakeStreamStep{
				Chunks: []string{"今日日程已整理完毕。"},
				Usage:  llm.TokenUsage{InputTokens: 150, OutputTokens: 20},
			}
		default:
			return llm.FakeStreamStep{
				Chunks: []string{"完成。"},
				Usage:  llm.TokenUsage{InputTokens: 50, OutputTokens: 10},
			}
		}
	}

	env, token, bot := newV24ATestEnv(t, fp, up, nil, nil)
	oauthApps = connectV24AOAuthApps(t, env, token, up)

	// Seed an open topic segment so scheduled turn persists expanded LoadedTools back to topic_segments.
	if _, err := env.store.CreateTopicSegment(context.Background(), store.TopicSegment{
		UserID:   bot.UserID,
		BotID:    bot.ID,
		Status:   store.TopicSegmentOpen,
		StartSeq: 1,
		EndSeq:   1,
	}); err != nil {
		t.Fatalf("CreateTopicSegment: %v", err)
	}

	stBot, err := env.store.GetBotByID(context.Background(), bot.UserID, bot.ID)
	if err != nil {
		t.Fatalf("GetBotByID: %v", err)
	}
	res, err := env.app.ChatSvc.ExecuteScheduledTurn(context.Background(), scheduler.ScheduledTurnInput{
		UserID:        bot.UserID,
		Bot:           stBot,
		Schedule:      storeScheduleForTest(bot.UserID, bot.ID),
		ScheduleRunID: "sched-expand-1",
		ScheduledFor:  time.Now().UTC(),
	})
	if err != nil || res.Status != protocol.MessageStatusCompleted {
		t.Fatalf("ExecuteScheduledTurn failed: res=%+v err=%v", res, err)
	}
	if !sawCalendar.Load() {
		t.Fatalf("P1-3: expected scheduled turn to dynamically expand deferred connector tool %s via tool_search", oauthApps.CalListTool)
	}
	if !sawSysDyn.Load() || sawPrefixCap.Load() {
		t.Fatalf("V2.7: expected CapabilityOverview in scheduled user message with empty SystemDynamic (not SystemPrefix), userCap=%v prefixHasCap=%v", sawSysDyn.Load(), sawPrefixCap.Load())
	}

	openSeg, err := env.store.GetOpenTopicSegment(context.Background(), bot.UserID, bot.ID)
	if err != nil || openSeg == nil {
		t.Fatalf("GetOpenTopicSegment: seg=%v err=%v", openSeg, err)
	}
	foundPersisted := false
	for _, id := range openSeg.LoadedTools {
		if id == oauthApps.CalListTool {
			foundPersisted = true
			break
		}
	}
	if !foundPersisted {
		t.Fatalf("P1-3: expected expanded tool persisted to open segment LoadedTools, got %v", openSeg.LoadedTools)
	}
}
