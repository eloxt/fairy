package protocol

import "testing"

func TestNormalizeAndResolveLocale(t *testing.T) {
	cases := []struct {
		raw      string
		wantNorm string
		wantRes  string
	}{
		{"", "", LocaleZhCN},
		{"   ", "", LocaleZhCN},
		{"*", "", LocaleZhCN},
		{"system", "", LocaleZhCN},
		{"auto", "", LocaleZhCN},
		{"123", "", LocaleZhCN},
		{"zh/../en", "", LocaleZhCN},
		{"zh", LocaleZhCN, LocaleZhCN},
		{"zh-CN", LocaleZhCN, LocaleZhCN},
		{"zh-cn", LocaleZhCN, LocaleZhCN},
		{"zh_CN", LocaleZhCN, LocaleZhCN},
		{"zh_CN.UTF-8", LocaleZhCN, LocaleZhCN},
		{"zh-Hans", LocaleZhCN, LocaleZhCN},
		{"zh-Hans-CN", LocaleZhCN, LocaleZhCN},
		{"zh-SG", LocaleZhCN, LocaleZhCN},
		{"zh-TW", LocaleZhCN, LocaleZhCN},
		{"zh-HK", LocaleZhCN, LocaleZhCN},
		{"zh-Hant-TW", LocaleZhCN, LocaleZhCN},
		{"en", LocaleEn, LocaleEn},
		{"en-US", LocaleEn, LocaleEn},
		{"en-GB", LocaleEn, LocaleEn},
		{"en_US.UTF-8", LocaleEn, LocaleEn},
		{"fr-FR", LocaleEn, LocaleEn},
		{"ja-JP", LocaleEn, LocaleEn},
		{"de@euro", LocaleEn, LocaleEn},
		{"es-419", LocaleEn, LocaleEn},
	}

	for _, tc := range cases {
		if got := NormalizeLocale(tc.raw); got != tc.wantNorm {
			t.Errorf("NormalizeLocale(%q) = %q, want %q", tc.raw, got, tc.wantNorm)
		}
		if got := ResolveLocale(tc.raw); got != tc.wantRes {
			t.Errorf("ResolveLocale(%q) = %q, want %q", tc.raw, got, tc.wantRes)
		}
	}
	if !IsEnglishLocale("en-US") || IsEnglishLocale("zh-CN") || IsEnglishLocale("") {
		t.Fatalf("IsEnglishLocale returned unexpected results")
	}
}

func TestParseAcceptLanguage(t *testing.T) {
	cases := []struct {
		header  string
		want    string
		wantOpt string
	}{
		{"", LocaleZhCN, ""},
		{"   ", LocaleZhCN, ""},
		{"*", LocaleZhCN, ""},
		{"en-US,en;q=0.9,zh-CN;q=0.8", LocaleEn, LocaleEn},
		{"zh-Hans-CN,zh;q=0.9,en;q=0.8", LocaleZhCN, LocaleZhCN},
		{"zh-TW,en;q=0.9", LocaleZhCN, LocaleZhCN},
		{"zh-CN;q=0.8,en-US;q=0.9", LocaleEn, LocaleEn},
		{"en-US;q=0,zh-CN;q=0.5", LocaleZhCN, LocaleZhCN},
		{"zh-CN;q=0,en-GB;q=0.4", LocaleEn, LocaleEn},
		{"en-US;q=0", LocaleZhCN, ""},
		{"zh-CN;q=0,en;q=0", LocaleZhCN, ""},
		{"fr-FR", LocaleEn, LocaleEn},
		{"fr-FR,de-DE;q=0.8", LocaleEn, LocaleEn},
		{"fr-FR;q=1.0,zh-CN;q=0.7", LocaleZhCN, LocaleZhCN},
		{"fr-FR;q=1.0,en-US;q=0.7", LocaleEn, LocaleEn},
		{"en,zh-CN", LocaleEn, LocaleEn},
		{"zh,en", LocaleZhCN, LocaleZhCN},
		{"en-US;q=invalid,zh-CN;q=0.5", LocaleZhCN, LocaleZhCN},
		{"en-US;q=1.5,zh-CN;q=0.5", LocaleZhCN, LocaleZhCN},
		{"en-US;q=-0.5,zh-CN;q=0.5", LocaleZhCN, LocaleZhCN},
		{"*;q=0.9,en-US;q=0.5", LocaleEn, LocaleEn},
	}

	for _, tc := range cases {
		if got := ParseAcceptLanguage(tc.header); got != tc.want {
			t.Errorf("ParseAcceptLanguage(%q) = %q, want %q", tc.header, got, tc.want)
		}
		if got := ParseAcceptLanguageOptional(tc.header); got != tc.wantOpt {
			t.Errorf("ParseAcceptLanguageOptional(%q) = %q, want %q", tc.header, got, tc.wantOpt)
		}
	}
}

func TestParseAcceptLanguage_StrictRFC9110QValue(t *testing.T) {
	validQCases := []struct {
		raw   string
		wantQ int
	}{
		{"0", 0},
		{"0.", 0},
		{"0.0", 0},
		{"0.00", 0},
		{"0.000", 0},
		{"0.5", 500},
		{"0.05", 50},
		{"0.123", 123},
		{"1", 1000},
		{"1.", 1000},
		{"1.0", 1000},
		{"1.00", 1000},
		{"1.000", 1000},
	}
	for _, tc := range validQCases {
		got, ok := parseRFC9110QValue(tc.raw)
		if !ok || got != tc.wantQ {
			t.Errorf("parseRFC9110QValue(%q) = (%d, %v), want (%d, true)", tc.raw, got, ok, tc.wantQ)
		}
	}

	invalidQValues := []string{
		"",
		"0.5_0",
		"1_0",
		"1e-1",
		"1E0",
		"0.5e0",
		"+0.5",
		"-0.5",
		".5",
		"0.1234",
		"1.0000",
		"1.001",
		"1.1",
		"00.5",
		"2",
		"NaN",
		"Inf",
		"+Inf",
		"0x1",
	}
	for _, bad := range invalidQValues {
		if got, ok := parseRFC9110QValue(bad); ok {
			t.Errorf("parseRFC9110QValue(%q) = (%d, true), want rejected", bad, got)
		}
		if opt := ParseAcceptLanguageOptional("en-US;q=" + bad); opt != "" {
			t.Errorf("ParseAcceptLanguageOptional(en-US;q=%s) = %q, want empty", bad, opt)
		}
		if got := ParseAcceptLanguage("en-US;q=" + bad + ",zh-CN;q=0.5"); got != LocaleZhCN {
			t.Errorf("ParseAcceptLanguage(en-US;q=%s,zh-CN;q=0.5) = %q, want %q", bad, got, LocaleZhCN)
		}
	}

	// Valid RFC 9110 boundary qvalues in headers.
	if got := ParseAcceptLanguageOptional("zh-CN;q=0.123,en-US;q=0.124"); got != LocaleEn {
		t.Errorf("expected 0.124 > 0.123 -> en, got %q", got)
	}
	if got := ParseAcceptLanguageOptional("en-US;q=1.000,zh-CN;q=0.999"); got != LocaleEn {
		t.Errorf("expected 1.000 > 0.999 -> en, got %q", got)
	}
	if got := ParseAcceptLanguageOptional("en-US;q=0.,zh-CN;q=0.5"); got != LocaleZhCN {
		t.Errorf("expected q=0. ignored -> zh-CN, got %q", got)
	}
	if got := ParseAcceptLanguageOptional("en-US;q=1.,zh-CN;q=0.5"); got != LocaleEn {
		t.Errorf("expected q=1. valid -> en, got %q", got)
	}
}
