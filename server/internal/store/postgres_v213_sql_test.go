package store

import (
	"strings"
	"testing"
	"time"

	"github.com/google/uuid"
)

func extractWhereClause(sqlStr string) string {
	idx := strings.Index(sqlStr, "WHERE ")
	if idx < 0 {
		return ""
	}
	return strings.TrimSpace(sqlStr[idx+len("WHERE "):])
}

func TestPostgresV213SQL_UserIDAlwaysFirstPredicate(t *testing.T) {
	uID := uuid.NewString()
	bID := uuid.NewString()
	mID := uuid.NewString()
	sID := uuid.NewString()
	exclUser := uuid.NewString()
	now := time.Now().UTC()
	excl := ConversationMessageExclusion{
		ExcludeMessageIDs:          []string{exclUser},
		ExcludeParentUserMessageID: exclUser,
	}

	queries := map[string]struct {
		sql          string
		ok           bool
		expectedPref string
	}{
		"search_messages": func() struct {
			sql          string
			ok           bool
			expectedPref string
		} {
			q, _, ok := buildSearchConversationMessagesSQL(ConversationMessageSearchFilter{
				UserID: uID, BotID: &bID, Query: "redis", From: &now, To: &now, Exclude: excl, Limit: 7,
			}, "redis", "redis", 10)
			return struct {
				sql          string
				ok           bool
				expectedPref string
			}{q, ok, "m.user_id = $1::uuid"}
		}(),
		"search_segments_vector": func() struct {
			sql          string
			ok           bool
			expectedPref string
		} {
			q, _, ok := buildSearchConversationTopicSegmentsVectorSQL(ConversationSegmentSearchFilter{
				UserID: uID, BotID: &bID, From: &now, To: &now, TopK: 7,
			}, "[1,0]", 20)
			return struct {
				sql          string
				ok           bool
				expectedPref string
			}{q, ok, "ts.user_id = $1::uuid"}
		}(),
		"search_segments_lexical": func() struct {
			sql          string
			ok           bool
			expectedPref string
		} {
			q, _, ok := buildSearchConversationTopicSegmentsLexicalSQL(ConversationSegmentSearchFilter{
				UserID: uID, BotID: nil, Query: "redis", From: &now, To: &now, TopK: 7,
			}, "redis", "redis", 20)
			return struct {
				sql          string
				ok           bool
				expectedPref string
			}{q, ok, "ts.user_id = $1::uuid"}
		}(),
		"get_active_message": func() struct {
			sql          string
			ok           bool
			expectedPref string
		} {
			q, _, ok := buildGetActiveMessageForConversationSearchSQL(uID, mID, excl)
			return struct {
				sql          string
				ok           bool
				expectedPref string
			}{q, ok, "m.user_id = $1::uuid"}
		}(),
		"get_closed_segment": func() struct {
			sql          string
			ok           bool
			expectedPref string
		} {
			q, _, ok := buildGetClosedTopicSegmentForConversationSearchSQL(uID, sID)
			return struct {
				sql          string
				ok           bool
				expectedPref string
			}{q, ok, "ts.user_id = $1::uuid"}
		}(),
		"list_adjacent_before": func() struct {
			sql          string
			ok           bool
			expectedPref string
		} {
			q, _, ok := buildListAdjacentConversationMessagesSQL(AdjacentConversationMessagesRequest{
				UserID: uID, BotID: bID, AnchorSeq: 10, BeforeCount: 3, Exclude: excl,
			}, true, 3)
			return struct {
				sql          string
				ok           bool
				expectedPref string
			}{q, ok, "m.user_id = $1::uuid"}
		}(),
		"list_adjacent_after": func() struct {
			sql          string
			ok           bool
			expectedPref string
		} {
			q, _, ok := buildListAdjacentConversationMessagesSQL(AdjacentConversationMessagesRequest{
				UserID: uID, BotID: bID, AnchorSeq: 10, AfterCount: 3, Exclude: excl,
			}, false, 3)
			return struct {
				sql          string
				ok           bool
				expectedPref string
			}{q, ok, "m.user_id = $1::uuid"}
		}(),
		"list_segment_sample_head": func() struct {
			sql          string
			ok           bool
			expectedPref string
		} {
			q, _, ok := buildListConversationSegmentSampleMessagesSQL(uID, bID, 1, 20, 3, true, excl)
			return struct {
				sql          string
				ok           bool
				expectedPref string
			}{q, ok, "m.user_id = $1::uuid"}
		}(),
	}

	for name, tc := range queries {
		if !tc.ok {
			t.Fatalf("%s: expected ok=true for valid UUIDs", name)
		}
		where := extractWhereClause(tc.sql)
		if !strings.HasPrefix(where, tc.expectedPref) {
			t.Fatalf("%s: WHERE must start with %q, got WHERE %q", name, tc.expectedPref, where)
		}
	}

	// Malformed UUIDs must be rejected before SQL execution (preventing PG 22P02 errors).
	if _, _, ok := buildSearchConversationMessagesSQL(ConversationMessageSearchFilter{UserID: "not-a-uuid", Query: "x"}, "x", "x", 5); ok {
		t.Fatalf("expected invalid user_id rejected")
	}
	badBot := "not-a-uuid"
	if _, _, ok := buildSearchConversationMessagesSQL(ConversationMessageSearchFilter{UserID: uID, BotID: &badBot, Query: "x"}, "x", "x", 5); ok {
		t.Fatalf("expected invalid bot_id rejected")
	}
	if _, _, ok := buildGetActiveMessageForConversationSearchSQL(uID, "not-a-uuid", excl); ok {
		t.Fatalf("expected invalid msg_id rejected")
	}
	if _, _, ok := buildGetClosedTopicSegmentForConversationSearchSQL(uID, "not-a-uuid"); ok {
		t.Fatalf("expected invalid segment_id rejected")
	}
}

func TestPostgresV213SQL_EnforcesTenantDeletedBotAndStatusGuards(t *testing.T) {
	uID := uuid.NewString()
	bID := uuid.NewString()
	mID := uuid.NewString()
	sID := uuid.NewString()
	exclUser := uuid.NewString()
	excl := ConversationMessageExclusion{
		ExcludeMessageIDs:          []string{exclUser},
		ExcludeParentUserMessageID: exclUser,
	}

	msgQueries := map[string]string{}
	msgQueries["search"], _, _ = buildSearchConversationMessagesSQL(ConversationMessageSearchFilter{
		UserID: uID, Query: "test", Exclude: excl, Limit: 7,
	}, "test", "test", 10)
	msgQueries["get"], _, _ = buildGetActiveMessageForConversationSearchSQL(uID, mID, excl)
	msgQueries["adj"], _, _ = buildListAdjacentConversationMessagesSQL(AdjacentConversationMessagesRequest{
		UserID: uID, BotID: bID, AnchorSeq: 5, BeforeCount: 3, Exclude: excl,
	}, true, 3)
	msgQueries["sample"], _, _ = buildListConversationSegmentSampleMessagesSQL(uID, bID, 1, 10, 3, true, excl)

	for name, sqlStr := range msgQueries {
		for _, mustContain := range []string{
			"JOIN bots b ON b.id = m.bot_id AND b.user_id = $1::uuid AND b.deleted_at IS NULL",
			"m.status NOT IN ('superseded', 'failed', 'streaming')",
			"btrim(m.content) <> ''",
			"NOT (m.id = ANY(",
			"m.parent_user_message_id IS NULL OR m.parent_user_message_id <>",
		} {
			if !strings.Contains(sqlStr, mustContain) {
				t.Fatalf("message SQL %q missing required security/validity guard %q\nSQL: %s", name, mustContain, sqlStr)
			}
		}
	}

	segQueries := map[string]string{}
	segQueries["vec"], _, _ = buildSearchConversationTopicSegmentsVectorSQL(ConversationSegmentSearchFilter{
		UserID: uID, TopK: 7,
	}, "[1,0]", 20)
	segQueries["lex"], _, _ = buildSearchConversationTopicSegmentsLexicalSQL(ConversationSegmentSearchFilter{
		UserID: uID, Query: "test", TopK: 7,
	}, "test", "test", 20)
	segQueries["get"], _, _ = buildGetClosedTopicSegmentForConversationSearchSQL(uID, sID)

	for name, sqlStr := range segQueries {
		for _, mustContain := range []string{
			"JOIN bots b ON b.id = ts.bot_id AND b.user_id = $1::uuid AND b.deleted_at IS NULL",
			"ts.status = 'closed'",
		} {
			if !strings.Contains(sqlStr, mustContain) {
				t.Fatalf("segment SQL %q missing required security/validity guard %q\nSQL: %s", name, mustContain, sqlStr)
			}
		}
	}
}
