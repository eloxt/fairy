package main

import (
	"image"
	"math"
	"testing"
	"time"

	s "github.com/egoist/mygo/style"
	"github.com/egoist/mygo/ui"

	"github.com/eloxt/fairy/desktop/model"
	"github.com/eloxt/fairy/shared/protocol"
)

func relLuminanceHex(hex string) float64 {
	c := s.Hex(hex)
	ch := func(v uint8) float64 {
		f := float64(v) / 255.0
		if f <= 0.03928 {
			return f / 12.92
		}
		return math.Pow((f+0.055)/1.055, 2.4)
	}
	return 0.2126*ch(c.R) + 0.7152*ch(c.G) + 0.0722*ch(c.B)
}

func contrastRatioColor(a, b s.Color) float64 {
	lum := func(c s.Color) float64 {
		ch := func(v uint8) float64 {
			f := float64(v) / 255.0
			if f <= 0.03928 {
				return f / 12.92
			}
			return math.Pow((f+0.055)/1.055, 2.4)
		}
		return 0.2126*ch(c.R) + 0.7152*ch(c.G) + 0.0722*ch(c.B)
	}
	l1 := lum(a)
	l2 := lum(b)
	if l1 < l2 {
		l1, l2 = l2, l1
	}
	return (l1 + 0.05) / (l2 + 0.05)
}

func imagePixelHash(img *image.RGBA) (opaqueCount int, brightCount int, sumR, sumG, sumB uint64) {
	b := img.Bounds()
	for y := b.Min.Y; y < b.Max.Y; y++ {
		for x := b.Min.X; x < b.Max.X; x++ {
			px := img.RGBAAt(x, y)
			if px.A > 20 {
				opaqueCount++
				sumR += uint64(px.R)
				sumG += uint64(px.G)
				sumB += uint64(px.B)
				if px.R > 220 && px.G > 220 && px.B > 220 {
					brightCount++
				}
			}
		}
	}
	return
}

func diffPixelCount(a, b *image.RGBA) int {
	ba := a.Bounds()
	bb := b.Bounds()
	if ba.Dx() != bb.Dx() || ba.Dy() != bb.Dy() {
		return -1
	}
	diff := 0
	for y := 0; y < ba.Dy(); y++ {
		for x := 0; x < ba.Dx(); x++ {
			pa := a.RGBAAt(ba.Min.X+x, ba.Min.Y+y)
			pb := b.RGBAAt(bb.Min.X+x, bb.Min.Y+y)
			dr := int(pa.R) - int(pb.R)
			dg := int(pa.G) - int(pb.G)
			db := int(pa.B) - int(pb.B)
			da := int(pa.A) - int(pb.A)
			if dr < 0 {
				dr = -dr
			}
			if dg < 0 {
				dg = -dg
			}
			if db < 0 {
				db = -db
			}
			if da < 0 {
				da = -da
			}
			if dr+dg+db+da > 12 {
				diff++
			}
		}
	}
	return diff
}

func TestBotAvatar3D_All14ShapesDistinctAndNonEmpty(t *testing.T) {
	ResetBotAvatar3DCache()
	if len(bot3DShapePresets) != 14 || len(protocol.ValidBotAvatarIcons) != 14 {
		t.Fatalf("expected 14 3D shapes, got presets=%d protocol=%d", len(bot3DShapePresets), len(protocol.ValidBotAvatarIcons))
	}

	rendered := make([]*image.RGBA, 0, len(bot3DShapePresets))
	for i, sh := range bot3DShapePresets {
		if sh.ID != protocol.ValidBotAvatarIcons[i] {
			t.Fatalf("shape order mismatch at %d: preset=%q protocol=%q", i, sh.ID, protocol.ValidBotAvatarIcons[i])
		}
		shapeID := sh.ID
		tt := ui.NewTester(func() {
			ui.Box().Style(s.Size(64), s.Background(s.Transparent)).Children(func() {
				renderBot3DStaticFixed(shapeID, "sky", 64)
			})
		}, 64, 64)
		tt.Frame()
		img := tt.Image()
		opaque, bright, _, _, _ := imagePixelHash(img)
		if opaque < 900 {
			t.Fatalf("shape %q rendered too few opaque pixels (%d)", shapeID, opaque)
		}
		if bright < 25 {
			t.Fatalf("shape %q missing high-contrast white dual pill eyes (bright=%d)", shapeID, bright)
		}
		// Corner pixel must remain clean white background (rim-free margin guard, zero blue body bleed)
		if corner := img.RGBAAt(1, 1); corner.R < 250 || corner.G < 250 || corner.B < 250 {
			t.Fatalf("shape %q corner pixel (1,1) should be clean rim-free margin, got %+v", shapeID, corner)
		}
		rendered = append(rendered, img)
	}

	// Pairwise distinctness check across all 14 shapes
	for i := 0; i < len(rendered); i++ {
		for j := i + 1; j < len(rendered); j++ {
			d := diffPixelCount(rendered[i], rendered[j])
			if d < 40 {
				t.Fatalf("shapes %q and %q are too similar (diff pixels=%d)", bot3DShapePresets[i].ID, bot3DShapePresets[j].ID, d)
			}
		}
	}
}

func TestBotAvatar3D_11ColorsDualModeAndGraphiteFlip(t *testing.T) {
	if len(bot3DPalette) != 11 {
		t.Fatalf("expected 11 3D colors, got %d", len(bot3DPalette))
	}
	wantPalette := map[string]struct {
		lightFront, lightEye string
		darkFront, darkEye   string
	}{
		"graphite": {"#000000", "#FFFFFF", "#FFFFFF", "#181818"},
		"caramel":  {"#A06B39", "#FFFFFF", "#A16B39", "#FFFFFF"},
		"coral":    {"#FB2B3E", "#FFFFFF", "#FC2C3E", "#FFFFFF"},
		"orange":   {"#FD690F", "#FFFFFF", "#F9670E", "#FFFFFF"},
		"amber":    {"#F59312", "#FFFFFF", "#F69412", "#FFFFFF"},
		"emerald":  {"#14C16F", "#FFFFFF", "#14C370", "#FFFFFF"},
		"teal":     {"#13B7A2", "#FFFFFF", "#13B8A3", "#FFFFFF"},
		"sky":      {"#1E86FC", "#FFFFFF", "#1884FC", "#FFFFFF"},
		"violet":   {"#8F59F9", "#FFFFFF", "#905AFB", "#FFFFFF"},
		"rose":     {"#F93498", "#FFFFFF", "#FB3499", "#FFFFFF"},
		"slate":    {"#959595", "#FFFFFF", "#959595", "#FFFFFF"},
	}

	for _, cID := range protocol.ValidBotAvatarColors {
		want, ok := wantPalette[cID]
		if !ok {
			t.Fatalf("missing expected palette entry for %q", cID)
		}
		lightMat := lookupBot3DMaterial(cID, false)
		darkMat := lookupBot3DMaterial(cID, true)
		if lightMat.FrontHex != want.lightFront || lightMat.EyeHex != want.lightEye {
			t.Fatalf("color %q Light mismatch: got (%s, %s) want (%s, %s)",
				cID, lightMat.FrontHex, lightMat.EyeHex, want.lightFront, want.lightEye)
		}
		if darkMat.FrontHex != want.darkFront || darkMat.EyeHex != want.darkEye {
			t.Fatalf("color %q Dark mismatch: got (%s, %s) want (%s, %s)",
				cID, darkMat.FrontHex, darkMat.EyeHex, want.darkFront, want.darkEye)
		}
		// Single source of truth: swatch hex & bot3DBodyColorForID MUST match avatar Front 1:1
		if got := bot3DSwatchColorHex(cID, false); got != want.lightFront {
			t.Fatalf("bot3DSwatchColorHex(%q, Light) = %s, want %s", cID, got, want.lightFront)
		}
		if got := bot3DSwatchColorHex(cID, true); got != want.darkFront {
			t.Fatalf("bot3DSwatchColorHex(%q, Dark) = %s, want %s", cID, got, want.darkFront)
		}
		gotBodyCol := bot3DBodyColorForID(cID)
		if lCol, dCol, isPair := gotBodyCol.Pair(); isPair {
			if lCol != lightMat.Front || dCol != darkMat.Front {
				t.Fatalf("bot3DBodyColorForID(%q) drifted from bot3DPalette: light=%+v dark=%+v", cID, lCol, dCol)
			}
		} else if gotBodyCol != lightMat.Front || gotBodyCol != darkMat.Front {
			t.Fatalf("bot3DBodyColorForID(%q) static color drifted from bot3DPalette: got=%+v light=%+v dark=%+v", cID, gotBodyCol, lightMat.Front, darkMat.Front)
		}
		if cID == "graphite" {
			crL := contrastRatioColor(lightMat.Front, lightMat.Eye)
			crD := contrastRatioColor(darkMat.Front, darkMat.Eye)
			if crL < 20.0 || crD < 17.0 {
				t.Fatalf("graphite pure black/white flip contrast out of range: Light=%.2f Dark=%.2f", crL, crD)
			}
		}
	}

	// Render graphite in Light and Dark mode and confirm pixels invert dramatically
	ResetBotAvatar3DCache()
	tt := ui.NewTester(func() {
		ui.Box().Style(s.Size(64), s.Background(s.Transparent)).Children(func() {
			renderBot3DStaticFixed("clover", "graphite", 64)
		})
	}, 64, 64)
	tt.SetDark(false)
	tt.Frame()
	lightImg := tt.Image()
	tt.SetDark(true)
	tt.Frame()
	darkImg := tt.Image()
	if diff := diffPixelCount(lightImg, darkImg); diff < 1200 {
		t.Fatalf("graphite Light vs Dark 3D flip produced insufficient visual delta: %d pixels", diff)
	}
}

func TestBotAvatar3D_Tier3SmallSizesZeroLiveShaderAndLRUHit(t *testing.T) {
	ResetBotAvatar3DCache()
	for _, sz := range []float32{16, 20, 22, 24} {
		size := sz
		tt := ui.NewTester(func() {
			ui.Row().Style(s.Gap(4)).Children(func() {
				renderBotAvatar("clover", "emerald", size, size)
				renderBotAvatar("clover", "emerald", size, size)
				renderBotAvatar("clover", "emerald", size, size)
			})
		}, 120, 40)
		tt.Frame()
		tt.Frame()
		if tt.Animating() {
			t.Fatalf("Tier 3 size %.0fpx must NEVER run animation loops", size)
		}
		if ut := tt.Untracked(); len(ut) > 0 {
			t.Fatalf("Tier 3 size %.0fpx Untracked reads: %v", size, ut)
		}
		if se := tt.StaticEffects(); len(se) > 0 {
			t.Fatalf("Tier 3 size %.0fpx StaticEffects: %v", size, se)
		}
	}
	if live := bot3DLiveShaderDraws.Load(); live != 0 {
		t.Fatalf("Tier 3 <=24px avatars MUST have 0 live shader draws, got %d", live)
	}
	if hits := bot3DCacheHits.Load(); hits < 8 {
		t.Fatalf("expected strong LRU cache reuse across identical <=24px avatars, got hits=%d misses=%d", hits, bot3DCacheMisses.Load())
	}
}

func TestBotAvatar3D_20SidebarBotsZeroIdleCPU_HoverSpring_FocusAndReduceMotion(t *testing.T) {
	ResetBotAvatar3DCache()
	focusSig := ui.NewSignal(true)
	gaze0 := newBotAvatarGazeHandle(84)

	scenes := []BotAvatarScene{
		AvatarSceneSidebarRow,
		AvatarSceneSidebarPinned,
		AvatarSceneSidebarCompact,
	}

	tt := ui.NewTester(func() {
		ui.Column().Style(s.Width(240), s.Gap(2)).Children(func() {
			for i := 0; i < 20; i++ {
				shape := bot3DShapePresets[i%len(bot3DShapePresets)].ID
				col := botColorPresets[i%len(botColorPresets)].ID
				botID := "bot-" + shape + "-" + col
				scene := scenes[i%len(scenes)]
				row := ui.Row().Style(s.Width(240), s.Height(48), s.Align(s.Center), s.Padding(4, 8))
				var gz *botAvatarGazeHandle
				if i == 0 {
					gz = gaze0
					gz.AttachHotzone(row)
				}
				row.Children(func() {
					renderBotAvatarLive(botAvatarLiveOpts{
						BotID:         botID,
						Scene:         scene,
						GetIcon:       func() string { return shape },
						GetColor:      func() string { return col },
						DipSize:       40,
						Gaze:          gz,
						MaxFPS:        30, // background sidebar cap; hover MUST upgrade to 60fps
						WindowFocused: focusSig,
					})
				})
			}
		})
	}, 260, 1000)

	// 1. Initial paint + 10s idle advance: all 20 idle sidebar bots MUST stay 100% still
	//    with 0 live shader draws, 0 RepaintAfter idle timers, and 0 continuous animation frames!
	tt.Frame()
	tt.Advance(10 * time.Second)
	tt.Frame()
	if live := bot3DLiveShaderDraws.Load(); live != 0 {
		t.Fatalf("20 idle sidebar bots MUST use static cache over 10s (0 live shader draws), got %d", live)
	}
	if timers := bot3DIdleTimersScheduled.Load(); timers != 0 {
		t.Fatalf("20 idle sidebar bots MUST schedule 0 RepaintAfter idle timers, got %d", timers)
	}
	if tt.Animating() {
		t.Fatalf("20 idle sidebar bots MUST NOT run continuous animation frames (0%% idle CPU)")
	}
	if ut := tt.Untracked(); len(ut) > 0 {
		t.Fatalf("unexpected Untracked reads: %v", ut)
	}
	if se := tt.StaticEffects(); len(se) > 0 {
		t.Fatalf("unexpected StaticEffects: %v", se)
	}

	// 2. Hover row 0 -> gaze engages live shader IMMEDIATELY on frame 1 at full 60fps (NOT capped to 30fps!)
	gaze0.setDirectTarget(true, 0.85, -0.45)
	tt.Frame()
	if bot3DLiveShaderDraws.Load() == 0 {
		t.Fatalf("expected hover gaze on row 0 to trigger live 3D shader immediately on frame 1")
	}
	if fps := bot3DLastAnimFPS.Load(); fps != 60 {
		t.Fatalf("sidebar hover gaze MUST upgrade to 60fps (not locked to 30fps), got %d", fps)
	}
	tt.Advance(80 * time.Millisecond)

	// 3. Leave row 0 -> critically damped spring returns smoothly within ~160-200ms and stops animation loop,
	//    scheduling ZERO idle blink/glance timers afterwards even over 10s!
	gaze0.setDirectTarget(false, 0, 0)
	tt.Advance(350 * time.Millisecond)
	tt.Frame()
	liveAfterSettle := bot3DLiveShaderDraws.Load()
	tt.Advance(10 * time.Second)
	tt.Frame()
	if bot3DLiveShaderDraws.Load() != liveAfterSettle {
		t.Fatalf("after hover leave settle, sidebar avatar must stay in static cache over 10s (delta=%d)", bot3DLiveShaderDraws.Load()-liveAfterSettle)
	}
	if timers := bot3DIdleTimersScheduled.Load(); timers != 0 {
		t.Fatalf("after hover leave settle, sidebar avatar must schedule 0 idle timers, got %d", timers)
	}
	if tt.Animating() {
		t.Fatalf("after hover leave settle, animation loop must stop completely")
	}

	// 4. Unfocused window gate: even while hovered, unfocused window emits 0 live shader draws
	focusSig.Set(false)
	gaze0.setDirectTarget(true, 0.9, 0.9)
	tt.Frame()
	liveUnfocused := bot3DLiveShaderDraws.Load()
	tt.Advance(200 * time.Millisecond)
	if bot3DLiveShaderDraws.Load() != liveUnfocused {
		t.Fatalf("unfocused window MUST emit 0 live shader draws, got delta=%d", bot3DLiveShaderDraws.Load()-liveUnfocused)
	}
	if tt.Animating() {
		t.Fatalf("unfocused window MUST NOT animate")
	}

	// 5. ReduceMotion gate: even when focused and hovered, emits 0 live shader draws & stays static
	focusSig.Set(true)
	tt.SetReduceMotion(true)
	tt.Frame()
	liveRM := bot3DLiveShaderDraws.Load()
	tt.Advance(200 * time.Millisecond)
	if bot3DLiveShaderDraws.Load() != liveRM {
		t.Fatalf("ReduceMotion MUST emit 0 live shader draws, got delta=%d", bot3DLiveShaderDraws.Load()-liveRM)
	}
	if tt.Animating() {
		t.Fatalf("ReduceMotion MUST NOT animate")
	}
}

func TestBotAvatar3D_CriticallyDampedSpringConvergence(t *testing.T) {
	pos, vel := float32(0), float32(0)
	// Hover track tau=85ms toward 1.0: monotonic (no overshoot > 1.001)
	for i := 0; i < 40; i++ {
		pos, vel = stepCritSpring(pos, vel, 1.0, 0.085, 1.0/60.0)
		if pos > 1.001 {
			t.Fatalf("critically damped spring overshot target 1.0: pos=%.4f", pos)
		}
	}
	if pos < 0.96 {
		t.Fatalf("expected hover spring to approach target within ~667ms, got pos=%.4f", pos)
	}
	// Leave return tau=110ms toward 0.0: monotonic (no undershoot < -0.001) and settles
	for i := 0; i < 60; i++ {
		pos, vel = stepCritSpring(pos, vel, 0.0, 0.110, 1.0/60.0)
		if pos < -0.001 {
			t.Fatalf("critically damped return spring undershot 0.0: pos=%.4f", pos)
		}
	}
	if !springSettled(pos, vel, 0.0) {
		t.Fatalf("expected return spring to settle cleanly, got pos=%.5f vel=%.5f", pos, vel)
	}
}

func TestBotAvatar3D_FSMPriority_V211Isolation_AndStoppedNoErrorShake(t *testing.T) {
	app := model.NewAppState(nil, nil, nil)
	app.SetDispatch(func(fn func()) { fn() })
	sh := NewShellUI(app)

	now := time.Now()
	botID := "bot-fsm-1"

	// 1. Default Idle
	if m, _ := ResolveBotAvatarMood(sh, botID, now, false); m != BotMoodIdle {
		t.Fatalf("expected Idle, got %v", m)
	}

	// 2. Feedback Completed (850ms)
	app.TriggerBotFeedback(botID, model.BotFeedbackCompleted)
	if m, _ := ResolveBotAvatarMood(sh, botID, time.Now(), false); m != BotMoodCompleted {
		t.Fatalf("expected Completed feedback mood, got %v", m)
	}
	// After expiry -> back to Idle
	if m, _ := ResolveBotAvatarMood(sh, botID, time.Now().Add(2*time.Second), false); m != BotMoodIdle {
		t.Fatalf("expected Idle after feedback expiry, got %v", m)
	}

	// 3. Feedback Error (1000ms) & ClearBotFeedback (as used by SSEEventStopped -> NO error shake!)
	app.TriggerBotFeedback(botID, model.BotFeedbackError)
	if m, _ := ResolveBotAvatarMood(sh, botID, time.Now(), false); m != BotMoodError {
		t.Fatalf("expected Error feedback mood, got %v", m)
	}
	app.ClearBotFeedback(botID)
	if m, _ := ResolveBotAvatarMood(sh, botID, time.Now(), false); m != BotMoodIdle {
		t.Fatalf("expected Idle after ClearBotFeedback (SSEEventStopped path), got %v", m)
	}

	// 4. Thinking (StreamingBotIDs) overrides Feedback
	app.TriggerBotFeedback(botID, model.BotFeedbackCompleted)
	app.StreamingBotIDs.Set(map[string]bool{botID: true})
	if m, _ := ResolveBotAvatarMood(sh, botID, time.Now(), false); m != BotMoodThinking {
		t.Fatalf("expected Thinking to override Feedback, got %v", m)
	}

	// 5. V2.11 AC #13 isolation: RecordToolStart/RecordToolEnd MUST NEVER mutate StatusText or ToolStatus
	run := &model.ActiveRunStream{
		BotID:           botID,
		RunID:           "run-iso",
		StatusText:      ui.NewSignal("思考中…"),
		ToolStatus:      ui.NewSignal(""),
		ActiveToolCalls: ui.NewSignal(0),
	}
	run.RecordToolStart("call-1", func(fn func()) { fn() })
	if run.ActiveToolCalls.Peek() != 1 {
		t.Fatalf("expected ActiveToolCalls=1, got %d", run.ActiveToolCalls.Peek())
	}
	if run.StatusText.Peek() != "思考中…" || run.ToolStatus.Peek() != "" {
		t.Fatalf("V2.11 AC #13 VIOLATION: RecordToolStart mutated Shimmer StatusText=%q ToolStatus=%q", run.StatusText.Peek(), run.ToolStatus.Peek())
	}
	run.RecordToolEnd("call-1", func(fn func()) { fn() })
	if run.ActiveToolCalls.Peek() != 0 {
		t.Fatalf("expected ActiveToolCalls=0 after tool end, got %d", run.ActiveToolCalls.Peek())
	}
	if run.StatusText.Peek() != "思考中…" || run.ToolStatus.Peek() != "" {
		t.Fatalf("V2.11 AC #13 VIOLATION: RecordToolEnd mutated Shimmer StatusText=%q ToolStatus=%q", run.StatusText.Peek(), run.ToolStatus.Peek())
	}

	// 6. WaitingUser overrides everything (Thinking + Feedback)
	app.SetBotWaitingUser(botID, true)
	if m, _ := ResolveBotAvatarMood(sh, botID, time.Now(), false); m != BotMoodWaitingUser {
		t.Fatalf("expected WaitingUser highest priority, got %v", m)
	}
	app.SetBotWaitingUser(botID, false)
	app.StreamingBotIDs.Set(map[string]bool{})
	app.ClearAllBotAvatarStates()
	if m, _ := ResolveBotAvatarMood(sh, botID, time.Now(), false); m != BotMoodIdle {
		t.Fatalf("expected Idle after ClearAllBotAvatarStates, got %v", m)
	}
}

func TestBotAvatar3D_ReduceMotion5StatesDistinctStaticPoses(t *testing.T) {
	ResetBotAvatar3DCache()
	moods := []BotAvatarMood{BotMoodIdle, BotMoodThinking, BotMoodWorking, BotMoodWaitingUser, BotMoodCompleted, BotMoodError}
	imgs := make([]*image.RGBA, len(moods))
	for i, m := range moods {
		moodVal := m
		tt := ui.NewTester(func() {
			renderBotAvatarLive(botAvatarLiveOpts{
				GetIcon:   func() string { return "clover" },
				GetColor:  func() string { return "sky" },
				DipSize:   64,
				ForceMood: &moodVal,
			})
		}, 64, 64)
		tt.SetReduceMotion(true)
		bot3DLiveShaderDraws.Store(0)
		tt.Frame()
		tt.Advance(150 * time.Millisecond)
		if tt.Animating() {
			t.Fatalf("ReduceMotion mood %v must not animate", moodVal)
		}
		if live := bot3DLiveShaderDraws.Load(); live != 0 {
			t.Fatalf("ReduceMotion mood %v must render purely from static LRU cache (0 live draws), got %d", moodVal, live)
		}
		imgs[i] = tt.Image()
	}
	// WaitingUser (+9° tilt), Thinking (squint), Completed (^ ^ smile), Error (half-lid) must be distinct from Idle
	for _, idx := range []int{1, 3, 4, 5} {
		if d := diffPixelCount(imgs[0], imgs[idx]); d < 15 {
			t.Fatalf("ReduceMotion static pose for mood %v not visually distinct from Idle (diff=%d)", moods[idx], d)
		}
	}
}

func TestBotAvatar3D_RandomNewBotPicker_NoGraphiteNoImmediateRepeat(t *testing.T) {
	prevShape, prevColor := "", ""
	shapes := make(map[string]bool)
	colors := make(map[string]bool)
	for i := 0; i < 40; i++ {
		sh, col := pickRandomBot3DAppearance()
		if !protocol.IsValidBotAvatarIcon(sh) {
			t.Fatalf("picked invalid 3D shape %q", sh)
		}
		if col == "graphite" {
			t.Fatalf("random New Bot picker must exclude graphite")
		}
		if sh == prevShape {
			t.Fatalf("random New Bot picker repeated shape immediately: %s", sh)
		}
		if col == prevColor {
			t.Fatalf("random New Bot picker repeated color immediately: %s", col)
		}
		shapes[sh] = true
		colors[col] = true
		prevShape, prevColor = sh, col
	}
	if len(shapes) < 5 || len(colors) < 5 {
		t.Fatalf("expected diverse random appearances across 40 picks, got %d shapes / %d colors", len(shapes), len(colors))
	}
}

func TestBotAvatar3D_P1_1_ReduceMotionTransientFeedbackAutoRevertsAfter600ms(t *testing.T) {
	for _, tc := range []struct {
		name string
		kind model.BotFeedbackKind
	}{
		{name: "Completed", kind: model.BotFeedbackCompleted},
		{name: "Error", kind: model.BotFeedbackError},
	} {
		t.Run(tc.name, func(t *testing.T) {
			ResetBotAvatar3DCache()
			app := model.NewAppState(nil, nil, nil)
			app.SetDispatch(func(fn func()) { fn() })
			sh := NewShellUI(app)
			botID := "bot-rm-fb"

			tt := ui.NewTester(func() {
				renderBotAvatarLive(botAvatarLiveOpts{
					Shell:    sh,
					BotID:    botID,
					GetIcon:  func() string { return "clover" },
					GetColor: func() string { return "sky" },
					DipSize:  64,
				})
			}, 64, 64)
			tt.SetReduceMotion(true)
			bot3DLiveShaderDraws.Store(0)
			tt.Frame()
			idleImg := tt.Image()

			// Trigger transient feedback pulse under ReduceMotion
			app.TriggerBotFeedback(botID, tc.kind)
			tt.Frame()
			fbImg := tt.Image()
			if tt.Animating() {
				t.Fatalf("ReduceMotion %s feedback must NOT run continuous AnimationFrame loop", tc.name)
			}
			if live := bot3DLiveShaderDraws.Load(); live != 0 {
				t.Fatalf("ReduceMotion %s feedback must use static cache (0 live draws), got %d", tc.name, live)
			}
			if d := diffPixelCount(idleImg, fbImg); d < 15 {
				t.Fatalf("ReduceMotion %s feedback must render distinct static pose from Idle (diff=%d)", tc.name, d)
			}

			// After 650ms (> 600ms V5.10 ReduceMotion feedback window), single RepaintAfter fires and reverts to Idle.
			tt.Advance(650 * time.Millisecond)
			tt.Frame()
			afterImg := tt.Image()
			if tt.Animating() {
				t.Fatalf("ReduceMotion %s feedback must remain 0 AnimationFrame after expiry", tc.name)
			}
			if live := bot3DLiveShaderDraws.Load(); live != 0 {
				t.Fatalf("ReduceMotion %s feedback after expiry must have 0 live draws, got %d", tc.name, live)
			}
			if d := diffPixelCount(idleImg, afterImg); d > 0 {
				t.Fatalf("P1-1 regression: ReduceMotion %s feedback did not revert to Idle after 600ms (diff=%d)", tc.name, d)
			}
		})
	}
}

func TestBotAvatar3D_P1_3_ApprovalProgressTriggersWorkingWithoutToolStatusPollution(t *testing.T) {
	app := model.NewAppState(nil, nil, nil)
	app.SetDispatch(func(fn func()) { fn() })
	sh := NewShellUI(app)
	botID := "bot-appr-work"

	// Active approval progress must trigger BotMoodWorking even with empty V2.11 ToolStatus.
	app.SetApprovalProgressLocal(protocol.ApprovalProgressEventData{
		BotID:      botID,
		MessageID:  "msg-ap-1",
		ApprovalID: "ap-exec-1",
		ToolName:   "shell_exec",
		Status:     "running",
	})
	if m, _ := ResolveBotAvatarMood(sh, botID, time.Now(), false); m != BotMoodWorking {
		t.Fatalf("P1-3 regression: expected BotMoodWorking during active ApprovalProgress, got %v", m)
	}
	// Sibling bot must stay unaffected.
	if m, _ := ResolveBotAvatarMood(sh, "other-bot", time.Now(), false); m != BotMoodIdle {
		t.Fatalf("expected sibling bot to stay Idle during approval progress, got %v", m)
	}
	// WaitingUser still outranks Working.
	app.SetBotWaitingUser(botID, true)
	if m, _ := ResolveBotAvatarMood(sh, botID, time.Now(), false); m != BotMoodWaitingUser {
		t.Fatalf("expected WaitingUser to outrank ApprovalProgress Working, got %v", m)
	}
	app.SetBotWaitingUser(botID, false)

	// Clearing approval progress returns cleanly to Idle.
	app.ClearApprovalProgressLocal("ap-exec-1")
	if m, _ := ResolveBotAvatarMood(sh, botID, time.Now(), false); m != BotMoodIdle {
		t.Fatalf("expected Idle after ClearApprovalProgressLocal, got %v", m)
	}
}

func TestBotAvatar3D_P1_4_StandaloneWindowHeroesRespectStandaloneFocusAndResetGaze(t *testing.T) {
	ResetBotAvatar3DCache()
	app := model.NewAppState(nil, nil, nil)
	app.SetDispatch(func(fn func()) { fn() })
	bot := protocol.BotDTO{ID: "bot-solo", Name: "Solo Bot", AvatarIcon: "clover", AvatarColor: "sky"}
	app.Bots.Set([]protocol.BotDTO{bot})
	app.StreamingBotIDs.Set(map[string]bool{bot.ID: true}) // Thinking mood -> wants 60fps when focused

	sh := NewShellUI(app)
	sh.WindowFocused.Set(true) // Main window focused!
	soloFocused := ui.NewSignal(false)

	bindings := mainWindowChatBindings(sh)
	bindings.InspectorOpen = ui.NewSignal(true)
	bindings.InspectorTab = ui.NewSignal(InspectorTabMemory)
	bindings.WindowFocused = soloFocused
	bindings.IsStandalone = true
	botIDMemo := ui.NewMemo(func() string { return bot.ID })
	inspWidth := ui.NewMemo(func() float32 { return 360 })

	tt := ui.NewTester(func() {
		ui.Row().Style(s.Width(900), s.Height(600)).Children(func() {
			ui.Box().Style(s.Width(540), s.Height(600)).Children(func() {
				renderChatTimeline(sh, bot, bindings)
			})
			renderInspectorForBot(sh, botIDMemo, bindings, inspWidth, false, false, ui.NewSignal(false))
		})
	}, 900, 600)

	// 1. Main window focused == true, standalone window focused == false -> ZERO live shader draws!
	bot3DLiveShaderDraws.Store(0)
	tt.Frame()
	tt.Advance(200 * time.Millisecond)
	if live := bot3DLiveShaderDraws.Load(); live != 0 {
		t.Fatalf("P1-4 regression: unfocused standalone window Heroes emitted %d live shader draws while main window was focused", live)
	}

	// 2. Flip: main window unfocused, standalone window focused -> standalone Heroes animate cleanly!
	sh.WindowFocused.Set(false)
	soloFocused.Set(true)
	tt.Frame()
	tt.Advance(120 * time.Millisecond)
	if live := bot3DLiveShaderDraws.Load(); live == 0 {
		t.Fatalf("P1-4 regression: focused standalone window Heroes did not animate when main window was unfocused")
	}

	// 3. P2-4: Gaze handle Reset() and focus loss return gaze target to (0, 0).
	gz := newBotAvatarGazeHandle(140)
	gz.setDirectTarget(true, 0.8, -0.6)
	gz.Reset()
	if h, hp, tx, ty := gz.snapshot(); h || hp || tx != 0 || ty != 0 {
		t.Fatalf("P2-4 regression: Reset() failed to clear gaze handle: hovered=%v hasPointer=%v tx=%.2f ty=%.2f", h, hp, tx, ty)
	}
}

func TestBotAvatar3D_P1_5_InspectorHero332pxPopoverZeroClippingSingleRow11Swatches(t *testing.T) {
	app := model.NewAppState(nil, nil, nil)
	app.SetDispatch(func(fn func()) { fn() })
	bot := protocol.BotDTO{ID: "bot-insp-w", Name: "Inspector Bot", AvatarIcon: "clover", AvatarColor: "sky"}
	app.Bots.Set([]protocol.BotDTO{bot})
	sh := NewShellUI(app)

	for _, inspW := range []float32{282, 320, 360} {
		w := inspW
		t.Run(
			"w="+string(rune('0'+int(w/100)))+string(rune('0'+int(w/10)%10))+string(rune('0'+int(w)%10)),
			func(t *testing.T) {
				widthSig := ui.NewSignal(w)
				widthMemo := ui.NewMemo(func() float32 { return widthSig.Get() })
				bindings := mainWindowChatBindings(sh)
				bindings.InspectorOpen.Set(true)
				bindings.InspectorTab.Set(InspectorTabMemory)
				botIDMemo := ui.NewMemo(func() string { return bot.ID })

				tt := ui.NewTester(func() {
					ui.Row().Style(s.Width(s.Fill), s.Height(s.Fill), s.Justify(s.End)).Children(func() {
						renderInspectorForBot(sh, botIDMemo, bindings, widthMemo, false, false, ui.NewSignal(false))
					})
				}, 900, 760)
				tt.Frame()

				if err := tt.Click("更换头像与颜色"); err != nil {
					t.Fatalf("width %.0f: open Hero 3D Popover: %v", w, err)
				}
				tt.Advance(180 * time.Millisecond)

				popRect, ok := tt.Find("选择头像与颜色")
				if !ok || popRect.W < 328 || popRect.W > 336 {
					t.Fatalf("width %.0f: expected 332px Hero Popover, got ok=%v rect=%+v", w, ok, popRect)
				}

				// Verify all 14 3D shapes fit in 2x7 grid inside the 332px Popover with zero clipping.
				shapeRows := make(map[int]int)
				for _, sp := range bot3DShapePresets {
					spName := sp.DisplayName()
					b, ok := tt.Find(tUIf("avatar.shape_a11y", spName))
					if !ok {
						t.Fatalf("width %.0f: missing 3D shape %q in Popover", w, spName)
					}
					if b.W <= 0 || b.H <= 0 || b.X < popRect.X-0.5 || b.X+b.W > popRect.X+popRect.W+0.5 {
						t.Fatalf("P1-5 clipping at inspector width %.0f: shape %q bounds %+v exceeds popover %+v", w, spName, b, popRect)
					}
					shapeRows[int(math.Round(float64(b.Y/16.0)))]++
				}
				if len(shapeRows) != 2 {
					t.Fatalf("width %.0f: expected 2 rows of 7 shapes in Popover, got %d (row counts=%v)", w, len(shapeRows), shapeRows)
				}

				// Verify all 11 color swatches fit in a single row inside the 332px Popover with zero clipping.
				ys := make(map[int]int)
				for _, cp := range botColorPresets {
					cpName := cp.DisplayName()
					b, ok := tt.Find(tUIf("avatar.color_a11y", cpName))
					if !ok {
						t.Fatalf("width %.0f: missing color swatch %q", w, cpName)
					}
					if b.W <= 0 || b.H <= 0 {
						t.Fatalf("width %.0f: swatch %q has invalid bounds %+v", w, cpName, b)
					}
					if b.X < popRect.X-0.5 || b.X+b.W > popRect.X+popRect.W+0.5 {
						t.Fatalf("P1-5 clipping at width %.0f: swatch %q bounds %+v exceeds popover %+v", w, cpName, b, popRect)
					}
					rowKey := int(math.Round(float64(b.Y / 8.0)))
					ys[rowKey]++
				}
				if len(ys) != 1 {
					t.Fatalf("P1-5 at width %.0f: expected 1 swatch row in 332px Popover, got %d (row counts=%v)", w, len(ys), ys)
				}
			},
		)
	}
}

func TestBotAvatar3D_P1_6_And_P2_8_Default260pxSidebar3PinnedBotsFitAndUnreadVisibleWhileStreaming(t *testing.T) {
	ResetBotAvatar3DCache()
	app := model.NewAppState(nil, nil, nil)
	app.SetDispatch(func(fn func()) { fn() })
	bots := []protocol.BotDTO{
		{ID: "p-1", Name: "Pin One", AvatarIcon: "clover", AvatarColor: "sky", IsPinned: true, PinnedOrder: 0, UnreadCount: 3},
		{ID: "p-2", Name: "Pin Two", AvatarIcon: "flower", AvatarColor: "emerald", IsPinned: true, PinnedOrder: 1},
		{ID: "p-3", Name: "Pin Three", AvatarIcon: "gem", AvatarColor: "violet", IsPinned: true, PinnedOrder: 2},
		{ID: "r-1", Name: "Reg Streaming", AvatarIcon: "heart", AvatarColor: "rose", UnreadCount: 2},
	}
	app.Bots.Set(bots)
	app.SelectedBotID.Set("p-2")
	// Mark p-1 and r-1 as actively streaming AND having unread messages -> P2-8 must keep unread dots visible!
	app.StreamingBotIDs.Set(map[string]bool{"p-1": true, "r-1": true})

	sh := NewShellUI(app)
	sh.App.SidebarWidth.Set(260)
	tt := ui.NewTester(func() {
		renderSidebar(sh)
	}, 260, 720)
	tt.Frame()

	// Verify V6.2 pinnedGridLayout at default 260px (>=248px) returns cols=3, boxSize=54 (and <248px returns cols=2, boxSize=58).
	cols, iconSz := pinnedGridLayout(260, 3)
	if cols != 3 || iconSz != 54 {
		t.Fatalf("expected pinnedGridLayout(260, 3) = (3, 54), got (%d, %.0f)", cols, iconSz)
	}
	if c2, sz2 := pinnedGridLayout(240, 3); c2 != 2 || sz2 != 58 {
		t.Fatalf("expected pinnedGridLayout(240, 3) = (2, 58), got (%d, %.0f)", c2, sz2)
	}

	// Verify pinned tile renders cleanly within 260px sidebar.
	tb, ok := tt.Find("置顶助手 Pin One")
	if !ok {
		t.Fatalf("expected pinned tile '置顶助手 Pin One'")
	}
	if tb.W <= 0 || tb.W > 92.5 {
		t.Fatalf("unexpected pinned tile width at 260px: %+v", tb)
	}

	// P1-6: Verify reactive GetDipSize binds the 3D avatar box strictly to pinnedGridLayout boxSize (48px at 260px, 52px at 220px).
	sidebarW := ui.NewSignal(float32(260))
	var avatarEl ui.Element
	var containerEl ui.Element
	ttPin := ui.NewTester(func() {
		containerEl = ui.Box().Style(
			s.Align(s.Center),
			s.Justify(s.Center),
			s.Dynamic(func() s.Attr {
				_, sz := pinnedGridLayout(sidebarW.Get(), 3)
				return s.Size(sz)
			}),
		)
		containerEl.Children(func() {
			avatarEl = renderBotAvatarLive(botAvatarLiveOpts{
				Shell:    sh,
				BotID:    "p-2",
				GetIcon:  func() string { return "flower" },
				GetColor: func() string { return "emerald" },
				DipSize:  52,
				GetDipSize: func() float32 {
					_, sz := pinnedGridLayout(sidebarW.Get(), 3)
					return sz
				},
				MaxFPS: 30,
			})
		})
	}, 80, 80)
	ttPin.Frame()
	cb := containerEl.Bounds()
	ab := avatarEl.Bounds()
	if ab.W > cb.W+0.5 || ab.H > cb.H+0.5 || math.Abs(float64(ab.W-54)) > 0.5 {
		t.Fatalf("P1-6 regression at 260px: expected 54x54 avatar fitting container %.1fx%.1f, got %.1fx%.1f", cb.W, cb.H, ab.W, ab.H)
	}
	sidebarW.Set(220)
	ttPin.Frame()
	cb2 := containerEl.Bounds()
	ab2 := avatarEl.Bounds()
	if math.Abs(float64(ab2.W-58)) > 0.5 || ab2.W > cb2.W+0.5 {
		t.Fatalf("P1-6 regression at 220px: expected 58x58 avatar fitting container %.1fx%.1f, got %.1fx%.1f", cb2.W, cb2.H, ab2.W, ab2.H)
	}

	// P2-8: Streaming bots with UnreadCount > 0 MUST still display their unread dot ("未读")!
	if _, ok := tt.Find("未读"); !ok {
		t.Fatalf("P2-8 regression: expected visible unread dot ('未读') for streaming bot with UnreadCount > 0")
	}
}

// --- V2.17.1 Regression Suites (5 Real-World Fixes) ---

func TestBotAvatar3D_V2171_SnappyGazeFirstFrameExpFollowAndReturn(t *testing.T) {
	// 1. 1st-order exponential follower (tau = 20ms): snappy, monotonic, zero overshoot
	pos := float32(0)
	pos1 := stepExpFollow(pos, 1.0, 0.020, 1.0/60.0)
	if pos1 < 0.50 || pos1 > 0.65 {
		t.Fatalf("expected 1st-frame (16.7ms) tau=20ms exp follow in [0.50, 0.65], got %.4f", pos1)
	}
	pos = pos1
	for i := 0; i < 2; i++ {
		pos = stepExpFollow(pos, 1.0, 0.020, 1.0/60.0)
		if pos > 1.0 {
			t.Fatalf("1st-order exp follow overshot 1.0: %.4f", pos)
		}
	}
	if pos < 0.90 {
		t.Fatalf("expected tau=20ms exp follow to exceed 90%% within 50ms (3 frames), got %.4f", pos)
	}

	// 2. Critically damped leave return (tau = 32ms): smooth 160-200ms return, zero undershoot
	rPos, rVel := float32(1.0), float32(0)
	var posAt160, posAt200 float32
	for frame := 1; frame <= 20; frame++ {
		rPos, rVel = stepCritSpring(rPos, rVel, 0.0, 0.032, 1.0/60.0)
		if rPos < -0.001 {
			t.Fatalf("leave return spring undershot 0 at frame %d: %.5f", frame, rPos)
		}
		if frame == 10 { // ~167ms
			posAt160 = rPos
		}
		if frame == 12 { // 200ms
			posAt200 = rPos
		}
	}
	if posAt160 > 0.05 {
		t.Fatalf("expected >=95%% leave return by ~167ms, residual=%.4f", posAt160)
	}
	if posAt200 > 0.02 {
		t.Fatalf("expected >=98%% leave return by 200ms, residual=%.4f", posAt200)
	}
	if !springSettled(rPos, rVel, 0.0) {
		t.Fatalf("expected leave return to settle completely within 333ms, got pos=%.5f vel=%.5f", rPos, rVel)
	}

	// 3. Headless wake first-frame pixel check: waking from static cache MUST move immediately on frame 1 (no dt=0 waste)
	ResetBotAvatar3DCache()
	gz := newBotAvatarGazeHandle(84)
	tt := ui.NewTester(func() {
		ui.Box().Style(s.Size(64), s.Background(s.Hex("#FFFFFF"))).Children(func() {
			renderBotAvatarLive(botAvatarLiveOpts{
				BotID:    "bot-wake-f1",
				Scene:    AvatarSceneSidebarRow,
				GetIcon:  func() string { return "square" },
				GetColor: func() string { return "sky" },
				DipSize:  64,
				Gaze:     gz,
				MaxFPS:   30, // sidebar cap; hover MUST upgrade to 60fps
			})
		})
	}, 64, 64)
	tt.Frame()
	restImg := tt.Image()

	// Trigger hover gaze and render ONLY ONE frame (zero Advance!)
	gz.setDirectTarget(true, 0.95, 0.0)
	tt.Frame()
	frame1Img := tt.Image()
	if diff := diffPixelCount(restImg, frame1Img); diff < 80 {
		t.Fatalf("wake first-frame dt=0 regression: expected immediate gaze movement on frame 1 (>=80 diff pixels), got %d", diff)
	}
	if fps := bot3DLastAnimFPS.Load(); fps != 60 {
		t.Fatalf("expected sidebar hover frame rate to upgrade to 60fps, got %d", fps)
	}
}

func TestBotAvatar3D_V2171_SidebarIdleZeroTimersAfterMoodReturnAndPreviewBlinkPolicy(t *testing.T) {
	// Scene policy check
	for _, stillScene := range []BotAvatarScene{
		AvatarSceneSidebarRow,
		AvatarSceneSidebarPinned,
		AvatarSceneSidebarCompact,
		AvatarSceneInspectorHero,
		AvatarSceneGeneric,
	} {
		if allowBotAvatarIdleBlink(stillScene) {
			t.Fatalf("scene %v MUST disable Idle blink timers", stillScene)
		}
	}
	for _, blinkScene := range []BotAvatarScene{AvatarSceneModal, AvatarSceneChatEmpty} {
		if !allowBotAvatarIdleBlink(blinkScene) {
			t.Fatalf("companion preview scene %v MUST allow restrained Idle blink", blinkScene)
		}
	}

	// Sidebar bot transitioning WaitingUser -> Idle MUST clear timers and emit 0 RepaintAfter over 10s
	ResetBotAvatar3DCache()
	app := model.NewAppState(nil, nil, nil)
	app.SetDispatch(func(fn func()) { fn() })
	sh := NewShellUI(app)
	botID := "bot-sidebar-still"

	tt := ui.NewTester(func() {
		renderBotAvatarLive(botAvatarLiveOpts{
			Shell:    sh,
			BotID:    botID,
			Scene:    AvatarSceneSidebarRow,
			GetIcon:  func() string { return "clover" },
			GetColor: func() string { return "emerald" },
			DipSize:  40,
			MaxFPS:   30,
		})
	}, 48, 48)

	// Start in WaitingUser (which schedules its gentle 4.5s active blink)
	app.SetBotWaitingUser(botID, true)
	tt.Frame()
	tt.Advance(400 * time.Millisecond)

	// Return to Idle -> tilt settles back to 0, then MUST stay 100% still with 0 Idle timers over 10s!
	app.SetBotWaitingUser(botID, false)
	tt.Frame()
	tt.Advance(800 * time.Millisecond)
	tt.Frame()
	bot3DIdleTimersScheduled.Store(0)
	liveAfterIdle := bot3DLiveShaderDraws.Load()

	tt.Advance(10 * time.Second)
	tt.Frame()
	if timers := bot3DIdleTimersScheduled.Load(); timers != 0 {
		t.Fatalf("sidebar bot returning from WaitingUser to Idle scheduled %d idle timers (want 0)", timers)
	}
	if delta := bot3DLiveShaderDraws.Load() - liveAfterIdle; delta != 0 {
		t.Fatalf("sidebar bot in Idle after WaitingUser emitted %d live shader draws over 10s (want 0)", delta)
	}
	if tt.Animating() {
		t.Fatalf("sidebar bot in Idle must not animate")
	}

	// Contrast: Modal 96px preview DOES schedule restrained Idle blink timers
	ResetBotAvatar3DCache()
	ttModal := ui.NewTester(func() {
		renderBotAvatarLive(botAvatarLiveOpts{
			Scene:    AvatarSceneModal,
			GetIcon:  func() string { return "clover" },
			GetColor: func() string { return "sky" },
			DipSize:  96,
			MaxFPS:   60,
		})
	}, 96, 96)
	ttModal.Frame()
	if timers := bot3DIdleTimersScheduled.Load(); timers == 0 {
		t.Fatalf("expected New Bot 96px modal preview to schedule restrained Idle blink timer")
	}
}

func absInt(v int) int {
	if v < 0 {
		return -v
	}
	return v
}

func colorClose(px, target s.Color, tol int) bool {
	return absInt(int(px.R)-int(target.R)) <= tol &&
		absInt(int(px.G)-int(target.G)) <= tol &&
		absInt(int(px.B)-int(target.B)) <= tol
}

func TestBotAvatar3D_V2171_FlatSolidFillAndTrue3DPerspectiveMorphing(t *testing.T) {
	// 1. Flat solid fill check: interior non-eye, non-AA body pixels MUST be 100% uniform FrontCol (tol <= 1),
	//    with ZERO Half-Lambert gradient, ZERO highlight, and ZERO dark RimCol side wall — both at rest and rotated!
	testCases := []struct {
		name  string
		shape string
		color string
		dark  bool
		gx    float32
		gy    float32
	}{
		{"rest_clover_sky_light", "clover", "sky", false, 0, 0},
		{"rest_square_coral_light", "square", "coral", false, 0, 0},
		{"rest_blob_emerald_dark", "blob", "emerald", true, 0, 0},
		{"rest_clover_graphite_dark", "clover", "graphite", true, 0, 0},
		{"rot_right_square_sky_light", "square", "sky", false, 1.0, 0},
		{"rot_diag_clover_violet_light", "clover", "violet", false, 0.85, 0.75},
	}

	for _, tc := range testCases {
		t.Run(tc.name, func(t *testing.T) {
			ResetBotAvatar3DCache()
			mat := lookupBot3DMaterial(tc.color, tc.dark)
			bg := s.Hex("#FFFFFF")
			if tc.dark {
				bg = s.Hex("#141414")
			}
			tt := ui.NewTester(func() {
				box := ui.Box().Style(s.Size(64), s.Background(bg))
				box.Draw(func(p *ui.Painter, r ui.Rect) {
					pose := defaultBot3DPose(tc.shape, tc.color, tc.dark, 64, 64)
					pose.GazeX = tc.gx
					pose.GazeY = tc.gy
					pose.YawDeg = tc.gx * 20.0
					pose.PitchDeg = -tc.gy * 20.0
					pose.DynRollDeg = tc.gx * 4.0
					vals := botAvatar3DShader.NewValues()
					drawBot3DLive(p, r, vals, pose)
				})
			}, 64, 64)
			tt.SetScale(2)
			tt.SetDark(tc.dark)
			tt.Frame()
			img := tt.Image()
			b := img.Bounds()

			isBg := func(x, y int) bool {
				px := img.RGBAAt(x, y)
				return colorClose(s.RGBA(px.R, px.G, px.B, 1), bg, 4)
			}
			isEye := func(x, y int) bool {
				px := img.RGBAAt(x, y)
				return colorClose(s.RGBA(px.R, px.G, px.B, 1), mat.Eye, 18)
			}

			// Erode by 3px from background and eye edges to isolate pure interior body pixels.
			interiorCount := 0
			maxDelta := 0
			for y := b.Min.Y + 3; y < b.Max.Y-3; y++ {
				for x := b.Min.X + 3; x < b.Max.X-3; x++ {
					// Check 7x7 neighborhood has zero bg and zero eye pixels -> strictly interior body
					pureInterior := true
					for dy := -3; dy <= 3 && pureInterior; dy++ {
						for dx := -3; dx <= 3; dx++ {
							if isBg(x+dx, y+dy) || isEye(x+dx, y+dy) {
								pureInterior = false
								break
							}
						}
					}
					if !pureInterior {
						continue
					}
					interiorCount++
					px := img.RGBAAt(x, y)
					dr := absInt(int(px.R) - int(mat.Front.R))
					dg := absInt(int(px.G) - int(mat.Front.G))
					db := absInt(int(px.B) - int(mat.Front.B))
					d := dr
					if dg > d {
						d = dg
					}
					if db > d {
						d = db
					}
					if d > maxDelta {
						maxDelta = d
					}
				}
			}
			if interiorCount < 2000 {
				t.Fatalf("expected >=2000 pure interior body pixels at @2x, got %d", interiorCount)
			}
			if maxDelta > 1 {
				t.Fatalf("body interior is NOT 100%% flat solid fill: max channel delta from %s = %d (want <=1, zero shading/rim)", mat.FrontHex, maxDelta)
			}
		})
	}

	// 2. True 3D perspective trapezoidal morphing + eye X/Y shift & near/far foreshortening check:
	//    Render symmetric 'hex' on dark backdrop so white eye pixels are 100% unambiguous from background.
	perspBg := s.Hex("#141414")
	renderPose := func(gx, gy float32) *image.RGBA {
		tt := ui.NewTester(func() {
			box := ui.Box().Style(s.Size(96), s.Background(perspBg))
			box.Draw(func(p *ui.Painter, r ui.Rect) {
				pose := defaultBot3DPose("hex", "sky", false, 96, 96)
				pose.GazeX = gx
				pose.GazeY = gy
				pose.YawDeg = gx * 20.0
				pose.PitchDeg = -gy * 20.0
				pose.DynRollDeg = 0 // isolate pure perspective warp & eye projection
				vals := botAvatar3DShader.NewValues()
				drawBot3DLive(p, r, vals, pose)
			})
		}, 96, 96)
		tt.SetScale(2)
		tt.Frame()
		return tt.Image()
	}

	imgRest := renderPose(0, 0)
	imgRight := renderPose(1.0, 0)
	imgDown := renderPose(0, 1.0)

	// Measure vertical silhouette span on near (left) column vs far (right) column when looking right (yaw=+20°).
	measureColSpan := func(img *image.RGBA, colX int) int {
		b := img.Bounds()
		minY, maxY := b.Max.Y, b.Min.Y-1
		for y := b.Min.Y; y < b.Max.Y; y++ {
			px := img.RGBAAt(colX, y)
			if !colorClose(s.RGBA(px.R, px.G, px.B, 1), perspBg, 10) {
				if y < minY {
					minY = y
				}
				if y > maxY {
					maxY = y
				}
			}
		}
		if maxY < minY {
			return 0
		}
		return maxY - minY + 1
	}
	cx := imgRight.Bounds().Dx() / 2
	nearSpan := measureColSpan(imgRight, cx-44)
	farSpan := measureColSpan(imgRight, cx+44)
	if nearSpan <= farSpan+4 {
		t.Fatalf("expected true 3D perspective trapezoidal foreshortening (near left span > far right span + 4px), got near=%d far=%d", nearSpan, farSpan)
	}

	// Measure eye centroid & widths unambiguously (only eye pixels are pure white on #141414 backdrop).
	measureEyes := func(img *image.RGBA) (eyeCX, eyeCY float64, leftEyeW, rightEyeW int) {
		b := img.Bounds()
		var sumX, sumY float64
		count := 0
		eyeCols := make(map[int]bool)
		for y := b.Min.Y; y < b.Max.Y; y++ {
			for x := b.Min.X; x < b.Max.X; x++ {
				px := img.RGBAAt(x, y)
				if px.R > 235 && px.G > 235 && px.B > 235 {
					sumX += float64(x) + 0.5
					sumY += float64(y) + 0.5
					count++
					eyeCols[x] = true
				}
			}
		}
		if count == 0 {
			return 0, 0, 0, 0
		}
		eyeCX = sumX / float64(count)
		eyeCY = sumY / float64(count)
		lMin, lMax := b.Max.X, b.Min.X
		rMin, rMax := b.Max.X, b.Min.X
		for x := range eyeCols {
			if float64(x) < eyeCX {
				if x < lMin {
					lMin = x
				}
				if x > lMax {
					lMax = x
				}
			} else {
				if x < rMin {
					rMin = x
				}
				if x > rMax {
					rMax = x
				}
			}
		}
		return eyeCX, eyeCY, lMax - lMin + 1, rMax - rMin + 1
	}

	restEX, restEY, _, _ := measureEyes(imgRest)
	rightEX, _, nearEW, farEW := measureEyes(imgRight)
	_, downEY, _, _ := measureEyes(imgDown)

	if rightEX-restEX < 6.5 {
		t.Fatalf("expected rightward gaze eye shift >= 6.5px at @2x, got rest=%.1f right=%.1f", restEX, rightEX)
	}
	if downEY-restEY < 8.0 {
		t.Fatalf("expected downward gaze eye shift >= 8.0px at @2x, got rest=%.1f down=%.1f", restEY, downEY)
	}
	if nearEW <= farEW {
		t.Fatalf("expected near (left) eye wider than far (right) eye when looking right, got near=%dpx far=%dpx", nearEW, farEW)
	}
}

// measureSilhouetteCenter computes both bounding-box center and pixel-mass centroid (in pixel coords)
// of all pixels inside cropRect whose color differs from bgColor.
func measureSilhouetteCenter(img *image.RGBA, crop image.Rectangle, bg s.Color) (bboxCX, bboxCY, massCX, massCY float64, clipped bool, count int) {
	b := crop.Intersect(img.Bounds())
	minX, maxX := b.Max.X, b.Min.X-1
	minY, maxY := b.Max.Y, b.Min.Y-1
	var sumX, sumY float64
	for y := b.Min.Y; y < b.Max.Y; y++ {
		for x := b.Min.X; x < b.Max.X; x++ {
			px := img.RGBAAt(x, y)
			if !colorClose(s.RGBA(px.R, px.G, px.B, 1), bg, 12) {
				if x < minX {
					minX = x
				}
				if x > maxX {
					maxX = x
				}
				if y < minY {
					minY = y
				}
				if y > maxY {
					maxY = y
				}
				sumX += float64(x) + 0.5
				sumY += float64(y) + 0.5
				count++
			}
		}
	}
	if count == 0 {
		return 0, 0, 0, 0, false, 0
	}
	bboxCX = (float64(minX) + float64(maxX) + 1.0) * 0.5
	bboxCY = (float64(minY) + float64(maxY) + 1.0) * 0.5
	massCX = sumX / float64(count)
	massCY = sumY / float64(count)
	clipped = minX <= b.Min.X || maxX >= b.Max.X-1 || minY <= b.Min.Y || maxY >= b.Max.Y-1
	return
}

func TestBotAvatar3D_V2171_All14ShapesAndRealHeroContainersStrictCentering(t *testing.T) {
	bg := s.Hex("#FFFFFF")

	// 1. All 14 shapes standalone at 64x64 @1x and @2x: bounding-box center MUST be within <= 0.5px DIP!
	//    Symmetric shapes MUST also have pixel-mass centroid within <= 0.5px DIP!
	symmetricShapes := map[string]bool{
		"blob": true, "square": true, "sparkle": true, "clover": true,
		"flower": true, "tablet": true, "star": true, "hex": true, "gem": true,
	}
	for _, scale := range []float32{1, 2} {
		for _, sh := range bot3DShapePresets {
			ResetBotAvatar3DCache()
			shapeID := sh.ID
			tt := ui.NewTester(func() {
				ui.Box().Style(s.Size(64), s.Background(bg)).Children(func() {
					renderBot3DStaticFixed(shapeID, "sky", 64)
				})
			}, 64, 64)
			tt.SetScale(scale)
			tt.Frame()
			img := tt.Image()
			crop := img.Bounds()
			boxCX := float64(crop.Min.X+crop.Max.X) * 0.5
			boxCY := float64(crop.Min.Y+crop.Max.Y) * 0.5
			bboxCX, bboxCY, massCX, massCY, clipped, count := measureSilhouetteCenter(img, crop, bg)
			if count == 0 {
				t.Fatalf("shape %q @%.0fx rendered 0 pixels", shapeID, scale)
			}
			if clipped {
				t.Fatalf("shape %q @%.0fx clipped against 64x64 container edge", shapeID, scale)
			}
			dxDip := (bboxCX - boxCX) / float64(scale)
			dyDip := (bboxCY - boxCY) / float64(scale)
			mdxDip := (massCX - boxCX) / float64(scale)
			mdyDip := (massCY - boxCY) / float64(scale)
			t.Logf("shape %-8s @%.0fx: bbox Δ=(%+.2f, %+.2f)dip mass Δ=(%+.2f, %+.2f)dip", shapeID, scale, dxDip, dyDip, mdxDip, mdyDip)
			if math.Abs(dxDip) > 0.5 || math.Abs(dyDip) > 0.5 {
				t.Errorf("shape %q @%.0fx bbox center off by (%+.2fdip, %+.2fdip) > 0.5px", shapeID, scale, dxDip, dyDip)
			}
			if symmetricShapes[shapeID] {
				if math.Abs(mdxDip) > 0.5 || math.Abs(mdyDip) > 0.5 {
					t.Errorf("symmetric shape %q @%.0fx pixel centroid off by (%+.2fdip, %+.2fdip) > 0.5px", shapeID, scale, mdxDip, mdyDip)
				}
			}
		}
	}

	// 2. Real production Inspector 64x64 clickable Hero button (@1x and @2x) across symmetric shapes:
	//    Verify the rendered avatar silhouette inside "更换头像与颜色" has |Δx| <= 0.5px & |Δy| <= 0.5px!
	for _, scale := range []float32{1, 2} {
		for _, shapeID := range []string{"clover", "blob", "square", "hex"} {
			ResetBotAvatar3DCache()
			app := model.NewAppState(nil, nil, nil)
			app.SetDispatch(func(fn func()) { fn() })
			bot := protocol.BotDTO{ID: "bot-center", Name: "Center Bot", AvatarIcon: shapeID, AvatarColor: "sky"}
			app.Bots.Set([]protocol.BotDTO{bot})
			sh := NewShellUI(app)
			bindings := mainWindowChatBindings(sh)
			bindings.InspectorOpen.Set(true)
			bindings.InspectorTab.Set(InspectorTabMemory)
			botIDMemo := ui.NewMemo(func() string { return bot.ID })
			inspW := ui.NewMemo(func() float32 { return 340 })

			tt := ui.NewTester(func() {
				ui.Row().Style(s.Width(s.Fill), s.Height(s.Fill), s.Background(bg)).Children(func() {
					renderInspectorForBot(sh, botIDMemo, bindings, inspW, false, false, ui.NewSignal(false))
				})
			}, 360, 420)
			tt.SetScale(scale)
			tt.SetReduceMotion(true) // skip enter scale/rotate animation to measure true resting pose
			tt.Frame()

			btnRect, ok := tt.Find("更换头像与颜色")
			if !ok {
				t.Fatalf("Inspector Hero button '更换头像与颜色' not found")
			}
			img := tt.Image()
			// Convert button rect to physical pixels and sample inner background color from corner inside border
			sc := float64(scale)
			crop := image.Rect(
				int(math.Round(float64(btnRect.X)*sc)),
				int(math.Round(float64(btnRect.Y)*sc)),
				int(math.Round(float64(btnRect.X+btnRect.W)*sc)),
				int(math.Round(float64(btnRect.Y+btnRect.H)*sc)),
			)
			cornerPx := img.RGBAAt(crop.Min.X+int(2*sc), crop.Min.Y+int(2*sc))
			inspBg := s.RGBA(cornerPx.R, cornerPx.G, cornerPx.B, 1)
			boxCX := (float64(btnRect.X) + float64(btnRect.W)*0.5) * sc
			boxCY := (float64(btnRect.Y) + float64(btnRect.H)*0.5) * sc
			bboxCX, bboxCY, massCX, massCY, clipped, count := measureSilhouetteCenter(img, crop, inspBg)
			if count < 200 {
				t.Fatalf("Inspector Hero %q @%.0fx rendered too few pixels (%d)", shapeID, scale, count)
			}
			if clipped {
				t.Fatalf("Inspector Hero %q @%.0fx clipped against clickable button bounds %+v", shapeID, scale, btnRect)
			}
			dx := math.Abs(massCX-boxCX) / sc
			dy := math.Abs(massCY-boxCY) / sc
			bdx := math.Abs(bboxCX-boxCX) / sc
			bdy := math.Abs(bboxCY-boxCY) / sc
			t.Logf("Inspector Hero %-6s @%.0fx btn=%.0fx%.0f: centroid Δ=(%.2f, %.2f)px bbox Δ=(%.2f, %.2f)px",
				shapeID, scale, btnRect.W, btnRect.H, dx, dy, bdx, bdy)
			if dx > 0.5 || dy > 0.5 || bdx > 0.5 || bdy > 0.5 {
				t.Fatalf("Inspector Hero %q @%.0fx centering violation: centroid Δ=(%.2f, %.2f)px bbox Δ=(%.2f, %.2f)px > 0.5px",
					shapeID, scale, dx, dy, bdx, bdy)
			}
		}
	}

	// 3. Real production Chat Empty 64x64 Hero (@2x): verify centered within chat empty canvas (<=0.5px)
	for _, shapeID := range []string{"clover", "blob"} {
		ResetBotAvatar3DCache()
		app := model.NewAppState(nil, nil, nil)
		app.SetDispatch(func(fn func()) { fn() })
		bot := protocol.BotDTO{ID: "bot-empty-c", Name: "Empty Hero", AvatarIcon: shapeID, AvatarColor: "sky"}
		app.Bots.Set([]protocol.BotDTO{bot})
		sh := NewShellUI(app)
		bindings := mainWindowChatBindings(sh)

		tt := ui.NewTester(func() {
			ui.Box().Style(s.Width(400), s.Height(400), s.Background(bg)).Children(func() {
				renderChatTimeline(sh, bot, bindings)
			})
		}, 400, 400)
		tt.SetScale(2)
		tt.SetReduceMotion(true)
		tt.Frame()
		img := tt.Image()

		// Find exact sky-blue avatar pixels in the empty chat area and verify horizontal centering at X=200dip (400px @2x).
		matSky := lookupBot3DMaterial("sky", false)
		b := img.Bounds()
		minX, maxX := b.Max.X, b.Min.X-1
		var sumX float64
		count := 0
		for y := b.Min.Y; y < b.Max.Y; y++ {
			for x := b.Min.X; x < b.Max.X; x++ {
				px := img.RGBAAt(x, y)
				if colorClose(s.RGBA(px.R, px.G, px.B, 1), matSky.Front, 30) {
					if x < minX {
						minX = x
					}
					if x > maxX {
						maxX = x
					}
					sumX += float64(x) + 0.5
					count++
				}
			}
		}
		if count < 500 {
			t.Fatalf("Chat Empty Hero %q rendered too few body pixels (%d)", shapeID, count)
		}
		massCX := sumX / float64(count)
		bboxCX := (float64(minX) + float64(maxX) + 1.0) * 0.5
		targetCX := float64(b.Dx()) * 0.5
		dxMass := math.Abs(massCX-targetCX) / 2.0
		dxBBox := math.Abs(bboxCX-targetCX) / 2.0
		t.Logf("Chat Empty Hero %-6s @2x: horizontal centroid Δ=%.2fpx bbox Δ=%.2fpx", shapeID, dxMass, dxBBox)
		if dxMass > 0.5 || dxBBox > 0.5 {
			t.Fatalf("Chat Empty Hero %q centering violation: mass Δx=%.2fpx bbox Δx=%.2fpx > 0.5px", shapeID, dxMass, dxBBox)
		}
	}

	// 4. Real production New Bot 96x96 dialog preview (@2x): verify centered horizontally inside 440px dialog (<=0.5px)
	ResetBotAvatar3DCache()
	app := model.NewAppState(nil, nil, nil)
	app.SetDispatch(func(fn func()) { fn() })
	sh := NewShellUI(app)
	sh.NewBotDialogOpen.Set(true)
	ttDlg := ui.NewTester(func() {
		ui.Box().Style(s.Width(600), s.Height(720), s.Background(bg)).Children(func() {
			renderNewBotDialog(sh)
		})
	}, 600, 720)
	ttDlg.SetScale(2)
	ttDlg.SetReduceMotion(true)
	ttDlg.Frame()
	if dlgRect, ok := ttDlg.Find("新建助手弹窗"); !ok || dlgRect.W <= 0 {
		t.Fatalf("New Bot dialog not found")
	} else {
		// Select symmetric clover + sky so we can locate the exact 96px top preview
		_ = ttDlg.Click("头像 四叶草")
		_ = ttDlg.Click("颜色 晴空蓝")
		ttDlg.Frame()
		img := ttDlg.Image()
		matSky := lookupBot3DMaterial("sky", false)
		sc := 2.0
		// Scan only top preview band (y in [dlg.Y + 40, dlg.Y + 180])
		crop := image.Rect(
			int(math.Round(float64(dlgRect.X)*sc)),
			int(math.Round(float64(dlgRect.Y+36)*sc)),
			int(math.Round(float64(dlgRect.X+dlgRect.W)*sc)),
			int(math.Round(float64(dlgRect.Y+180)*sc)),
		)
		var sumX float64
		count := 0
		for y := crop.Min.Y; y < crop.Max.Y; y++ {
			for x := crop.Min.X; x < crop.Max.X; x++ {
				px := img.RGBAAt(x, y)
				if colorClose(s.RGBA(px.R, px.G, px.B, 1), matSky.Front, 20) {
					sumX += float64(x) + 0.5
					count++
				}
			}
		}
		if count < 1000 {
			t.Fatalf("New Bot 96px preview rendered too few sky pixels (%d)", count)
		}
		massCX := sumX / float64(count)
		dlgCX := (float64(dlgRect.X) + float64(dlgRect.W)*0.5) * sc
		dx := math.Abs(massCX-dlgCX) / sc
		t.Logf("New Bot 96px preview @2x: horizontal centroid Δ=%.2fpx", dx)
		if dx > 0.5 {
			t.Fatalf("New Bot 96px preview centering violation: Δx=%.2fpx > 0.5px", dx)
		}
	}
}

// --- V2.17.2 Pixel-Level PCA, Anti-Clipping, Continuity & Cache Isolation Tests ---

type eyePCAStats struct {
	bodyPCADeg  float64
	pairLineDeg float64
	eyeLDeg     float64
	eyeRDeg     float64
	eyeAvgDeg   float64
	dxNormD     float64
	dyNormD     float64
	bodyW       int
	bodyH       int
	eyeCount    int
}

func computeMajorAxis(pts [][2]float64) (cx, cy, vx, vy float64) {
	if len(pts) == 0 {
		return 0, 0, 1, 0
	}
	for _, p := range pts {
		cx += p[0]
		cy += p[1]
	}
	n := float64(len(pts))
	cx /= n
	cy /= n
	var cxx, cyy, cxy float64
	for _, p := range pts {
		dx := p[0] - cx
		dy := p[1] - cy
		cxx += dx * dx
		cyy += dy * dy
		cxy += dx * dy
	}
	diff := cxx - cyy
	disc := math.Sqrt(diff*diff + 4.0*cxy*cxy)
	lambda1 := 0.5 * (cxx + cyy + disc)
	if math.Abs(cxy) > 1e-9 {
		vx = cxy
		vy = lambda1 - cxx
	} else if cxx >= cyy {
		vx, vy = 1, 0
	} else {
		vx, vy = 0, 1
	}
	norm := math.Hypot(vx, vy)
	if norm > 1e-9 {
		vx /= norm
		vy /= norm
	}
	return cx, cy, vx, vy
}

func analyzeAvatarPCA(t *testing.T, img *image.RGBA, bg s.Color) eyePCAStats {
	t.Helper()
	b := img.Bounds()
	w, h := b.Dx(), b.Dy()
	bodyPts := make([][2]float64, 0, w*h/2)
	isEye := make([]bool, w*h)

	minX, maxX := b.Max.X, b.Min.X-1
	minY, maxY := b.Max.Y, b.Min.Y-1

	for y := b.Min.Y; y < b.Max.Y; y++ {
		for x := b.Min.X; x < b.Max.X; x++ {
			px := img.RGBAAt(x, y)
			if !colorClose(s.RGBA(px.R, px.G, px.B, 1), bg, 15) {
				bodyPts = append(bodyPts, [2]float64{float64(x) + 0.5, float64(y) + 0.5})
				if x < minX {
					minX = x
				}
				if x > maxX {
					maxX = x
				}
				if y < minY {
					minY = y
				}
				if y > maxY {
					maxY = y
				}
				if px.R > 220 && px.G > 220 && px.B > 220 {
					isEye[(y-b.Min.Y)*w+(x-b.Min.X)] = true
				}
			}
		}
	}
	if len(bodyPts) < 200 {
		t.Fatalf("analyzeAvatarPCA: too few body pixels (%d)", len(bodyPts))
	}

	// Connected components on white eye pixels
	visited := make([]bool, w*h)
	type comp struct {
		pts [][2]float64
		cx  float64
		cy  float64
		vx  float64
		vy  float64
	}
	var comps []comp
	queue := make([]int, 0, 256)
	for sy := 0; sy < h; sy++ {
		for sx := 0; sx < w; sx++ {
			idx := sy*w + sx
			if !isEye[idx] || visited[idx] {
				continue
			}
			visited[idx] = true
			queue = append(queue[:0], idx)
			var pts [][2]float64
			for len(queue) > 0 {
				cur := queue[0]
				queue = queue[1:]
				cyi := cur / w
				cxi := cur % w
				pts = append(pts, [2]float64{float64(b.Min.X+cxi) + 0.5, float64(b.Min.Y+cyi) + 0.5})
				for _, d := range [4][2]int{{-1, 0}, {1, 0}, {0, -1}, {0, 1}} {
					nx, ny := cxi+d[0], cyi+d[1]
					if nx >= 0 && nx < w && ny >= 0 && ny < h {
						nIdx := ny*w + nx
						if isEye[nIdx] && !visited[nIdx] {
							visited[nIdx] = true
							queue = append(queue, nIdx)
						}
					}
				}
			}
			if len(pts) >= 12 {
				cx, cy, vx, vy := computeMajorAxis(pts)
				comps = append(comps, comp{pts: pts, cx: cx, cy: cy, vx: vx, vy: vy})
			}
		}
	}
	if len(comps) < 2 {
		t.Fatalf("analyzeAvatarPCA: expected 2 eye components, got %d", len(comps))
	}
	// Keep 2 largest components and order left-to-right by cx
	for i := 0; i < len(comps); i++ {
		for j := i + 1; j < len(comps); j++ {
			if len(comps[j].pts) > len(comps[i].pts) {
				comps[i], comps[j] = comps[j], comps[i]
			}
		}
	}
	eL, eR := comps[0], comps[1]
	if eL.cx > eR.cx {
		eL, eR = eR, eL
	}

	// Body PCA angle relative to +X (CCW negative in Y-down screen coords)
	_, _, bvx, bvy := computeMajorAxis(bodyPts)
	if bvx < 0 {
		bvx, bvy = -bvx, -bvy
	}
	bodyPCADeg := math.Atan2(bvy, bvx) * 180.0 / math.Pi

	// Pair baseline angle (eyeL -> eyeR)
	pairLineDeg := math.Atan2(eR.cy-eL.cy, eR.cx-eL.cx) * 180.0 / math.Pi

	// Individual eye tilt relative to downward vertical (0, +1): CCW (top-left -> bottom-right) is negative
	eyeAngle := func(vx, vy float64) float64 {
		if vy < 0 {
			vx, vy = -vx, -vy
		}
		return -math.Atan2(vx, vy) * 180.0 / math.Pi
	}
	eyeLDeg := eyeAngle(eL.vx, eL.vy)
	eyeRDeg := eyeAngle(eR.vx, eR.vy)

	bodyW := maxX - minX + 1
	bodyH := maxY - minY + 1
	D := float64(bodyW)
	if float64(bodyH) > D {
		D = float64(bodyH)
	}
	bodyCX := (float64(minX) + float64(maxX) + 1.0) * 0.5
	bodyCY := (float64(minY) + float64(maxY) + 1.0) * 0.5
	eyeMidX := 0.5 * (eL.cx + eR.cx)
	eyeMidY := 0.5 * (eL.cy + eR.cy)

	return eyePCAStats{
		bodyPCADeg:  bodyPCADeg,
		pairLineDeg: pairLineDeg,
		eyeLDeg:     eyeLDeg,
		eyeRDeg:     eyeRDeg,
		eyeAvgDeg:   0.5 * (eyeLDeg + eyeRDeg),
		dxNormD:     (eyeMidX - bodyCX) / D,
		dyNormD:     (eyeMidY - bodyCY) / D,
		bodyW:       bodyW,
		bodyH:       bodyH,
		eyeCount:    len(comps),
	}
}

func TestBotAvatar3D_V2172_TabletPCAGeometryAndPerspectiveShearSign(t *testing.T) {
	bg := s.Hex("#141414")
	renderTablet := func(pose bot3DPose) *image.RGBA {
		tt := ui.NewTester(func() {
			box := ui.Box().Style(s.Size(128), s.Background(bg))
			box.Draw(func(p *ui.Painter, r ui.Rect) {
				vals := botAvatar3DShader.NewValues()
				drawBot3DLive(p, r, vals, pose)
			})
		}, 128, 128)
		tt.SetScale(2)
		tt.Frame()
		return tt.Image()
	}

	// 1. Center pose: pairLine & single-eye axis both follow RestRoll (-15°), zero perspective shear
	centerPose := staticPoseForMood("tablet", "rose", false, 128, 128, BotMoodIdle, 0, RestPoseCenter)
	stCenter := analyzeAvatarPCA(t, renderTablet(centerPose), bg)
	t.Logf("tablet Center:      bodyPCA=%+.2f° pairLine=%+.2f° eyeL=%+.2f° eyeR=%+.2f° eyeAvg=%+.2f° dx/D=%+.4f dy/D=%+.4f",
		stCenter.bodyPCADeg, stCenter.pairLineDeg, stCenter.eyeLDeg, stCenter.eyeRDeg, stCenter.eyeAvgDeg, stCenter.dxNormD, stCenter.dyNormD)

	if math.Abs(stCenter.pairLineDeg-stCenter.bodyPCADeg) > 1.0 {
		t.Fatalf("tablet Center pairLine (%+.2f°) not parallel to bodyPCA (%+.2f°), diff=%.2f° > 1.0°",
			stCenter.pairLineDeg, stCenter.bodyPCADeg, math.Abs(stCenter.pairLineDeg-stCenter.bodyPCADeg))
	}
	if stCenter.eyeAvgDeg > -13.0 || stCenter.eyeAvgDeg < -17.0 {
		t.Fatalf("tablet Center eyeAvg should be near RestRoll -15° ([-17°, -13°]), got %+.2f°", stCenter.eyeAvgDeg)
	}

	// 2. LookUpRight pose: pairLine parallel to bodyPCA (<1.0°), single-eye tilted to -24°..-29° (shear ~ -11°),
	//    midpoint offset dx/D in [+0.12, +0.17], dy/D in [-0.17, -0.12]
	upRightPose := staticPoseForMood("tablet", "rose", false, 128, 128, BotMoodIdle, 0, RestPoseLookUpRight)
	stUR := analyzeAvatarPCA(t, renderTablet(upRightPose), bg)
	t.Logf("tablet LookUpRight: bodyPCA=%+.2f° pairLine=%+.2f° eyeL=%+.2f° eyeR=%+.2f° eyeAvg=%+.2f° shear=%+.2f° dx/D=%+.4f dy/D=%+.4f",
		stUR.bodyPCADeg, stUR.pairLineDeg, stUR.eyeLDeg, stUR.eyeRDeg, stUR.eyeAvgDeg, stUR.eyeAvgDeg-stUR.pairLineDeg, stUR.dxNormD, stUR.dyNormD)

	if math.Abs(stUR.pairLineDeg-stUR.bodyPCADeg) > 1.0 {
		t.Fatalf("tablet LookUpRight pairLine (%+.2f°) not parallel to bodyPCA (%+.2f°), diff=%.2f° > 1.0°",
			stUR.pairLineDeg, stUR.bodyPCADeg, math.Abs(stUR.pairLineDeg-stUR.bodyPCADeg))
	}
	if stUR.eyeAvgDeg < -29.0 || stUR.eyeAvgDeg > -24.0 {
		t.Fatalf("tablet LookUpRight eyeAvg out of [-29°, -24°]: got %+.2f°", stUR.eyeAvgDeg)
	}
	if shearUR := stUR.eyeAvgDeg - stUR.pairLineDeg; shearUR > -9.5 || shearUR < -13.0 {
		t.Fatalf("tablet LookUpRight perspective shear out of [-13°, -9.5°]: got %+.2f°", shearUR)
	}
	if stUR.dxNormD < 0.12 || stUR.dxNormD > 0.17 {
		t.Fatalf("tablet LookUpRight dx/D out of [+0.12, +0.17]: got %+.4f", stUR.dxNormD)
	}
	if stUR.dyNormD < -0.17 || stUR.dyNormD > -0.12 {
		t.Fatalf("tablet LookUpRight dy/D out of [-0.17, -0.12]: got %+.4f", stUR.dyNormD)
	}

	// 3. LookUpLeft pose: shear MUST automatically flip sign to POSITIVE (+9.5°..+13°)!
	upLeftPose := defaultBot3DPose("tablet", "rose", false, 128, 128)
	upLeftPose.GazeX = -restLookUpRightGazeX
	upLeftPose.GazeY = restLookUpRightGazeY
	upLeftPose.YawDeg = -restLookUpRightYawDeg
	upLeftPose.PitchDeg = restLookUpRightPitchDeg
	stUL := analyzeAvatarPCA(t, renderTablet(upLeftPose), bg)
	shearUL := stUL.eyeAvgDeg - stUL.pairLineDeg
	t.Logf("tablet LookUpLeft:  bodyPCA=%+.2f° pairLine=%+.2f° eyeL=%+.2f° eyeR=%+.2f° eyeAvg=%+.2f° shear=%+.2f° dx/D=%+.4f dy/D=%+.4f",
		stUL.bodyPCADeg, stUL.pairLineDeg, stUL.eyeLDeg, stUL.eyeRDeg, stUL.eyeAvgDeg, shearUL, stUL.dxNormD, stUL.dyNormD)
	if shearUL < 9.5 || shearUL > 13.0 {
		t.Fatalf("tablet LookUpLeft perspective shear MUST flip sign to [+9.5°, +13°], got %+.2f°", shearUL)
	}

	// 4. All 14 shapes RestRoll unified CCW negative audit
	for _, sh := range bot3DShapePresets {
		if sh.RestRoll >= 0 {
			t.Fatalf("shape %q has non-negative RestRoll=%.1f (V2.17.2 requires unified CCW negative)", sh.ID, sh.RestRoll)
		}
		if sh.ID == "blob" || sh.ID == "gem" {
			if sh.RestRoll < -24 || sh.RestRoll > -16 {
				t.Fatalf("shape %q RestRoll=%.1f out of [-24°, -16°]", sh.ID, sh.RestRoll)
			}
		} else {
			if sh.RestRoll < -16 || sh.RestRoll > -14 {
				t.Fatalf("shape %q RestRoll=%.1f out of [-16°, -14°]", sh.ID, sh.RestRoll)
			}
		}
	}
}

func TestBotAvatar3D_V2172_All14ShapesZeroEyeClippingAcrossAll9Directions(t *testing.T) {
	bg := s.Hex("#141414")
	type dirCase struct {
		name      string
		gx, gy    float32
		yaw, pit  float32
	}
	dirs := []dirCase{
		{"LookUpRight", restLookUpRightGazeX, restLookUpRightGazeY, restLookUpRightYawDeg, restLookUpRightPitchDeg},
		{"Right", 1.0, 0.0, 25.0, 0.0},
		{"Left", -1.0, 0.0, -25.0, 0.0},
		{"Up", 0.0, -1.0, 0.0, 25.0},
		{"Down", 0.0, 1.0, 0.0, -25.0},
		{"FullUpRight", 1.0, -1.0, 25.0, 25.0},
		{"FullUpLeft", -1.0, -1.0, -25.0, 25.0},
		{"FullDownRight", 1.0, 1.0, 25.0, -25.0},
		{"FullDownLeft", -1.0, 1.0, -25.0, -25.0},
	}

	for _, sh := range bot3DShapePresets {
		for _, dc := range dirs {
			pose := defaultBot3DPose(sh.ID, "sky", false, 56, 56)
			pose.GazeX = dc.gx
			pose.GazeY = dc.gy
			pose.YawDeg = dc.yaw
			pose.PitchDeg = dc.pit
			tt := ui.NewTester(func() {
				box := ui.Box().Style(s.Size(56), s.Background(bg))
				box.Draw(func(p *ui.Painter, r ui.Rect) {
					vals := botAvatar3DShader.NewValues()
					drawBot3DLive(p, r, vals, pose)
				})
			}, 56, 56)
			tt.SetScale(1)
			tt.Frame()
			img := tt.Image()
			b := img.Bounds()

			eyePxCount := 0
			clippedPxCount := 0
			for y := b.Min.Y; y < b.Max.Y; y++ {
				for x := b.Min.X; x < b.Max.X; x++ {
					px := img.RGBAAt(x, y)
					if px.R > 220 && px.G > 220 && px.B > 220 {
						eyePxCount++
						// Every bright eye pixel must have zero background pixels in its 3x3 neighborhood
						if x <= b.Min.X || x >= b.Max.X-1 || y <= b.Min.Y || y >= b.Max.Y-1 {
							clippedPxCount++
							continue
						}
						for dy := -1; dy <= 1; dy++ {
							for dx := -1; dx <= 1; dx++ {
								nb := img.RGBAAt(x+dx, y+dy)
								if colorClose(s.RGBA(nb.R, nb.G, nb.B, 1), bg, 15) {
									clippedPxCount++
									dy = 2
									break
								}
							}
						}
					}
				}
			}
			if eyePxCount < 40 {
				t.Fatalf("shape %q dir %q: too few rendered eye pixels (%d)", sh.ID, dc.name, eyePxCount)
			}
			if clippedPxCount > 0 {
				t.Errorf("shape %q dir %q: %d eye pixels clipped/touched background (anti-clipping violation)", sh.ID, dc.name, clippedPxCount)
			}
		}
	}
}

func TestBotAvatar3D_V2172_LiveStaticExactContinuityAndCacheIsolation(t *testing.T) {
	// 1. Live <-> Static exact continuity (< 1e-6) across both RestPoseCenter and RestPoseLookUpRight
	//    and both rest-cacheable moods (BotMoodIdle and BotMoodWaitingUser).
	for _, profile := range []BotAvatarRestProfile{RestPoseCenter, RestPoseLookUpRight} {
		for _, mood := range []BotAvatarMood{BotMoodIdle, BotMoodWaitingUser} {
			eng := newBot3DAnimEngine("continuity-test", false, profile)
			eng.snapToStaticMood(mood, profile)
			base := defaultBot3DPose("tablet", "rose", false, 40, 40)
			staticPose := staticPoseForMood("tablet", "rose", false, 40, 40, mood, 0, profile)

			livePose := composeBot3DLivePose(
				base,
				eng.gazeX, eng.gazeY, eng.yawNorm, eng.pitchNorm, eng.tiltDeg, eng.hoverRollDeg,
				0,
			)
			checks := [][3]float64{
				{float64(livePose.GazeX), float64(staticPose.GazeX), 0},
				{float64(livePose.GazeY), float64(staticPose.GazeY), 1},
				{float64(livePose.YawDeg), float64(staticPose.YawDeg), 2},
				{float64(livePose.PitchDeg), float64(staticPose.PitchDeg), 3},
				{float64(livePose.DynRollDeg), float64(staticPose.DynRollDeg), 4},
			}
			names := []string{"GazeX", "GazeY", "YawDeg", "PitchDeg", "DynRollDeg"}
			for _, ck := range checks {
				if math.Abs(ck[0]-ck[1]) > 1e-6 {
					t.Fatalf("profile=%d mood=%v field %s continuity mismatch: live=%.8f static=%.8f",
						profile, mood, names[int(ck[2])], ck[0], ck[1])
				}
			}
		}
	}

	// 2. Cache key isolation & capacity (256): same shape/color/size with Center vs LookUpRight produce distinct keys & distinct bitmaps
	if bot3DCacheMaxEntries < 256 {
		t.Fatalf("expected bot3DCacheMaxEntries >= 256, got %d", bot3DCacheMaxEntries)
	}
	poseC := staticPoseForMood("tablet", "rose", false, 48, 48, BotMoodIdle, 0, RestPoseCenter)
	poseUR := staticPoseForMood("tablet", "rose", false, 48, 48, BotMoodIdle, 0, RestPoseLookUpRight)
	kC := makeBot3DCacheKey(poseC, BotMoodIdle, 96, RestPoseCenter)
	kUR := makeBot3DCacheKey(poseUR, BotMoodIdle, 96, RestPoseLookUpRight)
	if kC == kUR {
		t.Fatalf("cache key collision between RestPoseCenter and RestPoseLookUpRight: %+v", kC)
	}

	ResetBotAvatar3DCache()
	bg := s.Hex("#141414")
	renderStatic := func(prof BotAvatarRestProfile) *image.RGBA {
		tt := ui.NewTester(func() {
			ui.Box().Style(s.Size(48), s.Background(bg)).Children(func() {
				renderBot3DStaticFixedWithProfile("tablet", "rose", 48, prof)
			})
		}, 48, 48)
		tt.SetScale(2)
		tt.Frame()
		return tt.Image()
	}
	imgC := renderStatic(RestPoseCenter)
	imgUR := renderStatic(RestPoseLookUpRight)
	imgC2 := renderStatic(RestPoseCenter)
	if diff := diffPixelCount(imgC, imgUR); diff < 120 {
		t.Fatalf("Center vs LookUpRight cached avatars must be visually distinct (>=120px diff), got %d", diff)
	}
	if diff := diffPixelCount(imgC, imgC2); diff != 0 {
		t.Fatalf("Center cache was polluted by LookUpRight render: diff=%d", diff)
	}
	if hits := bot3DCacheHits.Load(); hits < 1 {
		t.Fatalf("expected Center second render to hit static cache, got hits=%d", hits)
	}

	// 3. Sidebar hover -> move to lower-left -> leave -> converges back to LookUpRight (NOT Center!) and stops animating
	ResetBotAvatar3DCache()
	gz := newBotAvatarGazeHandle(84)
	tt := ui.NewTester(func() {
		ui.Box().Style(s.Size(64), s.Background(bg)).Children(func() {
			renderBotAvatarLive(botAvatarLiveOpts{
				BotID:    "bot-sidebar-return-ur",
				Scene:    AvatarSceneSidebarRow,
				GetIcon:  func() string { return "tablet" },
				GetColor: func() string { return "rose" },
				DipSize:  64,
				Gaze:     gz,
				MaxFPS:   30,
			})
		})
	}, 64, 64)
	tt.SetScale(2)
	tt.Frame()
	initialURImg := tt.Image()
	if live := bot3DLiveShaderDraws.Load(); live != 0 {
		t.Fatalf("initial sidebar LookUpRight frame must hit static cache (0 live draws), got %d", live)
	}

	// Hover toward bottom-left -> visually diverges from LookUpRight
	gz.setDirectTarget(true, -0.9, 0.8)
	tt.Frame()
	tt.Advance(100 * time.Millisecond)
	tt.Frame()
	hoveredImg := tt.Image()
	if diff := diffPixelCount(initialURImg, hoveredImg); diff < 200 {
		t.Fatalf("expected strong visual delta when hovering bottom-left vs LookUpRight, got %d", diff)
	}

	// Leave hover -> returns to LookUpRight within 350ms, matches initial LookUpRight pixel-for-pixel, and stays 0% CPU for 15s
	gz.setDirectTarget(false, 0, 0)
	tt.Advance(350 * time.Millisecond)
	tt.Frame()
	returnedImg := tt.Image()
	if diff := diffPixelCount(initialURImg, returnedImg); diff != 0 {
		t.Fatalf("sidebar avatar after hover leave must return pixel-identically to LookUpRight (diff=%d)", diff)
	}
	if tt.Animating() {
		t.Fatalf("sidebar avatar must stop animating once settled at LookUpRight")
	}
	liveSettled := bot3DLiveShaderDraws.Load()
	bot3DIdleTimersScheduled.Store(0)
	tt.Advance(15 * time.Second)
	tt.Frame()
	if bot3DLiveShaderDraws.Load() != liveSettled || bot3DIdleTimersScheduled.Load() != 0 {
		t.Fatalf("sidebar avatar after settle must have 0 live draws and 0 timers over 15s (liveDelta=%d timers=%d)",
			bot3DLiveShaderDraws.Load()-liveSettled, bot3DIdleTimersScheduled.Load())
	}

	// Scene rest profile matrix verification
	for _, sc := range []BotAvatarScene{AvatarSceneSidebarRow, AvatarSceneSidebarPinned, AvatarSceneSidebarCompact} {
		if restProfileForScene(sc) != RestPoseLookUpRight {
			t.Fatalf("sidebar scene %v must map to RestPoseLookUpRight", sc)
		}
	}
	for _, sc := range []BotAvatarScene{AvatarSceneChatHeader, AvatarSceneChatEmpty, AvatarSceneInspectorHero, AvatarSceneModal} {
		if restProfileForScene(sc) != RestPoseCenter {
			t.Fatalf("center scene %v must map to RestPoseCenter", sc)
		}
	}
}

func TestBotAvatar3D_V2172_R2_SidebarActiveMoodContinuityAndPointerGuard(t *testing.T) {
	const dt float32 = 1.0 / 60.0
	profile := restProfileForScene(AvatarSceneSidebarRow)
	if profile != RestPoseLookUpRight {
		t.Fatalf("expected AvatarSceneSidebarRow to use RestPoseLookUpRight")
	}

	stepPose := func(
		eng *bot3DAnimEngine,
		mood BotAvatarMood,
		moodElapsed float32,
		hoverActive bool,
		hoverTX, hoverTY float32,
	) (bot3DPose, bool, bool) {
		motionAmp := float32(1.0)
		if hoverActive {
			motionAmp = 0.5
		}
		var moodGazeX, moodGazeY, moodYaw, moodPitch, moodRoll, targetTilt float32
		switch mood {
		case BotMoodWaitingUser:
			targetTilt = 9.0
			moodPitch = 4.0 * motionAmp
		case BotMoodWorking:
			scanPhase := float64(moodElapsed) * (2.0 * math.Pi / 1.4)
			nodPhase := float64(moodElapsed) * (2.0 * math.Pi / 0.75)
			sinScan := float32(math.Sin(scanPhase))
			sinNod := float32(math.Sin(nodPhase))
			moodGazeX = 0.45 * sinScan
			moodGazeY = 0.05 * sinNod
			moodYaw = 7.0 * sinScan * motionAmp
			moodPitch = (1.0 + 3.0*sinNod) * motionAmp
		}
		orientSettled, tiltSettled := eng.stepOrientationSprings(
			profile, mood, hoverActive, hoverTX, hoverTY,
			moodGazeX, moodGazeY, moodYaw, moodPitch, targetTilt, dt,
		)
		base := defaultBot3DPose("tablet", "rose", false, 40, 40)
		pose := composeBot3DLivePose(
			base,
			eng.gazeX, eng.gazeY, eng.yawNorm, eng.pitchNorm, eng.tiltDeg, eng.hoverRollDeg,
			moodRoll,
		)
		return pose, orientSettled, tiltSettled
	}

	// 1. P1-1 WaitingUser on SidebarRow (LookUpRight): hover-enter zero whip, hover-leave <= 5°/frame + <1e-3 static handoff, WaitingUser->Idle smooth return
	t.Run("WaitingUser_HoverEnter_HoverLeave_AndReturnToIdle", func(t *testing.T) {
		eng := newBot3DAnimEngine("r2-waiting", false, profile)
		eng.snapToStaticMood(BotMoodWaitingUser, profile)
		staticWaiting := staticPoseForMood("tablet", "rose", false, 40, 40, BotMoodWaitingUser, 0, profile)
		staticIdleUR := staticPoseForMood("tablet", "rose", false, 40, 40, BotMoodIdle, 0, profile)

		prevPose, orientSettled, tiltSettled := stepPose(eng, BotMoodWaitingUser, 0, false, 0, 0)
		if !orientSettled || !tiltSettled {
			t.Fatalf("cold-mounted WaitingUser should start settled (orient=%v tilt=%v)", orientSettled, tiltSettled)
		}

		// Hover-enter at avatar center (0, 0): frame 1 must NOT whip toward top-right (+25°, +25°)
		enterPose, _, _ := stepPose(eng, BotMoodWaitingUser, dt, true, 0, 0)
		if math.Abs(float64(enterPose.YawDeg-prevPose.YawDeg)) > 0.5 || math.Abs(float64(enterPose.YawDeg)) > 0.5 {
			t.Fatalf("WaitingUser hover-enter at center whipped yaw: prev=%.3f° enter=%.3f°", prevPose.YawDeg, enterPose.YawDeg)
		}
		if math.Abs(float64(enterPose.PitchDeg-prevPose.PitchDeg)) > 3.0 || enterPose.PitchDeg > 5.0 {
			t.Fatalf("WaitingUser hover-enter at center whipped pitch: prev=%.3f° enter=%.3f°", prevPose.PitchDeg, enterPose.PitchDeg)
		}
		if math.Abs(float64(enterPose.DynRollDeg-prevPose.DynRollDeg)) > 0.5 {
			t.Fatalf("WaitingUser hover-enter at center snapped roll: prev=%.3f° enter=%.3f°", prevPose.DynRollDeg, enterPose.DynRollDeg)
		}

		// Move cursor to top-right corner then leave hover -> must return smoothly to WaitingUser (0°, +4°), NEVER 25° hard jump!
		prevPose = enterPose
		for i := 0; i < 15; i++ {
			prevPose, _, _ = stepPose(eng, BotMoodWaitingUser, float32(i+2)*dt, true, 0.85, -0.75)
		}
		if prevPose.YawDeg < 18.0 {
			t.Fatalf("expected hover to deflect yaw near +21°, got %.2f°", prevPose.YawDeg)
		}

		settledWaiting := false
		for i := 0; i < 45; i++ {
			p, os, ts := stepPose(eng, BotMoodWaitingUser, float32(i+17)*dt, false, 0, 0)
			if dy := math.Abs(float64(p.YawDeg - prevPose.YawDeg)); dy > 5.0 {
				t.Fatalf("WaitingUser hover-leave frame %d |ΔYaw|=%.3f° > 5.0° (prev=%.3f° cur=%.3f°)", i, dy, prevPose.YawDeg, p.YawDeg)
			}
			if dp := math.Abs(float64(p.PitchDeg - prevPose.PitchDeg)); dp > 5.0 {
				t.Fatalf("WaitingUser hover-leave frame %d |ΔPitch|=%.3f° > 5.0° (prev=%.3f° cur=%.3f°)", i, dp, prevPose.PitchDeg, p.PitchDeg)
			}
			prevPose = p
			if os && ts {
				settledWaiting = true
				break
			}
		}
		if !settledWaiting {
			t.Fatalf("WaitingUser hover-leave did not settle within 45 frames (final yaw=%.3f° pitch=%.3f°)", prevPose.YawDeg, prevPose.PitchDeg)
		}
		// Settled handoff to WaitingUser static cache must be < 1e-3 across all 5 channels
		for name, diff := range map[string]float64{
			"GazeX":      math.Abs(float64(prevPose.GazeX - staticWaiting.GazeX)),
			"GazeY":      math.Abs(float64(prevPose.GazeY - staticWaiting.GazeY)),
			"YawDeg":     math.Abs(float64(prevPose.YawDeg - staticWaiting.YawDeg)),
			"PitchDeg":   math.Abs(float64(prevPose.PitchDeg - staticWaiting.PitchDeg)),
			"DynRollDeg": math.Abs(float64(prevPose.DynRollDeg - staticWaiting.DynRollDeg)),
		} {
			if diff >= 1e-3 {
				t.Fatalf("WaitingUser hover-leave static handoff %s diff=%.6f >= 1e-3", name, diff)
			}
		}

		// Transition WaitingUser -> Idle (non-hover): MUST smoothly spring over multiple frames to LookUpRight (+25°, +25°)
		framesToIdle := 0
		settledIdle := false
		for i := 0; i < 60; i++ {
			p, os, ts := stepPose(eng, BotMoodIdle, float32(i)*dt, false, 0, 0)
			framesToIdle++
			if i == 0 && (p.YawDeg > 6.0 || p.PitchDeg > 10.0) {
				t.Fatalf("WaitingUser -> Idle hard-snapped on frame 1 (yaw=%.2f° pitch=%.2f°)", p.YawDeg, p.PitchDeg)
			}
			if dy := math.Abs(float64(p.YawDeg - prevPose.YawDeg)); dy > 5.0 {
				t.Fatalf("WaitingUser -> Idle frame %d |ΔYaw|=%.3f° > 5.0°", i, dy)
			}
			if dp := math.Abs(float64(p.PitchDeg - prevPose.PitchDeg)); dp > 5.0 {
				t.Fatalf("WaitingUser -> Idle frame %d |ΔPitch|=%.3f° > 5.0°", i, dp)
			}
			prevPose = p
			if os && ts {
				settledIdle = true
				break
			}
		}
		if !settledIdle || framesToIdle < 6 {
			t.Fatalf("WaitingUser -> Idle must smoothly settle over >=6 frames (settled=%v frames=%d)", settledIdle, framesToIdle)
		}
		if math.Abs(float64(prevPose.YawDeg-staticIdleUR.YawDeg)) > 1e-6 ||
			math.Abs(float64(prevPose.PitchDeg-staticIdleUR.PitchDeg)) > 1e-6 ||
			math.Abs(float64(prevPose.GazeX-staticIdleUR.GazeX)) > 1e-6 ||
			math.Abs(float64(prevPose.GazeY-staticIdleUR.GazeY)) > 1e-6 ||
			math.Abs(float64(prevPose.DynRollDeg-staticIdleUR.DynRollDeg)) > 1e-6 {
			t.Fatalf("WaitingUser -> Idle settled pose mismatch vs static LookUpRight: got %+v want %+v", prevPose, staticIdleUR)
		}
	})

	// 2. P1-1 Working on SidebarRow (LookUpRight): hover-enter zero whip, hover-leave <= 5°/frame, Working->Idle smooth return
	t.Run("Working_HoverEnter_HoverLeave_AndReturnToIdle", func(t *testing.T) {
		eng := newBot3DAnimEngine("r2-working", false, profile)
		eng.snapToStaticMood(BotMoodWorking, profile)
		staticIdleUR := staticPoseForMood("tablet", "rose", false, 40, 40, BotMoodIdle, 0, profile)

		var prevPose bot3DPose
		for i := 0; i < 24; i++ {
			prevPose, _, _ = stepPose(eng, BotMoodWorking, float32(i)*dt, false, 0, 0)
		}

		// Hover-enter at center (0, 0): must stay smooth and never whip toward +25° top-right
		enterPose, _, _ := stepPose(eng, BotMoodWorking, 24*dt, true, 0, 0)
		if dy := math.Abs(float64(enterPose.YawDeg - prevPose.YawDeg)); dy > 5.0 || enterPose.YawDeg > 10.0 {
			t.Fatalf("Working hover-enter at center whipped yaw: prev=%.3f° enter=%.3f° |Δ|=%.3f°", prevPose.YawDeg, enterPose.YawDeg, dy)
		}
		if dp := math.Abs(float64(enterPose.PitchDeg - prevPose.PitchDeg)); dp > 5.0 || enterPose.PitchDeg > 8.0 {
			t.Fatalf("Working hover-enter at center whipped pitch: prev=%.3f° enter=%.3f° |Δ|=%.3f°", prevPose.PitchDeg, enterPose.PitchDeg, dp)
		}

		// Hover toward upper-right, then leave hover -> smooth return to Working wave without any 25° jump
		prevPose = enterPose
		for i := 0; i < 15; i++ {
			prevPose, _, _ = stepPose(eng, BotMoodWorking, float32(25+i)*dt, true, 0.85, -0.75)
		}
		for i := 0; i < 30; i++ {
			p, _, _ := stepPose(eng, BotMoodWorking, float32(40+i)*dt, false, 0, 0)
			if dy := math.Abs(float64(p.YawDeg - prevPose.YawDeg)); dy > 5.0 {
				t.Fatalf("Working hover-leave frame %d |ΔYaw|=%.3f° > 5.0° (prev=%.3f° cur=%.3f°)", i, dy, prevPose.YawDeg, p.YawDeg)
			}
			if dp := math.Abs(float64(p.PitchDeg - prevPose.PitchDeg)); dp > 5.0 {
				t.Fatalf("Working hover-leave frame %d |ΔPitch|=%.3f° > 5.0° (prev=%.3f° cur=%.3f°)", i, dp, prevPose.PitchDeg, p.PitchDeg)
			}
			prevPose = p
		}
		if prevPose.YawDeg > 10.0 || prevPose.PitchDeg > 8.0 {
			t.Fatalf("Working after hover-leave should stay near Working wave, not LookUpRight (+25°): yaw=%.2f° pitch=%.2f°", prevPose.YawDeg, prevPose.PitchDeg)
		}

		// Working -> Idle (non-hover): smooth multi-frame return to LookUpRight
		framesToIdle := 0
		settledIdle := false
		for i := 0; i < 60; i++ {
			p, os, ts := stepPose(eng, BotMoodIdle, float32(i)*dt, false, 0, 0)
			framesToIdle++
			if i == 0 && (p.YawDeg > 12.0 || p.PitchDeg > 12.0) {
				t.Fatalf("Working -> Idle hard-snapped on frame 1 (yaw=%.2f° pitch=%.2f°)", p.YawDeg, p.PitchDeg)
			}
			// Across a ~32° total arc (from negative scan yaw -7° to +25°), tau=32ms critically damped spring peaks ~5.8°/frame
			if dy := math.Abs(float64(p.YawDeg - prevPose.YawDeg)); dy > 7.0 {
				t.Fatalf("Working -> Idle frame %d |ΔYaw|=%.3f° > 7.0°", i, dy)
			}
			if dp := math.Abs(float64(p.PitchDeg - prevPose.PitchDeg)); dp > 7.0 {
				t.Fatalf("Working -> Idle frame %d |ΔPitch|=%.3f° > 7.0°", i, dp)
			}
			prevPose = p
			if os && ts {
				settledIdle = true
				break
			}
		}
		if !settledIdle || framesToIdle < 6 {
			t.Fatalf("Working -> Idle must smoothly settle over >=6 frames (settled=%v frames=%d)", settledIdle, framesToIdle)
		}
		if math.Abs(float64(prevPose.YawDeg-staticIdleUR.YawDeg)) > 1e-6 ||
			math.Abs(float64(prevPose.PitchDeg-staticIdleUR.PitchDeg)) > 1e-6 {
			t.Fatalf("Working -> Idle settled pose mismatch vs static LookUpRight: got %+v want %+v", prevPose, staticIdleUR)
		}
	})

	// 3. P2-2 hasPointer guard + end-to-end Working -> Idle smooth static cache settle on AvatarSceneSidebarRow
	t.Run("P2_2_HoverWithoutPointerDoesNotWhipCenter_AndWorkingToIdleSettlesStatic", func(t *testing.T) {
		ResetBotAvatar3DCache()
		app := model.NewAppState(nil, nil, nil)
		app.SetDispatch(func(fn func()) { fn() })
		sh := NewShellUI(app)
		botID := "bot-r2-sidebar-guard"
		gz := newBotAvatarGazeHandle(84)
		bg := s.Hex("#141414")

		tt := ui.NewTester(func() {
			outer := ui.Box().Style(s.Size(64), s.Background(bg))
			gz.AttachHotzone(outer)
			outer.Children(func() {
				renderBotAvatarLive(botAvatarLiveOpts{
					Shell:    sh,
					BotID:    botID,
					Scene:    AvatarSceneSidebarRow,
					GetIcon:  func() string { return "tablet" },
					GetColor: func() string { return "rose" },
					DipSize:  64,
					Gaze:     gz,
					MaxFPS:   30,
				})
			})
		}, 64, 64)
		tt.SetScale(2)
		tt.Frame()
		idleURImg := tt.Image()
		if bot3DLiveShaderDraws.Load() != 0 {
			t.Fatalf("initial sidebar Idle must hit static cache (0 live draws), got %d", bot3DLiveShaderDraws.Load())
		}

		// Simulate OnHover(true) without OnPointerMove (e.g. layout shift placing cursor over row before pointer move)
		gz.mu.Lock()
		gz.hovered = true
		gz.hasPointer = false
		gz.targetX = 0
		gz.targetY = 0
		rep := gz.repaint
		gz.mu.Unlock()
		if rep != nil {
			rep()
		}
		tt.Frame()
		tt.Advance(50 * time.Millisecond)
		tt.Frame()
		if diff := diffPixelCount(idleURImg, tt.Image()); diff != 0 {
			t.Fatalf("P2-2: hovered && !hasPointer pulled LookUpRight avatar away from rest pose (diff=%d px)", diff)
		}
		if bot3DLiveShaderDraws.Load() != 0 || tt.Animating() {
			t.Fatalf("P2-2: hovered && !hasPointer should stay on static cache (live=%d anim=%v)", bot3DLiveShaderDraws.Load(), tt.Animating())
		}

		// Reset clears both hovered and hasPointer
		gz.setDirectTarget(true, -0.85, 0.75)
		tt.Frame()
		tt.Advance(80 * time.Millisecond)
		tt.Frame()
		if diff := diffPixelCount(idleURImg, tt.Image()); diff < 150 {
			t.Fatalf("expected active pointer move to deflect avatar from LookUpRight, got diff=%d", diff)
		}
		gz.Reset()
		if h, hp, _, _ := gz.snapshot(); h || hp {
			t.Fatalf("Reset() must clear both hovered and hasPointer (got hovered=%v hasPointer=%v)", h, hp)
		}
		tt.Advance(350 * time.Millisecond)
		tt.Frame()
		if diff := diffPixelCount(idleURImg, tt.Image()); diff != 0 {
			t.Fatalf("after Reset(), sidebar avatar must return pixel-identically to LookUpRight (diff=%d)", diff)
		}

		// End-to-end Working -> Idle smooth transition & final static cache lock
		app.SetApprovalProgressLocal(protocol.ApprovalProgressEventData{
			BotID:      botID,
			MessageID:  "msg-r2-work",
			ApprovalID: "ap-r2-work",
			ToolName:   "grep",
			Status:     "running",
		})
		if m, _ := ResolveBotAvatarMood(sh, botID, time.Now(), false); m != BotMoodWorking {
			t.Fatalf("expected ResolveBotAvatarMood=BotMoodWorking, got %v", m)
		}
		liveBeforeWork := bot3DLiveShaderDraws.Load()
		tt.Frame()
		tt.Advance(350 * time.Millisecond)
		tt.Frame()
		if delta := bot3DLiveShaderDraws.Load() - liveBeforeWork; delta < 5 {
			t.Fatalf("expected sidebar Working bot to render continuous live frames, got liveDelta=%d", delta)
		}

		// Stop Working -> frame 1 must NOT hard-snap to static LookUpRight; must smoothly return over >=6 live frames, then settle into static cache
		liveBeforeReturn := bot3DLiveShaderDraws.Load()
		app.ClearApprovalProgressLocal("ap-r2-work")
		tt.Frame()
		if diff := diffPixelCount(idleURImg, tt.Image()); diff < 50 {
			t.Fatalf("Working -> Idle frame 1 hard-snapped to LookUpRight instead of smoothly returning (diff=%d px)", diff)
		}
		tt.Advance(450 * time.Millisecond)
		tt.Frame()
		if returnDraws := bot3DLiveShaderDraws.Load() - liveBeforeReturn; returnDraws < 6 {
			t.Fatalf("Working -> Idle must smoothly return over >=6 live frames, got %d", returnDraws)
		}
		if tt.Animating() {
			t.Fatalf("Working -> Idle must settle and stop animating within 450ms")
		}
		if diff := diffPixelCount(idleURImg, tt.Image()); diff != 0 {
			t.Fatalf("Working -> Idle settled frame must match static LookUpRight pixel-for-pixel (diff=%d)", diff)
		}
		liveAfter := bot3DLiveShaderDraws.Load()
		tt.Advance(5 * time.Second)
		tt.Frame()
		if bot3DLiveShaderDraws.Load() != liveAfter {
			t.Fatalf("settled Idle sidebar bot after Working emitted %d live draws over 5s (want 0)", bot3DLiveShaderDraws.Load()-liveAfter)
		}
	})
}
