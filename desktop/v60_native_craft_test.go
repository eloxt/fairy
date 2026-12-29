package main

import (
	"bytes"
	"encoding/binary"
	"image"
	"image/color"
	"image/draw"
	"image/png"
	"math"
	"os"
	"path/filepath"
	"strings"
	"testing"
	"time"

	"github.com/egoist/mygo"
	s "github.com/egoist/mygo/style"
	"github.com/egoist/mygo/ui"

	"github.com/eloxt/fairy/desktop/model"
	"github.com/eloxt/fairy/shared/protocol"
)

func absDiffU8(a, b uint8) uint8 {
	if a > b {
		return a - b
	}
	return b - a
}

func TestV60_SVGNormalizationAndDistinctHistory(t *testing.T) {
	iconDir := filepath.Join("assets", "icons")
	entries, err := os.ReadDir(iconDir)
	if err != nil {
		t.Fatalf("read %s: %v", iconDir, err)
	}
	count := 0
	for _, e := range entries {
		if e.IsDir() || !strings.HasSuffix(e.Name(), ".svg") {
			continue
		}
		count++
		raw, err := os.ReadFile(filepath.Join(iconDir, e.Name()))
		if err != nil {
			t.Fatalf("read %s: %v", e.Name(), err)
		}
		txt := string(raw)
		if !strings.Contains(txt, `stroke-width="1.6"`) {
			t.Errorf("%s missing unified V6.0 stroke-width=\"1.6\": %s", e.Name(), txt)
		}
		parsed, err := ui.ParseSVG(raw)
		if err != nil {
			t.Errorf("ParseSVG(%s) error: %v", e.Name(), err)
			continue
		}
		if len(parsed.Unsupported()) != 0 {
			t.Errorf("ParseSVG(%s) unsupported elements = %v, want empty", e.Name(), parsed.Unsupported())
		}
	}
	if count < 28 {
		t.Fatalf("expected at least 28 normalized UI SVGs, got %d", count)
	}

	histRaw, err := os.ReadFile(filepath.Join(iconDir, "history.svg"))
	if err != nil {
		t.Fatalf("read history.svg: %v", err)
	}
	clockRaw, err := os.ReadFile(filepath.Join(iconDir, "clock.svg"))
	if err != nil {
		t.Fatalf("read clock.svg: %v", err)
	}
	if bytes.Equal(bytes.TrimSpace(histRaw), bytes.TrimSpace(clockRaw)) {
		t.Fatalf("history.svg must be visually distinct from clock.svg")
	}

	for _, req := range []string{"external-link.svg", "arrow-left.svg"} {
		if _, err := os.Stat(filepath.Join(iconDir, req)); err != nil {
			t.Fatalf("required V6.0 icon %s missing: %v", req, err)
		}
	}
}

func TestV60_SchemeAObsidianCloverAssetsAndPackaging(t *testing.T) {
	checkPNG := func(rel string, wantW, wantH int) image.Image {
		t.Helper()
		raw, err := os.ReadFile(rel)
		if err != nil {
			t.Fatalf("read %s: %v", rel, err)
		}
		img, err := png.Decode(bytes.NewReader(raw))
		if err != nil {
			t.Fatalf("decode %s: %v", rel, err)
		}
		b := img.Bounds()
		if b.Dx() != wantW || b.Dy() != wantH {
			t.Fatalf("%s dimensions = %dx%d, want %dx%d", rel, b.Dx(), b.Dy(), wantW, wantH)
		}
		return img
	}

	checkPNG(filepath.Join("assets", "icon.png"), 1024, 1024)
	checkPNG(filepath.Join("assets", "icon_512.png"), 512, 512)
	checkPNG(filepath.Join("assets", "icon_256.png"), 256, 256)
	checkPNG(filepath.Join("assets", "tray-color.png"), 32, 32)

	// macOS template tray icon: pure black (0,0,0) + alpha channel only, with hollow transparent eyes
	tplImg := checkPNG(filepath.Join("assets", "tray-template.png"), 32, 32)
	opaqueCount := 0
	for y := 0; y < 32; y++ {
		for x := 0; x < 32; x++ {
			c := color.NRGBAModel.Convert(tplImg.At(x, y)).(color.NRGBA)
			if c.A > 0 {
				opaqueCount++
				if c.R != 0 || c.G != 0 || c.B != 0 {
					t.Fatalf("tray-template.png pixel (%d,%d) has non-black RGB (%d,%d,%d,a=%d)", x, y, c.R, c.G, c.B, c.A)
				}
			}
		}
	}
	if opaqueCount < 120 {
		t.Fatalf("tray-template.png opaque pixel count too low: %d", opaqueCount)
	}
	// Verify hollow eye cutouts exist inside the silhouette
	leftEye := color.NRGBAModel.Convert(tplImg.At(13, 16)).(color.NRGBA)
	rightEye := color.NRGBAModel.Convert(tplImg.At(18, 16)).(color.NRGBA)
	if leftEye.A > 64 || rightEye.A > 64 {
		t.Fatalf("expected hollow transparent eye cutouts in tray-template.png, got leftA=%d rightA=%d", leftEye.A, rightEye.A)
	}

	// icon.ico must contain 7 standard sizes
	icoRaw, err := os.ReadFile(filepath.Join("assets", "icon.ico"))
	if err != nil {
		t.Fatalf("read assets/icon.ico: %v", err)
	}
	if len(icoRaw) < 6 {
		t.Fatalf("icon.ico too short: %d", len(icoRaw))
	}
	icoType := binary.LittleEndian.Uint16(icoRaw[2:4])
	icoCount := binary.LittleEndian.Uint16(icoRaw[4:6])
	if icoType != 1 || icoCount != 7 {
		t.Fatalf("icon.ico header type=%d count=%d, want type=1 count=7", icoType, icoCount)
	}

	// Windows COFF .syso resources for amd64 & arm64
	for _, tc := range []struct {
		file    string
		machine uint16
	}{
		{"rsrc_windows_amd64.syso", 0x8664},
		{"rsrc_windows_arm64.syso", 0xAA64},
	} {
		raw, err := os.ReadFile(tc.file)
		if err != nil {
			t.Fatalf("read %s: %v", tc.file, err)
		}
		if len(raw) < 60 {
			t.Fatalf("%s too short: %d", tc.file, len(raw))
		}
		gotMachine := binary.LittleEndian.Uint16(raw[0:2])
		if gotMachine != tc.machine {
			t.Fatalf("%s COFF machine = 0x%04x, want 0x%04x", tc.file, gotMachine, tc.machine)
		}
		if !bytes.Contains(raw, []byte(".rsrc")) {
			t.Fatalf("%s missing .rsrc section", tc.file)
		}
	}

	// mygo.json packaging wiring
	cfgRaw, err := os.ReadFile("mygo.json")
	if err != nil {
		t.Fatalf("read mygo.json: %v", err)
	}
	cfg := string(cfgRaw)
	for _, needle := range []string{`"assets/icon.png"`, `"assets/icon.ico"`, `"installDirName": "Fairy"`} {
		if !strings.Contains(cfg, needle) {
			t.Errorf("mygo.json missing expected packaging setting %s", needle)
		}
	}
}

func TestV60_TrayTemplateIconOnlyAndPlatformVibrancy(t *testing.T) {
	macOpts := buildTrayOptionsForOS("darwin", nil)
	if !macOpts.IconIsTemplate {
		t.Fatalf("macOS tray must set IconIsTemplate=true")
	}
	if macOpts.Title != "" {
		t.Fatalf("macOS tray must remain icon-only with empty Title, got %q", macOpts.Title)
	}
	if !bytes.Equal(macOpts.Icon, trayTemplatePNG()) {
		t.Fatalf("macOS tray Icon must use trayTemplatePNG()")
	}

	winOpts := buildTrayOptionsForOS("windows", nil)
	if winOpts.IconIsTemplate {
		t.Fatalf("Windows tray must set IconIsTemplate=false")
	}
	if !bytes.Equal(winOpts.Icon, trayColorPNG()) {
		t.Fatalf("Windows tray Icon must use trayColorPNG()")
	}

	if got := formatTrayShowMainLabel(0); got != "显示 Fairy 主窗口" {
		t.Fatalf("formatTrayShowMainLabel(0) = %q", got)
	}
	if got := formatTrayShowMainLabel(5); got != "显示 Fairy 主窗口（5 条未读）" {
		t.Fatalf("formatTrayShowMainLabel(5) = %q", got)
	}

	if got := platformMainWindowVibrancy("darwin"); got != mygo.VibrancySidebar {
		t.Fatalf("darwin main vibrancy = %v, want VibrancySidebar", got)
	}
	if got := platformMainWindowVibrancy("windows"); got != mygo.VibrancyMica {
		t.Fatalf("windows main vibrancy = %v, want VibrancyMica", got)
	}
	if got := platformMainWindowVibrancy("linux"); got != mygo.VibrancyNone {
		t.Fatalf("linux main vibrancy = %v, want VibrancyNone", got)
	}

	if got := platformQuickChatVibrancy("darwin"); got != mygo.VibrancyPopover {
		t.Fatalf("darwin quickchat vibrancy = %v, want VibrancyPopover", got)
	}
	if got := platformQuickChatVibrancy("windows"); got != mygo.VibrancyAcrylic {
		t.Fatalf("windows quickchat vibrancy = %v, want VibrancyAcrylic", got)
	}
	if got := platformQuickChatVibrancy("linux"); got != mygo.VibrancyNone {
		t.Fatalf("linux quickchat vibrancy = %v, want VibrancyNone", got)
	}
}

func TestV60_SourceGuardrails_BrandMarksCobaltUnicodeSwitch(t *testing.T) {
	entries, err := os.ReadDir(".")
	if err != nil {
		t.Fatalf("readdir desktop: %v", err)
	}

	semanticBlueAllowed := map[string]bool{
		"attachments_ui.go": true,
		"diff_highlight.go": true,
		"ui_charts.go":      true,
		"theme.go":          true,
		"bot_avatar_3d.go":  true,
	}

	brandFiles := map[string]bool{}
	for _, e := range entries {
		name := e.Name()
		if e.IsDir() || !strings.HasSuffix(name, ".go") || strings.HasSuffix(name, "_test.go") {
			continue
		}
		raw, err := os.ReadFile(name)
		if err != nil {
			t.Fatalf("read %s: %v", name, err)
		}
		txt := string(raw)

		if strings.Contains(txt, "cobaltBadge") {
			t.Errorf("%s still references removed cobaltBadge helper", name)
		}
		if !semanticBlueAllowed[name] {
			for _, hex := range []string{"#1D4ED8", "#2563EB", "#1d4ed8", "#2563eb"} {
				if strings.Contains(txt, hex) {
					t.Errorf("%s contains forbidden cobalt blue %s", name, hex)
				}
			}
		}
		if strings.Contains(txt, "↗") {
			t.Errorf("%s still contains raw unicode arrow ↗ (must use svgExternalLink)", name)
		}
		if strings.Contains(txt, "← 返回登录") {
			t.Errorf("%s still contains raw text arrow ← 返回登录 (must use svgArrowLeft)", name)
		}
		if strings.Contains(txt, "ui.Switch(") {
			t.Errorf("%s contains forbidden ui.Switch( (must use fairySwitch)", name)
		}
		if name == "chat.go" && strings.Contains(txt, "ui.SearchField(") {
			t.Errorf("chat.go must not use ui.SearchField( (causes duplicate magnifier overlap inside custom capsule)")
		}
		// Enforce zero hardcoded s.Scale(0.98) / s.Scale(0.96) bypasses outside pressScaleNormalAttr in theme.go.
		for lineNo, line := range strings.Split(txt, "\n") {
			if strings.Contains(line, "s.Scale(0.98)") {
				if name == "theme.go" && strings.Contains(line, "pressScaleNormalAttr") {
					continue
				}
				t.Errorf("%s:%d contains hardcoded s.Scale(0.98) bypassing ReduceMotion-aware pressScaleAttr", name, lineNo+1)
			}
			if strings.Contains(line, "s.Scale(0.96)") {
				t.Errorf("%s:%d contains hardcoded s.Scale(0.96) bypassing ReduceMotion-aware pressScaleAttr", name, lineNo+1)
			}
		}
		if strings.Contains(txt, "renderObsidianCloverMark(") {
			brandFiles[name] = true
		}
	}

	for _, want := range []string{"mainwindow.go", "auth_view.go", "settings.go"} {
		if !brandFiles[want] {
			t.Errorf("expected unified brand mark renderObsidianCloverMark in %s", want)
		}
	}
}

func newV60TestShell(t *testing.T, theme string, platformOS string) (*ShellUI, protocol.BotDTO) {
	t.Helper()
	now := time.Now().UTC()
	bot1 := protocol.BotDTO{
		ID:                 "bot-v60-1",
		UserID:             "u-v60",
		Name:               "Fairy",
		IsDefault:          true,
		IsPinned:           true,
		AvatarIcon:         "clover",
		AvatarColor:        "graphite",
		LastMessagePreview: "这是一段超过二十四个汉字长度的长消息摘要预览验证自适应截断",
		LastMessageAt:      &now,
	}
	bot2 := protocol.BotDTO{
		ID:                 "bot-v60-2",
		UserID:             "u-v60",
		Name:               "产品架构师",
		AvatarIcon:         "prism",
		AvatarColor:        "sky",
		UnreadCount:        3,
		LastMessagePreview: "V6.0 原生桌面工艺规范已就绪，请检查右侧面板与搜索胶囊",
		LastMessageAt:      &now,
	}
	sh := newTestShell(t)
	sh.PlatformOS = platformOS
	sh.App.Appearance.Set(theme)
	sh.App.SetCurrentUser(&protocol.UserDTO{
		ID:       "u-v60",
		Nickname: "Zane",
		Email:    "zane@fairy.app",
		Role:     protocol.RoleAdmin,
		Status:   protocol.UserStatusActive,
	})
	sh.App.SetGate(model.GateReady)
	sh.App.Bots.Set([]protocol.BotDTO{bot1, bot2})
	sh.App.SelectedBotID.Set(bot1.ID)
	sh.InspectorOpen.Set(true)
	sh.App.InspectorWidth.Set(300)
	sh.App.SidebarWidth.Set(260)
	sh.App.SidebarCompact.Set(false)

	msgs := []protocol.MessageDTO{
		{
			ID:        "m-v60-1",
			BotID:     bot1.ID,
			Seq:       1,
			Role:      protocol.MessageRoleUser,
			Content:   "帮我核对一下 V6.0 的原生三栏材质分层",
			Status:    protocol.MessageStatusCompleted,
			CreatedAt: now.Add(-3 * time.Minute),
		},
		{
			ID:        "m-v60-2",
			BotID:     bot1.ID,
			Seq:       2,
			Role:      protocol.MessageRoleUser,
			Content:   "顺便确认连续气泡圆角分组和顶部渐变融隐效果",
			Status:    protocol.MessageStatusCompleted,
			CreatedAt: now.Add(-2 * time.Minute),
		},
		{
			ID:        "m-v60-3",
			BotID:     bot1.ID,
			Seq:       3,
			Role:      protocol.MessageRoleAssistant,
			Content:   "已完成三栏材质与光学细节校准：\n\n- **左栏导航**：原生 Vibrancy 透底 + 无障碍降级实色 `#F3F3F5 / #0F0F10`\n- **中栏画布**：100% 实色 `#FFFFFF / #141414` + `glass.ScrollEdge` 顶部融隐\n- **右栏检查器**：Apple 浅冷灰 `#F5F5F7 / #161617` + 凹槽分段控件与分组卡片",
			Status:    protocol.MessageStatusCompleted,
			CreatedAt: now.Add(-1 * time.Minute),
		},
	}
	sh.App.Messages.Set(msgs)
	sh.App.BotState(bot1.ID).Messages.Set(msgs)
	botIDCopy := bot1.ID
	mems := []protocol.MemoryDTO{
		{ID: "mem-1", BotID: &botIDCopy, Content: "偏好 Apple 原生桌面工艺、0.5dip 极细描边与克制中性灰阶", UpdatedAt: now},
		{ID: "mem-2", BotID: &botIDCopy, Content: "桌面端所有开关统一使用 fairySwitch 并在暗色下保持反相滑块", UpdatedAt: now.Add(-time.Hour)},
	}
	sh.App.BotState(bot1.ID).Memory.Memories.Set(mems)
	sh.App.BotMemory.Memories.Set(mems)
	sh.App.BotState(bot1.ID).Connectors.Set([]protocol.BotConnectorItemDTO{
		{SourceKey: "oauth:calendar", Kind: protocol.BotConnectorKindOAuth, DisplayName: "日历", IsEnabled: true, Icon: "calendar", Color: "emerald"},
	})
	return sh, bot1
}

func TestHeadlessV60_VibrancyThreeColumnAndReduceTransparency(t *testing.T) {
	for _, tc := range []struct {
		mode      string
		dark      bool
		sideFallR uint8
		sideFallG uint8
		sideFallB uint8
		chatR     uint8
		chatG     uint8
		chatB     uint8
		inspR     uint8
		inspG     uint8
		inspB     uint8
	}{
		{"light", false, 0xF3, 0xF3, 0xF5, 0xFF, 0xFF, 0xFF, 0xF5, 0xF5, 0xF7},
		{"dark", true, 0x0F, 0x0F, 0x10, 0x14, 0x14, 0x14, 0x16, 0x16, 0x17},
	} {
		t.Run(tc.mode, func(t *testing.T) {
			sh, _ := newV60TestShell(t, tc.mode, "darwin")
			tt := ui.NewTester(func() {
				renderRootView(sh)
			}, 1280, 800)
			defer tt.Close()
			tt.SetDark(tc.dark)
			tt.SetTitleBar(ui.TitleBar{Height: 52, Left: 72})
			tt.SetVibrancy(true)
			tt.Frame()
			tt.Advance(200 * time.Millisecond)

			img := tt.Image()
			// Left sidebar (x=24, y=24) must be transparent (A==0) when Vibrancy is ON
			sidePx := img.RGBAAt(24, 24)
			if sidePx.A != 0 {
				t.Fatalf("%s vibrancy ON: expected transparent sidebar pixel (A=0), got RGBA=%v", tc.mode, sidePx)
			}
			// Center chat canvas (x=420, y=140) must remain 100% opaque
			chatPx := img.RGBAAt(420, 140)
			if chatPx.A != 255 || chatPx.R != tc.chatR || chatPx.G != tc.chatG || chatPx.B != tc.chatB {
				t.Fatalf("%s vibrancy ON: expected opaque center chat canvas #%02X%02X%02X, got RGBA=%v", tc.mode, tc.chatR, tc.chatG, tc.chatB, chatPx)
			}
			// Right inspector (x=1260, y=24) must remain 100% opaque
			inspPx := img.RGBAAt(1260, 24)
			if inspPx.A != 255 || inspPx.R != tc.inspR || inspPx.G != tc.inspG || inspPx.B != tc.inspB {
				t.Fatalf("%s vibrancy ON: expected opaque right inspector #%02X%02X%02X, got RGBA=%v", tc.mode, tc.inspR, tc.inspG, tc.inspB, inspPx)
			}

			// Toggle ReduceTransparency=true -> sidebar must immediately fall back to opaque cool-gray
			tt.SetPreferences(ui.Preferences{ReduceTransparency: true})
			tt.Frame()
			imgRT := tt.Image()
			rtPx := imgRT.RGBAAt(24, 24)
			if rtPx.A != 255 || rtPx.R != tc.sideFallR || rtPx.G != tc.sideFallG || rtPx.B != tc.sideFallB {
				t.Fatalf("%s ReduceTransparency ON: expected opaque fallback #%02X%02X%02X, got RGBA=%v", tc.mode, tc.sideFallR, tc.sideFallG, tc.sideFallB, rtPx)
			}
			assertReactiveClean(t, tt, "V60Vibrancy_"+tc.mode)
		})
	}
}

func TestHeadlessV60_InChatSearchSingleCapsuleAndSidebarAdaptivePreview(t *testing.T) {
	sh, _ := newV60TestShell(t, "light", "darwin")
	tt := ui.NewTester(func() {
		renderRootView(sh)
	}, 1280, 800)
	defer tt.Close()
	tt.SetTitleBar(ui.TitleBar{Height: 52, Left: 72})
	tt.Frame()

	// Adaptive preview: full >24 rune preview on list row bot2 must NOT be truncated by hardcoded 24-rune cap
	if !tt.HasText("V6.0 原生桌面工艺规范已就绪，请检查右侧面板与搜索胶囊") {
		t.Fatalf("expected full sidebar preview text without hardcoded 24-rune truncation, texts=%v", tt.Texts())
	}

	// Open in-chat search capsule
	sh.ChatSearchOpen.Set(true)
	tt.Frame()
	tt.Advance(220 * time.Millisecond)

	// Clear button must be hidden while search query is empty
	if _, ok := tt.Find("清空搜索"); ok {
		t.Fatalf("expected 清空搜索 clear button to be hidden when search query is empty")
	}

	_ = tt.Focus("查找消息")
	tt.Type("材质")
	tt.Frame()
	tt.Advance(220 * time.Millisecond)

	canvasRect, ok := tt.Find("聊天主画布")
	if !ok {
		t.Fatalf("expected 聊天主画布 container")
	}
	capRect, ok := tt.Find("聊天搜索胶囊")
	if !ok {
		t.Fatalf("expected 聊天搜索胶囊 container")
	}
	// Capsule must be horizontally centered inside the chat canvas (<= 1.0 dip delta)
	canvasCenterX := canvasRect.X + canvasRect.W/2
	capCenterX := capRect.X + capRect.W/2
	if math.Abs(float64(capCenterX-canvasCenterX)) > 1.0 {
		t.Fatalf("search capsule not horizontally centered in chat canvas: capsuleCenter=%.2f canvasCenter=%.2f (cap=%+v canvas=%+v)", capCenterX, canvasCenterX, capRect, canvasRect)
	}

	// Single leading magnifier icon, borderless input strictly to its right, clear button strictly right of input
	iconRect, ok := tt.Find("搜索放大镜")
	if !ok {
		t.Fatalf("expected single leading 搜索放大镜 icon inside capsule")
	}
	inputRect, ok := tt.Find("查找消息")
	if !ok {
		t.Fatalf("expected borderless 查找消息 input inside capsule")
	}
	clearRect, ok := tt.Find("清空搜索")
	if !ok {
		t.Fatalf("expected 清空搜索 clear button when search query is non-empty")
	}
	if inputRect.X < iconRect.X+iconRect.W-0.5 {
		t.Fatalf("search input overlaps leading magnifier icon: icon=%+v input=%+v", iconRect, inputRect)
	}
	if clearRect.X < inputRect.X+inputRect.W-0.5 {
		t.Fatalf("clear button overlaps search input: input=%+v clear=%+v", inputRect, clearRect)
	}
	if _, ok := tt.Find("关闭查找"); !ok {
		t.Fatalf("expected in-chat search close button inside single optical capsule")
	}

	// First date separator must sit strictly below the search capsule (zero vertical occlusion)
	if dateRect, ok := tt.Find("消息日期分隔"); ok {
		if dateRect.Y < capRect.Y+capRect.H-0.5 {
			t.Fatalf("search capsule occludes first date separator: capsule=%+v date=%+v", capRect, dateRect)
		}
	}

	// First Esc clears text while keeping search capsule open; second Esc closes search capsule
	tt.Key(0, ui.KeyEscape)
	tt.Frame()
	if !sh.ChatSearchOpen.Peek() {
		t.Fatalf("first Esc on non-empty search should clear query and keep capsule open")
	}
	if _, ok := tt.Find("清空搜索"); ok {
		t.Fatalf("expected 清空搜索 to hide after first Esc cleared query")
	}
	tt.Key(0, ui.KeyEscape)
	tt.Frame()
	if sh.ChatSearchOpen.Peek() {
		t.Fatalf("second Esc on empty search should close search capsule")
	}
	assertReactiveClean(t, tt, "V60SearchCapsule")
}

func TestHeadlessV60_ReduceMotionLiveToggle(t *testing.T) {
	// Measure painted ink bounding box inside a clipped region of an RGBA frame.
	inkBBox := func(img *image.RGBA, clip ui.Rect, bg color.RGBA) (minX, minY, maxX, maxY int) {
		minX, minY = 1<<30, 1<<30
		maxX, maxY = -1, -1
		x0 := max(0, int(math.Floor(float64(clip.X))))
		y0 := max(0, int(math.Floor(float64(clip.Y))))
		x1 := min(img.Bounds().Dx(), int(math.Ceil(float64(clip.X+clip.W))))
		y1 := min(img.Bounds().Dy(), int(math.Ceil(float64(clip.Y+clip.H))))
		for y := y0; y < y1; y++ {
			for x := x0; x < x1; x++ {
				px := img.RGBAAt(x, y)
				if absDiffU8(px.R, bg.R) > 6 || absDiffU8(px.G, bg.G) > 6 || absDiffU8(px.B, bg.B) > 6 {
					if x < minX {
						minX = x
					}
					if y < minY {
						minY = y
					}
					if x > maxX {
						maxX = x
					}
					if y > maxY {
						maxY = y
					}
				}
			}
		}
		return
	}

	// 1. Live ReduceMotion toggle on pressScaleAttr + heroHoverScaleAttr without remounting.
	tt := ui.NewTester(func() {
		ctx := ui.Current()
		ui.Row().Style(
			s.Width(s.Fill),
			s.Height(s.Fill),
			s.Background(s.Hex("#FFFFFF")),
			s.Align(s.Center),
			s.Justify(s.SpaceEvenly),
		).Children(func() {
			ui.ButtonBase().
				Label("动效测试按钮").
				Style(
					s.Width(120),
					s.Height(40),
					s.Radius(8),
					s.Background(s.Hex("#171717")),
					pressScaleAttr(ctx),
				)
			ui.ButtonBase().
				Label("动效测试头像").
				Style(
					s.Width(80),
					s.Height(80),
					s.Radius(16),
					s.Background(s.Hex("#171717")),
					heroHoverScaleAttr(ctx),
				)
		})
	}, 420, 220)
	defer tt.Close()
	tt.SetScale(2)
	tt.SetPreferences(ui.Preferences{ReduceMotion: false})
	tt.Frame()

	btnRect, ok := tt.Find("动效测试按钮")
	if !ok {
		t.Fatalf("missing 动效测试按钮")
	}
	heroRect, ok := tt.Find("动效测试头像")
	if !ok {
		t.Fatalf("missing 动效测试头像")
	}
	btnClip := ui.Rect{X: (btnRect.X - 16) * 2, Y: (btnRect.Y - 16) * 2, W: (btnRect.W + 32) * 2, H: (btnRect.H + 32) * 2}
	heroClip := ui.Rect{X: (heroRect.X - 20) * 2, Y: (heroRect.Y - 20) * 2, W: (heroRect.W + 40) * 2, H: (heroRect.H + 40) * 2}
	white := color.RGBA{255, 255, 255, 255}

	restImg := tt.Image()
	bMinX0, _, bMaxX0, _ := inkBBox(restImg, btnClip, white)
	hMinX0, _, hMaxX0, _ := inkBBox(restImg, heroClip, white)
	btnRestW := bMaxX0 - bMinX0 + 1
	heroRestW := hMaxX0 - hMinX0 + 1

	measureBtnPressedW := func() int {
		pt := ui.Point{X: btnRect.X + btnRect.W/2, Y: btnRect.Y + btnRect.H/2}
		tt.Press(pt, 0)
		tt.Frame()
		tt.Advance(200 * time.Millisecond)
		minX, _, maxX, _ := inkBBox(tt.Image(), btnClip, white)
		tt.Release(pt)
		tt.MoveTo(ui.Point{X: 2, Y: 2})
		tt.Frame()
		tt.Advance(200 * time.Millisecond)
		return maxX - minX + 1
	}
	measureHeroHoveredW := func() int {
		_ = tt.Hover("动效测试头像")
		tt.Frame()
		tt.Advance(200 * time.Millisecond)
		minX, _, maxX, _ := inkBBox(tt.Image(), heroClip, white)
		tt.MoveTo(ui.Point{X: 2, Y: 2})
		tt.Frame()
		tt.Advance(200 * time.Millisecond)
		return maxX - minX + 1
	}

	// Phase A: ReduceMotion=false -> press shrinks (0.98x), hero hover grows (1.05x)
	if gotW := measureBtnPressedW(); gotW >= btnRestW-1 {
		t.Fatalf("ReduceMotion=false: expected pressed button width < rest width (%d), got %d", btnRestW, gotW)
	}
	if gotW := measureHeroHoveredW(); gotW <= heroRestW+2 {
		t.Fatalf("ReduceMotion=false: expected hovered hero width > rest width (%d), got %d", heroRestW, gotW)
	}

	// Phase B: Toggle ReduceMotion=true LIVE without remount -> BOTH scales freeze at 1.0x
	tt.SetPreferences(ui.Preferences{ReduceMotion: true})
	tt.Frame()
	if gotW := measureBtnPressedW(); gotW != btnRestW {
		t.Fatalf("ReduceMotion=true (live toggle): expected pressed button width == rest width (%d), got %d", btnRestW, gotW)
	}
	if gotW := measureHeroHoveredW(); gotW != heroRestW {
		t.Fatalf("ReduceMotion=true (live toggle): expected hovered hero width == rest width (%d), got %d", heroRestW, gotW)
	}

	// Phase C: Toggle ReduceMotion=false LIVE -> scales resume immediately
	tt.SetPreferences(ui.Preferences{ReduceMotion: false})
	tt.Frame()
	if gotW := measureBtnPressedW(); gotW >= btnRestW-1 {
		t.Fatalf("ReduceMotion=false (restored live): expected pressed button width < rest width (%d), got %d", btnRestW, gotW)
	}
	if gotW := measureHeroHoveredW(); gotW <= heroRestW+2 {
		t.Fatalf("ReduceMotion=false (restored live): expected hovered hero width > rest width (%d), got %d", heroRestW, gotW)
	}
	assertReactiveClean(t, tt, "V60ReduceMotionLiveToggle")
}

func TestHeadlessV60_InspectorHeroHoverSegmentedAndMemoryCards(t *testing.T) {
	sh, _ := newV60TestShell(t, "dark", "darwin")
	tt := ui.NewTester(func() {
		renderRootView(sh)
	}, 1280, 800)
	defer tt.Close()
	tt.SetDark(true)
	tt.SetTitleBar(ui.TitleBar{Height: 52, Left: 72})
	tt.Frame()
	tt.Advance(200 * time.Millisecond)

	heroRect, ok := tt.Find("更换头像与颜色")
	if !ok {
		t.Fatalf("expected Inspector Hero avatar button 更换头像与颜色")
	}
	if heroRect.W < 62 || heroRect.W > 66 || heroRect.H < 62 || heroRect.H > 66 {
		t.Fatalf("expected 64x64 Inspector Hero box, got %.1fx%.1f", heroRect.W, heroRect.H)
	}

	if err := tt.Hover("更换头像与颜色"); err != nil {
		t.Fatalf("hover Inspector Hero: %v", err)
	}
	tt.Frame()
	tt.Advance(200 * time.Millisecond)

	if _, ok := tt.Find("编辑头像徽标"); !ok {
		t.Fatalf("expected bottom-right 编辑头像徽标 badge on Inspector Hero")
	}
	if _, ok := tt.Find("分段控件激活滑块"); !ok {
		t.Fatalf("expected macOS recessed segmented control thumb 分段控件激活滑块")
	}
	// Segmented control tabs & Inspector memory cards present with zero quota bar
	if !tt.HasText("记忆") || !tt.HasText("提醒") || !tt.HasText("设置") {
		t.Fatalf("expected Inspector segmented rail tabs 记忆 / 提醒 / 设置, texts=%v", tt.Texts())
	}
	if !tt.HasText("偏好 Apple 原生桌面工艺、0.5dip 极细描边与克制中性灰阶") {
		t.Fatalf("expected hot memory item inside Inspector insetGroup card")
	}
	assertReactiveClean(t, tt, "V60Inspector")
}

func TestHeadlessV60_SettingsAboutBrandAndAuthLogin(t *testing.T) {
	// 1. Settings -> General -> About & Updates 40px Obsidian Clover brand mark
	sh, _ := newV60TestShell(t, "light", "darwin")
	sh.ActiveRoute.Set(RouteSettings)
	sh.SettingsTab.Set(SettingsTabGeneral)
	ttSet := ui.NewTester(func() {
		renderRootView(sh)
	}, 1180, 840)
	defer ttSet.Close()
	ttSet.SetTitleBar(ui.TitleBar{Height: 52, Left: 72})
	ttSet.Frame()
	ttSet.Advance(200 * time.Millisecond)

	brandRect, ok := ttSet.Find("Fairy 品牌标识")
	if !ok {
		t.Fatalf("expected Fairy 品牌标识 in Settings -> General -> About & Updates")
	}
	if brandRect.W < 39 || brandRect.W > 41 || brandRect.H < 39 || brandRect.H > 41 {
		t.Fatalf("expected 40x40 Obsidian Clover mark in Settings About, got %.1fx%.1f", brandRect.W, brandRect.H)
	}
	assertReactiveClean(t, ttSet, "V60SettingsAbout")

	// 2. Auth Login 48px Obsidian Clover mark + Register vector back link
	shAuth := newTestShell(t)
	shAuth.PlatformOS = "darwin"
	shAuth.App.Appearance.Set("light")
	shAuth.App.SetGate(model.GateLogin)
	ttAuth := ui.NewTester(func() {
		renderRootView(shAuth)
	}, 1024, 720)
	defer ttAuth.Close()
	ttAuth.Frame()
	ttAuth.Advance(200 * time.Millisecond)

	loginBrand, ok := ttAuth.Find("Fairy 品牌标识")
	if !ok {
		t.Fatalf("expected Fairy 品牌标识 on Login view")
	}
	if loginBrand.W < 47 || loginBrand.W > 49 || loginBrand.H < 47 || loginBrand.H > 49 {
		t.Fatalf("expected 48x48 Obsidian Clover mark on Login view, got %.1fx%.1f", loginBrand.W, loginBrand.H)
	}
	if err := ttAuth.Click("去注册"); err != nil {
		t.Fatalf("click 去注册: %v", err)
	}
	ttAuth.Frame()
	if ttAuth.HasText("← 返回登录") {
		t.Fatalf("Register view must not use raw unicode arrow ← 返回登录")
	}
	if !ttAuth.HasText("返回登录") {
		t.Fatalf("Register view missing vector 返回登录 button")
	}
	assertReactiveClean(t, ttAuth, "V60AuthLogin")
}

// TestV60VisualScreenshots exports >= 20 @2x Light & Dark verification PNGs to FAIRY_V60_SHOTS_DIR
// (outside the git repo) for V2.19 / V6.0 AC-15 visual inspection.
func TestV60VisualScreenshots(t *testing.T) {
	shotDir := strings.TrimSpace(os.Getenv("FAIRY_V60_SHOTS_DIR"))
	if shotDir == "" {
		t.Skip("set FAIRY_V60_SHOTS_DIR to generate V6.0 @2x visual screenshots")
	}
	if err := os.MkdirAll(shotDir, 0o755); err != nil {
		t.Fatalf("mkdir %s: %v", shotDir, err)
	}

	makeTester := func(view func(), w, h float32, dark bool, vibrancy bool) *ui.Tester {
		tt := ui.NewTester(view, w, h)
		tt.SetScale(2)
		tt.SetDark(dark)
		tt.SetTitleBar(ui.TitleBar{Height: 52, Left: 72})
		tt.SetVibrancy(vibrancy)
		tt.Frame()
		tt.Advance(220 * time.Millisecond)
		return tt
	}

	// Composite vibrancy screenshot over a subtle desktop wallpaper tint so the visual review
	// clearly shows sidebar transparency vs opaque center chat & inspector.
	compositeWallpaper := func(src *image.RGBA, dark bool) *image.RGBA {
		b := src.Bounds()
		out := image.NewRGBA(b)
		for y := b.Min.Y; y < b.Max.Y; y++ {
			tY := float64(y-b.Min.Y) / float64(max(1, b.Dy()-1))
			for x := b.Min.X; x < b.Max.X; x++ {
				tX := float64(x-b.Min.X) / float64(max(1, b.Dx()-1))
				var bg color.RGBA
				if dark {
					bg = color.RGBA{
						R: uint8(24 + 14*tX),
						G: uint8(26 + 12*tY),
						B: uint8(34 + 18*(1-tX)),
						A: 255,
					}
				} else {
					bg = color.RGBA{
						R: uint8(226 + 16*tX),
						G: uint8(230 + 14*tY),
						B: uint8(238 + 10*(1-tX)),
						A: 255,
					}
				}
				out.SetRGBA(x, y, bg)
			}
		}
		draw.Draw(out, b, src, b.Min, draw.Over)
		return out
	}

	for _, tc := range []struct {
		mode string
		dark bool
	}{
		{"light", false},
		{"dark", true},
	} {
		// 01/02: Three-column workspace (opaque fallback)
		{
			sh, _ := newV60TestShell(t, tc.mode, "darwin")
			tt := makeTester(func() { renderRootView(sh) }, 1280, 820, tc.dark, false)
			saveVisualShotIfRequested(t, shotDir, "01-workspace-fallback-"+tc.mode+".png", tt.Image())
			tt.Close()
		}

		// 03/04: Three-column workspace (vibrancy ON, composited over subtle desktop tint)
		{
			sh, _ := newV60TestShell(t, tc.mode, "darwin")
			tt := makeTester(func() { renderRootView(sh) }, 1280, 820, tc.dark, true)
			saveVisualShotIfRequested(t, shotDir, "02-workspace-vibrancy-"+tc.mode+".png", compositeWallpaper(tt.Image(), tc.dark))
			tt.Close()
		}

		// 05/06: In-chat search open (single 34px optical capsule)
		{
			sh, _ := newV60TestShell(t, tc.mode, "darwin")
			sh.ChatSearchOpen.Set(true)
			tt := makeTester(func() { renderRootView(sh) }, 1280, 820, tc.dark, false)
			_ = tt.Focus("查找消息")
			tt.Type("材质")
			tt.Frame()
			tt.Advance(150 * time.Millisecond)
			saveVisualShotIfRequested(t, shotDir, "03-chat-search-capsule-"+tc.mode+".png", tt.Image())
			tt.Close()
		}

		// 07/08: Inspector Hero hover + segmented rail + memory insetGroup
		{
			sh, _ := newV60TestShell(t, tc.mode, "darwin")
			tt := makeTester(func() { renderRootView(sh) }, 1280, 820, tc.dark, false)
			_ = tt.Hover("更换头像与颜色")
			tt.Frame()
			tt.Advance(220 * time.Millisecond)
			saveVisualShotIfRequested(t, shotDir, "04-inspector-hero-hover-"+tc.mode+".png", tt.Image())
			tt.Close()
		}

		// 09/10: Spotlight Command Palette
		{
			sh, _ := newV60TestShell(t, tc.mode, "darwin")
			sh.PaletteState.Open.Set(true)
			tt := makeTester(func() { renderRootView(sh) }, 1280, 820, tc.dark, false)
			saveVisualShotIfRequested(t, shotDir, "05-palette-"+tc.mode+".png", tt.Image())
			tt.Close()
		}

		// 11/12: QuickChat panel with reply + native bottom toolbar
		{
			sh, bot := newV60TestShell(t, tc.mode, "darwin")
			mgr := NewQuickChatManager(sh)
			mgr.BotID.Set(bot.ID)
			mgr.LastQuestionText.Set("总结一下 V6.0 的核心视觉升级")
			mgr.LastAssistantMsgID.Set("m-qc-1")
			mgr.Expanded.Set(true)
			now := time.Now().UTC()
			qcMsg := protocol.MessageDTO{
				ID:        "m-qc-1",
				BotID:     bot.ID,
				Seq:       10,
				Role:      protocol.MessageRoleAssistant,
				Content:   "1. **Scheme A 曜石四叶草**全平台统一图标\n2. **三栏材质分层**：边栏原生 Vibrancy + 画布实色 + 极细 0.5dip 描边\n3. **交互收口**：单层搜索胶囊、悬浮编辑铅笔标与原生底栏按钮",
				Status:    protocol.MessageStatusCompleted,
				CreatedAt: now,
			}
			sh.App.Messages.Set([]protocol.MessageDTO{qcMsg})
			sh.App.BotState(bot.ID).Messages.Set([]protocol.MessageDTO{qcMsg})
			tt := makeTester(func() { renderQuickChatPanel(sh, mgr) }, 620, 440, tc.dark, false)
			saveVisualShotIfRequested(t, shotDir, "06-quickchat-"+tc.mode+".png", tt.Image())
			tt.Close()
		}

		// 13/14: Approval cards (file edit diff + shell exec + generic)
		{
			sh, bot := newV60TestShell(t, tc.mode, "darwin")
			sh.InspectorOpen.Set(false)
			now := time.Now().UTC()
			msgs := []protocol.MessageDTO{
				{
					ID:        "m-ap-1",
					BotID:     bot.ID,
					Role:      protocol.MessageRoleAssistant,
					Content:   "以下两项本地操作需要你的确认：",
					Status:    protocol.MessageStatusCompleted,
					CreatedAt: now,
					Approvals: []protocol.ToolApprovalDTO{
						{
							ID:         "ap-file-1",
							BotID:      bot.ID,
							ToolName:   "file_edit",
							HumanTitle: "修改本地文件",
							Status:     protocol.ToolApprovalPending,
							UIMeta: map[string]any{
								"op_kind":       "edit",
								"rel_path":      "desktop/theme.go",
								"lines_added":   2,
								"lines_removed": 1,
								"diff_preview":  "@@ -10,4 +10,5 @@\n-func oldToken() {}\n+func hairlineDefaultColor() s.Color {\n+  return s.LightDark(s.RGBA(0,0,0,0.08), s.RGBA(255,255,255,0.10))\n+}",
							},
						},
						{
							ID:         "ap-gen-1",
							BotID:      bot.ID,
							ToolName:   "calendar_create",
							HumanTitle: "创建日程提醒",
							Status:     protocol.ToolApprovalPending,
							Icon:       "calendar",
							Color:      "emerald",
							HumanFields: []protocol.ToolApprovalFieldDTO{
								{Label: "日程标题", Value: "Fairy V2.19 发布验收评审"},
								{Label: "开始时间", Value: "明天 10:00 (Asia/Shanghai)"},
							},
						},
					},
				},
			}
			sh.App.Messages.Set(msgs)
			sh.App.BotState(bot.ID).Messages.Set(msgs)
			tt := makeTester(func() { renderRootView(sh) }, 1180, 820, tc.dark, false)
			saveVisualShotIfRequested(t, shotDir, "07-approvals-"+tc.mode+".png", tt.Image())
			tt.Close()
		}

		// 15/16: Settings -> General (with 40px Obsidian Clover About & Updates)
		{
			sh, _ := newV60TestShell(t, tc.mode, "darwin")
			sh.ActiveRoute.Set(RouteSettings)
			sh.SettingsTab.Set(SettingsTabGeneral)
			tt := makeTester(func() { renderRootView(sh) }, 1180, 860, tc.dark, false)
			saveVisualShotIfRequested(t, shotDir, "08-settings-about-"+tc.mode+".png", tt.Image())
			tt.Close()
		}

		// 17/18: Admin -> Models (V2.18 declutter preserved + V6.0 nav rail & cards)
		{
			sh, _ := newV60TestShell(t, tc.mode, "darwin")
			sh.ActiveRoute.Set(RouteAdmin)
			sh.AdminTab.Set(AdminTabModels)
			tt := makeTester(func() { renderRootView(sh) }, 1180, 860, tc.dark, false)
			saveVisualShotIfRequested(t, shotDir, "09-admin-models-"+tc.mode+".png", tt.Image())
			tt.Close()
		}

		// 19/20: Login View (48px Obsidian Clover + 36px inputs)
		{
			sh := newTestShell(t)
			sh.PlatformOS = "darwin"
			sh.App.Appearance.Set(tc.mode)
			sh.App.SetGate(model.GateLogin)
			tt := makeTester(func() { renderRootView(sh) }, 960, 680, tc.dark, false)
			saveVisualShotIfRequested(t, shotDir, "10-login-"+tc.mode+".png", tt.Image())
			tt.Close()
		}
	}

	// 21: Scheme A Icon & Tray Contact Sheet (Light & Dark backdrop showcase)
	{
		tt := ui.NewTester(func() {
			ui.Column().Style(
				s.Width(s.Fill),
				s.Height(s.Fill),
				s.Background(s.Hex("#F5F5F7")),
				s.Padding(28),
				s.Gap(20),
			).Children(func() {
				ui.Text("Fairy V6.0 · Scheme A Obsidian Clover Icon & Tray Verification").Style(
					typoTitle(),
					s.TextColor(s.Hex("#171717")),
				)
				ui.Row().Style(s.Align(s.End), s.Gap(24)).Children(func() {
					renderObsidianCloverMark(128)
					renderObsidianCloverMark(64)
					renderObsidianCloverMark(48)
					renderObsidianCloverMark(40)
					renderObsidianCloverMark(32)
					renderObsidianCloverMark(20)
				})
				ui.Row().Style(s.Gap(20)).Children(func() {
					// Light macOS menu bar mock
					ui.Row().Style(
						s.Height(36),
						s.Padding(0, 16),
						s.Radius(8),
						s.Background(s.Hex("#EAEAEF")),
						s.Align(s.Center),
						s.Gap(10),
					).Children(func() {
						if bmp, err := ui.DecodeBitmap(trayTemplatePNG()); err == nil {
							ui.Image(bmp).Style(s.Size(18))
						}
						ui.Text("macOS Light Menu Bar (IconIsTemplate=true)").Style(s.FontSize(12), s.TextColor(s.Hex("#171717")))
					})
					// Dark tray color mock
					ui.Row().Style(
						s.Height(36),
						s.Padding(0, 16),
						s.Radius(8),
						s.Background(s.Hex("#1C1C1E")),
						s.Align(s.Center),
						s.Gap(10),
					).Children(func() {
						if bmp, err := ui.DecodeBitmap(trayColorPNG()); err == nil {
							ui.Image(bmp).Style(s.Size(18))
						}
						ui.Text("Windows / Dark Tray (tray-color.png)").Style(s.FontSize(12), s.TextColor(s.Hex("#F2F2F2")))
					})
				})
			})
		}, 760, 320)
		tt.SetScale(2)
		tt.Frame()
		saveVisualShotIfRequested(t, shotDir, "11-icon-contact-sheet.png", tt.Image())
		tt.Close()
	}
}
