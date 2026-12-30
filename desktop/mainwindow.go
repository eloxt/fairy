package main

import (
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
			applyAppearanceTheme(sh)
		}
	})

	// Mirror ActiveRoute into thread-safe atomic snapshot for background OS notification focus checks.
	sh.SetCachedRoute(sh.ActiveRoute.Peek())
	ui.Watch(sh.ActiveRoute.Get, func(route, _ string) {
		sh.SetCachedRoute(route)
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
			sh.SettingsTab.Set(SettingsTabGeneral)
			sh.AdminTab.Set(AdminTabModels)
			sh.PaletteState.Open.Set(false)
			sh.GlobalSearchHits.Set(nil)
			sh.NewBotDialogOpen.Set(false)
			sh.SectionDialogOpen.Set(false)
			sh.DeleteSectionConfirmOpen.Set(false)
			sh.ClearDeleteBotDialog()
			sh.ChatSearchOpen.Set(false)
			if sh.ConnectionsModalOpen != nil {
				sh.ConnectionsModalOpen.Set(false)
			}
			if sh.MainLightbox != nil {
				sh.MainLightbox.Close()
			}
			if sh.HugeMsgModal != nil {
				sh.HugeMsgModal.Close()
			}
			sh.clearQuestionDrafts()
			sh.clearTodoCollapsed()
			sh.clearAttachmentBitmaps()
			sh.clearConnectorIconBitmaps()
			sh.App.ClearConnectorIconCache()
			sh.StandaloneWindows.CloseAll()
			if sh.QuickChat != nil {
				sh.QuickChat.ResetForLogout()
			}
		}
	})

	// Also reset QuickChat state if the active user ID switches directly between accounts.
	userWatchInit := false
	ui.Watch(func() string {
		if u := sh.App.CurrentUser.Get(); u != nil {
			return u.ID
		}
		return ""
	}, func(uid, prevUID string) {
		if !userWatchInit {
			userWatchInit = true
			return
		}
		if prevUID != "" && uid != prevUID {
			sh.SettingsTab.Set(SettingsTabGeneral)
			sh.AdminTab.Set(AdminTabModels)
			sh.PaletteState.Open.Set(false)
			sh.GlobalSearchHits.Set(nil)
			if sh.ConnectionsModalOpen != nil {
				sh.ConnectionsModalOpen.Set(false)
			}
			sh.clearConnectorIconBitmaps()
			sh.App.ClearConnectorIconCache()
			if sh.QuickChat != nil {
				sh.QuickChat.ResetForLogout()
			}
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
			sessCtx := sh.App.SessionContext()
			_ = sh.App.LoadMemoryScope(sessCtx, protocol.MemoryScopeGlobal, nil)
			_ = sh.App.LoadMyUsage(sessCtx)
		}()
	})
	ui.Shortcut(ui.Cmd|ui.Shift, ui.KeyF, func() {
		if sh.App.Gate.Peek() != model.GateReady {
			return
		}
		sh.PaletteState.Open.Set(true)
	})
	ui.Shortcut(ui.Cmd, ui.KeyN, func() {
		if sh.App.Gate.Peek() != model.GateReady {
			return
		}
		sh.NewBotDialogOpen.Set(true)
	})
	// V4.2: Cmd+\ (macOS) / Ctrl+\ (Windows) toggles Left Sidebar expanded <-> 88px icon-only rail.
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
		if sh.CancelSidebarDrag != nil && sh.CancelSidebarDrag() {
			return
		}
		if sh.ChatSearchOpen.Peek() {
			sh.ChatSearchOpen.Set(false)
		}
	})

	renderFairyToastViewport(sh)

	// Global modal overlays mounted once at root.
	renderHugeMessageModal(sh)

	// V6.0: Root reveals OS-native sidebar vibrancy (macOS VibrancySidebar / Win11 VibrancyMica)
	// when active and ReduceTransparency is off; seamlessly falls back to calibrated solid surface
	// (#F3F3F5 / #0F0F10) otherwise. Chat canvas, Inspector, Settings/Admin, and Auth stay 100% opaque.
	if ctx != nil {
		ctx.Root().Style(s.Dynamic(func() s.Attr {
			return sidebarSurfaceAttr()
		}))
	}

	winWidthMemo := ui.NewMemo(func() float32 {
		if ctx == nil {
			return 1280
		}
		w := ctx.Size().Get().Width
		if w <= 0 {
			return 1280
		}
		return w
	})
	leftWidthMemo := ui.NewMemo(func() float32 {
		if sh.App.SidebarCompact.Get() {
			return model.CompactSidebarWidth
		}
		return model.ClampSidebarWidth(sh.App.SidebarWidth.Get())
	})
	inspectorWidthMemo := ui.NewMemo(func() float32 {
		return model.ClampInspectorWidthForWindow(sh.App.InspectorWidth.Get(), winWidthMemo.Get(), leftWidthMemo.Get())
	})
	inspectorDragging := ui.NewSignal(false)

	ui.Column().Style(
		s.Width(s.Fill),
		s.Height(s.Fill),
		s.Dynamic(func() s.Attr {
			return sidebarSurfaceAttr()
		}),
	).Children(func() {
		// Windows 11 integrated draggable title bar (reserves native caption controls on right).
		if !sh.IsMacOS() {
			renderWindowsTitleBar(sh)
		}

		ui.Box().Style(s.Grow(1), s.Width(s.Fill), s.MinHeight(0)).Children(func() {
			ui.Dynamic(func() {
				_ = activeUILang(sh)
				if sh.App.Gate.Get() != model.GateReady {
					renderAuthGateView(sh)
					return
				}

				// V4.2/V4.5 Instant (0ms) Full-Width Route Switch (zero fade/translate transition):
				// - RouteSettings / RouteAdmin: 2-column full-width layout (208px gray nav rail + pure white canvas)
				// - RouteChat: 3-column pure flat layout (resizable/compact 88px gray sidebar + pure white chat + resizable 248-420px Inspector)
				switch sh.ActiveRoute.Get() {
				case RouteSettings:
					renderSettingsView(sh)
				case RouteAdmin:
					renderAdminView(sh)
				default:
					inspectorCanEnter := !sh.InspectorOpen.Peek()
					ui.Row().Style(
						s.Width(s.Fill),
						s.Height(s.Fill),
					).Children(func() {
						// Always-visible Left Sidebar: expanded 180..340px or 88px icon-only rail (NEVER hidden / width=0)
						renderSidebar(sh)
						// Drag Resize Handle between Sidebar and Chat Canvas
						renderSidebarResizer(sh)
						// Center Pure-White Chat Canvas (protected >= 420px via Inspector dynamic clamp)
						renderChatArea(sh)
						// Collapsible & Resizable Right Inspector (default 282px, range 248..420px)
						ui.Show(func() bool {
							open := sh.InspectorOpen.Get()
							if !open {
								inspectorCanEnter = true
							}
							return open
						}, func() {
							renderInspectorResizer(sh, winWidthMemo, leftWidthMemo, inspectorDragging)
							renderInspector(sh, inspectorCanEnter, inspectorWidthMemo, inspectorDragging)
						})
					})
				}
			})
		})
	})

	// Global dialogs & overlays: Search Modal, Connections Modal, New Bot Dialog, Section/Delete Dialogs, 409 Memory Conflict Modal, V2.1 Lightbox
	ui.Dynamic(func() {
		_ = activeUILang(sh)
		renderCommandPalette(sh)
		renderConnectionsModal(sh)
		renderNewBotDialog(sh)
		renderSectionDialogs(sh)
		renderDeleteBotDialog(sh, "")
		renderMemoryConflictDialog(sh, "")
		renderLightboxOverlay(sh, sh.MainLightbox)
	})
}

// renderWindowsTitleBar draws the 36px draggable Win11 title strip while leaving native
// minimize/maximize/close controls clear via ui.Context.TitleBar().
func renderWindowsTitleBar(sh *ShellUI) {
	ctx := ui.Current()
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
			sidebarSurfaceAttr(),
			s.BorderWidth(0, 0, 0.5, 0),
			s.BorderColor(hairlineSubtleColor()),
			s.Padding(0, padRight, 0, 14),
			s.Align(s.Center),
			s.Gap(8),
		)
	})).DragWindow().Children(func() {
		renderObsidianCloverMark(20)
		ui.Text("Fairy").Style(s.FontSize(13), s.FontWeight(s.Semibold), s.LetterSpacing(-0.05), s.TextColor(s.Palette.Text))
	})
}
