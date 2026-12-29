package store

import (
	"context"
	"errors"
	"testing"
	"time"

	"github.com/google/uuid"

	"github.com/eloxt/fairy/shared/protocol"
)

func TestV213_SearchConversationMessages_BotScoped(t *testing.T) {
	ctx := context.Background()
	st := NewMemoryStore()
	u1 := uuid.NewString()
	u2 := uuid.NewString()

	fairyBot, err := st.CreateBot(ctx, Bot{ID: uuid.NewString(), UserID: u1, Name: "Fairy"})
	if err != nil {
		t.Fatalf("CreateBot fairy: %v", err)
	}
	coderBot, err := st.CreateBot(ctx, Bot{ID: uuid.NewString(), UserID: u1, Name: "编程助手"})
	if err != nil {
		t.Fatalf("CreateBot coder: %v", err)
	}
	otherUserBot, err := st.CreateBot(ctx, Bot{ID: uuid.NewString(), UserID: u2, Name: "Fairy"})
	if err != nil {
		t.Fatalf("CreateBot u2: %v", err)
	}

	_, _ = st.CreateMessage(ctx, Message{
		BotID: fairyBot.ID, UserID: u1, Role: protocol.MessageRoleUser,
		Content: "我们在 Fairy 里讨论过 Redis 连接池超时参数调整", Status: protocol.MessageStatusCompleted,
	})
	_, _ = st.CreateMessage(ctx, Message{
		BotID: coderBot.ID, UserID: u1, Role: protocol.MessageRoleAssistant,
		Content: "编程助手建议把 Redis 连接池 MaxActive 设为 64", Status: protocol.MessageStatusCompleted,
	})
	_, _ = st.CreateMessage(ctx, Message{
		BotID: otherUserBot.ID, UserID: u2, Role: protocol.MessageRoleUser,
		Content: "用户 B 的机密 Redis 连接池配置", Status: protocol.MessageStatusCompleted,
	})

	// Bot-scoped search must only return Fairy hits.
	scopedHits, err := st.SearchConversationMessages(ctx, ConversationMessageSearchFilter{
		UserID: u1,
		BotID:  &fairyBot.ID,
		Query:  "Redis 连接池",
		Limit:  10,
	})
	if err != nil {
		t.Fatalf("SearchConversationMessages bot-scoped: %v", err)
	}
	if len(scopedHits) != 1 || scopedHits[0].BotName != "Fairy" || scopedHits[0].Message.BotID != fairyBot.ID {
		t.Fatalf("expected 1 hit from Fairy only, got %+v", scopedHits)
	}

	// Cross-bot search (BotID == nil) must return both u1 bots and zero u2 hits.
	allHits, err := st.SearchConversationMessages(ctx, ConversationMessageSearchFilter{
		UserID: u1,
		BotID:  nil,
		Query:  "Redis 连接池",
		Limit:  10,
	})
	if err != nil {
		t.Fatalf("SearchConversationMessages cross-bot: %v", err)
	}
	if len(allHits) != 2 {
		t.Fatalf("expected 2 hits across u1 bots, got %d: %+v", len(allHits), allHits)
	}
	for _, h := range allHits {
		if h.Message.UserID != u1 {
			t.Fatalf("cross-tenant leak detected: %+v", h)
		}
	}
}

func TestV213_DateRangeMessageAndSegmentOverlap(t *testing.T) {
	ctx := context.Background()
	st := NewMemoryStore()
	u1 := uuid.NewString()
	bot, _ := st.CreateBot(ctx, Bot{ID: uuid.NewString(), UserID: u1, Name: "Fairy"})

	loc, err := time.LoadLocation("Asia/Shanghai")
	if err != nil {
		t.Fatalf("LoadLocation: %v", err)
	}
	// Local date boundaries for 2026-12-27 Asia/Shanghai (UTC+8):
	// [2026-12-26 16:00:00Z, 2026-12-27 16:00:00Z)
	fromUTC := time.Date(2026, 12, 27, 0, 0, 0, 0, loc).UTC()
	toExclUTC := time.Date(2026, 12, 28, 0, 0, 0, 0, loc).UTC()

	// Just before local midnight (2026-12-26 23:59 CST -> 2026-12-26 15:59 UTC): excluded.
	mBefore, _ := st.CreateMessage(ctx, Message{
		BotID: bot.ID, UserID: u1, Role: protocol.MessageRoleUser,
		Content: "机票行程确认 alpha-before", Status: protocol.MessageStatusCompleted,
		CreatedAt: time.Date(2026, 12, 26, 23, 59, 0, 0, loc).UTC(),
	})
	// Just after local midnight (2026-12-27 00:30 CST -> 2026-12-26 16:30 UTC): included.
	mEarly, _ := st.CreateMessage(ctx, Message{
		BotID: bot.ID, UserID: u1, Role: protocol.MessageRoleUser,
		Content: "机票行程确认 beta-early", Status: protocol.MessageStatusCompleted,
		CreatedAt: time.Date(2026, 12, 27, 0, 30, 0, 0, loc).UTC(),
	})
	// Late local evening (2026-12-27 23:30 CST -> 2026-12-27 15:30 UTC): included.
	mLate, _ := st.CreateMessage(ctx, Message{
		BotID: bot.ID, UserID: u1, Role: protocol.MessageRoleAssistant,
		Content: "机票行程确认 gamma-late", Status: protocol.MessageStatusCompleted,
		CreatedAt: time.Date(2026, 12, 27, 23, 30, 0, 0, loc).UTC(),
	})
	// Next day local midnight (2026-12-28 00:00 CST -> 2026-12-27 16:00 UTC): excluded (half-open).
	mNextDay, _ := st.CreateMessage(ctx, Message{
		BotID: bot.ID, UserID: u1, Role: protocol.MessageRoleUser,
		Content: "机票行程确认 delta-next", Status: protocol.MessageStatusCompleted,
		CreatedAt: time.Date(2026, 12, 28, 0, 0, 0, 0, loc).UTC(),
	})
	_ = mBefore
	_ = mNextDay

	msgHits, err := st.SearchConversationMessages(ctx, ConversationMessageSearchFilter{
		UserID: u1,
		BotID:  &bot.ID,
		Query:  "机票行程确认",
		From:   &fromUTC,
		To:     &toExclUTC,
		Limit:  10,
	})
	if err != nil {
		t.Fatalf("SearchConversationMessages: %v", err)
	}
	if len(msgHits) != 2 {
		t.Fatalf("expected 2 local-day hits, got %d: %+v", len(msgHits), msgHits)
	}
	hitIDs := map[string]bool{msgHits[0].Message.ID: true, msgHits[1].Message.ID: true}
	if !hitIDs[mEarly.ID] || !hitIDs[mLate.ID] {
		t.Fatalf("expected mEarly and mLate only, got %+v", hitIDs)
	}

	// Topic segments overlap check:
	// segOverlap spans Dec 26 20:00 CST -> Dec 27 09:00 CST (overlaps Dec 27 -> included).
	overlapEnd := time.Date(2026, 12, 27, 9, 0, 0, 0, loc).UTC()
	segOverlap, _ := st.CreateTopicSegment(ctx, TopicSegment{
		BotID: bot.ID, UserID: u1, StartSeq: 1, EndSeq: 2,
		Summary:   "跨日机票行程讨论总结",
		Status:    TopicSegmentClosed,
		CreatedAt: time.Date(2026, 12, 26, 20, 0, 0, 0, loc).UTC(),
		EndedAt:   &overlapEnd,
	})
	// segTooOld ended Dec 26 23:00 CST -> excluded.
	oldEnd := time.Date(2026, 12, 26, 23, 0, 0, 0, loc).UTC()
	_, _ = st.CreateTopicSegment(ctx, TopicSegment{
		BotID: bot.ID, UserID: u1, StartSeq: 3, EndSeq: 4,
		Summary:   "更早的机票行程讨论总结",
		Status:    TopicSegmentClosed,
		CreatedAt: time.Date(2026, 12, 26, 18, 0, 0, 0, loc).UTC(),
		EndedAt:   &oldEnd,
	})
	// segTooNew created Dec 28 00:00 CST -> excluded.
	newEnd := time.Date(2026, 12, 28, 2, 0, 0, 0, loc).UTC()
	_, _ = st.CreateTopicSegment(ctx, TopicSegment{
		BotID: bot.ID, UserID: u1, StartSeq: 5, EndSeq: 6,
		Summary:   "次日机票行程讨论总结",
		Status:    TopicSegmentClosed,
		CreatedAt: time.Date(2026, 12, 28, 0, 0, 0, 0, loc).UTC(),
		EndedAt:   &newEnd,
	})

	segHits, err := st.SearchConversationTopicSegments(ctx, ConversationSegmentSearchFilter{
		UserID: u1,
		BotID:  &bot.ID,
		Query:  "机票行程",
		From:   &fromUTC,
		To:     &toExclUTC,
		TopK:   10,
	})
	if err != nil {
		t.Fatalf("SearchConversationTopicSegments: %v", err)
	}
	if len(segHits) != 1 || segHits[0].Segment.ID != segOverlap.ID || segHits[0].BotName != "Fairy" {
		t.Fatalf("expected only segOverlap with BotName=Fairy, got %+v", segHits)
	}
}

func TestV213_ChineseHybridAndTechnicalTokensWithoutEmbedding(t *testing.T) {
	ctx := context.Background()
	st := NewMemoryStore()
	u1 := uuid.NewString()
	bot, _ := st.CreateBot(ctx, Bot{ID: uuid.NewString(), UserID: u1, Name: "编程助手"})

	mDentist, _ := st.CreateMessage(ctx, Message{
		BotID: bot.ID, UserID: u1, Role: protocol.MessageRoleUser,
		Content: "周五下午三点预约了城西牙医复诊洗牙", Status: protocol.MessageStatusCompleted,
	})
	mGateway, _ := st.CreateMessage(ctx, Message{
		BotID: bot.ID, UserID: u1, Role: protocol.MessageRoleAssistant,
		Content: "线上 order-gateway 频繁触发 ERR_CONN_RESET，把 IdleConnTimeout 调大后已恢复", Status: protocol.MessageStatusCompleted,
	})
	segEnd := time.Now().UTC()
	segTech, _ := st.CreateTopicSegment(ctx, TopicSegment{
		BotID: bot.ID, UserID: u1, StartSeq: 1, EndSeq: 2,
		Summary:     "排查 order-gateway 代理层报错与恢复记录",
		KeyEntities: []string{"ERR_CONN_RESET", "order-gateway"},
		Status:      TopicSegmentClosed,
		EndedAt:     &segEnd,
	})

	// 2-char Chinese core word without embedding.
	zhHits, err := st.SearchConversationMessages(ctx, ConversationMessageSearchFilter{
		UserID: u1, Query: "牙医", Limit: 5,
	})
	if err != nil || len(zhHits) != 1 || zhHits[0].Message.ID != mDentist.ID {
		t.Fatalf("expected 2-char Chinese hit mDentist, got hits=%+v err=%v", zhHits, err)
	}

	// Mixed Chinese + compound technical identifiers without embedding.
	techHits, err := st.SearchConversationMessages(ctx, ConversationMessageSearchFilter{
		UserID: u1, Query: "order-gateway ERR_CONN_RESET 报错", Limit: 5,
	})
	if err != nil || len(techHits) != 1 || techHits[0].Message.ID != mGateway.ID {
		t.Fatalf("expected mixed technical hit mGateway, got hits=%+v err=%v", techHits, err)
	}

	segHits, err := st.SearchConversationTopicSegments(ctx, ConversationSegmentSearchFilter{
		UserID: u1, Query: "ERR_CONN_RESET", QueryVec: nil, TopK: 5,
	})
	if err != nil || len(segHits) != 1 || segHits[0].Segment.ID != segTech.ID {
		t.Fatalf("expected lexical-only segment hit segTech, got hits=%+v err=%v", segHits, err)
	}
}

func TestV213_SegmentHybridVectorRRFFusion(t *testing.T) {
	ctx := context.Background()
	st := NewMemoryStore()
	u1 := uuid.NewString()
	bot, _ := st.CreateBot(ctx, Bot{ID: uuid.NewString(), UserID: u1, Name: "旅游助手"})
	now := time.Now().UTC()

	// Semantic-only match (does not contain literal query words, but cosine similarity == 1.0).
	segVecOnly, _ := st.CreateTopicSegment(ctx, TopicSegment{
		BotID: bot.ID, UserID: u1, StartSeq: 1, EndSeq: 4,
		Summary:   "关西自由行交通券与新干线攻略",
		Embedding: []float32{1, 0, 0, 0},
		Status:    TopicSegmentClosed,
		EndedAt:   &now,
	})
	// Both vector + lexical match: RRF double-boost should rank it #1.
	segBoth, _ := st.CreateTopicSegment(ctx, TopicSegment{
		BotID: bot.ID, UserID: u1, StartSeq: 5, EndSeq: 8,
		Summary:   "京都酒店预订与大阪机票行程安排",
		Embedding: []float32{0.95, 0.31, 0, 0},
		Status:    TopicSegmentClosed,
		EndedAt:   &now,
	})

	hits, err := st.SearchConversationTopicSegments(ctx, ConversationSegmentSearchFilter{
		UserID:   u1,
		Query:    "京都酒店",
		QueryVec: []float32{1, 0, 0, 0},
		TopK:     5,
	})
	if err != nil {
		t.Fatalf("SearchConversationTopicSegments hybrid: %v", err)
	}
	if len(hits) != 2 {
		t.Fatalf("expected 2 hybrid hits (both + vector-only), got %d: %+v", len(hits), hits)
	}
	if hits[0].Segment.ID != segBoth.ID || hits[1].Segment.ID != segVecOnly.ID {
		t.Fatalf("expected RRF double-hit segBoth ranked #1 and segVecOnly #2, got %+v", hits)
	}
}

func TestV213_ExcludesInvalidStatusesBlankCurrentTurnAndDeletedBots(t *testing.T) {
	ctx := context.Background()
	st := NewMemoryStore()
	u1 := uuid.NewString()

	activeBot, _ := st.CreateBot(ctx, Bot{ID: uuid.NewString(), UserID: u1, Name: "Fairy"})
	deletedAt := time.Now().UTC().Add(-time.Hour)
	deletedBot, _ := st.CreateBot(ctx, Bot{ID: uuid.NewString(), UserID: u1, Name: "旧助手", DeletedAt: &deletedAt})

	// Valid anchor + neighbors
	m1, _ := st.CreateMessage(ctx, Message{
		BotID: activeBot.ID, UserID: u1, Role: protocol.MessageRoleUser,
		Content: "历史锚点前文：讨论量子缓存", Status: protocol.MessageStatusCompleted,
	})
	mValid, _ := st.CreateMessage(ctx, Message{
		BotID: activeBot.ID, UserID: u1, Role: protocol.MessageRoleAssistant,
		Content: "历史有效记录：量子缓存命中率提升到 92%", Status: protocol.MessageStatusCompleted,
	})
	// Invalid statuses and blank content
	mSuperseded, _ := st.CreateMessage(ctx, Message{
		BotID: activeBot.ID, UserID: u1, Role: protocol.MessageRoleAssistant,
		Content: "量子缓存 superseded 记录", Status: protocol.MessageStatusSuperseded,
	})
	mFailed, _ := st.CreateMessage(ctx, Message{
		BotID: activeBot.ID, UserID: u1, Role: protocol.MessageRoleAssistant,
		Content: "量子缓存 failed 记录", Status: protocol.MessageStatusFailed,
	})
	mStreaming, _ := st.CreateMessage(ctx, Message{
		BotID: activeBot.ID, UserID: u1, Role: protocol.MessageRoleAssistant,
		Content: "量子缓存 streaming 记录", Status: protocol.MessageStatusStreaming,
	})
	mBlank, _ := st.CreateMessage(ctx, Message{
		BotID: activeBot.ID, UserID: u1, Role: protocol.MessageRoleAssistant,
		Content: "   \n\t  ", Status: protocol.MessageStatusCompleted,
	})
	// V2.11 lazy carrier shell (must be excluded even if non-empty content exists) and scheduled in-flight run bubble
	mCarrier, _ := st.CreateMessage(ctx, Message{
		BotID: activeBot.ID, UserID: u1, Role: protocol.MessageRoleAssistant,
		Content: "量子缓存 carrier 壳子", Status: protocol.MessageStatusCompleted,
		IsCarrier: true,
	})
	inflightRunID := uuid.NewString()
	mScheduledInflight, _ := st.CreateMessage(ctx, Message{
		BotID: activeBot.ID, UserID: u1, Role: protocol.MessageRoleAssistant,
		Content: "量子缓存 定时任务当前轮气泡", Status: protocol.MessageStatusCompleted,
		RunID: &inflightRunID,
	})
	// Current in-flight turn: current user message + V2.11 multi-bubble child + assistant placeholder
	mCurrUser, _ := st.CreateMessage(ctx, Message{
		BotID: activeBot.ID, UserID: u1, Role: protocol.MessageRoleUser,
		Content: "帮我查一下量子缓存", Status: protocol.MessageStatusCompleted,
	})
	mCurrBubble, _ := st.CreateMessage(ctx, Message{
		BotID: activeBot.ID, UserID: u1, Role: protocol.MessageRoleAssistant,
		ParentUserMessageID: &mCurrUser.ID,
		Content:             "好的我这就查量子缓存", Status: protocol.MessageStatusCompleted,
	})
	// Deleted bot message & closed segment
	mDeletedBot, _ := st.CreateMessage(ctx, Message{
		BotID: deletedBot.ID, UserID: u1, Role: protocol.MessageRoleUser,
		Content: "已删助手里的量子缓存记录", Status: protocol.MessageStatusCompleted,
	})
	now := time.Now().UTC()
	segDeletedBot, _ := st.CreateTopicSegment(ctx, TopicSegment{
		BotID: deletedBot.ID, UserID: u1, StartSeq: 1, EndSeq: 1,
		Summary: "已删助手的量子缓存归档总结", Status: TopicSegmentClosed, EndedAt: &now,
	})
	segOpen, _ := st.CreateTopicSegment(ctx, TopicSegment{
		BotID: activeBot.ID, UserID: u1, StartSeq: 1, EndSeq: 8,
		Summary: "未归档的量子缓存话题段", Status: TopicSegmentOpen,
	})

	excl := ConversationMessageExclusion{
		ExcludeMessageIDs:          []string{mCurrUser.ID},
		ExcludeParentUserMessageID: mCurrUser.ID,
		ExcludeRunID:               inflightRunID,
	}

	hits, err := st.SearchConversationMessages(ctx, ConversationMessageSearchFilter{
		UserID: u1, Query: "量子缓存", Exclude: excl, Limit: 20,
	})
	if err != nil {
		t.Fatalf("SearchConversationMessages: %v", err)
	}
	if len(hits) != 2 {
		t.Fatalf("expected only m1 and mValid (2 hits), got %d: %+v", len(hits), hits)
	}
	for _, h := range hits {
		if h.Message.ID != m1.ID && h.Message.ID != mValid.ID {
			t.Fatalf("unexpected excluded message returned: %+v", h.Message)
		}
	}

	segHits, err := st.SearchConversationTopicSegments(ctx, ConversationSegmentSearchFilter{
		UserID: u1, Query: "量子缓存", TopK: 10,
	})
	if err != nil || len(segHits) != 0 {
		t.Fatalf("expected 0 segments (deleted bot & open segment excluded), got %+v err=%v", segHits, err)
	}

	// GetActiveMessageForConversationSearch must return ErrNotFound for every excluded category.
	for name, id := range map[string]string{
		"superseded":         mSuperseded.ID,
		"failed":             mFailed.ID,
		"streaming":          mStreaming.ID,
		"blank":              mBlank.ID,
		"carrier":            mCarrier.ID,
		"scheduled_inflight": mScheduledInflight.ID,
		"curr_user":          mCurrUser.ID,
		"curr_bubble":        mCurrBubble.ID,
		"deleted_bot":        mDeletedBot.ID,
	} {
		if _, _, gErr := st.GetActiveMessageForConversationSearch(ctx, u1, id, excl); !errors.Is(gErr, ErrNotFound) {
			t.Fatalf("expected ErrNotFound for %s (%s), got %v", name, id, gErr)
		}
	}

	// GetClosedTopicSegmentForConversationSearch must reject deleted bot & open segment.
	for name, id := range map[string]string{
		"deleted_bot_seg": segDeletedBot.ID,
		"open_seg":        segOpen.ID,
	} {
		if _, _, gErr := st.GetClosedTopicSegmentForConversationSearch(ctx, u1, id); !errors.Is(gErr, ErrNotFound) {
			t.Fatalf("expected ErrNotFound for %s (%s), got %v", name, id, gErr)
		}
	}

	// Adjacent query around mValid must see m1 before and ZERO invalid/current-turn messages after.
	before, after, err := st.ListAdjacentConversationMessages(ctx, AdjacentConversationMessagesRequest{
		UserID:      u1,
		BotID:       activeBot.ID,
		AnchorSeq:   mValid.Seq,
		BeforeCount: 3,
		AfterCount:  3,
		Exclude:     excl,
	})
	if err != nil {
		t.Fatalf("ListAdjacentConversationMessages: %v", err)
	}
	if len(before) != 1 || before[0].ID != m1.ID {
		t.Fatalf("expected before=[m1], got %+v", before)
	}
	if len(after) != 0 {
		t.Fatalf("expected after=[] (all invalid/current-turn filtered), got %+v", after)
	}

	// Segment sample messages must also exclude invalid/current-turn rows and preserve seq ASC.
	samples, err := st.ListConversationSegmentSampleMessages(ctx, u1, activeBot.ID, 1, 100, 3, 3, excl)
	if err != nil {
		t.Fatalf("ListConversationSegmentSampleMessages: %v", err)
	}
	if len(samples) != 2 || samples[0].ID != m1.ID || samples[1].ID != mValid.ID {
		t.Fatalf("expected samples=[m1, mValid], got %+v", samples)
	}

	// Short-circuit when startSeq > endSeq (>0).
	emptySamples, err := st.ListConversationSegmentSampleMessages(ctx, u1, activeBot.ID, 50, 10, 3, 3, excl)
	if err != nil || len(emptySamples) != 0 {
		t.Fatalf("expected empty slice when startSeq > endSeq, got %+v err=%v", emptySamples, err)
	}
}

// R1 [P1-1][P2-2][P2-9]: Wildcard literal queries ("%", "_", "5%", "\") zero false positives + UserID whitespace trimming.
func TestV213_WildcardLiteralMatchingAndUserIDTrimming(t *testing.T) {
	ctx := context.Background()
	st := NewMemoryStore()
	u1 := uuid.NewString()
	bot, _ := st.CreateBot(ctx, Bot{ID: uuid.NewString(), UserID: u1, Name: "Fairy"})

	// Non-matching message containing standalone "5" and normal text (must NOT match "%", "_", "5%", or "\").
	mPlain, _ := st.CreateMessage(ctx, Message{
		BotID: bot.ID, UserID: u1, Role: protocol.MessageRoleUser,
		Content: "第 5 天完成全部常规任务，无特殊通配符",
		Status:  protocol.MessageStatusCompleted,
	})
	mPct, _ := st.CreateMessage(ctx, Message{
		BotID: bot.ID, UserID: u1, Role: protocol.MessageRoleAssistant,
		Content: "今年目标增长率 5% 已确认",
		Status:  protocol.MessageStatusCompleted,
	})
	mUnder, _ := st.CreateMessage(ctx, Message{
		BotID: bot.ID, UserID: u1, Role: protocol.MessageRoleUser,
		Content: "环境变量名 foo_bar 需保持小写",
		Status:  protocol.MessageStatusCompleted,
	})
	mSlash, _ := st.CreateMessage(ctx, Message{
		BotID: bot.ID, UserID: u1, Role: protocol.MessageRoleUser,
		Content: `Windows 路径是 C:\temp\logs`,
		Status:  protocol.MessageStatusCompleted,
	})

	now := time.Now().UTC()
	segPlain, _ := st.CreateTopicSegment(ctx, TopicSegment{
		BotID: bot.ID, UserID: u1, StartSeq: 1, EndSeq: 1,
		Summary: "第 5 天常规讨论总结", KeyEntities: []string{"日程"},
		Status: TopicSegmentClosed, EndedAt: &now,
	})
	segSpecial, _ := st.CreateTopicSegment(ctx, TopicSegment{
		BotID: bot.ID, UserID: u1, StartSeq: 2, EndSeq: 4,
		Summary: "财务增长率 5% 与 Windows 路径记录", KeyEntities: []string{"foo_bar", `C:\temp`},
		Status: TopicSegmentClosed, EndedAt: &now,
	})
	_ = mPlain
	_ = segPlain

	for _, tc := range []struct {
		query     string
		wantMsgID string
		wantSegID string
	}{
		{query: "%", wantMsgID: mPct.ID, wantSegID: segSpecial.ID},
		{query: "5%", wantMsgID: mPct.ID, wantSegID: segSpecial.ID},
		{query: "_", wantMsgID: mUnder.ID, wantSegID: segSpecial.ID},
		{query: `\`, wantMsgID: mSlash.ID, wantSegID: segSpecial.ID},
	} {
		// Also pass whitespace-padded UserID to assert [P2-2] trimming symmetry.
		msgHits, err := st.SearchConversationMessages(ctx, ConversationMessageSearchFilter{
			UserID: "  " + u1 + "  ",
			Query:  tc.query,
			Limit:  10,
		})
		if err != nil {
			t.Fatalf("SearchConversationMessages(%q): %v", tc.query, err)
		}
		if len(msgHits) != 1 || msgHits[0].Message.ID != tc.wantMsgID {
			t.Fatalf("query %q: expected single exact message %s (0 false hits), got %+v", tc.query, tc.wantMsgID, msgHits)
		}

		segHits, err := st.SearchConversationTopicSegments(ctx, ConversationSegmentSearchFilter{
			UserID: "  " + u1 + "  ",
			Query:  tc.query,
			TopK:   10,
		})
		if err != nil {
			t.Fatalf("SearchConversationTopicSegments(%q): %v", tc.query, err)
		}
		if len(segHits) != 1 || segHits[0].Segment.ID != tc.wantSegID {
			t.Fatalf("query %q: expected single exact segment %s (0 false hits), got %+v", tc.query, tc.wantSegID, segHits)
		}
	}
}
