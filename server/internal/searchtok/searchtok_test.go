package searchtok

import (
	"slices"
	"strings"
	"testing"
	"time"
)

func TestTokenizeDocumentAndQuery_ChineseCoreAndWordOrderSwap(t *testing.T) {
	doc := TokenizeDocument("下周去上海出差住全季酒店，回来记得报销酒店费用", MemoryDocMaxRunes)
	docFreq := BuildTokenFreq(doc)

	for _, want := range []string{"上海", "出差", "酒店", "报销", "u_报", "u_销"} {
		if _, ok := docFreq[want]; !ok {
			t.Errorf("expected doc tokens to contain %q, got: %s", want, doc)
		}
	}

	// Two-char Chinese core query must emit ONLY bigram, NOT unigrams u_报/u_销.
	q2 := TokenizeQuery("报销")
	if !slices.Equal(q2, []string{"报销"}) {
		t.Fatalf("TokenizeQuery(报销) = %v, want [报销]", q2)
	}

	// Swapped word order query "出差报销" produces OR tokens that match the doc via "出差" and "报销".
	qSwap := TokenizeQuery("出差报销")
	if !slices.Contains(qSwap, "出差") || !slices.Contains(qSwap, "报销") {
		t.Fatalf("TokenizeQuery(出差报销) = %v, expected 出差 and 报销", qSwap)
	}
	tsq := BuildPostgresORQuery("出差报销")
	if !strings.Contains(tsq, " | ") {
		t.Fatalf("expected OR-joined tsquery, got %q", tsq)
	}
	score := ScoreLexicalMemoryStore(qSwap, docFreq, nil)
	if score <= 0 {
		t.Fatalf("expected positive score for swapped-order query against doc, got %v", score)
	}

	// Ensure scattered single characters "报" and "销" in an unrelated doc do NOT match "报销".
	unrelatedDoc := BuildTokenFreq(TokenizeDocument("我今天买了一份早报，然后去超市买促销苹果", MemoryDocMaxRunes))
	if sc := ScoreLexicalMemoryStore(q2, unrelatedDoc, nil); sc != 0 {
		t.Fatalf("expected 0 score for scattered chars on 2-char query 报销, got %v", sc)
	}
}

func TestTokenizeQuery_SingleChineseCharFallback(t *testing.T) {
	doc := BuildTokenFreq(TokenizeDocument("家里养了一只可爱的布偶猫，平时花钱买猫粮", MemoryDocMaxRunes))

	for _, tc := range []struct {
		query string
		want  string
	}{
		{"猫", "u_猫"},
		{"我的猫", "u_猫"},
		{"钱", "u_钱"},
	} {
		toks := TokenizeQuery(tc.query)
		if !slices.Equal(toks, []string{tc.want}) {
			t.Errorf("TokenizeQuery(%q) = %v, want [%s]", tc.query, toks, tc.want)
		}
		if sc := ScoreLexicalMemoryStore(toks, doc, nil); sc <= 0 {
			t.Errorf("expected single-char query %q to match doc, got score=%v", tc.query, sc)
		}
	}
}

func TestTokenize_TechnicalIdentifiersVersionsDatesAndURLRedaction(t *testing.T) {
	raw := "升级 Fairy v2.8.1 后在 2026-03-02 调用 https://api.github.com/repos/eloxt/MemorySleep?api_key=sk-secret123&token=abc 报错 ERR_CONN_RESET (order-gateway MemorySleepConsolidator)"
	doc := TokenizeDocument(raw, DefaultDocMaxRunes)
	docFreq := BuildTokenFreq(doc)

	// Query string secrets MUST NEVER be indexed!
	for _, forbidden := range []string{"sk", "secret123", "api_key", "abc", "token"} {
		if _, ok := docFreq[forbidden]; ok {
			t.Fatalf("URL query parameter leaked into search tokens: found %q in %q", forbidden, doc)
		}
	}

	// Expected structured technical tokens.
	for _, want := range []string{
		"v2_8_1", "2_8_1",
		"2026_03_02", "20260302", "2026",
		"api_github_com", "api", "github", "com", "repos", "eloxt",
		"err_conn_reset", "err", "conn", "reset",
		"order_gateway", "order", "gateway",
		"memorysleepconsolidator", "memory", "sleep", "consolidator",
		"fairy", "升级", "报错",
	} {
		if _, ok := docFreq[want]; !ok {
			t.Errorf("missing expected technical token %q in: %s", want, doc)
		}
	}

	// Verify queries for v2.8.1, 2.8.1, ERR_CONN_RESET, and 2026-3-2 all match.
	for _, q := range []string{"v2.8.1", "2.8.1", "ERR_CONN_RESET", "2026-3-2", "order-gateway", "MemorySleepConsolidator"} {
		qt := TokenizeQuery(q)
		if len(qt) == 0 {
			t.Fatalf("TokenizeQuery(%q) returned empty", q)
		}
		if sc := ScoreLexicalMemoryStore(qt, docFreq, nil); sc <= 0 {
			t.Errorf("expected query %q (tokens=%v) to match doc", q, qt)
		}
	}
}

func TestTokenize_FullWidthAndEnglishPlurals(t *testing.T) {
	doc := BuildTokenFreq(TokenizeDocument("ＡＰＩ　设计支持多个 projects，全角　Ｖ２．８．１", MemoryDocMaxRunes))
	if _, ok := doc["api"]; !ok {
		t.Fatalf("expected full-width API folded to api, got %v", doc)
	}
	if _, ok := doc["project"]; !ok {
		t.Fatalf("expected plural projects normalized to include project, got %v", doc)
	}
	if _, ok := doc["v2_8_1"]; !ok {
		t.Fatalf("expected full-width version folded to v2_8_1, got %v", doc)
	}
	if sc := ScoreLexicalMemoryStore(TokenizeQuery("project"), doc, nil); sc <= 0 {
		t.Fatalf("expected singular query 'project' to match 'projects'")
	}
}

func TestBuildPostgresORQuery_InjectionAndSpecialCharSafety(t *testing.T) {
	adversarial := []string{
		`foo' & !bar | (baz:*) <-> \ / ; DROP TABLE memories; --`,
		`!!! &&& ||| ((( ))) ''' ::: *** <> _ __ ___`,
		`报销' | (删除 & !all) -- ERR_CONN_RESET`,
		`   `,
		`https://example.com/a?key=secret'&x=1`,
		strings.Repeat("牙医复查报销出差酒店租房", 20), // exceeds MaxQueryTokens=24
	}
	for _, input := range adversarial {
		tsq := BuildPostgresORQuery(input)
		if tsq == "" {
			continue
		}
		parts := strings.Split(tsq, " | ")
		if len(parts) > MaxQueryTokens {
			t.Fatalf("query exceeded MaxQueryTokens (%d): got %d for %q", MaxQueryTokens, len(parts), input)
		}
		for _, p := range parts {
			if !IsSafePGToken(p) {
				t.Fatalf("unsafe PG token %q produced for input %q (tsq=%q)", p, input, tsq)
			}
		}
	}
}

func TestMinCoverageGuard_LongQueryNoiseSuppression(t *testing.T) {
	// Long query with >= 4 tokens: matching only 1 generic bigram must be suppressed (score == 0),
	// whereas matching >= 2 tokens or a high-specificity code succeeds.
	qToks := TokenizeQuery("上海出差报销酒店费用")
	if len(qToks) < 4 {
		t.Fatalf("expected >=4 query tokens, got %v", qToks)
	}

	noisyDoc := BuildTokenFreq(TokenizeDocument("今天听说上海天气很好", MemoryDocMaxRunes))
	if sc := ScoreLexicalMemoryStore(qToks, noisyDoc, nil); sc != 0 {
		t.Fatalf("expected 1-token noise match on long query to be suppressed, got %v", sc)
	}

	goodDoc := BuildTokenFreq(TokenizeDocument("去上海出差住全季酒店", MemoryDocMaxRunes))
	if sc := ScoreLexicalMemoryStore(qToks, goodDoc, nil); sc <= 0 {
		t.Fatalf("expected >=2-token match on long query to score >0, got %v", sc)
	}

	// Single high-specificity error code inside a long query still passes coverage guard.
	qCode := TokenizeQuery("排查生产环境支付网关偶发报错 ERR_CONN_RESET")
	codeDoc := BuildTokenFreq(TokenizeDocument("上游连接重置日志 ERR_CONN_RESET 已记录", MemoryDocMaxRunes))
	if sc := ScoreLexicalMemoryStore(qCode, codeDoc, nil); sc <= 0 {
		t.Fatalf("expected high-specificity code match to pass coverage guard, got %v", sc)
	}
}

func TestTokenizeDocument_CapsAndPerformance(t *testing.T) {
	// Verify MaxDocTokens=512 cap on huge input.
	var sb strings.Builder
	for i := 0; i < 2000; i++ {
		sb.WriteString("测试文本模块编号")
		sb.WriteString(" item_")
		sb.WriteString(strings.Repeat("a", 2))
		sb.WriteByte(byte('0' + i%10))
		sb.WriteByte(' ')
	}
	doc := TokenizeDocument(sb.String(), DefaultDocMaxRunes)
	if n := len(strings.Fields(doc)); n > MaxDocTokens {
		t.Fatalf("TokenizeDocument emitted %d tokens, exceeds MaxDocTokens=%d", n, MaxDocTokens)
	}

	// Performance target: < 1ms per typical memory/message.
	sample := "用户下周五（2026-03-06）要去上海出差参加 Fairy v2.8.1 发布评审，住静安区全季酒店，回来记得走报销流程；之前遇到 ERR_CONN_RESET 问题已记录。"
	start := time.Now()
	const iters = 200
	for i := 0; i < iters; i++ {
		_ = TokenizeDocument(sample, MemoryDocMaxRunes)
	}
	perOp := time.Since(start) / iters
	if perOp > time.Millisecond {
		t.Fatalf("TokenizeDocument too slow: %v/op (target < 1ms/op)", perOp)
	}
}

func BenchmarkTokenizeDocument(b *testing.B) {
	sample := "下周五 2026-03-06 去上海出差参加 Fairy v2.8.1 架构评审，排查 order-gateway 报错 ERR_CONN_RESET 并整理报销单据。"
	b.ResetTimer()
	for i := 0; i < b.N; i++ {
		_ = TokenizeDocument(sample, MemoryDocMaxRunes)
	}
}
