package main

import (
	"context"

	s "github.com/egoist/mygo/style"
	"github.com/egoist/mygo/ui"

	"github.com/eloxt/fairy/desktop/model"
	"github.com/eloxt/fairy/shared/protocol"
)

const inspectorAutoCollapseWidth float32 = 1080

// renderRootView builds the complete Pure Go MyGo Native UI tree (V4.1 Pure Flat 3-Column).
// Kept pure & window-independent so Headless UI tests can mount it directly via ui.NewTester.
func renderRootView(sh *ShellUI) {
	ctx := ui.Current()

	// Synchronize platform native Light/Dark theme + user Appearance preference ("auto" | "light" | "dark").
	ui.Effect(func() {
		if ctx != nil {
			applyAppearanceTheme(ctx, sh)
		}
	})

	// Reset route and transient overlays whenever leaving GateReady (logout or account_revoked).
	gateInit := false
	ui.Watch(sh.App.Gate.Get, func(g, _ model.AuthGate) {
		if !gateInit {
			gateInit = true
			return
		}
		if g != model.GateReady {
			sh.ActiveRoute.Set(RouteChat)
			sh.PaletteState.Open.Set(false)
			sh.NewBotDialogOpen.Set(false)
			sh.ChatSearchOpen.Set(false)
			sh.SidebarSearchOpen.Set(false)
			sh.App.BotSearchQuery.Set("")
		}
	})

	// Auto-collapse right Inspector when window narrows below 1080px.
	if ctx != nil {
		if w := ctx.Size().Peek().Width; w > 0 && w < inspectorAutoCollapseWidth {
			ctx.Post(func() { sh.InspectorOpen.Set(false) })
		}
		ui.Watch(func() bool {
			w := ctx.Size().Get().Width
			return w > 0 && w < inspectorAutoCollapseWidth
		}, func(narrow, prev bool) {
			if narrow && !prev {
				sh.InspectorOpen.Set(false)
			}
		})
	}

	// Global keyboard shortcuts matching native system menu.
	ui.Shortcut(ui.Cmd, ui.KeyComma, func() {
		if sh.App.Gate.Peek() != model.GateReady {
			return
		}
		sh.ActiveRoute.Set(RouteSettings)
		go func() {
			_ = sh.App.LoadMemoryScope(context.Background(), protocol.MemoryScopeGlobal, nil)
			_ = sh.App.LoadMyUsage(context.Background())
		}()
	})
	ui.Shortcut(ui.Cmd, ui.KeyN, func() {
		if sh.App.Gate.Peek() != model.GateReady {
			return
		}
		sh.NewBotDialogOpen.Set(true)
	})
	// V4.1: Cmd+\ (macOS) / Ctrl+\ (Windows) toggles Left Sidebar collapse/expand.
	ui.Shortcut(ui.Cmd, ui.KeyBackslash, func() {
		if sh.App.Gate.Peek() != model.GateReady || sh.ActiveRoute.Peek() != RouteChat {
			return
		}
		sh.ToggleSidebar()
	})
	ui.Shortcut(ui.Cmd|ui.Shift, ui.KeyBackslash, func() {
		if sh.App.Gate.Peek() != model.GateReady || sh.ActiveRoute.Peek() != RouteChat {
			return
		}
		sh.InspectorOpen.Set(!sh.InspectorOpen.Peek())
	})
	ui.Shortcut(ui.Cmd, ui.KeyF, func() {
		if sh.App.Gate.Peek() != model.GateReady || sh.ActiveRoute.Peek() != RouteChat {
			return
		}
		sh.ChatSearchOpen.Set(!sh.ChatSearchOpen.Peek())
	})
	ui.Shortcut(0, ui.KeyEscape, func() {
		if sh.ChatSearchOpen.Peek() {
			sh.ChatSearchOpen.Set(false)
		}
		if sh.SidebarSearchOpen.Peek() {
			sh.SidebarSearchOpen.Set(false)
			sh.App.BotSearchQuery.Set("")
		}
	})

	ui.ToastViewport(func(v ui.Element) {
		v.Style(s.AlignSelf(s.End), s.Margin(16))
	})

	// V4.1: Pure opaque solid canvas root (zero macOS Vibrancy/Glass, zero black corner bleed).
	if ctx != nil {
		ctx.Root().Style(s.Background(canvasSurfaceColor()))
	}

	ui.Column().Style(
		s.Width(s.Fill),
		s.Height(s.Fill),
		s.Background(canvasSurfaceColor()),
	).Children(func() {
		// Windows 11 integrated draggable title bar (reserves native caption controls on right).
		if !sh.IsMacOS() {
			renderWindowsTitleBar(sh, ctx)
		}

		ui.Box().Style(s.Grow(1), s.Width(s.Fill), s.MinHeight(0)).Children(func() {
			ui.Dynamic(func() {
				if sh.App.Gate.Get() != model.GateReady {
					ui.Box().Style(
						s.Width(s.Fill),
						s.Height(s.Fill),
						ui.Animate(&ui.Transition{Opacity: true, Pose: true, Animation: animView200}),
						s.Enter(s.Opacity(0), s.Y(5)),
					).Children(func() {
						renderAuthGateView(sh)
					})
					return
				}

				// V4.1 Full-Width Route Layout with 200ms subtle glide transition (#9):
				// - RouteSettings / RouteAdmin: 2-column full-width layout (208px gray nav rail + pure white canvas)
				// - RouteChat: 3-column pure flat layout (resizable/collapsible gray sidebar + pure white chat + collapsible 272px gray Inspector)
				switch sh.ActiveRoute.Get() {
				case RouteSettings:
					ui.Box().Style(
						s.Width(s.Fill),
						s.Height(s.Fill),
						ui.Animate(&ui.Transition{Opacity: true, Pose: true, Animation: animView200}),
						s.Enter(s.Opacity(0), s.Y(5)),
					).Children(func() {
						renderSettingsView(sh)
					})
				case RouteAdmin:
					ui.Box().Style(
						s.Width(s.Fill),
						s.Height(s.Fill),
						ui.Animate(&ui.Transition{Opacity: true, Pose: true, Animation: animView200}),
						s.Enter(s.Opacity(0), s.Y(5)),
					).Children(func() {
						renderAdminView(sh)
					})
				default:
					sidebarCanEnter := sh.App.SidebarCollapsed.Peek()
					inspectorCanEnter := !sh.InspectorOpen.Peek()
					ui.Row().Style(
						s.Width(s.Fill),
						s.Height(s.Fill),
						ui.Animate(&ui.Transition{Opacity: true, Pose: true, Animation: animView200}),
						s.Enter(s.Opacity(0), s.Y(5)),
					).Children(func() {
						// Collapsible & resizable Left Sidebar (#1)
						ui.Show(func() bool {
							collapsed := sh.App.SidebarCollapsed.Get()
							if collapsed {
								sidebarCanEnter = true
							}
							return !collapsed
						}, func() {
							renderSidebar(sh, sidebarCanEnter)
						})
						// Drag Resize Handle between Sidebar and Chat Canvas
						ui.Show(func() bool { return !sh.App.SidebarCollapsed.Get() }, func() {
							renderSidebarResizer(sh)
						})
						// Center Pure-White Chat Canvas
						renderChatArea(sh)
						// Collapsible Right Inspector 272px (#2)
						ui.Show(func() bool {
							open := sh.InspectorOpen.Get()
							if !open {
								inspectorCanEnter = true
							}
							return open
						}, func() {
							renderInspector(sh, inspectorCanEnter)
						})
					})
				}
			})
		})
	})

	// Global dialogs & overlays: Cmd/Ctrl+K Command Palette, New Bot Dialog, 409 Memory Conflict Modal
	renderCommandPalette(sh)
	renderNewBotDialog(sh)
	renderMemoryConflictDialog(sh)
}

// renderWindowsTitleBar draws the 36px draggable Win11 title strip while leaving native
// minimize/maximize/close controls clear via ui.Context.TitleBar().
func renderWindowsTitleBar(sh *ShellUI, ctx *ui.Context) {
	ui.Row().Style(s.Dynamic(func() s.Attr {
		h := float32(36)
		padRight := float32(136)
		if ctx != nil {
			tb := ctx.TitleBar().Get()
			if tb.Height > 0 {
				h = tb.Height
			}
			if tb.Right > 0 {
				padRight = tb.Right + 12
			}
		}
		return s.Of(
			s.Width(s.Fill),
			s.Height(h),
			s.NoShrink(true),
			s.Background(sidebarSurfaceColor()),
			s.BorderWidth(0, 0, 1, 0),
			s.BorderColor(s.Palette.Border),
			s.Padding(0, padRight, 0, 14),
			s.Align(s.Center),
			s.Gap(8),
		)
	})).DragWindow().Children(func() {
		renderBrandBadge(sh, 18)
		ui.Text("Fairy").Style(s.FontSize(12.5), s.FontWeight(s.Semibold), s.TextColor(s.Palette.Text))
	})
}
