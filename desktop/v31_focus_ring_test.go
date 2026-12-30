package main

import (
	"go/ast"
	"go/parser"
	"go/token"
	"image"
	"image/color"
	"io/fs"
	"math"
	"os"
	"path/filepath"
	"strings"
	"testing"
	"time"

	s "github.com/egoist/mygo/style"
	"github.com/egoist/mygo/ui"

	"github.com/eloxt/fairy/desktop/model"
	"github.com/eloxt/fairy/shared/protocol"
)

func assertColorMatchesRGBA(t *testing.T, label string, got, want s.Color) {
	t.Helper()
	if got.R != want.R || got.G != want.G || got.B != want.B || got.A != want.A {
		t.Errorf("%s = RGBA(%d,%d,%d,%d) (#%02X%02X%02X), want RGBA(%d,%d,%d,%d) (#%02X%02X%02X)",
			label, got.R, got.G, got.B, got.A, got.R, got.G, got.B,
			want.R, want.G, want.B, want.A, want.R, want.G, want.B)
	}
}

func assertPixelNear(t *testing.T, img *image.RGBA, x, y int, want color.NRGBA, tol uint8, label string) {
	t.Helper()
	if !image.Pt(x, y).In(img.Bounds()) {
		t.Fatalf("%s: point (%d,%d) out of bounds %v", label, x, y, img.Bounds())
	}
	got := color.NRGBAModel.Convert(img.RGBAAt(x, y)).(color.NRGBA)
	if absDiffU8(got.R, want.R) > tol || absDiffU8(got.G, want.G) > tol || absDiffU8(got.B, want.B) > tol || absDiffU8(got.A, want.A) > tol {
		t.Errorf("%s pixel (%d,%d) = RGBA(%d,%d,%d,%d), want RGBA(%d,%d,%d,%d) ±%d",
			label, x, y, got.R, got.G, got.B, got.A, want.R, want.G, want.B, want.A, tol)
	}
}

func TestV31FocusRing_TokensShadowsAndTransition(t *testing.T) {
	light := buildMacLightTheme(ui.Preferences{})
	dark := buildMacDarkTheme(ui.Preferences{})

	// 1. Exact Light & Dark tokens (100% opaque stroke colors + restrained neutral/danger halos)
	assertAppleNeutralColor(t, "inputFocusStrokeColor", inputFocusStrokeColor())
	assertAppleNeutralColor(t, "inputFocusHaloColor", inputFocusHaloColor())

	lightStroke := light.Resolve(inputFocusStrokeColor())
	darkStroke := dark.Resolve(inputFocusStrokeColor())
	assertColorMatchesRGBA(t, "inputFocusStroke.Light", lightStroke, s.Hex("#171717"))
	assertColorMatchesRGBA(t, "inputFocusStroke.Dark", darkStroke, s.Hex("#F2F2F2"))
	if lightStroke.A != 255 || darkStroke.A != 255 {
		t.Fatalf("inputFocusStrokeColor must be 100%% opaque (A=255), got light.A=%d dark.A=%d", lightStroke.A, darkStroke.A)
	}

	assertColorMatchesRGBA(t, "inputFocusHalo.Light", light.Resolve(inputFocusHaloColor()), s.RGBA(23, 23, 23, 0.10))
	assertColorMatchesRGBA(t, "inputFocusHalo.Dark", dark.Resolve(inputFocusHaloColor()), s.RGBA(242, 242, 242, 0.14))

	lightErrStroke := light.Resolve(inputErrorFocusStrokeColor())
	darkErrStroke := dark.Resolve(inputErrorFocusStrokeColor())
	assertColorMatchesRGBA(t, "inputErrorFocusStroke.Light", lightErrStroke, s.Hex("#DC2626"))
	assertColorMatchesRGBA(t, "inputErrorFocusStroke.Dark", darkErrStroke, s.Hex("#FF6961"))
	if lightErrStroke.A != 255 || darkErrStroke.A != 255 {
		t.Fatalf("inputErrorFocusStrokeColor must be 100%% opaque (A=255), got light.A=%d dark.A=%d", lightErrStroke.A, darkErrStroke.A)
	}

	assertColorMatchesRGBA(t, "inputErrorFocusHalo.Light", light.Resolve(inputErrorFocusHaloColor()), s.RGBA(220, 38, 38, 0.14))
	assertColorMatchesRGBA(t, "inputErrorFocusHalo.Dark", dark.Resolve(inputErrorFocusHaloColor()), s.RGBA(255, 105, 97, 0.18))

	// 2. Transition must explicitly animate both Colors and Shadow with animHover140 (140ms)
	tr := inputFocusTransition()
	if tr == nil || !tr.Colors || !tr.Shadow {
		t.Fatalf("inputFocusTransition must set Colors:true and Shadow:true, got %+v", tr)
	}
	if tr.Animation.Duration != 140*time.Millisecond {
		t.Fatalf("inputFocusTransition duration = %v, want 140ms (animHover140)", tr.Animation.Duration)
	}

	// 3. Helper 1: fairyFloatingCapsuleFocusShadows (4 layers aligned with elevation2Shadow()[0..2] for smooth shadowsMix)
	capsule := fairyFloatingCapsuleFocusShadows()
	if len(capsule) != 4 {
		t.Fatalf("fairyFloatingCapsuleFocusShadows len = %d, want 4", len(capsule))
	}
	if capsule[0].Inset || capsule[0].X != 0 || capsule[0].Y != 10 || capsule[0].Blur != 24 || capsule[0].Spread != 0 {
		t.Errorf("capsule[0] elevation2 main drop = %+v, want Y:10 Blur:24 !Inset", capsule[0])
	}
	assertColorMatchesRGBA(t, "capsule[0].Light", light.Resolve(capsule[0].Color), s.RGBA(0, 0, 0, 0.10))
	assertColorMatchesRGBA(t, "capsule[0].Dark", dark.Resolve(capsule[0].Color), s.RGBA(0, 0, 0, 0.46))

	if capsule[1].Inset || capsule[1].X != 0 || capsule[1].Y != 2 || capsule[1].Blur != 6 || capsule[1].Spread != 0 {
		t.Errorf("capsule[1] elevation2 near drop = %+v, want Y:2 Blur:6 !Inset", capsule[1])
	}
	assertColorMatchesRGBA(t, "capsule[1].Light", light.Resolve(capsule[1].Color), s.RGBA(0, 0, 0, 0.05))
	assertColorMatchesRGBA(t, "capsule[1].Dark", dark.Resolve(capsule[1].Color), s.RGBA(0, 0, 0, 0.28))

	if !capsule[2].Inset || capsule[2].X != 0 || capsule[2].Y != 0 || capsule[2].Blur != 0 || capsule[2].Spread != 1.0 {
		t.Errorf("capsule[2] inset stroke = %+v, want Inset:true Blur:0 Spread:1.0 (0.5+1.0=1.5dip)", capsule[2])
	}
	assertColorMatchesRGBA(t, "capsule[2].Light", light.Resolve(capsule[2].Color), s.Hex("#171717"))
	assertColorMatchesRGBA(t, "capsule[2].Dark", dark.Resolve(capsule[2].Color), s.Hex("#F2F2F2"))

	if capsule[3].Inset || capsule[3].X != 0 || capsule[3].Y != 0 || capsule[3].Blur != 0 || capsule[3].Spread != 3.0 {
		t.Errorf("capsule[3] outer halo = %+v, want Spread:3.0 Blur:0 !Inset", capsule[3])
	}
	assertColorMatchesRGBA(t, "capsule[3].Light", light.Resolve(capsule[3].Color), s.RGBA(23, 23, 23, 0.10))
	assertColorMatchesRGBA(t, "capsule[3].Dark", dark.Resolve(capsule[3].Color), s.RGBA(242, 242, 242, 0.14))

	// 4. Helper 2: fairyHairlineInputFocusShadows (0.5dip + 1.0dip inset = 1.5dip)
	hairline := fairyHairlineInputFocusShadows()
	if len(hairline) != 2 {
		t.Fatalf("fairyHairlineInputFocusShadows len = %d, want 2", len(hairline))
	}
	if hairline[0].Inset || hairline[0].Blur != 0 || hairline[0].Spread != 2.5 {
		t.Errorf("hairline[0] outer halo = %+v, want Spread:2.5 Blur:0 !Inset", hairline[0])
	}
	if !hairline[1].Inset || hairline[1].Blur != 0 || hairline[1].Spread != 1.0 {
		t.Errorf("hairline[1] inset stroke = %+v, want Inset:true Blur:0 Spread:1.0", hairline[1])
	}
	assertColorMatchesRGBA(t, "hairline[1].Light", light.Resolve(hairline[1].Color), s.Hex("#171717"))
	assertColorMatchesRGBA(t, "hairline[1].Dark", dark.Resolve(hairline[1].Color), s.Hex("#F2F2F2"))

	// 5. Helper 3: fairyInputFocusShadows (1.0dip + 0.5dip inset = 1.5dip)
	standard := fairyInputFocusShadows()
	if len(standard) != 2 {
		t.Fatalf("fairyInputFocusShadows len = %d, want 2", len(standard))
	}
	if standard[0].Inset || standard[0].Blur != 0 || standard[0].Spread != 2.5 {
		t.Errorf("standard[0] outer halo = %+v, want Spread:2.5 Blur:0 !Inset", standard[0])
	}
	if !standard[1].Inset || standard[1].Blur != 0 || standard[1].Spread != 0.5 {
		t.Errorf("standard[1] inset stroke = %+v, want Inset:true Blur:0 Spread:0.5", standard[1])
	}
	assertColorMatchesRGBA(t, "standard[1].Light", light.Resolve(standard[1].Color), s.Hex("#171717"))
	assertColorMatchesRGBA(t, "standard[1].Dark", dark.Resolve(standard[1].Color), s.Hex("#F2F2F2"))

	// 6. Helper 4: fairyInputErrorFocusShadows (hairline=true -> 1.0dip inset; hairline=false -> 0.5dip inset)
	for _, tc := range []struct {
		name       string
		isHairline bool
		wantSpread float32
	}{
		{"hairline", true, 1.0},
		{"standard", false, 0.5},
	} {
		shs := fairyInputErrorFocusShadows(tc.isHairline)
		if len(shs) != 2 {
			t.Fatalf("fairyInputErrorFocusShadows(%v) len = %d, want 2", tc.isHairline, len(shs))
		}
		if shs[0].Inset || shs[0].Blur != 0 || shs[0].Spread != 2.5 {
			t.Errorf("error(%s)[0] halo = %+v, want Spread:2.5 Blur:0 !Inset", tc.name, shs[0])
		}
		assertColorMatchesRGBA(t, "error("+tc.name+")[0].Light", light.Resolve(shs[0].Color), s.RGBA(220, 38, 38, 0.14))
		assertColorMatchesRGBA(t, "error("+tc.name+")[0].Dark", dark.Resolve(shs[0].Color), s.RGBA(255, 105, 97, 0.18))
		if !shs[1].Inset || shs[1].Blur != 0 || shs[1].Spread != tc.wantSpread {
			t.Errorf("error(%s)[1] inset = %+v, want Inset:true Blur:0 Spread:%.1f", tc.name, shs[1], tc.wantSpread)
		}
		assertColorMatchesRGBA(t, "error("+tc.name+")[1].Light", light.Resolve(shs[1].Color), s.Hex("#DC2626"))
		assertColorMatchesRGBA(t, "error("+tc.name+")[1].Dark", dark.Resolve(shs[1].Color), s.Hex("#FF6961"))
	}
}

func TestV31FocusRing_ZeroJitterLayoutAndRetinaPixels(t *testing.T) {
	for _, themeCase := range []struct {
		name           string
		dark           bool
		wantNormalRGBA color.NRGBA
		wantErrorRGBA  color.NRGBA
	}{
		{
			name:           "Light",
			dark:           false,
			wantNormalRGBA: color.NRGBA{R: 0x17, G: 0x17, B: 0x17, A: 255},
			wantErrorRGBA:  color.NRGBA{R: 0xDC, G: 0x26, B: 0x26, A: 255},
		},
		{
			name:           "Dark",
			dark:           true,
			wantNormalRGBA: color.NRGBA{R: 0xF2, G: 0xF2, B: 0xF2, A: 255},
			wantErrorRGBA:  color.NRGBA{R: 0xFF, G: 0x69, B: 0x61, A: 255},
		},
	} {
		t.Run(themeCase.name, func(t *testing.T) {
			capSig := ui.NewSignal("hello")
			authSig := ui.NewSignal("user@example.com")
			modalSig := ui.NewSignal("modal-val")
			stdSig := ui.NewSignal("standard-val")
			errStdSig := ui.NewSignal("bad-std")
			errHairSig := ui.NewSignal("bad-hair")

			tt := ui.NewTester(func() {
				c := ui.Current()
				if themeCase.dark {
					c.SetTheme(buildMacDarkTheme(ui.Preferences{}))
				} else {
					c.SetTheme(buildMacLightTheme(ui.Preferences{}))
				}
				ui.Column().Style(
					s.Size(s.Fill),
					s.Background(s.Palette.Background),
					s.Padding(24),
					s.Gap(16),
				).Children(func() {
					ui.ButtonBase().Label("失焦锚点按钮").Style(s.Width(120), s.Height(28)).Children(func() {
						ui.Text("blur")
					})

					// 1. Floating 0.5dip capsule (FocusWithin)
					ui.Column().Label("测试悬浮胶囊").Style(
						s.Width(320),
						s.Height(40),
						s.Radius(16),
						s.Background(elevatedSurfaceColor()),
						s.BorderWidth(0.5),
						s.BorderColor(hairlineDefaultColor()),
						elevation2Shadow(),
						fairyFloatingCapsuleFocusAttr(),
						s.Padding(6, 12),
					).Children(func() {
						ta := ui.TextAreaBase(capSig).Lines(1, 2)
						ta.FocusRing(false)
						ta.Label("胶囊内输入框").Style(
							s.Width(s.Fill),
							s.MinHeight(0),
							s.BorderWidth(0),
							s.Background(s.Transparent),
							s.TextColor(s.Palette.Text),
						)
					})

					// 2. Auth 0.5dip hairline input
					ui.TextInput(authSig).Label("认证输入框").Style(authInputStyle(), s.Width(320))

					// 3. Modal 0.5dip hairline input
					ui.TextInput(modalSig).Label("弹窗输入框").Style(modalInputStyle(), s.Width(320))

					// 4. Standard 1.0dip input
					fairyTextInput(stdSig).Label("标准输入框").Style(s.Width(320))

					// 5. Error 1.0dip input
					ui.TextInput(errStdSig).Label("报错标准框").Style(s.Width(320), s.BorderWidth(1), fairyInputErrorFocusAttr(false))

					// 6. Error 0.5dip hairline input
					ui.TextInput(errHairSig).Label("报错发丝框").Style(s.Width(320), s.Height(32), s.Radius(8), s.Padding(0, 10), s.Background(elevatedSurfaceColor()), s.BorderWidth(0.5), fairyInputErrorFocusAttr(true))
				})
			}, 480, 480)
			defer tt.Close()

			tt.SetScale(2)
			tt.Frame()

			theme := buildMacLightTheme(ui.Preferences{})
			if themeCase.dark {
				theme = buildMacDarkTheme(ui.Preferences{})
			}
			elevBg := theme.Resolve(elevatedSurfaceColor())
			surfBg := theme.Resolve(s.Palette.Surface)
			elevNRGBA := color.NRGBA{R: elevBg.R, G: elevBg.G, B: elevBg.B, A: elevBg.A}
			surfNRGBA := color.NRGBA{R: surfBg.R, G: surfBg.G, B: surfBg.B, A: surfBg.A}

			targets := []struct {
				focusLabel  string
				borderLabel string
				wantColor   color.NRGBA
				wantInnerBg color.NRGBA
			}{
				{"胶囊内输入框", "测试悬浮胶囊", themeCase.wantNormalRGBA, elevNRGBA},
				{"认证输入框", "认证输入框", themeCase.wantNormalRGBA, elevNRGBA},
				{"弹窗输入框", "弹窗输入框", themeCase.wantNormalRGBA, elevNRGBA},
				{"标准输入框", "标准输入框", themeCase.wantNormalRGBA, surfNRGBA},
				{"报错标准框", "报错标准框", themeCase.wantErrorRGBA, surfNRGBA},
				{"报错发丝框", "报错发丝框", themeCase.wantErrorRGBA, elevNRGBA},
			}

			for _, tc := range targets {
				// Start blurred on anchor button
				if err := tt.Focus("失焦锚点按钮"); err != nil {
					t.Fatalf("focus blur anchor: %v", err)
				}
				tt.Advance(220 * time.Millisecond)

				rectBefore, ok := tt.Find(tc.borderLabel)
				if !ok {
					t.Fatalf("missing element %q", tc.borderLabel)
				}
				inputRectBefore, ok := tt.Find(tc.focusLabel)
				if !ok {
					t.Fatalf("missing input %q", tc.focusLabel)
				}

				statsBefore := tt.Stats()
				if err := tt.Focus(tc.focusLabel); err != nil {
					t.Fatalf("focus %q: %v", tc.focusLabel, err)
				}
				tt.Advance(220 * time.Millisecond)
				statsAfter := tt.Stats()

				rectAfter, ok := tt.Find(tc.borderLabel)
				if !ok {
					t.Fatalf("missing element %q after focus", tc.borderLabel)
				}
				inputRectAfter, ok := tt.Find(tc.focusLabel)
				if !ok {
					t.Fatalf("missing input %q after focus", tc.focusLabel)
				}

				// Zero layout jitter: exact 0px bounds change & zero Measured/Arranged growth
				if rectBefore != rectAfter {
					t.Errorf("%s (%s): container bounds shifted on focus: before=%+v after=%+v", tc.borderLabel, themeCase.name, rectBefore, rectAfter)
				}
				if inputRectBefore != inputRectAfter {
					t.Errorf("%s (%s): input bounds shifted on focus: before=%+v after=%+v", tc.focusLabel, themeCase.name, inputRectBefore, inputRectAfter)
				}
				if statsAfter.Measured != statsBefore.Measured || statsAfter.Arranged != statsBefore.Arranged {
					t.Errorf("%s (%s): focus triggered dirtyLayout! Measured %d->%d, Arranged %d->%d",
						tc.borderLabel, themeCase.name, statsBefore.Measured, statsAfter.Measured, statsBefore.Arranged, statsAfter.Arranged)
				}

				caretFirst, hasCaret := tt.TextCaret()
				if !hasCaret {
					t.Errorf("%s (%s): expected active text caret when focused", tc.focusLabel, themeCase.name)
				}

				// Verify 20 rapid focus/blur cycles produce strictly 0px caret & bounds jitter
				for i := 0; i < 20; i++ {
					if err := tt.Focus("失焦锚点按钮"); err != nil {
						t.Fatalf("cycle %d blur: %v", i, err)
					}
					tt.Frame()
					if err := tt.Focus(tc.focusLabel); err != nil {
						t.Fatalf("cycle %d refocus: %v", i, err)
					}
					tt.Frame()
				}
				tt.Advance(220 * time.Millisecond)

				rectFinal, _ := tt.Find(tc.borderLabel)
				if rectFinal != rectBefore {
					t.Errorf("%s (%s): bounds drifted after 20 focus cycles: before=%+v final=%+v", tc.borderLabel, themeCase.name, rectBefore, rectFinal)
				}
				if caretFinal, ok := tt.TextCaret(); !ok || caretFinal != caretFirst {
					t.Errorf("%s (%s): caret shifted across 20 focus cycles: first=%+v final=%+v ok=%v", tc.focusLabel, themeCase.name, caretFirst, caretFinal, ok)
				}

				// Verify 2x Retina pixel rendering along top center edge:
				// exact 3px (1.5dip) solid opaque stroke at dy=0..2, and dy=3 falls back cleanly to interior fill!
				img := tt.Image()
				cx := int(math.Round(float64(rectAfter.X+rectAfter.W/2) * 2))
				topY := int(math.Round(float64(rectAfter.Y) * 2))
				for dy := 0; dy < 3; dy++ {
					assertPixelNear(t, img, cx, topY+dy, tc.wantColor, 3, tc.borderLabel+"("+themeCase.name+") top-stroke["+string(rune('0'+dy))+"]")
				}
				assertPixelNear(t, img, cx, topY+3, tc.wantInnerBg, 4, tc.borderLabel+"("+themeCase.name+") interior[dy=3]")
			}

			if ow := tt.OwnedWrites(); len(ow) > 0 {
				t.Errorf("%s: unexpected OwnedWrites: %v", themeCase.name, ow)
			}
			if ut := tt.Untracked(); len(ut) > 0 {
				t.Errorf("%s: unexpected Untracked: %v", themeCase.name, ut)
			}
			if se := tt.StaticEffects(); len(se) > 0 {
				t.Errorf("%s: unexpected StaticEffects: %v", themeCase.name, se)
			}
		})
	}
}

func TestV31FocusRing_ExemptionsBorderless_PaletteAndQuickChat(t *testing.T) {
	sh := newTestShell(t)
	sh.PlatformOS = "darwin"
	sh.App.CurrentUser.Set(&protocol.UserDTO{
		ID:       "u1",
		Email:    "u@example.com",
		Nickname: "Alice",
		Role:     protocol.RoleUser,
		Status:   protocol.UserStatusActive,
	})
	sh.App.Bots.Set([]protocol.BotDTO{
		{ID: "b1", Name: "Fairy", IsDefault: true, AvatarIcon: "sparkles", AvatarColor: "cobalt"},
	})
	sh.App.SelectedBotID.Set("b1")
	sh.App.Gate.Set(model.GateReady)

	// 1. Spotlight Command Palette input (palette.go): strictly borderless, zero focus ring stroke pixels
	tt := ui.NewTester(func() {
		ui.Current().SetTheme(buildMacLightTheme(ui.Preferences{}))
		ui.Box().Style(s.Size(s.Fill), s.Background(s.Palette.Background)).Children(func() {
			renderCommandPalette(sh)
		})
	}, 960, 680)
	defer tt.Close()

	tt.SetScale(2)
	sh.PaletteState.Open.Set(true)
	tt.Advance(250 * time.Millisecond)

	inLabel := sh.PaletteState.Label
	if inLabel == "" {
		inLabel = "搜索"
	}
	inRect, ok := tt.Find(inLabel)
	if !ok {
		t.Fatalf("expected palette input %q", inLabel)
	}
	if _, hasCaret := tt.TextCaret(); !hasCaret {
		t.Errorf("exempt palette.go Spotlight input must actively hold keyboard focus (TextCaret) during borderless assertion")
	}
	img := tt.Image()
	// Sample the top border pixel of the inner Spotlight input: must NOT be dark #171717 focus stroke
	cx := int(math.Round(float64(inRect.X+inRect.W/2) * 2))
	topY := int(math.Round(float64(inRect.Y) * 2))
	got := color.NRGBAModel.Convert(img.RGBAAt(cx, topY)).(color.NRGBA)
	if got.R < 200 || got.G < 200 || got.B < 200 {
		t.Errorf("exempt palette.go Spotlight input painted dark focus border at (%d,%d): RGBA(%d,%d,%d,%d)",
			cx, topY, got.R, got.G, got.B, got.A)
	}

	// 2. QuickChat inner TextAreaBase (quickchat_panel.go): strictly borderless, zero inner focus ring
	qc := NewQuickChatManager(sh)
	qc.BotID.Set("b1")
	ttQC := ui.NewTester(func() {
		ui.Current().SetTheme(buildMacLightTheme(ui.Preferences{}))
		renderQuickChatPanel(sh, qc)
	}, 640, 420)
	defer ttQC.Close()

	ttQC.SetScale(2)
	ttQC.Advance(220 * time.Millisecond)
	if err := ttQC.Focus("瞬时提问输入框"); err != nil {
		t.Fatalf("focus quickchat input: %v", err)
	}
	ttQC.Advance(220 * time.Millisecond)

	qcRect, ok := ttQC.Find("瞬时提问输入框")
	if !ok {
		t.Fatalf("expected quickchat input 瞬时提问输入框")
	}
	if _, hasCaret := ttQC.TextCaret(); !hasCaret {
		t.Errorf("exempt quickchat_panel.go inner TextAreaBase must actively hold keyboard focus (TextCaret) during borderless assertion")
	}
	qcImg := ttQC.Image()
	qcx := int(math.Round(float64(qcRect.X+qcRect.W/2) * 2))
	qtopY := int(math.Round(float64(qcRect.Y) * 2))
	qgot := color.NRGBAModel.Convert(qcImg.RGBAAt(qcx, qtopY)).(color.NRGBA)
	if qgot.R < 200 || qgot.G < 200 || qgot.B < 200 {
		t.Errorf("exempt quickchat_panel.go inner TextAreaBase painted dark focus border at (%d,%d): RGBA(%d,%d,%d,%d)",
			qcx, qtopY, qgot.R, qgot.G, qgot.B, qgot.A)
	}
}

func TestV31FocusRing_RealScreens_ComposerChatSearchAndAuth(t *testing.T) {
	// 1. Auth login screen inputs (authInputStyle -> fairyHairlineInputFocusAttr)
	shAuth := newTestShell(t)
	shAuth.PlatformOS = "darwin"
	shAuth.App.Gate.Set(model.GateLogin)
	ttAuth := ui.NewTester(func() {
		ui.Current().SetTheme(buildMacLightTheme(ui.Preferences{}))
		renderRootView(shAuth)
	}, 960, 680)
	defer ttAuth.Close()

	ttAuth.SetScale(2)
	ttAuth.Advance(250 * time.Millisecond)
	emailBefore, ok := ttAuth.Find("邮箱")
	if !ok {
		t.Fatalf("expected auth 邮箱 input")
	}
	if err := ttAuth.Focus("邮箱"); err != nil {
		t.Fatalf("focus auth 邮箱: %v", err)
	}
	ttAuth.Advance(220 * time.Millisecond)
	emailAfter, _ := ttAuth.Find("邮箱")
	if emailBefore != emailAfter {
		t.Errorf("auth 邮箱 bounds shifted on focus: before=%+v after=%+v", emailBefore, emailAfter)
	}
	authImg := ttAuth.Image()
	acx := int(math.Round(float64(emailAfter.X+emailAfter.W/2) * 2))
	atopY := int(math.Round(float64(emailAfter.Y) * 2))
	wantLightStroke := color.NRGBA{R: 0x17, G: 0x17, B: 0x17, A: 255}
	for dy := 0; dy < 3; dy++ {
		assertPixelNear(t, authImg, acx, atopY+dy, wantLightStroke, 3, "auth 邮箱 top-stroke")
	}

	// 2. Real Chat View: Composer dock & Cmd+F Search Capsule (fairyFloatingCapsuleFocusAttr)
	shChat := newTestShell(t)
	shChat.PlatformOS = "darwin"
	shChat.App.CurrentUser.Set(&protocol.UserDTO{
		ID:       "u1",
		Email:    "u@example.com",
		Nickname: "Alice",
		Role:     protocol.RoleUser,
		Status:   protocol.UserStatusActive,
	})
	shChat.App.Bots.Set([]protocol.BotDTO{
		{ID: "b1", Name: "Fairy", IsDefault: true, AvatarIcon: "sparkles", AvatarColor: "cobalt"},
	})
	shChat.App.SelectedBotID.Set("b1")
	shChat.App.Gate.Set(model.GateReady)

	ttChat := ui.NewTester(func() {
		ui.Current().SetTheme(buildMacDarkTheme(ui.Preferences{}))
		renderRootView(shChat)
	}, 1100, 760)
	defer ttChat.Close()

	ttChat.SetScale(2)
	ttChat.Advance(250 * time.Millisecond)

	// Open Cmd+F search capsule and focus its inner input
	shChat.ChatSearchOpen.Set(true)
	ttChat.Advance(260 * time.Millisecond)
	capBefore, ok := ttChat.Find("聊天搜索胶囊")
	if !ok {
		t.Fatalf("expected 聊天搜索胶囊")
	}
	if err := ttChat.Focus("查找消息"); err != nil {
		t.Fatalf("focus 查找消息: %v", err)
	}
	ttChat.Advance(220 * time.Millisecond)
	capAfter, _ := ttChat.Find("聊天搜索胶囊")
	if capBefore != capAfter {
		t.Errorf("聊天搜索胶囊 bounds shifted on FocusWithin: before=%+v after=%+v", capBefore, capAfter)
	}
	chatImg := ttChat.Image()
	scx := int(math.Round(float64(capAfter.X+capAfter.W/2) * 2))
	stopY := int(math.Round(float64(capAfter.Y) * 2))
	wantDarkStroke := color.NRGBA{R: 0xF2, G: 0xF2, B: 0xF2, A: 255}
	for dy := 0; dy < 3; dy++ {
		assertPixelNear(t, chatImg, scx, stopY+dy, wantDarkStroke, 3, "Cmd+F 聊天搜索胶囊 Dark top-stroke")
	}

	// Focus Composer dock (click inside 消息输入框容器) and verify 0px shift + 3px Dark stroke
	shChat.ChatSearchOpen.Set(false)
	ttChat.Advance(260 * time.Millisecond)
	compBefore, ok := ttChat.Find("消息输入框容器")
	if !ok {
		t.Fatalf("expected 消息输入框容器")
	}
	ttChat.ClickAt(ui.Point{X: compBefore.X + compBefore.W/2, Y: compBefore.Y + compBefore.H/2})
	ttChat.Advance(220 * time.Millisecond)
	compAfter, _ := ttChat.Find("消息输入框容器")
	if compBefore != compAfter {
		t.Errorf("消息输入框容器 bounds shifted on FocusWithin: before=%+v after=%+v", compBefore, compAfter)
	}
	compImg := ttChat.Image()
	ccx := int(math.Round(float64(compAfter.X+compAfter.W/2) * 2))
	ctopY := int(math.Round(float64(compAfter.Y) * 2))
	for dy := 0; dy < 3; dy++ {
		assertPixelNear(t, compImg, ccx, ctopY+dy, wantDarkStroke, 3, "Composer 消息输入框容器 Dark top-stroke")
	}
}

func TestV31FocusRing_FloatingCapsuleSmoothTransition_NoDoubleShadowFlicker(t *testing.T) {
	for _, tc := range []struct {
		name       string
		dark       bool
		wantStroke color.NRGBA
	}{
		{"Light", false, color.NRGBA{R: 0x17, G: 0x17, B: 0x17, A: 255}},
		{"Dark", true, color.NRGBA{R: 0xF2, G: 0xF2, B: 0xF2, A: 255}},
	} {
		t.Run(tc.name, func(t *testing.T) {
			capSig := ui.NewSignal("smooth transition")
			tt := ui.NewTester(func() {
				c := ui.Current()
				if tc.dark {
					c.SetTheme(buildMacDarkTheme(ui.Preferences{}))
				} else {
					c.SetTheme(buildMacLightTheme(ui.Preferences{}))
				}
				ui.Column().Style(
					s.Size(s.Fill),
					s.Background(s.Palette.Background),
					s.Padding(24),
					s.Gap(16),
				).Children(func() {
					ui.ButtonBase().Label("平滑过渡锚点").Style(s.Width(100), s.Height(24)).Children(func() {
						ui.Text("anchor")
					})
					ui.Column().Label("平滑过渡胶囊").Style(
						s.Width(320),
						s.Height(44),
						s.Radius(16),
						s.Background(elevatedSurfaceColor()),
						s.BorderWidth(0.5),
						s.BorderColor(hairlineDefaultColor()),
						elevation2Shadow(),
						fairyFloatingCapsuleFocusAttr(),
						s.Padding(8, 12),
					).Children(func() {
						ta := ui.TextAreaBase(capSig).Lines(1, 2)
						ta.FocusRing(false)
						ta.Label("平滑过渡输入").Style(
							s.Width(s.Fill),
							s.MinHeight(0),
							s.BorderWidth(0),
							s.Background(s.Transparent),
							s.TextColor(s.Palette.Text),
						)
					})
				})
			}, 440, 220)
			defer tt.Close()

			tt.SetScale(2)
			if err := tt.Focus("平滑过渡锚点"); err != nil {
				t.Fatalf("focus anchor: %v", err)
			}
			tt.Advance(220 * time.Millisecond)

			rect, ok := tt.Find("平滑过渡胶囊")
			if !ok {
				t.Fatalf("missing 平滑过渡胶囊")
			}
			cx := int(math.Round(float64(rect.X+rect.W/2) * 2))
			topY := int(math.Round(float64(rect.Y) * 2))
			// Sample well inside the elevation2 main drop shadow below the 3dip (6px) outer halo: 10dip = 20px below bottom edge
			dropY := int(math.Round(float64(rect.Y+rect.H)*2)) + 20

			imgUnfocused := tt.Image()
			insetUnfocused := color.NRGBAModel.Convert(imgUnfocused.RGBAAt(cx, topY+2)).(color.NRGBA)
			dropUnfocused := color.NRGBAModel.Convert(imgUnfocused.RGBAAt(cx, dropY)).(color.NRGBA)

			// Trigger FocusWithin and step one 16ms frame into the 140ms transition
			if err := tt.Focus("平滑过渡输入"); err != nil {
				t.Fatalf("focus input: %v", err)
			}
			tt.Frame() // t = 16ms intermediate frame
			imgMid := tt.Image()
			insetMid := color.NRGBAModel.Convert(imgMid.RGBAAt(cx, topY+2)).(color.NRGBA)
			dropMid := color.NRGBAModel.Convert(imgMid.RGBAAt(cx, dropY)).(color.NRGBA)

			// 1. At t=16ms, inset stroke pixel (dy=2) must be smoothly interpolating (strictly between unfocused fill and full target stroke)
			distMidToTarget := int(absDiffU8(insetMid.R, tc.wantStroke.R)) + int(absDiffU8(insetMid.G, tc.wantStroke.G)) + int(absDiffU8(insetMid.B, tc.wantStroke.B))
			distMidToUnfocused := int(absDiffU8(insetMid.R, insetUnfocused.R)) + int(absDiffU8(insetMid.G, insetUnfocused.G)) + int(absDiffU8(insetMid.B, insetUnfocused.B))
			if distMidToTarget <= 15 {
				t.Errorf("%s t=16ms inset stroke snapped to target color immediately (shadowsMix aborted?): unfocused=%+v mid=%+v target=%+v",
					tc.name, insetUnfocused, insetMid, tc.wantStroke)
			}
			if distMidToUnfocused <= 15 {
				t.Errorf("%s t=16ms inset stroke did not begin interpolating: unfocused=%+v mid=%+v target=%+v",
					tc.name, insetUnfocused, insetMid, tc.wantStroke)
			}

			// 2. At t=16ms, outer drop-shadow pixel must stay constant (zero double-shadow darkening flicker)
			assertPixelNear(t, imgMid, cx, dropY, dropUnfocused, 2, tc.name+" t=16ms drop-shadow stability")

			// 3. At t=220ms, settle to exact 3px opaque focus stroke + stable drop shadow
			tt.Advance(220 * time.Millisecond)
			imgSettled := tt.Image()
			for dy := 0; dy < 3; dy++ {
				assertPixelNear(t, imgSettled, cx, topY+dy, tc.wantStroke, 3, tc.name+" t=220ms settled top-stroke")
			}
			assertPixelNear(t, imgSettled, cx, dropY, dropUnfocused, 2, tc.name+" t=220ms settled drop-shadow")
			_ = dropMid
		})
	}
}

func TestV31FocusRing_ErrorInputHoverPreservesDangerBorder(t *testing.T) {
	for _, tc := range []struct {
		name       string
		dark       bool
		wantDanger color.NRGBA
	}{
		{"Light", false, color.NRGBA{R: 0xDC, G: 0x26, B: 0x26, A: 255}},
		{"Dark", true, color.NRGBA{R: 0xFF, G: 0x69, B: 0x61, A: 255}},
	} {
		t.Run(tc.name, func(t *testing.T) {
			stdSig := ui.NewSignal("invalid-std")
			hairSig := ui.NewSignal("invalid-hair")
			tt := ui.NewTester(func() {
				c := ui.Current()
				if tc.dark {
					c.SetTheme(buildMacDarkTheme(ui.Preferences{}))
				} else {
					c.SetTheme(buildMacLightTheme(ui.Preferences{}))
				}
				ui.Column().Style(
					s.Size(s.Fill),
					s.Background(s.Palette.Background),
					s.Padding(24),
					s.Gap(16),
				).Children(func() {
					ui.ButtonBase().Label("报错悬停锚点").Style(s.Width(100), s.Height(24)).Children(func() {
						ui.Text("anchor")
					})
					ui.TextInput(stdSig).Label("失焦报错标准框").Style(
						s.Width(280),
						s.BorderWidth(1),
						fairyInputErrorFocusAttr(false),
					)
					ui.TextInput(hairSig).Label("失焦报错发丝框").Style(
						s.Width(280),
						s.Height(32),
						s.Radius(8),
						s.Padding(0, 10),
						s.Background(elevatedSurfaceColor()),
						s.BorderWidth(0.5),
						fairyInputErrorFocusAttr(true),
					)
				})
			}, 400, 220)
			defer tt.Close()

			tt.SetScale(2)
			if err := tt.Focus("报错悬停锚点"); err != nil {
				t.Fatalf("focus anchor: %v", err)
			}
			tt.Advance(220 * time.Millisecond)

			for _, label := range []string{"失焦报错标准框", "失焦报错发丝框"} {
				if err := tt.Hover(label); err != nil {
					t.Fatalf("hover %s: %v", label, err)
				}
				tt.Advance(220 * time.Millisecond)
				if tt.Focused(label) {
					t.Fatalf("%s should remain unfocused during hover test", label)
				}
				r, ok := tt.Find(label)
				if !ok {
					t.Fatalf("missing %s", label)
				}
				img := tt.Image()
				cx := int(math.Round(float64(r.X+r.W/2) * 2))
				topY := int(math.Round(float64(r.Y) * 2))
				assertPixelNear(t, img, cx, topY, tc.wantDanger, 4, tc.name+" "+label+" unfocused hover border")
			}
		})
	}
}

func TestV31FocusRing_StaticSourceInvariants(t *testing.T) {
	fset := token.NewFileSet()
	var scanned int

	// Per-call-site policy for raw ui.TextInput / ui.TextArea outside theme.go:
	// every single call site's surrounding style window MUST explicitly reference an approved token for that file.
	requiredRawStyleTokens := map[string][]string{
		"auth_view.go":    {"authInputStyle("},
		"settings.go":     {"modalInputStyle("},
		"mcp_modal.go":    {"modalInputStyle("},
		"sheet_memory.go": {"modalInputStyle("},
		"sidebar.go":      {"modalInputStyle("},
		"admin_prompt.go": {"fairyInputFocusAttr(", "fairyHairlineInputFocusAttr(", "fairyInputErrorFocusAttr("},
		"inspector.go":    {"fairyInputFocusAttr("},
		"chat.go":         {"s.Focused(s.BorderWidth(0), s.Background(s.Transparent), s.Shadow(s.BoxShadow{}))"},
		"palette.go":      {"s.Focused(s.BorderWidth(0), s.Background(s.Transparent), s.Shadow(s.BoxShadow{}))"},
	}

	var rawInputCount int
	var fairyInputCount int
	borderlessInnerCounts := map[string]int{}
	textInputBaseCounts := map[string]int{}
	textAreaBaseCounts := map[string]int{}

	err := filepath.WalkDir(".", func(path string, d fs.DirEntry, err error) error {
		if err != nil {
			return err
		}
		if d.IsDir() {
			if d.Name() == ".git" || d.Name() == "bin" {
				return filepath.SkipDir
			}
			return nil
		}
		if !strings.HasSuffix(d.Name(), ".go") || strings.HasSuffix(d.Name(), "_test.go") {
			return nil
		}
		scanned++
		rel := filepath.ToSlash(path)
		raw, err := os.ReadFile(path)
		if err != nil {
			t.Fatalf("read %s: %v", rel, err)
		}
		lines := strings.Split(string(raw), "\n")
		file, err := parser.ParseFile(fset, rel, raw, 0)
		if err != nil {
			t.Fatalf("parse %s: %v", rel, err)
		}

		ast.Inspect(file, func(n ast.Node) bool {
			call, ok := n.(*ast.CallExpr)
			if !ok {
				return true
			}
			if sel, ok := call.Fun.(*ast.SelectorExpr); ok {
				pkgIdent, _ := sel.X.(*ast.Ident)
				if pkgIdent == nil {
					return true
				}
				// 1. Check every s.Focused(...) and s.FocusWithin(...) call
				if pkgIdent.Name == "s" && (sel.Sel.Name == "Focused" || sel.Sel.Name == "FocusWithin") {
					pos := fset.Position(call.Pos())
					var hasBorderWidth, hasPadding, hasZeroBorderWidth, hasEmptyShadow bool
					ast.Inspect(call, func(inner ast.Node) bool {
						ic, ok := inner.(*ast.CallExpr)
						if !ok {
							return true
						}
						isel, ok := ic.Fun.(*ast.SelectorExpr)
						if !ok {
							return true
						}
						ipkg, _ := isel.X.(*ast.Ident)
						if ipkg == nil || ipkg.Name != "s" {
							return true
						}
						name := isel.Sel.Name
						if strings.HasPrefix(name, "Padding") {
							hasPadding = true
						}
						if name == "BorderWidth" {
							hasBorderWidth = true
							if len(ic.Args) == 1 {
								if lit, ok := ic.Args[0].(*ast.BasicLit); ok && lit.Value == "0" {
									hasZeroBorderWidth = true
								}
							}
						}
						if name == "Shadow" && len(ic.Args) == 1 {
							if cl, ok := ic.Args[0].(*ast.CompositeLit); ok && len(cl.Elts) == 0 {
								hasEmptyShadow = true
							}
						}
						return true
					})

					if hasPadding {
						t.Errorf("V3.1 zero-jitter invariant violated: %s:%d modifies Padding inside s.%s", rel, pos.Line, sel.Sel.Name)
					}
					if rel == "theme.go" {
						if hasBorderWidth {
							t.Errorf("V3.1 zero-jitter invariant violated: %s:%d modifies BorderWidth inside s.%s", rel, pos.Line, sel.Sel.Name)
						}
					} else if rel == "palette.go" || rel == "chat.go" {
						// Borderless inner TextInput: BorderWidth(0) matches base BorderWidth(0) and explicitly clears Shadow.
						if !hasZeroBorderWidth || !hasEmptyShadow {
							t.Errorf("borderless inner input %s:%d s.%s must keep BorderWidth(0) and Shadow(BoxShadow{})", rel, pos.Line, sel.Sel.Name)
						}
					} else {
						t.Errorf("unexpected raw s.%s outside theme.go at %s:%d (must use standardized V6.3 helper)", sel.Sel.Name, rel, pos.Line)
					}
				}

				// 2. Per-call-site verification for ui.TextInput / ui.TextArea / ui.TextInputBase / ui.TextAreaBase
				if pkgIdent.Name == "ui" {
					pos := fset.Position(call.Pos())
					switch sel.Sel.Name {
					case "TextInputBase":
						textInputBaseCounts[rel]++
					case "TextAreaBase":
						textAreaBaseCounts[rel]++
					case "TextInput", "TextArea":
						rawInputCount++
						if rel == "theme.go" {
							// Allowed only inside fairyTextInput / fairyTextArea definitions
							break
						}
						tokens, ok := requiredRawStyleTokens[rel]
						if !ok {
							t.Errorf("unwrapped ui.%s at %s:%d: use fairyTextInput/fairyTextArea or a V6.3 focus helper", sel.Sel.Name, rel, pos.Line)
							break
						}
						if rel == "chat.go" || rel == "palette.go" {
							borderlessInnerCounts[rel]++
						}
						// Inspect the call site's style chain window (line..line+30) to verify this specific call wires an approved helper
						startIdx := pos.Line - 1
						endIdx := min(len(lines), startIdx+32)
						window := strings.Join(lines[startIdx:endIdx], "\n")
						matched := false
						for _, tok := range tokens {
							if strings.Contains(window, tok) {
								matched = true
								break
							}
						}
						if !matched {
							t.Errorf("raw ui.%s at %s:%d missing required V6.3 style token (one of %v) in its style chain", sel.Sel.Name, rel, pos.Line, tokens)
						}
					}
				}
			} else if ident, ok := call.Fun.(*ast.Ident); ok {
				if ident.Name == "fairyTextInput" || ident.Name == "fairyTextArea" {
					fairyInputCount++
				}
			}
			return true
		})
		return nil
	})
	if err != nil {
		t.Fatalf("WalkDir: %v", err)
	}
	if scanned < 20 {
		t.Fatalf("expected >=20 desktop .go files scanned, got %d", scanned)
	}
	if fairyInputCount < 60 {
		t.Errorf("expected >=60 fairyTextInput/fairyTextArea usages across desktop/, got %d", fairyInputCount)
	}
	if rawInputCount == 0 {
		t.Errorf("expected non-zero raw hairline/exempt ui.TextInput/TextArea usages, got 0")
	}

	// Lock exact borderless inner TextInput and TextInputBase / TextAreaBase counts across the entire desktop/ tree
	if borderlessInnerCounts["chat.go"] != 1 || borderlessInnerCounts["palette.go"] != 1 {
		t.Errorf("unexpected borderless inner ui.TextInput counts: %v (want chat.go=1, palette.go=1)", borderlessInnerCounts)
	}
	if len(textInputBaseCounts) != 0 {
		t.Errorf("unexpected ui.TextInputBase usages: %v (want 0)", textInputBaseCounts)
	}
	if len(textAreaBaseCounts) != 2 || textAreaBaseCounts["composer.go"] != 1 || textAreaBaseCounts["quickchat_panel.go"] != 1 {
		t.Errorf("unexpected ui.TextAreaBase usages: %v (want composer.go=1, quickchat_panel.go=1)", textAreaBaseCounts)
	}

	// 3. Targeted wiring & exemption checks
	mustContain := map[string][]string{
		"composer.go":         {"elevation2Shadow()", "fairyFloatingCapsuleFocusAttr()"},
		"chat.go":             {"elevation2Shadow()", "fairyFloatingCapsuleFocusAttr()", "ti.FocusRing(false)"},
		"auth_view.go":        {"fairyHairlineInputFocusAttr()"},
		"modal_primitives.go": {"fairyHairlineInputFocusAttr()"},
		"admin_prompt.go":     {"fairyInputErrorFocusAttr(false)", "fairyInputFocusAttr()", "fairyHairlineInputFocusAttr()"},
		"inspector.go":        {"fairyInputFocusAttr()"},
		"palette.go":          {"in.FocusRing(false)", "s.Focused(s.BorderWidth(0), s.Background(s.Transparent), s.Shadow(s.BoxShadow{}))"},
	}
	for file, needles := range mustContain {
		raw, err := os.ReadFile(file)
		if err != nil {
			t.Fatalf("read %s: %v", file, err)
		}
		src := string(raw)
		for _, needle := range needles {
			if !strings.Contains(src, needle) {
				t.Errorf("%s missing required V6.3 focus wiring %q", file, needle)
			}
		}
	}

	// 4. Exemptions: palette.go and quickchat_panel.go MUST NOT attach any fairy*FocusAttr or fairyTextInput/TextArea
	for _, exemptFile := range []string{"palette.go", "quickchat_panel.go"} {
		raw, err := os.ReadFile(exemptFile)
		if err != nil {
			t.Fatalf("read %s: %v", exemptFile, err)
		}
		src := string(raw)
		for _, forbidden := range []string{
			"fairyFloatingCapsuleFocusAttr",
			"fairyHairlineInputFocusAttr",
			"fairyInputFocusAttr",
			"fairyInputErrorFocusAttr",
			"fairyTextInput(",
			"fairyTextArea(",
		} {
			if strings.Contains(src, forbidden) {
				t.Errorf("exempt file %s must NOT use %s", exemptFile, forbidden)
			}
		}
	}
}
