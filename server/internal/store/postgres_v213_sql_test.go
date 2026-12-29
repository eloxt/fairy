package store

import (
	"fmt"
	"regexp"
	"strconv"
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
		ExcludeRunID:               uuid.NewString(),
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
		ExcludeRunID:               uuid.NewString(),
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
			"NOT m.is_carrier",
			"NOT (m.id = ANY(",
			"m.parent_user_message_id IS NULL OR m.parent_user_message_id <>",
			"m.run_id IS NULL OR m.run_id <>",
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

func TestPostgresV213_EscapePGILikePattern(t *testing.T) {
	cases := []struct {
		raw  string
		want string
	}{
		{raw: "%", want: `%\%%`},
		{raw: "_", want: `%\_%`},
		{raw: "5%", want: `%5\%%`},
		{raw: `\`, want: `%\\` + `%`},
		{raw: `a\b%c_d`, want: `%a\\b\%c\_d%`},
		{raw: "redis", want: `%redis%`},
	}
	for _, tc := range cases {
		if got := escapePGILikePattern(tc.raw); got != tc.want {
			t.Fatalf("escapePGILikePattern(%q) = %q, want %q", tc.raw, got, tc.want)
		}
	}
}

var (
	rePGPlaceholder   = regexp.MustCompile(`\$(\d+)`)
	reRuntimeEmptyTSQ = regexp.MustCompile(`\$\d+\s*(<>|=)\s*''`)
)

func assertContiguousPGPlaceholders(t *testing.T, label, sqlStr string, args []any) {
	t.Helper()
	matches := rePGPlaceholder.FindAllStringSubmatch(sqlStr, -1)
	if len(matches) == 0 {
		t.Fatalf("%s: expected placeholders in SQL", label)
	}
	seen := make(map[int]bool, len(args))
	maxN := 0
	for _, m := range matches {
		n, err := strconv.Atoi(m[1])
		if err != nil || n < 1 {
			t.Fatalf("%s: invalid placeholder %q", label, m[0])
		}
		if n > len(args) {
			t.Fatalf("%s: placeholder $%d exceeds len(args)=%d\nSQL: %s", label, n, len(args), sqlStr)
		}
		seen[n] = true
		if n > maxN {
			maxN = n
		}
	}
	if maxN != len(args) {
		t.Fatalf("%s: max placeholder $%d != len(args)=%d\nSQL: %s", label, maxN, len(args), sqlStr)
	}
	for i := 1; i <= len(args); i++ {
		if !seen[i] {
			t.Fatalf("%s: unused/gap placeholder $%d (len(args)=%d)\nSQL: %s", label, i, len(args), sqlStr)
		}
	}
}

// R1 [P1-1][P2-1][P2-3][P2-9]: Cartesian parameter combinations across tsq!="" / tsq=="" and all optional filters.
func TestPostgresV213SQL_CartesianPlaceholdersEscapeAndKeyEntities(t *testing.T) {
	uID := uuid.NewString()
	bID := uuid.NewString()
	exclID := uuid.NewString()
	now := time.Now().UTC()

	// 1. Messages lexical SQL cartesian product: (tsq empty vs non-empty) x (botID) x (from/to) x (exclude IDs / parent).
	for _, qCase := range []struct {
		name string
		rawQ string
		tsq  string
	}{
		{name: "tokenized", rawQ: "Redis 5%", tsq: "redis"},
		{name: "pct", rawQ: "%", tsq: ""},
		{name: "underscore", rawQ: "_", tsq: ""},
		{name: "five_pct", rawQ: "5%", tsq: ""},
		{name: "backslash", rawQ: `\`, tsq: ""},
	} {
		for _, withBot := range []bool{false, true} {
			for _, withDates := range []bool{false, true} {
				for _, withExcl := range []bool{false, true} {
					label := fmt.Sprintf("msg/%s/bot=%v/dates=%v/excl=%v", qCase.name, withBot, withDates, withExcl)
					filter := ConversationMessageSearchFilter{UserID: uID, Query: qCase.rawQ, Limit: 7}
					if withBot {
						filter.BotID = &bID
					}
					if withDates {
						filter.From = &now
						filter.To = &now
					}
					if withExcl {
						filter.Exclude = ConversationMessageExclusion{
							ExcludeMessageIDs:          []string{exclID},
							ExcludeParentUserMessageID: exclID,
						}
					}
					sqlStr, args, ok := buildSearchConversationMessagesSQL(filter, qCase.rawQ, qCase.tsq, 20)
					if !ok {
						t.Fatalf("%s: expected ok=true", label)
					}
					assertContiguousPGPlaceholders(t, label, sqlStr, args)
					if !strings.HasPrefix(extractWhereClause(sqlStr), "m.user_id = $1::uuid") {
						t.Fatalf("%s: WHERE must start with m.user_id = $1::uuid", label)
					}
					if reRuntimeEmptyTSQ.MatchString(sqlStr) || strings.Contains(sqlStr, "NULLIF(") {
						t.Fatalf("%s: must not contain runtime empty-tsq branch:\n%s", label, sqlStr)
					}
					if !strings.Contains(sqlStr, `ILIKE $`) || !strings.Contains(sqlStr, `ESCAPE '\'`) {
						t.Fatalf("%s: missing escaped ILIKE clause:\n%s", label, sqlStr)
					}
					wantEsc := escapePGILikePattern(qCase.rawQ)
					foundEsc := false
					for _, a := range args {
						if s, ok := a.(string); ok && s == wantEsc {
							foundEsc = true
							break
						}
					}
					if !foundEsc {
						t.Fatalf("%s: expected escaped arg %q in %#v", label, wantEsc, args)
					}
					if qCase.tsq != "" {
						if !strings.Contains(sqlStr, "m.search_tsv IS NOT NULL AND m.search_tsv @@ to_tsquery('simple',") {
							t.Fatalf("%s: non-empty tsq branch must use search_tsv GIN predicate:\n%s", label, sqlStr)
						}
					} else {
						if strings.Contains(sqlStr, "m.search_tsv @@ to_tsquery(") {
							t.Fatalf("%s: empty tsq branch must not query search_tsv with to_tsquery:\n%s", label, sqlStr)
						}
					}
				}
			}
		}
	}

	// 2. Topic segments lexical SQL cartesian product: verify key_entities fallback + ESCAPE '\' + static tsq branching.
	for _, qCase := range []struct {
		name string
		rawQ string
		tsq  string
	}{
		{name: "tokenized", rawQ: "ERR_CONN_RESET", tsq: "err_conn_reset"},
		{name: "pct", rawQ: "%", tsq: ""},
		{name: "five_pct", rawQ: "5%", tsq: ""},
		{name: "backslash", rawQ: `\`, tsq: ""},
	} {
		for _, withBot := range []bool{false, true} {
			for _, withDates := range []bool{false, true} {
				label := fmt.Sprintf("seg_lex/%s/bot=%v/dates=%v", qCase.name, withBot, withDates)
				filter := ConversationSegmentSearchFilter{UserID: uID, Query: qCase.rawQ, TopK: 7}
				if withBot {
					filter.BotID = &bID
				}
				if withDates {
					filter.From = &now
					filter.To = &now
				}
				sqlStr, args, ok := buildSearchConversationTopicSegmentsLexicalSQL(filter, qCase.rawQ, qCase.tsq, 20)
				if !ok {
					t.Fatalf("%s: expected ok=true", label)
				}
				assertContiguousPGPlaceholders(t, label, sqlStr, args)
				if !strings.HasPrefix(extractWhereClause(sqlStr), "ts.user_id = $1::uuid") {
					t.Fatalf("%s: WHERE must start with ts.user_id = $1::uuid", label)
				}
				if reRuntimeEmptyTSQ.MatchString(sqlStr) || strings.Contains(sqlStr, "NULLIF(") || strings.Contains(sqlStr, "ts.search_tsv IS NULL OR") {
					t.Fatalf("%s: must not contain runtime empty-tsq branch:\n%s", label, sqlStr)
				}
				if !strings.Contains(sqlStr, `ESCAPE '\'`) {
					t.Fatalf("%s: missing ESCAPE '\\':\n%s", label, sqlStr)
				}
				if !strings.Contains(sqlStr, "array_to_string(ts.key_entities, ' ')") {
					t.Fatalf("%s: missing key_entities fallback match:\n%s", label, sqlStr)
				}
				wantEsc := escapePGILikePattern(qCase.rawQ)
				foundEsc := false
				for _, a := range args {
					if s, ok := a.(string); ok && s == wantEsc {
						foundEsc = true
						break
					}
				}
				if !foundEsc {
					t.Fatalf("%s: expected escaped arg %q in %#v", label, wantEsc, args)
				}
			}
		}
	}

	// 3. Segment sample messages (head + tail, with/without endSeq, and startSeq > endSeq short-circuit).
	for _, fromHead := range []bool{true, false} {
		for _, endSeq := range []int64{0, 20} {
			for _, withExcl := range []bool{false, true} {
				label := fmt.Sprintf("sample/head=%v/end=%d/excl=%v", fromHead, endSeq, withExcl)
				var excl ConversationMessageExclusion
				if withExcl {
					excl = ConversationMessageExclusion{
						ExcludeMessageIDs:          []string{exclID},
						ExcludeParentUserMessageID: exclID,
					}
				}
				sqlStr, args, ok := buildListConversationSegmentSampleMessagesSQL(uID, bID, 5, endSeq, 3, fromHead, excl)
				if !ok {
					t.Fatalf("%s: expected ok=true", label)
				}
				assertContiguousPGPlaceholders(t, label, sqlStr, args)
				wantOrder := "ORDER BY m.seq ASC"
				if !fromHead {
					wantOrder = "ORDER BY m.seq DESC"
				}
				if !strings.Contains(sqlStr, wantOrder) {
					t.Fatalf("%s: expected %q in SQL:\n%s", label, wantOrder, sqlStr)
				}
			}
		}
	}
	if _, _, ok := buildListConversationSegmentSampleMessagesSQL(uID, bID, 10, 5, 3, true, ConversationMessageExclusion{}); ok {
		t.Fatalf("expected startSeq > endSeq short-circuit to return ok=false")
	}

	// 4. Vector segment SQL & adjacent SQL placeholder contiguity.
	vecSQL, vecArgs, ok := buildSearchConversationTopicSegmentsVectorSQL(ConversationSegmentSearchFilter{
		UserID: uID, BotID: &bID, From: &now, To: &now, TopK: 5,
	}, "[1,0]", 15)
	if !ok {
		t.Fatalf("expected vector SQL ok=true")
	}
	assertContiguousPGPlaceholders(t, "seg_vec", vecSQL, vecArgs)

	for _, isBefore := range []bool{true, false} {
		adjSQL, adjArgs, ok := buildListAdjacentConversationMessagesSQL(AdjacentConversationMessagesRequest{
			UserID: uID, BotID: bID, AnchorSeq: 10, BeforeCount: 3, AfterCount: 3,
			Exclude: ConversationMessageExclusion{ExcludeMessageIDs: []string{exclID}, ExcludeParentUserMessageID: exclID},
		}, isBefore, 3)
		if !ok {
			t.Fatalf("expected adjacent SQL ok=true (isBefore=%v)", isBefore)
		}
		assertContiguousPGPlaceholders(t, fmt.Sprintf("adj/before=%v", isBefore), adjSQL, adjArgs)
	}
}
