package main

import (
	s "github.com/egoist/mygo/style"
	"github.com/egoist/mygo/ui"

	"github.com/eloxt/fairy/desktop/model"
)

// renderRootView builds the complete Pure Go MyGo Native UI tree.
// Kept pure & window-independent so Headless UI tests can mount it directly via ui.NewTester.
func renderRootView(sh *ShellUI) {
	ui.ToastViewport(func(v ui.Element) {
		v.Style(s.AlignSelf(s.End), s.Margin(16))
	})

	ui.Dynamic(func() {
		if sh.App.Gate.Get() != model.GateReady {
			renderAuthGateView(sh)
			return
		}

		// Main 3-column Pure Go Native Desktop Shell:
		// Left: Bot Sidebar | Center: Continuous Chat / Settings / Admin | Right: Collapsible Inspector
		ui.Split(sh.SidebarWidth,
			func() { renderSidebar(sh) },
			func() {
				ui.Dynamic(func() {
					switch sh.ActiveRoute.Get() {
					case RouteSettings:
						renderSettingsView(sh)
					case RouteAdmin:
						renderAdminView(sh)
					default:
						inspectorCollapsed := ui.NewMemo(func() bool {
							return !sh.InspectorOpen.Get()
						})
						ui.Split(sh.InspectorWidth,
							func() { renderChatArea(sh) },
							func() { renderInspector(sh) },
						).Second().
							Collapsed(inspectorCollapsed).
							Limits(ui.SplitLimits{SecondMin: 280, SecondMax: 440}).
							Style(s.Width(s.Fill), s.Height(s.Fill))
					}
				})
			},
		).Limits(ui.SplitLimits{FirstMin: 220, FirstMax: 360}).
			Style(s.Width(s.Fill), s.Height(s.Fill))
	})

	// Global overlays: Cmd/Ctrl+K Command Palette & 409 Memory Conflict Modal
	renderCommandPalette(sh)
	renderMemoryConflictDialog(sh)
}
