package context

import (
	stdctx "context"
	"strings"
	"testing"
	"time"

	"github.com/eloxt/fairy/server/internal/store"
	"github.com/eloxt/fairy/shared/protocol"
)

func TestExtractTimeClues_CoverageAndEdgeCases(t *testing.T) {
	// Anchor: Saturday 2026-12-12 10:00 Asia/Shanghai
	shLoc, _ := time.LoadLocation("Asia/Shanghai")
	anchor := time.Date(2026, 12, 12, 10, 0, 0, 0, shLoc)

	t.Run("chinese_relative_weekdays_and_time", func(t *testing.T) {
		clues := ExtractTimeClues("我下周五下午三点半要去上海开会，明天上午9:30先对一下材料。", anchor, "Asia/Shanghai")
		if len(clues) != 2 {
			t.Fatalf("expected 2 clues, got %+v", clues)
		}
		// 2026-12-12 is Saturday -> Monday of that week is 2026-12-07 -> next week Friday is 2026-12-18
		if clues[0].Raw != "下周五下午三点半" || clues[0].Start != "2026-12-18" || clues[0].End != "2026-12-18" || clues[0].Time != "15:30" {
			t.Fatalf("unexpected clue[0]: %+v", clues[0])
		}
		if clues[1].Raw != "明天上午9:30" || clues[1].Start != "2026-12-13" || clues[1].End != "2026-12-13" || clues[1].Time != "09:30" {
			t.Fatalf("unexpected clue[1]: %+v", clues[1])
		}
	})

	t.Run("date_ranges_and_cross_year_and_leap_year", func(t *testing.T) {
		clues := ExtractTimeClues("出差安排在10月12日至14日，跨年假期是12月29日至1月3日，闰年见2028年2月29日。", anchor, "Asia/Shanghai")
		if len(clues) != 3 {
			t.Fatalf("expected 3 clues, got %+v", clues)
		}
		if clues[0].Start != "2026-10-12" || clues[0].End != "2026-10-14" {
			t.Fatalf("unexpected range clue[0]: %+v", clues[0])
		}
		if clues[1].Start != "2026-12-29" || clues[1].End != "2027-01-03" {
			t.Fatalf("unexpected cross-year clue[1]: %+v", clues[1])
		}
		if clues[2].Start != "2028-02-29" || clues[2].End != "2028-02-29" {
			t.Fatalf("unexpected leap-year clue[2]: %+v", clues[2])
		}
	})

	t.Run("exclude_non_temporal_week_words_and_mask_iso_dates", func(t *testing.T) {
		clues := ExtractTimeClues("这个周期和下周期都不算时间，但下周有评审；显式日期 2026-12-20 不重复解析。", anchor, "Asia/Shanghai")
		if len(clues) != 1 {
			t.Fatalf("expected strictly 1 clue ('下周'), got %+v", clues)
		}
		if clues[0].Raw != "下周" || clues[0].Start != "2026-12-14" || clues[0].End != "2026-12-20" {
			t.Fatalf("unexpected whole-week clue: %+v", clues[0])
		}
	})

	t.Run("month_year_and_english_and_timezone_shift", func(t *testing.T) {
		clues := ExtractTimeClues("本月底结算，下月初发薪，next Friday at 4pm sync, tomorrow 10:00.", anchor, "Asia/Shanghai")
		if len(clues) != 4 {
			t.Fatalf("expected 4 clues, got %+v", clues)
		}
		if clues[0].Start != "2026-12-31" || clues[1].Start != "2027-01-01" {
			t.Fatalf("unexpected month clues: %+v %+v", clues[0], clues[1])
		}
		if clues[2].Start != "2026-12-18" || clues[2].Time != "16:00" {
			t.Fatalf("unexpected english weekday clue: %+v", clues[2])
		}
		if clues[3].Start != "2026-12-13" || clues[3].Time != "10:00" {
			t.Fatalf("unexpected english day clue: %+v", clues[3])
		}

		// Timezone shift: 2026-12-12 02:00 UTC is 2026-12-12 in Shanghai, but 2026-12-11 in America/New_York!
		utcInstant := time.Date(2026, 12, 12, 2, 0, 0, 0, time.UTC)
		shClues := ExtractTimeClues("今天开会", utcInstant, "Asia/Shanghai")
		nyClues := ExtractTimeClues("今天开会", utcInstant, "America/New_York")
		if len(shClues) != 1 || shClues[0].Start != "2026-12-12" {
			t.Fatalf("expected Shanghai today=2026-12-12, got %+v", shClues)
		}
		if len(nyClues) != 1 || nyClues[0].Start != "2026-12-11" {
			t.Fatalf("expected NY today=2026-12-11, got %+v", nyClues)
		}
	})

	t.Run("cap_at_64_clues", func(t *testing.T) {
		msg := strings.Repeat("明天见 ", 80)
		clues := ExtractTimeClues(msg, anchor, "Asia/Shanghai")
		if len(clues) != MaxTimeCluesPerMessage {
			t.Fatalf("expected capped %d clues, got %d", MaxTimeCluesPerMessage, len(clues))
		}
	})
}

func TestFormatCrossDayTimeClueHeader_AndAssemblerZeroMutation(t *testing.T) {
	ctx := stdctx.Background()
	st := store.NewMemoryStore()
	shLoc, _ := time.LoadLocation("Asia/Shanghai")

	day1 := time.Date(2026, 12, 12, 23, 50, 0, 0, shLoc)
	day2 := time.Date(2026, 12, 13, 0, 10, 0, 0, shLoc)

	u, _ := st.CreateUser(ctx, store.User{ID: "u-tc", Email: "tc@local", Status: protocol.UserStatusActive, Timezone: "Asia/Shanghai"})
	bot, _ := st.CreateBot(ctx, store.Bot{ID: "b-tc", UserID: u.ID, Name: "Fairy"})
	model := store.Model{ID: "m1", ContextWindow: 128000}

	origText := "下周五我要飞上海"
	clues := ExtractTimeClues(origText, day1, "Asia/Shanghai")

	seg, _ := st.CreateTopicSegment(ctx, store.TopicSegment{
		ID:       "seg-1",
		UserID:   u.ID,
		BotID:    bot.ID,
		Status:   store.TopicSegmentOpen,
		StartSeq: 1,
		EndSeq:   2,
	})
	m1, _ := st.CreateMessage(ctx, store.Message{
		ID:             "m1",
		UserID:         u.ID,
		BotID:          bot.ID,
		Role:           protocol.MessageRoleUser,
		Content:        origText,
		Status:         protocol.MessageStatusCompleted,
		TopicSegmentID: &seg.ID,
		SentTimezone:   "Asia/Shanghai",
		TimeClues:      clues,
		CreatedAt:      day1,
		UpdatedAt:      day1,
	})
	_, _ = st.CreateMessage(ctx, store.Message{
		ID:             "m2",
		UserID:         u.ID,
		BotID:          bot.ID,
		Role:           protocol.MessageRoleAssistant,
		Content:        "好的，记下了。",
		Status:         protocol.MessageStatusCompleted,
		TopicSegmentID: &seg.ID,
		CreatedAt:      day1.Add(time.Minute),
		UpdatedAt:      day1.Add(time.Minute),
	})

	// Same-day: no header.
	if hdr := FormatCrossDayTimeClueHeader(m1, day1.Add(5*time.Minute), "Asia/Shanghai"); hdr != "" {
		t.Fatalf("expected empty same-day header, got %q", hdr)
	}
	// Cross-day: compact header with frozen mapping.
	hdr := FormatCrossDayTimeClueHeader(m1, day2, "Asia/Shanghai")
	if !strings.Contains(hdr, "Sent on 2026-12-12") || !strings.Contains(hdr, `"下周五"=2026-12-18`) {
		t.Fatalf("unexpected cross-day header: %q", hdr)
	}

	// V2.7: Day 1 Assemble freezes m1's <time_anchor> (including "下周五"=2026-12-18) into message_turn_contexts
	// without mutating DB content; Day 2 Assemble replays m1 byte-identically and freezes Day 2's <time_anchor> on m3.
	asm := NewAssembler(st, nil, nil)
	outDay1, err := asm.Assemble(ctx, AssembleInput{
		UserID:      u.ID,
		Bot:         bot,
		Model:       model,
		UserMessage: m1,
		Timezone:    "Asia/Shanghai",
		Now:         day1,
	})
	if err != nil {
		t.Fatalf("Assemble day1: %v", err)
	}
	m1WireDay1 := outDay1.Messages[len(outDay1.Messages)-1].Content
	if !strings.Contains(m1WireDay1, "<time_anchor>") || !strings.Contains(m1WireDay1, `"下周五"=2026-12-18`) {
		t.Fatalf("expected Day 1 frozen <time_anchor> on m1, got %q", m1WireDay1)
	}

	m3, _ := st.CreateMessage(ctx, store.Message{
		ID:             "m3",
		UserID:         u.ID,
		BotID:          bot.ID,
		Role:           protocol.MessageRoleUser,
		Content:        "继续说说我那天的行程",
		Status:         protocol.MessageStatusCompleted,
		TopicSegmentID: &seg.ID,
		SentTimezone:   "Asia/Shanghai",
		CreatedAt:      day2,
		UpdatedAt:      day2,
	})

	out, err := asm.Assemble(ctx, AssembleInput{
		UserID:      u.ID,
		Bot:         bot,
		Model:       model,
		UserMessage: m3,
		Timezone:    "Asia/Shanghai",
		Now:         day2,
	})
	if err != nil {
		t.Fatalf("Assemble day2: %v", err)
	}

	if len(out.Messages) < 3 {
		t.Fatalf("expected 3 messages on day2, got %d", len(out.Messages))
	}
	if out.Messages[0].Content != m1WireDay1 {
		t.Fatalf("V2.7: expected m1 replayed byte-identically on day2 without retro-mutation!\nday1=%q\nday2=%q", m1WireDay1, out.Messages[0].Content)
	}
	m3WireDay2 := out.Messages[len(out.Messages)-1].Content
	if !strings.Contains(m3WireDay2, "<time_anchor>") || !strings.Contains(m3WireDay2, "2026-12-13") {
		t.Fatalf("V2.7: expected Day 2 <time_anchor> on m3 after crossing calendar day, got %q", m3WireDay2)
	}

	// Verify persisted DB message content was NEVER mutated.
	reloaded, err := st.GetMessageByID(ctx, u.ID, bot.ID, m1.ID)
	if err != nil || reloaded.Content != origText {
		t.Fatalf("DB message content mutated! got %q want %q", reloaded.Content, origText)
	}
}
