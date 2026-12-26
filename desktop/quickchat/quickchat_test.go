package quickchat

import (
	"strings"
	"testing"
	"unicode/utf8"

	"github.com/eloxt/fairy/shared/protocol"
)

func TestSensitiveBlocklistAndSanitization(t *testing.T) {
	blockedCases := []struct {
		name   string
		app    string
		bundle string
		title  string
	}{
		{"1Password macOS", "1Password", "com.1password.1password", "Personal Vault"},
		{"Bitwarden Windows", "Bitwarden", "Bitwarden.exe", "My Vault"},
		{"KeePassXC", "KeePassXC", "org.keepassxc.keepassxc", "passwords.kdbx"},
		{"Keychain Access", "Keychain Access", "com.apple.keychainaccess", "login"},
		{"Apple Passwords", "密码", "com.apple.Passwords", "全部密码"},
		{"macOS SecurityAgent", "SecurityAgent", "com.apple.SecurityAgent", "Authenticate"},
		{"Windows CredentialUIBroker", "CredentialUIBroker", "CredentialUIBroker.exe", "Windows Security"},
		{"Safari Private Browsing", "Safari", "com.apple.Safari", "Private Browsing — Example"},
		{"Edge InPrivate", "Microsoft Edge", "msedge.exe", "GitHub - InPrivate"},
		{"Chrome Incognito", "Google Chrome", "com.google.Chrome", "Search (Incognito)"},
		{"Chinese Incognito", "Chrome", "com.google.Chrome", "测试页面 - 无痕模式"},
		{"Fairy Self", "Fairy", "com.eloxt.fairy", "Fairy"},
	}

	for _, tc := range blockedCases {
		t.Run(tc.name, func(t *testing.T) {
			if !IsBlockedAppOrWindow(tc.app, tc.bundle, tc.title) {
				t.Fatalf("expected (%q, %q, %q) to be blocked", tc.app, tc.bundle, tc.title)
			}
			san := SanitizeFrontContext(FrontContext{
				AppName:      tc.app,
				BundleID:     tc.bundle,
				WindowTitle:  tc.title,
				SelectedText: "super-secret-password",
			})
			if !san.Blocked || san.AppName != "" || san.WindowTitle != "" || san.SelectedText != "" {
				t.Fatalf("expected sanitized blocked context to be empty and Blocked=true, got %+v", san)
			}
			if dto := ToEphemeralDTO(san, true, true, nil); dto != nil {
				t.Fatalf("blocked context must serialize to nil DTO, got %+v", dto)
			}
		})
	}

	// Normal app with host paths, sensitive query params, and >4000 rune selected text
	longText := "HEAD_START_" + strings.Repeat("字", 4500) + "_TAIL_END"
	san := SanitizeFrontContext(FrontContext{
		AppName:              "Visual Studio Code",
		BundleID:             "com.microsoft.VSCode",
		PID:                  1234,
		WindowID:             888,
		WindowTitle:          "app.go — /Users/jane/Documents/secret-repo",
		BrowserURL:           "https://docs.example.com/guide?page=2&access_token=tok_123&api_key=k_456#oauth_token",
		SelectedText:         "See C:\\Users\\jane\\notes.txt and file:///home/jane/a.md " + longText,
		AccessibilityGranted: true,
	})
	if san.Blocked {
		t.Fatalf("normal VSCode window should not be blocked")
	}
	if strings.Contains(san.WindowTitle, "/Users/jane") || strings.Contains(san.WindowTitle, "jane") {
		t.Fatalf("WindowTitle leaked host path: %q", san.WindowTitle)
	}
	if strings.Contains(san.BrowserURL, "tok_123") || strings.Contains(san.BrowserURL, "k_456") || strings.Contains(san.BrowserURL, "oauth_token") {
		t.Fatalf("BrowserURL leaked sensitive query/fragment: %q", san.BrowserURL)
	}
	if !strings.Contains(san.BrowserURL, "page=2") {
		t.Fatalf("BrowserURL dropped safe query param: %q", san.BrowserURL)
	}
	if strings.Contains(san.SelectedText, "C:\\Users\\jane") || strings.Contains(san.SelectedText, "file:///home/jane") {
		t.Fatalf("SelectedText leaked host path")
	}
	if !san.SelectedTruncated || utf8.RuneCountInString(san.SelectedText) > protocol.MaxEphemeralSelectedTextRunes {
		t.Fatalf("expected head+tail truncation <=4000 runes, truncated=%v len=%d", san.SelectedTruncated, utf8.RuneCountInString(san.SelectedText))
	}
	if !strings.Contains(san.SelectedText, "HEAD_START_") || !strings.Contains(san.SelectedText, "_TAIL_END") {
		t.Fatalf("head+tail truncation lost head or tail markers")
	}

	// File URL must be dropped completely
	if got := SanitizeBrowserURL("file:///Users/jane/secret.html"); got != "" {
		t.Fatalf("expected file:// URL dropped, got %q", got)
	}

	// Dismissing chips excludes them from DTO
	dtoAppOnly := ToEphemeralDTO(san, true, false, nil)
	if dtoAppOnly == nil || dtoAppOnly.AppName != "Visual Studio Code" || dtoAppOnly.SelectedText != "" {
		t.Fatalf("expected app-only DTO when selected text dismissed, got %+v", dtoAppOnly)
	}
	if dtoNone := ToEphemeralDTO(san, false, false, nil); dtoNone != nil {
		t.Fatalf("expected nil DTO when all chips dismissed, got %+v", dtoNone)
	}
}

func TestLayoutControllerTopEdgeAnchoredThreeTiers(t *testing.T) {
	lc := NewLayoutController()
	wa := DisplayWorkArea{X: 1920, Y: 25, Width: 1440, Height: 900}

	// Tier 1: Compact input (~116px)
	r1 := lc.SummonBounds(wa, LayoutInput{Tier: TierCompactInput, InputLines: 1})
	if r1.Width != MaxPanelWidth {
		t.Fatalf("expected width %d, got %d", MaxPanelWidth, r1.Width)
	}
	if r1.X != 1920+(1440-600)/2 {
		t.Fatalf("expected centered X on secondary display, got %d", r1.X)
	}
	if r1.Y != 25+180 {
		t.Fatalf("expected top-20%% Y=205, got %d", r1.Y)
	}
	if r1.Height != HeightCompactBase {
		t.Fatalf("expected Tier 1 height %d, got %d", HeightCompactBase, r1.Height)
	}

	// Tier 2: Context chips (~146px) — top-left (X, Y) strictly invariant
	w2, h2, ch2 := lc.ComputeResize(LayoutInput{Tier: TierContextChips, HasChips: true, InputLines: 1})
	if !ch2 || w2 != r1.Width || h2 != HeightWithChipsBase {
		t.Fatalf("expected Tier 2 resize to %d, got w=%d h=%d changed=%v", HeightWithChipsBase, w2, h2, ch2)
	}
	if a := lc.Anchor(); a.X != r1.X || a.Y != r1.Y {
		t.Fatalf("top-edge anchor shifted on Tier 2: want (%d,%d) got (%d,%d)", r1.X, r1.Y, a.X, a.Y)
	}

	// Tier 3: Reply expanded ONCE to min(540, 68vh)
	w3, h3, ch3 := lc.ComputeResize(LayoutInput{Tier: TierReplyExpanded, InputLines: 1})
	if !ch3 || w3 != r1.Width || h3 != HeightMaxExpanded {
		t.Fatalf("expected Tier 3 single expansion to %d, got w=%d h=%d changed=%v", HeightMaxExpanded, w3, h3, ch3)
	}
	if a := lc.Anchor(); a.X != r1.X || a.Y != r1.Y {
		t.Fatalf("top-edge anchor shifted on Tier 3: want (%d,%d) got (%d,%d)", r1.X, r1.Y, a.X, a.Y)
	}

	// Subsequent streaming ticks inside TierReplyExpanded produce ZERO SetSize changes
	for i := 0; i < 20; i++ {
		_, _, changed := lc.ComputeResize(LayoutInput{Tier: TierReplyExpanded, InputLines: 1})
		if changed {
			t.Fatalf("expected 0 SetSize changes during streaming token tick %d", i)
		}
	}

	// Small display clamping (e.g. 1280x720 -> 68vh = 490px, still fits above bottom margin)
	lc.Reset()
	smallWA := DisplayWorkArea{X: 0, Y: 0, Width: 1280, Height: 720}
	rSmall := lc.SummonBounds(smallWA, LayoutInput{Tier: TierCompactInput, InputLines: 1})
	_, hSmallExp, _ := lc.ComputeResize(LayoutInput{Tier: TierReplyExpanded, InputLines: 1})
	if rSmall.Y+hSmallExp > smallWA.Height-BottomSafetyMargin {
		t.Fatalf("expanded height %d overflowed display bottom (Y=%d, H=%d)", hSmallExp, rSmall.Y, smallWA.Height)
	}
}

func TestPlatformShortcutDefaultsAndConflictDetection(t *testing.T) {
	if got := DefaultShortcutForPlatform("darwin"); got != "Alt+Space" {
		t.Fatalf("expected macOS default Alt+Space, got %q", got)
	}
	if got := DefaultShortcutForPlatform("windows"); got != "Alt+Shift+Space" {
		t.Fatalf("expected Windows default Alt+Shift+Space, got %q", got)
	}
	if !ShortcutsConflict("Option+Space", "Alt+Space", "darwin") {
		t.Fatalf("expected Option+Space and Alt+Space to conflict on darwin")
	}
	if !ShortcutsConflict("Cmd+Shift+F", "CommandOrControl+Shift+F", "darwin") {
		t.Fatalf("expected Cmd+Shift+F and CommandOrControl+Shift+F to conflict on darwin")
	}
	if !ShortcutsConflict("Ctrl+Shift+F", "CommandOrControl+Shift+F", "windows") {
		t.Fatalf("expected Ctrl+Shift+F and CommandOrControl+Shift+F to conflict on windows")
	}
	if ShortcutsConflict("Alt+Space", "CommandOrControl+Shift+F", "darwin") {
		t.Fatalf("default QuickChat and Main shortcuts must not conflict on darwin")
	}
	if ShortcutsConflict("Alt+Shift+Space", "CommandOrControl+Shift+F", "windows") {
		t.Fatalf("default QuickChat and Main shortcuts must not conflict on windows")
	}
}
