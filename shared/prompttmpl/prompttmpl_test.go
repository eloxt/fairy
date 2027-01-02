package prompttmpl

import (
	"strings"
	"testing"
	"time"
	"unicode/utf8"
)

func TestDefaultSystemPromptTemplate_ZeroBlockersZeroWarnings(t *testing.T) {
	res := ValidateTemplate(DefaultSystemPromptTemplate)
	if !res.Valid {
		t.Fatalf("DefaultSystemPromptTemplate must be valid, got blockers: %+v", res.Blockers)
	}
	if len(res.Blockers) != 0 {
		t.Fatalf("expected 0 blockers, got %+v", res.Blockers)
	}
	if len(res.Warnings) != 0 {
		t.Fatalf("expected 0 warnings, got %+v", res.Warnings)
	}
	if len(res.SHA256Prefix) != 16 {
		t.Fatalf("expected 16-char sha256 prefix, got %q", res.SHA256Prefix)
	}
	if res.SHA256Prefix != "1f952179d161b3b6" {
		t.Fatalf("DefaultSystemPromptTemplate SHA256 prefix mismatch: got %q want %q", res.SHA256Prefix, "1f952179d161b3b6")
	}
	if res.RuneCount != 7637 {
		t.Fatalf("DefaultSystemPromptTemplate rune count mismatch: got %d want 7637", res.RuneCount)
	}
	if len(DefaultSystemPromptTemplate) != 7643 {
		t.Fatalf("DefaultSystemPromptTemplate UTF-8 byte count mismatch: got %d want 7643", len(DefaultSystemPromptTemplate))
	}
	if res.RuneCount != utf8.RuneCountInString(DefaultSystemPromptTemplate) {
		t.Fatalf("rune count mismatch: got %d want %d", res.RuneCount, utf8.RuneCountInString(DefaultSystemPromptTemplate))
	}
	// Verify key Appendix A & V2.21.1 Standalone Markdown Tables phrases & all 3 default placeholders appear.
	for _, needle := range []string{
		"You are {{bot_name}}, a warm, sharp, and dependable personal AI assistant.",
		"## 1. Communication & Core Principles",
		"without `[1]`/`[2]` citation markers or reference URL lists",
		"## 2. Output (`send_message`) & Status (`<fairy_status>`)",
		"Always set `final=true` on the **last** `send_message` call that completes your reply",
		"2. **Standalone Markdown Tables**:",
		"in its own dedicated `send_message` call containing ONLY the Markdown table itself",
		"## 3. Context, Attachments, Search & Memory",
		"Conversation Search (`search_conversations`)",
		"Summary Pointers",
		"search_conversations(expand_id=",
		"attachment_read(attachment_id=",
		"## 4. Security, Grounding & Action Boundaries",
		"## Active Assistant\nName: {{bot_name}}",
		"## Current Local Date\n{{local_date}}",
		"## Interaction & Workflow Preferences\n{{procedural_preferences}}",
		"notification_summary",
		"<retrieved_context>",
	} {
		if !strings.Contains(DefaultSystemPromptTemplate, needle) {
			t.Fatalf("DefaultSystemPromptTemplate missing Appendix A fragment %q", needle)
		}
	}
	// Verify all valid placeholder highlight spans slice back to exact tokens.
	if len(res.Highlights) != 4 {
		t.Fatalf("expected 4 valid placeholder highlights in default template, got %d: %+v", len(res.Highlights), res.Highlights)
	}
	for _, h := range res.Highlights {
		if h.Kind != HighlightValidPlaceholder {
			t.Fatalf("expected HighlightValidPlaceholder, got %+v", h)
		}
		got := DefaultSystemPromptTemplate[h.StartByte:h.EndByte]
		if got != "{{bot_name}}" && got != "{{local_date}}" && got != "{{procedural_preferences}}" {
			t.Fatalf("unexpected highlight slice %q", got)
		}
	}
}

func TestNormalizeCRLFIdempotent(t *testing.T) {
	crlf := "Line1\r\n{{bot_name}}\rLine3\n"
	n1 := NormalizeTemplate(crlf)
	if n1 != "Line1\n{{bot_name}}\nLine3\n" {
		t.Fatalf("unexpected normalized string: %q", n1)
	}
	if n2 := NormalizeTemplate(n1); n2 != n1 {
		t.Fatalf("NormalizeTemplate not idempotent: %q vs %q", n1, n2)
	}
	if SHA256Prefix(crlf) != SHA256Prefix(n1) {
		t.Fatalf("SHA256Prefix must match across CRLF and LF")
	}
}

func TestValidateTemplate_AllFiveBlockerCategoriesAndHighlights(t *testing.T) {
	t.Run("EMPTY_TEMPLATE", func(t *testing.T) {
		res := ValidateTemplate("   \r\n\t  ")
		if res.Valid || !hasIssueCode(res.Blockers, CodeEmptyTemplate) {
			t.Fatalf("expected EMPTY_TEMPLATE blocker, got %+v", res)
		}
	})

	t.Run("TOO_LONG", func(t *testing.T) {
		raw := strings.Repeat("中", MaxTemplateRunes+1)
		res := ValidateTemplate(raw)
		if res.Valid || !hasIssueCode(res.Blockers, CodeTooLong) {
			t.Fatalf("expected TOO_LONG blocker, got %+v", res)
		}
		if res.RuneCount != MaxTemplateRunes+1 {
			t.Fatalf("expected RuneCount=%d, got %d", MaxTemplateRunes+1, res.RuneCount)
		}
	})

	t.Run("FULLWIDTH_BRACE_variants", func(t *testing.T) {
		cases := []string{
			"Hello ｛｛bot_name｝｝!",
			"Hello ｛{bot_name}｝!",
			"Hello {｛bot_name｝}!",
			"Hello {{bot_name｝｝!",
			"Unclosed ｛｛bot_name",
			"Stray ｝｝ here",
		}
		for _, tc := range cases {
			res := ValidateTemplate(tc)
			if res.Valid || !hasIssueCode(res.Blockers, CodeFullwidthBrace) {
				t.Fatalf("case %q: expected FULLWIDTH_BRACE blocker, got %+v", tc, res.Blockers)
			}
			if len(res.Highlights) == 0 || res.Highlights[0].Kind != HighlightSyntaxError {
				t.Fatalf("case %q: expected syntax error highlight, got %+v", tc, res.Highlights)
			}
			h := res.Highlights[0]
			slice := tc[h.StartByte:h.EndByte]
			if !strings.ContainsAny(slice, "｛｝") {
				t.Fatalf("case %q: highlight slice %q should contain fullwidth brace", tc, slice)
			}
			// Verify rune offset matches byte offset prefix.
			if gotRunes := utf8.RuneCountInString(tc[:h.StartByte]); gotRunes != h.StartRune {
				t.Fatalf("case %q: StartRune=%d want %d", tc, h.StartRune, gotRunes)
			}
			if gotRunes := utf8.RuneCountInString(tc[:h.EndByte]); gotRunes != h.EndRune {
				t.Fatalf("case %q: EndRune=%d want %d", tc, h.EndRune, gotRunes)
			}
		}
	})

	t.Run("UNCLOSED_BRACE_and_nested_and_stray", func(t *testing.T) {
		cases := []struct {
			input     string
			wantSlice string
		}{
			{"Prefix {{bot_name\nNext line", "{{"},
			{"Prefix {{bot_name", "{{"},
			{"Stray }} tail", "}}"},
			{"Nested {{{bot_name}}} tail", "{{{bot_name}}}"},
			{"Prefix {{first {{bot_name}}", "{{"},
		}
		for _, tc := range cases {
			res := ValidateTemplate(tc.input)
			if res.Valid || !hasIssueCode(res.Blockers, CodeUnclosedBrace) {
				t.Fatalf("case %q: expected UNCLOSED_BRACE blocker, got %+v", tc.input, res.Blockers)
			}
			found := false
			for _, h := range res.Highlights {
				if h.Kind == HighlightSyntaxError && h.Code == CodeUnclosedBrace && tc.input[h.StartByte:h.EndByte] == tc.wantSlice {
					found = true
				}
			}
			if !found {
				t.Fatalf("case %q: expected highlight slice %q in %+v", tc.input, tc.wantSlice, res.Highlights)
			}
		}
	})

	t.Run("UNKNOWN_PLACEHOLDER_and_whitespace", func(t *testing.T) {
		raw := "Hi {{bot_name}}, time={{current_time}}, spaced={{ date }}, mem={{user_memory}}."
		res := ValidateTemplate(raw)
		if res.Valid {
			t.Fatalf("expected invalid template")
		}
		var unknownTokens []string
		for _, b := range res.Blockers {
			if b.Code == CodeUnknownPlaceholder {
				unknownTokens = append(unknownTokens, b.Placeholder)
			}
		}
		want := []string{"{{current_time}}", "{{ date }}", "{{user_memory}}"}
		if len(unknownTokens) != len(want) {
			t.Fatalf("expected %v unknown blockers, got %v", want, unknownTokens)
		}
		for i := range want {
			if unknownTokens[i] != want[i] {
				t.Fatalf("unknown[%d]=%q want %q", i, unknownTokens[i], want[i])
			}
		}
		// Single braces like JSON examples must remain valid.
		jsonPrompt := DefaultSystemPromptTemplate + "\nExample JSON: {\"ok\": true}\n"
		resJSON := ValidateTemplate(jsonPrompt)
		if !resJSON.Valid {
			t.Fatalf("single JSON braces must not trigger blockers, got %+v", resJSON.Blockers)
		}
	})
}

func TestValidateTemplateSoftWarnings(t *testing.T) {
	// Valid placeholder syntax, zero blockers, but missing all 4 key protocol markers.
	res := ValidateTemplate("You are {{bot_name}} on {{date}} ({{weekday}}, {{timezone}}).")
	if !res.Valid {
		t.Fatalf("expected Valid=true when only soft warnings exist, got blockers: %+v", res.Blockers)
	}
	for _, code := range []string{
		CodeMissingSendMessage,
		CodeMissingFairyStatus,
		CodeMissingRetrievedContext,
		CodeMissingProceduralPlaceholder,
	} {
		if !hasIssueCode(res.Warnings, code) {
			t.Fatalf("expected soft warning %q in %+v", code, res.Warnings)
		}
	}
	// UsedPlaceholders should list the 4 used keys in order.
	wantUsed := []string{PlaceholderBotName, PlaceholderDate, PlaceholderWeekday, PlaceholderTimezone}
	if strings.Join(res.UsedPlaceholders, ",") != strings.Join(wantUsed, ",") {
		t.Fatalf("UsedPlaceholders=%v want %v", res.UsedPlaceholders, wantUsed)
	}
}

func TestBuildRenderVarsAndDefaultPreviewVars(t *testing.T) {
	// 2026-12-29 02:30:45 UTC == 2026-12-29 10:30:45 Asia/Shanghai (Tuesday).
	fixed := time.Date(2026, 12, 29, 2, 30, 45, 0, time.UTC)
	vars := BuildRenderVars(fixed, "Fairy", "Asia/Shanghai", "- 结论先行")
	if vars.BotName != "Fairy" {
		t.Fatalf("BotName=%q", vars.BotName)
	}
	if vars.Date != "2026-12-29" {
		t.Fatalf("Date=%q", vars.Date)
	}
	if vars.Weekday != "Tuesday" {
		t.Fatalf("Weekday=%q", vars.Weekday)
	}
	if vars.Timezone != "Asia/Shanghai" {
		t.Fatalf("Timezone=%q", vars.Timezone)
	}
	if vars.LocalDate != "2026-12-29 (Tuesday, Asia/Shanghai)" {
		t.Fatalf("LocalDate=%q", vars.LocalDate)
	}
	if strings.Contains(vars.LocalDate, "10:30") || strings.Contains(vars.LocalDate, "02:30") {
		t.Fatalf("LocalDate must never contain HH:MM:SS: %q", vars.LocalDate)
	}

	previewFilled := DefaultPreviewVars(fixed, "Fairy", "Asia/Shanghai", false)
	if strings.TrimSpace(previewFilled.ProceduralPreferences) == "" {
		t.Fatalf("expected non-empty sample procedural preferences")
	}
	previewEmpty := DefaultPreviewVars(fixed, "Fairy", "Asia/Shanghai", true)
	if previewEmpty.ProceduralPreferences != "" {
		t.Fatalf("expected empty procedural preferences when emptyProcedural=true")
	}
}

func TestRenderTemplate_SinglePassNoDoubleSubstitution(t *testing.T) {
	tmpl := "Assistant: {{bot_name}}\nDate: {{date}} / {{weekday}} / {{timezone}}\nPrefs:\n{{procedural_preferences}}"
	vars := RenderVars{
		BotName:               "Fairy",
		LocalDate:             "2026-12-29 (Tuesday, Asia/Shanghai)",
		Date:                  "2026-12-29",
		Weekday:               "Tuesday",
		Timezone:              "Asia/Shanghai",
		ProceduralPreferences: "- Never expand literal {{bot_name}} or {{local_date}}",
	}
	rendered, err := RenderTemplate(tmpl, vars)
	if err != nil {
		t.Fatalf("RenderTemplate: %v", err)
	}
	if !strings.Contains(rendered, "Assistant: Fairy") {
		t.Fatalf("bot_name not replaced: %s", rendered)
	}
	if !strings.Contains(rendered, "Date: 2026-12-29 / Tuesday / Asia/Shanghai") {
		t.Fatalf("date/weekday/timezone not replaced: %s", rendered)
	}
	if !strings.Contains(rendered, "- Never expand literal {{bot_name}} or {{local_date}}") {
		t.Fatalf("procedural preferences must not be double-substituted: %s", rendered)
	}
}

func TestRenderTemplate_EmptyProceduralFoldsHeadingAndBlankLines(t *testing.T) {
	fixed := time.Date(2026, 12, 29, 2, 0, 0, 0, time.UTC)
	varsEmpty := DefaultPreviewVars(fixed, "Fairy", "Asia/Shanghai", true)
	renderedEmpty, err := RenderTemplate(DefaultSystemPromptTemplate, varsEmpty)
	if err != nil {
		t.Fatalf("RenderTemplate empty: %v", err)
	}
	if strings.Contains(renderedEmpty, "## Interaction & Workflow Preferences") {
		t.Fatalf("empty procedural heading should be folded away:\n%s", renderedEmpty)
	}
	if strings.Contains(renderedEmpty, "{{procedural_preferences}}") {
		t.Fatalf("placeholder should not remain:\n%s", renderedEmpty)
	}
	if strings.Contains(renderedEmpty, "\n\n\n") {
		t.Fatalf("excessive blank lines should be collapsed:\n%s", renderedEmpty)
	}
	if !strings.HasSuffix(renderedEmpty, "## Current Local Date\n2026-12-29 (Tuesday, Asia/Shanghai)") {
		t.Fatalf("unexpected rendered tail:\n%s", renderedEmpty)
	}

	varsNonEmpty := DefaultPreviewVars(fixed, "Fairy", "Asia/Shanghai", false)
	renderedNonEmpty, err := RenderTemplate(DefaultSystemPromptTemplate, varsNonEmpty)
	if err != nil {
		t.Fatalf("RenderTemplate non-empty: %v", err)
	}
	if !strings.Contains(renderedNonEmpty, "## Interaction & Workflow Preferences\n- 回答优先结论先行") {
		t.Fatalf("non-empty procedural section should preserve heading:\n%s", renderedNonEmpty)
	}
}

func TestRenderTemplate_ConsecutiveDuplicateEmptyProceduralPlaceholdersFoldHeading(t *testing.T) {
	tmpl := "# Core\nYou are {{bot_name}}.\n\n## Preferences\n{{procedural_preferences}}\n{{procedural_preferences}}\n\n## Date\n{{local_date}}"
	vars := RenderVars{
		BotName:               "Fairy",
		LocalDate:             "2026-12-29",
		ProceduralPreferences: "",
	}
	rendered, err := RenderTemplate(tmpl, vars)
	if err != nil {
		t.Fatalf("RenderTemplate duplicate empty placeholders: %v", err)
	}
	if strings.Contains(rendered, "## Preferences") {
		t.Fatalf("heading above consecutive duplicate empty procedural placeholders must fold away:\n%s", rendered)
	}
	if strings.Contains(rendered, "{{procedural_preferences}}") {
		t.Fatalf("placeholders should not remain:\n%s", rendered)
	}
	if !strings.Contains(rendered, "## Date\n2026-12-29") {
		t.Fatalf("subsequent section must be preserved:\n%s", rendered)
	}

	// Heading MUST be preserved when real content still follows duplicate empty placeholders.
	tmplWithTrailing := "## Preferences\n{{procedural_preferences}}\n{{procedural_preferences}}\nAlways be concise."
	renderedKeep, err := RenderTemplate(tmplWithTrailing, vars)
	if err != nil {
		t.Fatalf("RenderTemplate with trailing content: %v", err)
	}
	if !strings.Contains(renderedKeep, "## Preferences") || !strings.Contains(renderedKeep, "Always be concise.") {
		t.Fatalf("heading with remaining body content must be preserved:\n%s", renderedKeep)
	}
}

func TestSupportedPlaceholdersAndEstimateTokens(t *testing.T) {
	specs := SupportedPlaceholders()
	if len(specs) != 6 {
		t.Fatalf("expected 6 supported placeholders, got %d", len(specs))
	}
	if EstimateTokens("") != 0 {
		t.Fatalf("expected 0 tokens for empty text")
	}
	if est := EstimateTokens(DefaultSystemPromptTemplate); est < 200 {
		t.Fatalf("expected reasonable token estimate for default template, got %d", est)
	}
}

func hasIssueCode(issues []ValidationIssue, code string) bool {
	for _, it := range issues {
		if it.Code == code {
			return true
		}
	}
	return false
}
