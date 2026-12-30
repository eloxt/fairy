package main

import (
	"strings"
	"time"

	s "github.com/egoist/mygo/style"
	"github.com/egoist/mygo/ui"
	"github.com/egoist/mygo/ui/shader"

	"github.com/eloxt/fairy/shared/protocol"
)

// statusShimmerKage sweeps a soft ~35% gaussian highlight band from left to right
// across status text every ~1.72s (1.6-1.8s cycle), outputting premultiplied RGBA.
const statusShimmerKage = `package main

var Time float
var Base vec4
var Shine vec4

func Fragment(dst vec4, pos vec2) vec4 {
	w := max(rectSize().x, 1.0)
	x := pos.x / w
	s := fract(Time*0.58)*2.2 - 0.6
	k := exp(-(x - s) * (x - s) * 14.0)
	c := mix(Base, Shine, k)
	return vec4(c.rgb*c.a, c.a)
}
`

var (
	statusShimmerShader = shader.MustCompile(statusShimmerKage)
	shimmerUniformTime  = statusShimmerShader.Uniform("Time")
	shimmerUniformBase  = statusShimmerShader.Uniform("Base")
	shimmerUniformShine = statusShimmerShader.Uniform("Shine")

	shimmerLightBase  = s.Hex("#999999")
	shimmerLightShine = s.Hex("#404040")
	shimmerDarkBase   = s.Hex("#737373")
	shimmerDarkShine  = s.Hex("#E5E5E5")
	shimmerMaskWhite  = s.Hex("#FFFFFF")

	shimmerTextStyle = s.Of(
		s.FontSize(13.5),
		s.FontWeight(400),
		s.SingleLine(true),
	)
)

func shimmerPaletteColors(dark bool) (base, shine s.Color) {
	if dark {
		return shimmerDarkBase, shimmerDarkShine
	}
	return shimmerLightBase, shimmerLightShine
}

func botSyncedAvatarIcon(sh *ShellUI, botID, fallback string) string {
	if sh != nil && sh.App != nil && sh.App.Bots != nil {
		for _, b := range sh.App.Bots.Get() {
			if b.ID == botID {
				return protocol.NormalizeBotAvatarIcon(b.AvatarIcon)
			}
		}
	}
	return protocol.NormalizeBotAvatarIcon(fallback)
}

// renderBotShimmerStatusRow renders the V2.4.1 / V2.11 borderless Bot-avatar + Kage Shimmer status row
// (28px height, 9px gap, 22x22 radius-6 softly tinted Bot badge with 13px scene symbol,
// plus 13.5px native MyGo Kage Shimmer status text with 30 FPS throttling, ReduceMotion fallback,
// window-focus gating so unfocused/hidden windows emit 0 animation frames, and automatic cleanup).
func renderBotShimmerStatusRow(sh *ShellUI, bot protocol.BotDTO, text string, windowFocused ...*ui.Signal[bool]) {
	txt := strings.TrimSpace(text)
	if txt == "" {
		return
	}
	renderBotShimmerStatusRowDynamic(sh, bot, func() string { return txt }, windowFocused...)
}

// renderBotShimmerStatusRowDynamic renders the persistent Run-level Shimmer row whose status copy
// switches smoothly in-place (e.g. "思考中…" -> "<fairy_status>") without remounting the row
// or resetting the Kage highlight sweep phase.
func renderBotShimmerStatusRowDynamic(sh *ShellUI, bot protocol.BotDTO, textFn func() string, windowFocused ...*ui.Signal[bool]) {
	if textFn == nil {
		return
	}
	botID := bot.ID
	fallbackIcon := bot.AvatarIcon

	var focusSig *ui.Signal[bool]
	if len(windowFocused) > 0 && windowFocused[0] != nil {
		focusSig = windowFocused[0]
	} else if sh != nil {
		focusSig = sh.WindowFocused
	}

	vals := statusShimmerShader.NewValues()
	var (
		startTime    time.Time
		hasStart     bool
		cachedText   string
		cachedLayout *ui.TextLayout
		cachedWidth  float32 = -1
	)

	ui.Row().
		Label(func() string { return trLive(sh, "a11y.bot_live_status") }).
		Style(
			s.Width(s.Fill),
			s.Height(30),
			s.Align(s.Center),
			s.Gap(10),
			s.Background(s.Transparent),
			s.BorderWidth(0),
			ui.Animate(&ui.Transition{Opacity: true, Animation: animHover150}),
			s.Enter(s.Opacity(0)),
			s.Exit(s.Opacity(0)),
		).
		Children(func() {
			// Left: V2.17 / V5.10 rim-free 28x28 Live 3D Bot avatar via unified renderBotAvatarView
			// (60 FPS, 260ms elastic entrance, live 5-state FSM Thinking/Working/WaitingUser, zero outer chassis).
			renderBotAvatarView(BotAvatarProps{
				BotID:    botID,
				BoxSize:  28,
				IconSize: 28,
				Scene:    AvatarSceneChatShimmer,
				ReactiveIcon: func() string {
					return botSyncedAvatarIcon(sh, botID, fallbackIcon)
				},
				ReactiveColor: func() string {
					return botSyncedColorID(sh, botID)
				},
				IsWorking:     func() bool { return true },
				Shell:         sh,
				MaxFPS:        60,
				EntrancePop:   true,
				WindowFocused: focusSig,
			})

			// Right: 13.5px native Kage shader Shimmer text (reactive Label exposes text for a11y & Headless Tester.HasText)
			resolvedTextFn := func() string {
				return localizeThinkingStatus(sh, textFn())
			}
			shimmerBox := ui.Box().
				Label(resolvedTextFn).
				Style(
					s.Grow(1),
					s.MinWidth(0),
					s.Height(22),
				)
			ui.Effect(func() {
				_ = resolvedTextFn()
				if focusSig != nil {
					_ = focusSig.Get()
				}
				shimmerBox.Repaint()
			})
			shimmerBox.Draw(func(p *ui.Painter, r ui.Rect) {
				if r.W <= 0 || r.H <= 0 {
					return
				}
				txt := strings.TrimSpace(resolvedTextFn())
				if txt == "" {
					return
				}
				if cachedLayout == nil || cachedWidth != r.W || cachedText != txt {
					cachedLayout = p.ShapeText(txt, shimmerTextStyle, r.W)
					cachedWidth = r.W
					cachedText = txt
				}
				if cachedLayout == nil {
					return
				}
				y := r.Y + (r.H-cachedLayout.Height)/2
				dark := p.Theme() != nil && p.Theme().Dark
				baseCol, shineCol := shimmerPaletteColors(dark)

				active := focusSig == nil || focusSig.Peek()
				if !active || p.ReduceMotion() {
					p.Text(cachedLayout, r.X, y, baseCol)
					return
				}

				now := p.Now()
				if !hasStart {
					startTime = now
					hasStart = true
				}
				elapsed := float32(now.Sub(startTime).Seconds())
				if elapsed < 0 {
					elapsed = 0
				}

				vals.Float(shimmerUniformTime, elapsed).
					Color(shimmerUniformBase, baseCol).
					Color(shimmerUniformShine, shineCol)

				boxW := cachedLayout.Width
				if boxW < 1 {
					boxW = 1
				}
				boxH := cachedLayout.Height
				if boxH < 1 {
					boxH = r.H
				}
				statusShimmerShader.Fill(
					p,
					ui.Rect{X: r.X, Y: y, W: boxW, H: boxH},
					shader.Options{Values: vals},
					func() {
						p.Text(cachedLayout, r.X, y, shimmerMaskWhite)
					},
				)
				p.AnimationFrameRate(30)
			})
		})
}
