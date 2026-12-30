package main

import (
	"reflect"
	"sync/atomic"
	"time"

	"github.com/egoist/mygo"
	s "github.com/egoist/mygo/style"
	"github.com/egoist/mygo/ui"
)

// --- V6.1 Unified Modal, Alert, Popover & Toast Primitives ---

// ModalSize defines the 4-tier V6.1 modal width/max-height ladder.
type ModalSize int

const (
	ModalSizeSM     ModalSize = iota // 400 x min(440, 84vh)
	ModalSizeMD                      // 480 x min(620, 84vh)
	ModalSizeLG                      // 560 x min(660, 84vh)
	ModalSizeSearch                  // 620 x min(620, 84vh) (V6.2 independent Search modal)
	ModalSizeXL                      // 680 x min(640, 84vh)
	ModalSizeWide                    // 760 x min(680, 80vh) (V6.2 independent Connections modal)
)

func modalTierDimensions(size ModalSize) (width, maxH float32) {
	switch size {
	case ModalSizeSM:
		return 400, 440
	case ModalSizeMD:
		return 480, 620
	case ModalSizeLG:
		return 560, 660
	case ModalSizeSearch:
		return 620, 620
	case ModalSizeXL:
		return 680, 640
	case ModalSizeWide:
		return 760, 680
	default:
		return 480, 620
	}
}

func modalViewportWidth(ctx *ui.Context, tierW float32) float32 {
	return modalViewportWidthForSize(ctx, ModalSizeMD, tierW)
}

func modalViewportWidthForSize(ctx *ui.Context, size ModalSize, tierW float32) float32 {
	if ctx == nil {
		return tierW
	}
	winW := ctx.Size().Get().Width
	if winW <= 0 {
		return tierW
	}
	margin := float32(32)
	if size == ModalSizeWide {
		margin = 48
	}
	avail := winW - margin
	if avail < 0 {
		avail = 0
	}
	if avail < tierW {
		return avail
	}
	return tierW
}

func modalViewportMaxHeight(ctx *ui.Context, tierMaxH float32) float32 {
	return modalViewportMaxHeightForSize(ctx, ModalSizeMD, tierMaxH)
}

func modalViewportMaxHeightForSize(ctx *ui.Context, size ModalSize, tierMaxH float32) float32 {
	if ctx == nil {
		return tierMaxH
	}
	winH := ctx.Size().Get().Height
	if winH <= 0 {
		return tierMaxH
	}
	ratio := float32(0.84)
	if size == ModalSizeWide {
		ratio = 0.80
	}
	vh := winH * ratio
	if vh < tierMaxH {
		return vh
	}
	return tierMaxH
}

// modalScrimColor returns the calibrated V6.1 optical backdrop scrim.
// Nested (second-layer) modals step down opacity so stacked scrims never turn pitch black.
func modalScrimColor(nested bool) s.Color {
	if nested {
		return s.LightDark(s.RGBA(15, 15, 18, 0.12), s.RGBA(0, 0, 0, 0.28))
	}
	return s.LightDark(s.RGBA(15, 15, 18, 0.22), s.RGBA(0, 0, 0, 0.52))
}

const (
	modalEnterScale   float32 = 0.96
	modalExitScale    float32 = 0.97
	popoverEnterScale float32 = 0.96
)

// modalMotionAttr applies the V6.1 enter (200ms) / exit (140ms) modal & alert animation.
// Under ReduceMotion, Pose (scale + vertical slide) degrades to pure opacity fade while
// DialogBase's fadeWith continues synchronizing the backdrop scrim fade.
func modalMotionAttr() s.Attr {
	ctx := ui.Current()
	return s.Dynamic(func() s.Attr {
		if ctx != nil && ctx.Preferences().ReduceMotion {
			return s.Of(
				ui.Animate(&ui.Transition{
					Opacity:      true,
					Animation:    animModal200,
					ExitDuration: 140 * time.Millisecond,
					ExitEase:     easeGlide,
				}),
				s.Enter(s.Opacity(0)),
				s.Exit(s.Opacity(0)),
			)
		}
		return s.Of(
			ui.Animate(&ui.Transition{
				Opacity:      true,
				Pose:         true,
				Animation:    animModal200,
				ExitDuration: 140 * time.Millisecond,
				ExitEase:     easeGlide,
			}),
			s.Enter(s.Opacity(0), s.Scale(modalEnterScale), s.Y(6)),
			s.Exit(s.Opacity(0), s.Scale(modalExitScale), s.Y(3)),
		)
	})
}

// popoverMotionAttr applies the V6.1 160ms fade + subtle scale/slide enter/exit transition
// for anchored popovers, degrading Pose cleanly to pure opacity fade under ReduceMotion.
func popoverMotionAttr() s.Attr {
	ctx := ui.Current()
	return s.Dynamic(func() s.Attr {
		if ctx != nil && ctx.Preferences().ReduceMotion {
			return s.Of(
				ui.Animate(&ui.Transition{
					Opacity:      true,
					Animation:    ui.Animation{Duration: 160 * time.Millisecond, Ease: easePop},
					ExitDuration: 120 * time.Millisecond,
					ExitEase:     easeGlide,
				}),
				s.Enter(s.Opacity(0)),
				s.Exit(s.Opacity(0)),
			)
		}
		return s.Of(
			ui.Animate(&ui.Transition{
				Opacity:      true,
				Pose:         true,
				Animation:    ui.Animation{Duration: 160 * time.Millisecond, Ease: easePop},
				ExitDuration: 120 * time.Millisecond,
				ExitEase:     easeGlide,
			}),
			s.Enter(s.Opacity(0), s.Scale(popoverEnterScale), s.Y(-4)),
			s.Exit(s.Opacity(0), s.Scale(popoverEnterScale), s.Y(-4)),
		)
	})
}

// modalWellBgColor returns the recessed well background inside Layer 4 modals.
func modalWellBgColor() s.Color {
	return s.LightDark(s.Hex("#F5F5F7"), s.Hex("#161617"))
}

// modalWellBorderColor returns the subtle 0.5dip border for recessed modal wells.
func modalWellBorderColor() s.Color {
	return s.LightDark(s.RGBA(0, 0, 0, 0.06), s.RGBA(255, 255, 255, 0.07))
}

// modalWellStyle styles recessed section/summary/read-only wells inside Layer 4 modals,
// replacing same-color insetSubbox nesting.
func modalWellStyle() s.Attr {
	return s.Of(
		s.Width(s.Fill),
		s.Background(modalWellBgColor()),
		s.BorderWidth(0.5),
		s.BorderColor(modalWellBorderColor()),
		s.Radius(10),
		s.Padding(12, 14),
		s.Gap(8),
	)
}

func modalWell(children func()) ui.Element {
	return ui.Column().Style(modalWellStyle()).Children(children)
}

func modalSectionCaption(title string) {
	ui.Text(title).Style(
		s.FontSize(11.5),
		s.FontWeight(s.Semibold),
		s.TextColor(s.Palette.TextMuted),
		s.LetterSpacing(0.03),
	)
}

func modalLabelColor() s.Color {
	return s.LightDark(s.Hex("#525252"), s.Hex("#B3B3B3"))
}

// modalInputStyle gives standard V6.1/V6.3 32px r8 0.5dip text inputs inside modals.
func modalInputStyle() s.Attr {
	return s.Of(
		s.Width(s.Fill),
		s.Height(32),
		s.Radius(8),
		s.Padding(0, 10),
		s.FontSize(13),
		s.Background(elevatedSurfaceColor()),
		s.BorderWidth(0.5),
		s.BorderColor(hairlineDefaultColor()),
		fairyHairlineInputFocusAttr(),
	)
}

// modalField renders a top-aligned 12px Medium label above an input control.
func modalField[V ui.StringValue](label V, control func()) {
	ui.Column().Style(s.Width(s.Fill), s.Gap(5)).Children(func() {
		ui.Text(label).Style(
			s.FontSize(12),
			s.FontWeight(s.Medium),
			s.TextColor(modalLabelColor()),
		)
		if control != nil {
			control()
		}
	})
}

// modalSwitchRow renders a compact horizontal fairySwitch row inside modal forms
// (no bottom border line cluttering form fields).
func modalSwitchRow(label string, on *ui.Signal[bool], sub string) {
	ui.Row().Style(
		s.Width(s.Fill),
		s.Align(s.Center),
		s.Justify(s.SpaceBetween),
		s.Gap(12),
		s.Padding(2, 0),
	).Children(func() {
		ui.Column().Style(s.Grow(1), s.MinWidth(0), s.Gap(2)).Children(func() {
			ui.Text(label).Style(s.FontSize(13), s.FontWeight(s.Medium), s.TextColor(s.Palette.Text))
			if sub != "" {
				ui.Text(sub).Style(s.FontSize(11.5), s.TextColor(s.Palette.TextMuted), s.LineHeight(1.4))
			}
		})
		fairySwitch(on, "").Label(label)
	})
}

func bindDisabledAny(btn ui.Element, disabled any) {
	switch d := disabled.(type) {
	case *ui.Signal[bool]:
		if d != nil {
			btn.Disabled(d)
		}
	case *ui.Memo[bool]:
		if d != nil {
			btn.Disabled(d)
		}
	case func() bool:
		if d != nil {
			btn.Disabled(d)
		}
	case bool:
		btn.Disabled(d)
	}
}

func renderTextAny(val any, attrs ...s.Attr) ui.Element {
	var el ui.Element
	switch v := val.(type) {
	case string:
		el = ui.Text(v)
	case *ui.Signal[string]:
		el = ui.Text(v)
	case *ui.Memo[string]:
		el = ui.Text(v)
	case func() string:
		el = ui.Text(v)
	default:
		el = ui.Text("")
	}
	if len(attrs) > 0 {
		el.Style(attrs...)
	}
	return el
}

func bindLabelAny(el ui.Element, val any) {
	switch v := val.(type) {
	case string:
		if v != "" {
			el.Label(v)
		}
	case *ui.Signal[string]:
		if v != nil {
			el.Label(v)
		}
	case *ui.Memo[string]:
		if v != nil {
			el.Label(v)
		}
	case func() string:
		if v != nil {
			el.Label(v)
		}
	}
}

func peekTextAny(val any) string {
	switch v := val.(type) {
	case string:
		return v
	case *ui.Signal[string]:
		if v != nil {
			return v.Peek()
		}
	case *ui.Memo[string]:
		if v != nil {
			return v.Peek()
		}
	case func() string:
		if v != nil {
			return v()
		}
	}
	return ""
}

// primaryActionBtnDyn renders a V6.1 28px r7 primary action button with reactive label (e.g. "保存" / "保存中…").
func primaryActionBtnDyn[V ui.StringValue](_ *ShellUI, a11yLabel V, labelFn func() string, disabled any, onClick func()) ui.Element {
	btn := ui.ButtonBase().
		Style(
			s.MinHeight(28),
			s.Padding(5, 13),
			s.Radius(7),
			s.Align(s.Center),
			s.Justify(s.Center),
			s.Background(s.Palette.Accent),
			elevation1Shadow(),
			s.Hover(s.Background(s.Palette.AccentHover)),
			s.Pressed(s.Background(s.Palette.AccentPressed)),
			pressScaleAttr(),
			s.Disabled(s.Opacity(0.38)),
			ui.Animate(&ui.Transition{Colors: true, Opacity: true, Pose: true, Animation: animPress120}),
		).
		OnClick(onClick).
		Children(func() {
			if labelFn != nil {
				ui.Text(labelFn).Style(s.FontSize(13), s.FontWeight(s.Medium), s.TextColor(s.Palette.AccentText))
			} else {
				ui.Text(a11yLabel).Style(s.FontSize(13), s.FontWeight(s.Medium), s.TextColor(s.Palette.AccentText))
			}
		})
	if labelFn != nil {
		btn.Label(labelFn)
	} else {
		btn.Label(a11yLabel)
	}
	bindDisabledAny(btn, disabled)
	return btn
}

// dangerSolidBtnDyn renders a V6.1 28px r7 solid semantic-red button with reactive label.
func dangerSolidBtnDyn(_ *ShellUI, a11yLabel string, labelFn func() string, disabled any, onClick func()) ui.Element {
	btn := ui.ButtonBase().
		Style(
			s.MinHeight(28),
			s.Padding(5, 13),
			s.Radius(7),
			s.Align(s.Center),
			s.Justify(s.Center),
			s.Background(s.LightDark(s.Hex("#E53945"), s.Hex("#DC2626"))),
			elevation1Shadow(),
			s.Hover(s.Opacity(0.88)),
			pressScaleAttr(),
			s.Disabled(s.Opacity(0.38)),
			ui.Animate(&ui.Transition{Colors: true, Opacity: true, Pose: true, Animation: animPress120}),
		).
		OnClick(onClick).
		Children(func() {
			if labelFn != nil {
				ui.Text(labelFn).Style(s.FontSize(13), s.FontWeight(s.Medium), s.TextColor(s.Hex("#FFFFFF")))
			} else {
				ui.Text(a11yLabel).Style(s.FontSize(13), s.FontWeight(s.Medium), s.TextColor(s.Hex("#FFFFFF")))
			}
		})
	if labelFn != nil {
		btn.Label(labelFn)
	} else {
		btn.Label(a11yLabel)
	}
	bindDisabledAny(btn, disabled)
	return btn
}

// modalCopyButton renders a ghost copy button that morphs in place to semantic green "✓ 已复制" for 1.2s
// with zero height jitter.
func modalCopyButton(sh *ShellUI, idleLabel string, getText func() string, disabled any) ui.Element {
	ctx := ui.Current()
	copied := ui.NewSignal(false)
	var alive atomic.Bool
	alive.Store(true)
	var cancelReset func()
	ui.OnCleanup(func() {
		alive.Store(false)
		if cancelReset != nil {
			cancelReset()
			cancelReset = nil
		}
	})
	var copySeq atomic.Int64

	btn := ui.ButtonBase().
		Label(idleLabel).
		Style(
			s.MinHeight(28),
			s.Padding(5, 12),
			s.Radius(7),
			s.Align(s.Center),
			s.Justify(s.Center),
			s.Background(elevatedSurfaceColor()),
			s.BorderWidth(0.5),
			s.BorderColor(btnBorderColor()),
			elevation1Shadow(),
			s.Hover(s.Background(hoverSurfaceColor())),
			pressScaleAttr(),
			s.Disabled(s.Opacity(0.5)),
			ui.Animate(&ui.Transition{Colors: true, Opacity: true, Pose: true, Animation: animPress120}),
		).
		OnClick(func() {
			if getText == nil {
				return
			}
			txt := getText()
			if txt == "" {
				return
			}
			if ctx != nil {
				ctx.Clipboard().SetText(txt)
			}
			if sh != nil && sh.WriteClipboard != nil {
				if ctx == nil || reflect.ValueOf(sh.WriteClipboard).Pointer() != reflect.ValueOf(mygo.Clipboard.WriteText).Pointer() {
					sh.WriteClipboard(txt)
				}
			} else if ctx == nil {
				mygo.Clipboard.WriteText(txt)
			}
			seq := copySeq.Add(1)
			copied.Set(true)
			if cancelReset != nil {
				cancelReset()
				cancelReset = nil
			}
			if ctx != nil {
				cancelReset = ctx.After(1200*time.Millisecond, func() {
					if alive.Load() && copySeq.Load() == seq {
						copied.Set(false)
					}
				})
			}
		}).
		Children(func() {
			ui.Text(func() string {
				if copied.Get() {
					return trLive(sh, "modal.copied_check")
				}
				return idleLabel
			}).Style(
				s.FontSize(13),
				s.FontWeight(s.Medium),
				s.Dynamic(func() s.Attr {
					if copied.Get() {
						return s.TextColor(successBadgeTextColor())
					}
					return s.TextColor(s.Palette.Text)
				}),
			)
		})
	bindDisabledAny(btn, disabled)
	return btn
}

// fairyModalFooter renders the unified V6.1 3-slot modal footer:
// optional left slot (test button / destructive link / copy / checkbox) and right slot in strict
// platform button order (macOS: [secondary, primary], Windows: [primary, secondary]).
func fairyModalFooter(sh *ShellUI, scrollable bool, left, secondary, primary func()) {
	pad := s.Padding(4, 20, 18, 20)
	border := s.BorderWidth(0)
	if scrollable {
		pad = s.Padding(12, 20)
		border = s.BorderWidth(0.5, 0, 0, 0)
	}
	ui.Row().Style(
		s.Width(s.Fill),
		s.Align(s.Center),
		s.Justify(s.SpaceBetween),
		s.Gap(10),
		pad,
		border,
		s.BorderColor(hairlineSubtleColor()),
		s.NoShrink(true),
	).Children(func() {
		if left != nil {
			ui.Row().Style(s.Align(s.Center), s.Gap(8), s.MinWidth(0)).Children(left)
		} else {
			ui.Box().Style(s.Grow(1))
		}
		if secondary != nil || primary != nil {
			ui.Row().Style(s.Align(s.Center), s.Justify(s.End), s.Gap(8), s.NoShrink(true)).Children(func() {
				if sh != nil && !sh.IsMacOS() {
					if primary != nil {
						primary()
					}
					if secondary != nil {
						secondary()
					}
					return
				}
				if secondary != nil {
					secondary()
				}
				if primary != nil {
					primary()
				}
			})
		}
	})
}

// ModalSpec configures a V6.1 unified fairyModal built on ui.DialogBase.
type ModalSpec struct {
	Open            *ui.Signal[bool]
	Size            ModalSize
	Title           any // string, *ui.Signal[string], *ui.Memo[string], or func() string
	Subtitle        any // optional: string, *ui.Signal[string], *ui.Memo[string], or func() string
	HeaderTrailing  func()
	HideClose       bool // false => show standard 26x26 r6 borderless xmark close button
	Scrollable      bool // adds 0.5dip Header bottom divider, ScrollView body, 0.5dip Footer top divider
	Saving          *ui.Signal[bool]
	OnClose         func() // overrides default close action on xmark click
	IsNested        bool
	A11yLabel       any // optional: string, *ui.Signal[string], *ui.Memo[string], or func() string
	NoHeader        bool // true for Spotlight (A-14)
	NoBodyPadding   bool // true for Spotlight (A-14) / custom body layout
	BackdropStyle   []s.Attr
	PanelStyle      []s.Attr
	Body            func(panel ui.Element)
	Banners         func() // fixed outside ScrollView, directly above Footer
	FooterLeft      func()
	FooterSecondary func()
	FooterPrimary   func()
	CustomFooter    func()
}

// fairyModal mounts a V6.1 DialogBase modal with automatic BindBlockingModal, nested scrim step-down,
// saving refusable Esc/backdrop guard, 4-tier responsive sizing, and standard 3-zone skeleton.
func fairyModal(sh *ShellUI, spec ModalSpec) {
	if spec.Open == nil {
		return
	}
	sh.BindBlockingModal(spec.Open)

	if spec.Saving != nil {
		ui.Watch(spec.Open.Get, func(on, prev bool) {
			if !on && prev && spec.Saving.Peek() {
				spec.Open.Set(true)
			}
		})
	}

	tierW, tierMaxH := modalTierDimensions(spec.Size)

	ui.DialogBase(spec.Open, func(backdrop, panel ui.Element) {
		ctx := ui.Current()
		depthBefore := sh.pushModalLayer(ctx)
		ui.OnCleanup(func() {
			sh.popModalLayer(ctx)
		})
		nested := spec.IsNested || depthBefore > 0

		backdropAttrs := []s.Attr{
			s.Padding(16),
			s.Background(modalScrimColor(nested)),
		}
		if len(spec.BackdropStyle) > 0 {
			backdropAttrs = append(backdropAttrs, spec.BackdropStyle...)
		}
		backdrop.Style(backdropAttrs...)

		if spec.A11yLabel != nil {
			if sVal, ok := spec.A11yLabel.(string); ok {
				if sVal != "" {
					panel.Label(sVal)
				} else {
					bindLabelAny(panel, spec.Title)
				}
			} else {
				bindLabelAny(panel, spec.A11yLabel)
			}
		} else {
			bindLabelAny(panel, spec.Title)
		}

		panelAttrs := []s.Attr{
			s.Direction(s.Vertical),
			s.Padding(0),
			s.Gap(0),
			s.Radius(14),
			s.Background(elevatedSurfaceColor()),
			s.BorderWidth(0.5),
			s.BorderColor(hairlineDefaultColor()),
			elevation3Shadow(),
			s.Overflow(s.Clip),
			modalMotionAttr(),
			s.Dynamic(func() s.Attr {
				w := modalViewportWidthForSize(ctx, spec.Size, tierW)
				mh := modalViewportMaxHeightForSize(ctx, spec.Size, tierMaxH)
				return s.Of(s.Width(w), s.MaxHeight(mh))
			}),
		}
		if len(spec.PanelStyle) > 0 {
			panelAttrs = append(panelAttrs, spec.PanelStyle...)
		}
		panel.Style(panelAttrs...)

		// 1. Header (fixed, non-scrolling)
		if !spec.NoHeader {
			headerPad := s.Padding(18, 18, 10, 20)
			headerBorder := s.BorderWidth(0)
			if spec.Scrollable {
				headerPad = s.Padding(15, 18, 13, 20)
				headerBorder = s.BorderWidth(0, 0, 0.5, 0)
			}
			ui.Row().Style(
				s.Width(s.Fill),
				s.Align(s.Center),
				s.Justify(s.SpaceBetween),
				s.Gap(12),
				headerPad,
				headerBorder,
				s.BorderColor(hairlineSubtleColor()),
				s.NoShrink(true),
			).Children(func() {
				ui.Column().Style(s.Grow(1), s.MinWidth(0), s.Gap(3)).Children(func() {
					renderTextAny(spec.Title,
						s.FontSize(15),
						s.FontWeight(s.Semibold),
						s.LetterSpacing(-0.15),
						s.TextColor(s.Palette.Text),
					)
					if spec.Subtitle != nil {
						renderTextAny(spec.Subtitle,
							s.FontSize(12),
							s.TextColor(s.Palette.TextMuted),
							tnumAttr(),
						)
					}
				})
				if spec.HeaderTrailing != nil || !spec.HideClose {
					ui.Row().Style(s.Align(s.Center), s.Gap(8), s.NoShrink(true)).Children(func() {
						if spec.HeaderTrailing != nil {
							spec.HeaderTrailing()
						}
						if !spec.HideClose {
							ui.Dynamic(func() {
								_ = activeUILang(sh)
								closeBtn := renderIconButton(sh, tr(sh, "modal.close_dialog"), tr(sh, "common.close"), "xmark", svgClose, 13, false, func() {
									if spec.Saving != nil && spec.Saving.Peek() {
										return
									}
									if spec.OnClose != nil {
										spec.OnClose()
									} else {
										spec.Open.Set(false)
									}
								})
								// Keep close button keyboard-accessible (default TabStop); form modals explicitly
								// call .Focus() on their first editable control so initial focus never lands on ×.
								if spec.Saving != nil {
									closeBtn.Disabled(spec.Saving)
								}
							})
						}
					})
				}
			})
		}

		// 2. Body
		if spec.Body != nil {
			if spec.NoBodyPadding {
				ui.Column().Style(s.Width(s.Fill), s.Grow(1), s.MinHeight(0)).Children(func() {
					spec.Body(panel)
				})
			} else if spec.Scrollable {
				hasFooter := spec.FooterLeft != nil || spec.FooterSecondary != nil || spec.FooterPrimary != nil || spec.CustomFooter != nil
				chromeReserve := float32(64)
				if hasFooter {
					chromeReserve = 124
				}
				if spec.Banners != nil {
					chromeReserve += 48
				}
				ui.ScrollView().Style(
					s.Width(s.Fill),
					s.Grow(1),
					s.MinHeight(0),
					s.Dynamic(func() s.Attr {
						mh := modalViewportMaxHeightForSize(ctx, spec.Size, tierMaxH) - chromeReserve
						if mh < 120 {
							mh = 120
						}
						return s.MaxHeight(mh)
					}),
				).Children(func() {
					ui.Column().Style(
						s.Width(s.Fill),
						s.Padding(16, 20),
						s.Gap(13),
					).Children(func() {
						spec.Body(panel)
					})
				})
			} else {
				ui.Column().Style(
					s.Width(s.Fill),
					s.Padding(6, 20, 16, 20),
					s.Gap(12),
				).Children(func() {
					spec.Body(panel)
				})
			}
		}

		// 3. Banners (fixed outside scroll area, directly above Footer)
		if spec.Banners != nil {
			ui.Column().Style(
				s.Width(s.Fill),
				s.Padding(0, 20, 10, 20),
				s.Gap(8),
				s.NoShrink(true),
			).Children(spec.Banners)
		}

		// 4. Footer
		if spec.CustomFooter != nil {
			spec.CustomFooter()
		} else if spec.FooterLeft != nil || spec.FooterSecondary != nil || spec.FooterPrimary != nil {
			fairyModalFooter(sh, spec.Scrollable, spec.FooterLeft, spec.FooterSecondary, spec.FooterPrimary)
		}
	})
}

// AlertSeverity classifies the 3 semantic tiers of V6.1 fairyAlert.
type AlertSeverity int

const (
	AlertConfirm     AlertSeverity = iota // neutral soft badge + shield, primaryActionBtn
	AlertWarning                          // amber soft badge + alert-triangle, primaryActionBtn, default focus on cancel
	AlertDestructive                      // red soft badge + trash/log-out/terminal, dangerSolidBtn, default focus on cancel
)

// AlertSpec configures a V6.1 unified fairyAlert built on ui.DialogBase.
type AlertSpec struct {
	Open              *ui.Signal[bool]
	Severity          AlertSeverity
	Icon              *ui.SVG // optional override; defaults by Severity
	Title             any     // string, *ui.Signal[string], *ui.Memo[string], or func() string
	Message           any     // optional: string, *ui.Signal[string], *ui.Memo[string], or func() string
	CancelLabel         string  // defaults to tr("common.cancel") unless SingleButton is active
	CancelLabelFn       func() string
	OnCancel            func()
	PrimaryLabel        string
	PrimaryLabelFn      func() string
	PrimaryDisabled     any
	OnPrimary           func()
	SingleButton        bool
	SingleButtonFn      func() bool
	SingleButtonLabel   string // defaults to tr("common.got_it")
	SingleButtonLabelFn func() string
	LeftActionLabel     string // optional left-slot ghost button (e.g. C-17)
	LeftActionLabelFn   func() string
	OnLeftAction        func()
	Saving            *ui.Signal[bool]
	IsNested          bool
	A11yLabel         any
	OnDismiss         func() // invoked if closed via Esc (not button click)
}

func alertDefaultIcon(sev AlertSeverity) *ui.SVG {
	switch sev {
	case AlertConfirm:
		return svgShield
	case AlertWarning:
		return svgAlert
	default:
		return svgTrash
	}
}

// fairyAlert mounts a V6.1 DialogBase confirmation/warning/destructive alert dialog.
// Fixed SM 400px width, no × button, swallows outside clicks (Esc closes unless saving),
// explicit primary/cancel roles (permanently fixing Windows button-highlight & focus bugs),
// automatic BindBlockingModal, and automatic nested scrim opacity step-down.
func fairyAlert(sh *ShellUI, spec AlertSpec) {
	if spec.Open == nil {
		return
	}
	sh.BindBlockingModal(spec.Open)

	var handledByButton atomic.Bool

	if spec.Saving != nil || spec.OnDismiss != nil {
		ui.Watch(spec.Open.Get, func(on, prev bool) {
			if on && !prev {
				handledByButton.Store(false)
				return
			}
			if !on && prev {
				// Button-initiated closes (Primary / Cancel / LeftAction / SingleButton) always
				// proceed even if OnPrimary synchronously flips spec.Saving to true.
				if handledByButton.Swap(false) {
					return
				}
				if spec.Saving != nil && spec.Saving.Peek() {
					spec.Open.Set(true)
					return
				}
				if spec.OnDismiss != nil {
					spec.OnDismiss()
				}
			}
		})
	}

	ui.DialogBase(spec.Open, func(backdrop, panel ui.Element) {
		ctx := ui.Current()
		depthBefore := sh.pushModalLayer(ctx)
		ui.OnCleanup(func() {
			sh.popModalLayer(ctx)
		})
		nested := spec.IsNested || depthBefore > 0

		var defaultFocusEl ui.Element

		// Swallow clicks on the backdrop so outside clicks never accidentally dismiss alerts;
		// Escape still dismisses via MyGo's layerEscape (refused while saving == true).
		backdrop.Style(
			s.Padding(16),
			s.Background(modalScrimColor(nested)),
		).OnClick(func() {
			if defaultFocusEl.Valid() {
				defaultFocusEl.Focus()
			}
		})

		panel.Role(ui.RoleAlertDialog)
		if spec.A11yLabel != nil {
			if sVal, ok := spec.A11yLabel.(string); ok {
				if sVal != "" {
					panel.Label(sVal)
				} else {
					bindLabelAny(panel, spec.Title)
				}
			} else {
				bindLabelAny(panel, spec.A11yLabel)
			}
		} else {
			bindLabelAny(panel, spec.Title)
		}

		panel.Style(
			s.Direction(s.Vertical),
			s.Padding(20, 20, 18, 20),
			s.Gap(0),
			s.Radius(14),
			s.Background(elevatedSurfaceColor()),
			s.BorderWidth(0.5),
			s.BorderColor(hairlineDefaultColor()),
			elevation3Shadow(),
			s.Overflow(s.Clip),
			modalMotionAttr(),
			s.Dynamic(func() s.Attr {
				w := modalViewportWidth(ctx, 400)
				mh := modalViewportMaxHeight(ctx, 440)
				return s.Of(s.Width(w), s.MaxHeight(mh))
			}),
		)

		iconSVG := spec.Icon
		if iconSVG == nil {
			iconSVG = alertDefaultIcon(spec.Severity)
		}

		// Top horizontal row: 36x36 r10 soft semantic icon badge + right title & body
		ui.Row().Style(
			s.Width(s.Fill),
			s.Align(s.Start),
			s.Gap(14),
		).Children(func() {
			badgeAttrs := []s.Attr{
				s.Size(36),
				s.Radius(10),
				s.Align(s.Center),
				s.Justify(s.Center),
				s.NoShrink(true),
			}
			var iconCol s.Color
			switch spec.Severity {
			case AlertConfirm:
				badgeAttrs = append(badgeAttrs,
					s.Background(modalWellBgColor()),
					s.BorderWidth(0.5),
					s.BorderColor(modalWellBorderColor()),
				)
				iconCol = s.Palette.Text
			case AlertWarning:
				badgeAttrs = append(badgeAttrs, s.Background(warnSoftColor()))
				iconCol = memoryWarnColor()
			default:
				badgeAttrs = append(badgeAttrs, s.Background(dangerSoftColor()))
				iconCol = s.Palette.Danger
			}
			ui.Box().Style(badgeAttrs...).Children(func() {
				renderIcon(sh, "", iconSVG, 16, iconCol)
			})

			ui.Column().Style(s.Grow(1), s.MinWidth(0), s.Gap(6)).Children(func() {
				renderTextAny(spec.Title,
					s.FontSize(15),
					s.FontWeight(s.Semibold),
					s.LetterSpacing(-0.15),
					s.LineHeight(1.35),
					s.TextColor(s.Palette.Text),
				)
				if spec.Message != nil {
					ui.ScrollView().Style(
						s.Width(s.Fill),
						s.MaxHeight(220),
					).Children(func() {
						renderTextAny(spec.Message,
							s.FontSize(12.5),
							s.LineHeight(1.55),
							s.TextColor(s.Palette.TextMuted),
						)
					})
				}
			})
		})

		renderAlertActionRow := func(isSingle bool) {
			// Bottom action row
			ui.Row().Style(
				s.Width(s.Fill),
				s.MarginTop(18),
				s.Align(s.Center),
				s.Justify(s.SpaceBetween),
				s.Gap(8),
				s.NoShrink(true),
			).Children(func() {
				if isSingle {
					ui.Box().Style(s.Grow(1))
					lbl := spec.SingleButtonLabel
					if spec.SingleButtonLabelFn != nil {
						lbl = spec.SingleButtonLabelFn()
					}
					if lbl == "" {
						lbl = tr(sh, "common.got_it")
					}
					okBtn := primaryActionBtn(sh, lbl, false, func() {
						handledByButton.Store(true)
						spec.Open.Set(false)
						if spec.OnCancel != nil {
							spec.OnCancel()
						}
					})
					defaultFocusEl = okBtn
					okBtn.Focus()
					return
				}

				leftLabel := spec.LeftActionLabel
				if spec.LeftActionLabelFn != nil {
					leftLabel = spec.LeftActionLabelFn()
				}
				if leftLabel != "" {
					leftBtn := ghostActionBtnDisabled(sh, leftLabel, nil, spec.Saving, func() {
						if spec.Saving != nil && spec.Saving.Peek() {
							return
						}
						handledByButton.Store(true)
						spec.Open.Set(false)
						if spec.OnLeftAction != nil {
							spec.OnLeftAction()
						}
					})
					leftBtn.TabStop(true)
				} else {
					ui.Box().Style(s.Grow(1))
				}

				cancelLabel := spec.CancelLabel
				if spec.CancelLabelFn != nil {
					cancelLabel = spec.CancelLabelFn()
				}
				if cancelLabel == "" {
					cancelLabel = tr(sh, "common.cancel")
				}
				primaryLabel := spec.PrimaryLabel
				if spec.PrimaryLabelFn != nil {
					primaryLabel = spec.PrimaryLabelFn()
				}
				if primaryLabel == "" {
					primaryLabel = tr(sh, "common.confirm")
				}

				var cancelBtn, primaryBtn ui.Element

				renderCancel := func() {
					cancelBtn = ghostActionBtnDisabled(sh, cancelLabel, nil, spec.Saving, func() {
						if spec.Saving != nil && spec.Saving.Peek() {
							return
						}
						handledByButton.Store(true)
						spec.Open.Set(false)
						if spec.OnCancel != nil {
							spec.OnCancel()
						}
					})
				}

				renderPrimary := func() {
					onPrimaryClick := func() {
						if spec.Saving != nil && spec.Saving.Peek() {
							return
						}
						handledByButton.Store(true)
						spec.Open.Set(false)
						if spec.OnPrimary != nil {
							spec.OnPrimary()
						}
					}
					if spec.Severity == AlertDestructive {
						primaryBtn = dangerSolidBtnDyn(sh, primaryLabel, spec.PrimaryLabelFn, spec.PrimaryDisabled, onPrimaryClick)
					} else {
						primaryBtn = primaryActionBtnDyn(sh, primaryLabel, spec.PrimaryLabelFn, spec.PrimaryDisabled, onPrimaryClick)
					}
				}

				ui.Row().Style(s.Align(s.Center), s.Justify(s.End), s.Gap(8), s.NoShrink(true)).Children(func() {
					if sh != nil && !sh.IsMacOS() {
						renderPrimary()
						renderCancel()
					} else {
						renderCancel()
						renderPrimary()
					}
				})

				// Explicit platform-independent safe default focus:
				// AlertDestructive & AlertWarning ALWAYS focus the safe Cancel button (preventing accidental Enter);
				// AlertConfirm focuses the Primary button.
				if spec.Severity == AlertConfirm {
					defaultFocusEl = primaryBtn
				} else {
					defaultFocusEl = cancelBtn
				}
				if defaultFocusEl.Valid() {
					defaultFocusEl.Focus()
				}
			})
		}

		ui.Dynamic(func() {
			_ = activeUILang(sh)
			isSingle := spec.SingleButton
			if spec.SingleButtonFn != nil {
				isSingle = spec.SingleButtonFn()
			}
			renderAlertActionRow(isSingle)
		})
	})
}

// renderFairyToastViewport mounts the V6.0 calibrated global Toast viewport
// (Radius 10, 0.5dip hairline border, elevation2Shadow, Layer 4 surface).
func renderFairyToastViewport(sh *ShellUI) {
	ui.ToastViewportBase(func(v ui.Element) {
		v.Style(
			s.AlignSelf(s.End),
			s.Margin(16),
			s.Gap(8),
			s.Align(s.End),
		)
	}, func(t ui.ToastParts) {
		isErr := t.Type == "error"
		borderCol := hairlineDefaultColor()
		if isErr {
			borderCol = s.LightDark(s.RGBA(220, 38, 38, 0.28), s.RGBA(255, 105, 97, 0.34))
		}
		t.Root.Style(
			s.Direction(s.Horizontal),
			s.Align(s.Center),
			s.Gap(10),
			s.Padding(9, 14),
			s.Radius(10),
			s.MaxWidth(440),
			s.Background(elevatedSurfaceColor()),
			s.BorderWidth(0.5),
			s.BorderColor(borderCol),
			elevation2Shadow(),
			ui.Animate(&ui.Transition{
				Opacity:      true,
				Pose:         true,
				Animation:    animPop200,
				ExitDuration: 140 * time.Millisecond,
				ExitEase:     easeGlide,
			}),
			s.Enter(s.Opacity(0), s.Y(6)),
			s.Exit(s.Opacity(0), s.Y(4)),
		)
		if isErr {
			renderIcon(sh, "alert", svgAlert, 15, s.Palette.Danger)
		}
		ui.Column().Style(s.Grow(1), s.MinWidth(0), s.Gap(2)).Children(func() {
			titleCol := s.Palette.Text
			if isErr {
				titleCol = s.Palette.Danger
			}
			ui.Text(t.Title).Style(s.FontSize(13), s.FontWeight(s.Medium), s.TextColor(titleCol))
			if t.Description != "" {
				ui.Text(t.Description).Style(s.FontSize(12), s.TextColor(s.Palette.TextMuted), s.LineHeight(1.4))
			}
		})
		if t.Action != "" {
			t.ActionButton().Style(
				s.MinHeight(24),
				s.Padding(3, 10),
				s.Radius(6),
				s.Background(elevatedSurfaceColor()),
				s.BorderWidth(0.5),
				s.BorderColor(btnBorderColor()),
				s.Hover(s.Background(hoverSurfaceColor())),
				pressScaleAttr(),
			).Children(func() {
				ui.Text(t.Action).Style(s.FontSize(12), s.FontWeight(s.Medium), s.TextColor(s.Palette.Text))
			})
		}
	})
}
