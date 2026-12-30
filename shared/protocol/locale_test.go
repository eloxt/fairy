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
