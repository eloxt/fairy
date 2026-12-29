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
	for _, cID := range protocol.ValidBotAvatarColors {
		lightMat := lookupBot3DMaterial(cID, false)
		darkMat := lookupBot3DMaterial(cID, true)
		// Front vs Eye contrast must be crisp in both themes
		crL := contrastRatioColor(lightMat.Front, lightMat.Eye)
		crD := contrastRatioColor(darkMat.Front, darkMat.Eye)
		if crL < 2.2 {
			t.Fatalf("color %q Light Front/Eye contrast too low: %.2f", cID, crL)
		}
		if cID == "graphite" {
			if crD < 10.0 {
				t.Fatalf("graphite Dark mode MUST flip to silver body (#E6E6E6) + dark eyes (#181818), got CR=%.2f", crD)
			}
			if darkMat.Front.R < 215 || darkMat.Eye.R > 40 {
				t.Fatalf("graphite Dark flip colors mismatch: front=%+v eye=%+v", darkMat.Front, darkMat.Eye)
			}
		} else if cID == "amber" {
			if crD < 4.5 {
				t.Fatalf("P2-5: amber Dark mode Front/Eye contrast must be >= 4.5 (WCAG AA), got %.2f", crD)
			}
		} else if crD < 1.95 {
			t.Fatalf("color %q Dark Front/Eye contrast too low: %.2f", cID, crD)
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
	gaze0 := newBotAvatarGazeHandle(140)

	tt := ui.NewTester(func() {
		ui.Column().Style(s.Width(240), s.Gap(2)).Children(func() {
			for i := 0; i < 20; i++ {
				shape := bot3DShapePresets[i%len(bot3DShapePresets)].ID
				col := botColorPresets[i%len(botColorPresets)].ID
				botID := "bot-" + shape + "-" + col
				row := ui.Row().Style(s.Width(240), s.Height(48), s.Align(s.Center), s.Padding(4, 8))
				var gz *botAvatarGazeHandle
				if i == 0 {
					gz = gaze0
					gz.AttachHotzone(row)
				}
				row.Children(func() {
					renderBotAvatarLive(botAvatarLiveOpts{
						BotID:         botID,
						GetIcon:       func() string { return shape },
						GetColor:      func() string { return col },
						DipSize:       40,
						Gaze:          gz,
						MaxFPS:        30,
						WindowFocused: focusSig,
					})
				})
			}
		})
	}, 260, 1000)

	// 1. Initial paint: all 20 idle bots render from static LRU cache with 0 live shader draws & 0 animation loop!
	tt.Frame()
	if live := bot3DLiveShaderDraws.Load(); live != 0 {
		t.Fatalf("20 idle sidebar bots MUST use static cache (0 live shader draws), got %d", live)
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

	// 2. Hover row 0 -> gaze spring engages live shader smoothly
	gaze0.setDirectTarget(true, 0.85, -0.45)
	tt.Frame()
	tt.Advance(80 * time.Millisecond)
	liveAfterHover := bot3DLiveShaderDraws.Load()
	if liveAfterHover == 0 {
		t.Fatalf("expected hover gaze on row 0 to trigger live 3D shader rendering")
	}

	// 3. Leave row 0 -> critically damped spring returns smoothly to 0 and stops animation loop!
	gaze0.setDirectTarget(false, 0, 0)
	tt.Advance(900 * time.Millisecond)
	tt.Frame()
	liveAfterSettle := bot3DLiveShaderDraws.Load()
	tt.Frame()
	if bot3DLiveShaderDraws.Load() != liveAfterSettle {
		t.Fatalf("after hover leave settle, avatar must switch back to static cache (0 new live shader draws)")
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
	if h, tx, ty := gz.snapshot(); h || tx != 0 || ty != 0 {
		t.Fatalf("P2-4 regression: Reset() failed to clear gaze handle: hovered=%v tx=%.2f ty=%.2f", h, tx, ty)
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
				tt.Frame()

				popRect, ok := tt.Find("选择头像与颜色")
				if !ok || popRect.W < 328 || popRect.W > 336 {
					t.Fatalf("width %.0f: expected 332px Hero Popover, got ok=%v rect=%+v", w, ok, popRect)
				}

				// Verify all 14 3D shapes fit in 2x7 grid inside the 332px Popover with zero clipping.
				shapeRows := make(map[int]int)
				for _, sp := range bot3DShapePresets {
					b, ok := tt.Find("头像 " + sp.Name)
					if !ok {
						t.Fatalf("width %.0f: missing 3D shape %q in Popover", w, sp.Name)
					}
					if b.W <= 0 || b.H <= 0 || b.X < popRect.X-0.5 || b.X+b.W > popRect.X+popRect.W+0.5 {
						t.Fatalf("P1-5 clipping at inspector width %.0f: shape %q bounds %+v exceeds popover %+v", w, sp.Name, b, popRect)
					}
					shapeRows[int(math.Round(float64(b.Y/16.0)))]++
				}
				if len(shapeRows) != 2 {
					t.Fatalf("width %.0f: expected 2 rows of 7 shapes in Popover, got %d (row counts=%v)", w, len(shapeRows), shapeRows)
				}

				// Verify all 11 color swatches fit in a single row inside the 332px Popover with zero clipping.
				ys := make(map[int]int)
				for _, cp := range botColorPresets {
					b, ok := tt.Find("颜色 " + cp.Name)
					if !ok {
						t.Fatalf("width %.0f: missing color swatch %q", w, cp.Name)
					}
					if b.W <= 0 || b.H <= 0 {
						t.Fatalf("width %.0f: swatch %q has invalid bounds %+v", w, cp.Name, b)
					}
					if b.X < popRect.X-0.5 || b.X+b.W > popRect.X+popRect.W+0.5 {
						t.Fatalf("P1-5 clipping at width %.0f: swatch %q bounds %+v exceeds popover %+v", w, cp.Name, b, popRect)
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

	// Verify V5.9 pinnedGridLayout at default 260px (>=248px) returns cols=3, boxSize=48 (and <248px returns cols=2, boxSize=52).
	cols, iconSz := pinnedGridLayout(260, 3)
	if cols != 3 || iconSz != 48 {
		t.Fatalf("expected pinnedGridLayout(260, 3) = (3, 48), got (%d, %.0f)", cols, iconSz)
	}
	if c2, sz2 := pinnedGridLayout(240, 3); c2 != 2 || sz2 != 52 {
		t.Fatalf("expected pinnedGridLayout(240, 3) = (2, 52), got (%d, %.0f)", c2, sz2)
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
	if ab.W > cb.W+0.5 || ab.H > cb.H+0.5 || math.Abs(float64(ab.W-48)) > 0.5 {
		t.Fatalf("P1-6 regression at 260px: expected 48x48 avatar fitting container %.1fx%.1f, got %.1fx%.1f", cb.W, cb.H, ab.W, ab.H)
	}
	sidebarW.Set(220)
	ttPin.Frame()
	cb2 := containerEl.Bounds()
	ab2 := avatarEl.Bounds()
	if math.Abs(float64(ab2.W-52)) > 0.5 || ab2.W > cb2.W+0.5 {
		t.Fatalf("P1-6 regression at 220px: expected 52x52 avatar fitting container %.1fx%.1f, got %.1fx%.1f", cb2.W, cb2.H, ab2.W, ab2.H)
	}

	// P2-8: Streaming bots with UnreadCount > 0 MUST still display their unread dot ("未读")!
	if _, ok := tt.Find("未读"); !ok {
		t.Fatalf("P2-8 regression: expected visible unread dot ('未读') for streaming bot with UnreadCount > 0")
	}
}
