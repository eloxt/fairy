package main

import (
	"context"

	s "github.com/egoist/mygo/style"
	"github.com/egoist/mygo/ui"

	"github.com/eloxt/fairy/desktop/model"
	"github.com/eloxt/fairy/shared/protocol"
)

const inspectorAutoCollapseWidth float32 = 1080

// renderRootView builds the complete Pure Go MyGo Native UI tree (V3).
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
		}
	})

	// Auto-collapse right Inspector when window narrows below 1080px.
	if ctx != nil {
		if w := ctx.Size().Peek().Width; w > 0 && w < inspectorAutoCollapseWidth {
			sh.InspectorOpen.Set(false)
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
	ui.Shortcut(ui.Cmd, ui.KeyBackslash, func() {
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
	})

	ui.ToastViewport(func(v ui.Element) {
		v.Style(s.AlignSelf(s.End), s.Margin(16))
	})

	// Root element background: MyGo's ui.Context.Root() paints theme.Background (opaque) by default,
	// which covers NSVisualEffectView / Mica and marks CAMetalLayer opaque (causing macOS 26/27 corner
	// mask black pixel bleed). Explicitly set Root() to Transparent when OS vibrancy is active, and
	// gracefully fall back to the native sidebar surface color when vibrancy is off (e.g. Win10).
	if ctx != nil {
		vibrant := ctx.Vibrancy()
		ctx.Root().Style(s.Dynamic(func() s.Attr {
			return s.Background(sidebarSurfaceColor(vibrant.Get(), sh.IsMacOS()))
		}))
	}

	ui.Column().Style(
		s.Width(s.Fill),
		s.Height(s.Fill),
	).Children(func() {
		// Windows 11 integrated draggable title bar (reserves native caption controls + Snap Layouts on right).
		if !sh.IsMacOS() {
			renderWindowsTitleBar(sh, ctx)
		}

		ui.Box().Style(s.Grow(1), s.Width(s.Fill), s.MinHeight(0)).Children(func() {
			ui.Dynamic(func() {
				if sh.App.Gate.Get() != model.GateReady {
					renderAuthGateView(sh)
					return
				}

				// V3 Full-Width Route Layout:
				// - RouteSettings / RouteAdmin: 2-column full-width layout (204px nav rail + flush content surface, Bot list hidden)
				// - RouteChat: 3-column docked layout (232px Bot sidebar + flush chat canvas + collapsible 282px Inspector)
				switch sh.ActiveRoute.Get() {
				case RouteSettings:
					renderSettingsView(sh)
				case RouteAdmin:
					renderAdminView(sh)
				default:
					ui.Row().Style(s.Width(s.Fill), s.Height(s.Fill)).Children(func() {
						renderSidebar(sh)
						renderMainSurface(sh, func() {
							renderChatArea(sh)
							ui.Show(sh.InspectorOpen, func() {
								renderInspector(sh)
							})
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
			s.Padding(0, padRight, 0, 14),
			s.Align(s.Center),
			s.Gap(8),
		)
	})).DragWindow().Children(func() {
		renderBrandBadge(sh, 16)
		ui.Text("Fairy").Style(s.FontSize(12), s.FontWeight(s.Medium), s.TextColor(s.Palette.TextMuted))
	})
}
