package main

import (
	"context"
	"sort"
	"sync"

	"github.com/egoist/mygo"
	s "github.com/egoist/mygo/style"
	"github.com/egoist/mygo/ui"

	"github.com/eloxt/fairy/desktop/model"
)

const (
	standaloneDefaultWidth  = 760
	standaloneDefaultHeight = 680
	standaloneMinWidth      = 460
	standaloneMinHeight     = 440
)

// StandaloneWindowHandle abstracts a live MyGo window so StandaloneWindowManager can be
// thoroughly unit-tested in headless mode without spawning OS windows.
type StandaloneWindowHandle interface {
	Show()
	Focus()
	Close()
	IsDestroyed() bool
	SetTitle(title string)
}

// StandaloneWindowFactory creates a new native secondary window for a single Bot.
type StandaloneWindowFactory func(opts mygo.WindowOptions, onClosed func()) StandaloneWindowHandle

type mygoStandaloneHandle struct {
	w *mygo.Window
}

func (h *mygoStandaloneHandle) Show()                 { h.w.Show() }
func (h *mygoStandaloneHandle) Focus()                { h.w.Focus() }
func (h *mygoStandaloneHandle) Close()                { h.w.Close() }
func (h *mygoStandaloneHandle) IsDestroyed() bool     { return h.w.IsDestroyed() }
func (h *mygoStandaloneHandle) SetTitle(title string) { h.w.SetTitle(title) }

func defaultStandaloneWindowFactory(opts mygo.WindowOptions, onClosed func()) StandaloneWindowHandle {
	w := mygo.NewWindow(opts)
	if onClosed != nil {
		w.OnClosed(onClosed)
	}
	return &mygoStandaloneHandle{w: w}
}

type standaloneWindowEntry struct {
	botID    string
	handle   StandaloneWindowHandle
	lightbox *lightboxState
	offFocus func()
	offBlur  func()
	closed   bool
}

// StandaloneWindowManager manages V4.5 focused single-bot secondary windows.
// Rules:
//   - Same botID is strictly deduplicated: re-opening focuses the existing window.
//   - Different botIDs may stay open concurrently, sharing one AppState & SSE connection.
//   - Deleting a bot (locally or via remote SSE) immediately closes its standalone window.
type StandaloneWindowManager struct {
	sh      *ShellUI
	mu      sync.Mutex
	windows map[string]*standaloneWindowEntry
	Factory StandaloneWindowFactory
}

func NewStandaloneWindowManager(sh *ShellUI) *StandaloneWindowManager {
	return &StandaloneWindowManager{
		sh:      sh,
		windows: make(map[string]*standaloneWindowEntry),
		Factory: defaultStandaloneWindowFactory,
	}
}

// OpenOrFocus opens a focused single-bot window for botID, or brings the existing window
// to the front if one is already alive. Returns true if a new window was created.
func (m *StandaloneWindowManager) OpenOrFocus(botID string) bool {
	if m == nil || m.sh == nil || m.sh.App == nil || botID == "" {
		return false
	}
	bot := m.sh.App.BotByID(botID)
	if bot == nil {
		return false
	}

	m.mu.Lock()
	if existing, ok := m.windows[botID]; ok && !existing.closed && existing.handle != nil && !existing.handle.IsDestroyed() {
		h := existing.handle
		m.mu.Unlock()
		h.Show()
		h.Focus()
		return false
	}
	// Reserve entry slot before spawning to prevent race duplicates.
	entry := &standaloneWindowEntry{botID: botID}
	m.windows[botID] = entry
	factory := m.Factory
	if factory == nil {
		factory = defaultStandaloneWindowFactory
	}
	m.mu.Unlock()

	inspectorOpen := ui.NewSignal(false)
	inspectorTab := ui.NewSignal(InspectorTabMemory)
	chatSearchOpen := ui.NewSignal(false)
	windowFocused := ui.NewSignal(true)
	standaloneLightbox := newLightboxState()
	m.mu.Lock()
	entry.lightbox = standaloneLightbox
	m.mu.Unlock()

	opts := buildStandaloneWindowOptions(m.sh, bot.ID, bot.Name, inspectorOpen, inspectorTab, chatSearchOpen, windowFocused, standaloneLightbox, func(nextTitle string) {
		m.mu.Lock()
		cur := m.windows[botID]
		var h StandaloneWindowHandle
		if cur == entry && !cur.closed && cur.handle != nil && !cur.handle.IsDestroyed() {
			h = cur.handle
		}
		m.mu.Unlock()
		if h != nil {
			h.SetTitle(nextTitle)
		}
	})

	onClosed := func() {
		m.mu.Lock()
		entry.closed = true
		lb := entry.lightbox
		offF := entry.offFocus
		offB := entry.offBlur
		entry.offFocus = nil
		entry.offBlur = nil
		if cur, ok := m.windows[botID]; ok && cur == entry {
			delete(m.windows, botID)
		}
		m.mu.Unlock()
		if offF != nil {
			offF()
		}
		if offB != nil {
			offB()
		}
		if m.sh != nil && m.sh.App != nil {
			m.sh.App.RunOnUI(func() {
				windowFocused.Set(false)
				if lb != nil {
					lb.Close()
				}
				m.sh.ClearDeleteBotDialogForWindow("standalone:" + botID)
			})
			m.sh.App.ClearMemoryConflictForWindow("standalone:" + botID)
		} else if m.sh != nil {
			m.sh.ClearDeleteBotDialogForWindow("standalone:" + botID)
		}
	}

	handle := factory(opts, onClosed)
	var offFocus, offBlur func()
	if mh, ok := handle.(*mygoStandaloneHandle); ok && mh.w != nil {
		windowFocused.Set(mh.w.IsFocused())
		offFocus = mh.w.OnFocus(func() {
			if m.sh != nil && m.sh.App != nil {
				m.sh.App.RunOnUI(func() { windowFocused.Set(true) })
				m.sh.App.KickClientToolsWS()
			} else {
				windowFocused.Set(true)
			}
		})
		offBlur = mh.w.OnBlur(func() {
			if m.sh != nil && m.sh.App != nil {
				m.sh.App.RunOnUI(func() { windowFocused.Set(false) })
			} else {
				windowFocused.Set(false)
			}
		})
	}
	m.mu.Lock()
	if cur, ok := m.windows[botID]; ok && cur == entry {
		entry.handle = handle
		entry.offFocus = offFocus
		entry.offBlur = offBlur
	} else if handle != nil && !handle.IsDestroyed() {
		// Entry was closed concurrently while creating -> tear down immediately.
		m.mu.Unlock()
		if offFocus != nil {
			offFocus()
		}
		if offBlur != nil {
			offBlur()
		}
		handle.Close()
		return false
	}
	m.mu.Unlock()

	if handle != nil {
		handle.Show()
		handle.Focus()
	}

	// Hydrate conversation & bot memories asynchronously without switching main window's SelectedBotID.
	go func() {
		_ = m.sh.App.LoadBotConversation(context.Background(), botID)
	}()

	return true
}

// CloseForBot gracefully closes the standalone window for botID if open.
func (m *StandaloneWindowManager) CloseForBot(botID string) {
	if m == nil || botID == "" {
		return
	}
	m.mu.Lock()
	entry, ok := m.windows[botID]
	var lb *lightboxState
	if ok {
		entry.closed = true
		lb = entry.lightbox
		delete(m.windows, botID)
	}
	m.mu.Unlock()
	if m.sh != nil && m.sh.App != nil {
		m.sh.App.RunOnUI(func() {
			if lb != nil {
				lb.Close()
			}
			m.sh.ClearDeleteBotDialogForWindow("standalone:" + botID)
		})
	} else if m.sh != nil {
		m.sh.ClearDeleteBotDialogForWindow("standalone:" + botID)
	}
	if ok && entry.handle != nil && !entry.handle.IsDestroyed() {
		entry.handle.Close()
	}
	if m.sh != nil && m.sh.App != nil {
		m.sh.App.ClearMemoryConflictForWindow("standalone:" + botID)
	}
}

// CloseAll closes every open standalone bot window (e.g., on logout, account revocation, or quit).
func (m *StandaloneWindowManager) CloseAll() {
	if m == nil {
		return
	}
	m.mu.Lock()
	handles := make([]StandaloneWindowHandle, 0, len(m.windows))
	lightboxes := make([]*lightboxState, 0, len(m.windows))
	closedIDs := make([]string, 0, len(m.windows))
	for id, entry := range m.windows {
		entry.closed = true
		closedIDs = append(closedIDs, id)
		if entry.lightbox != nil {
			lightboxes = append(lightboxes, entry.lightbox)
		}
		if entry.handle != nil && !entry.handle.IsDestroyed() {
			handles = append(handles, entry.handle)
		}
		delete(m.windows, id)
	}
	m.mu.Unlock()
	if m.sh != nil && m.sh.App != nil {
		if len(lightboxes) > 0 || len(closedIDs) > 0 {
			m.sh.App.RunOnUI(func() {
				for _, lb := range lightboxes {
					lb.Close()
				}
				for _, id := range closedIDs {
					m.sh.ClearDeleteBotDialogForWindow("standalone:" + id)
				}
			})
		}
	} else if m.sh != nil {
		for _, id := range closedIDs {
			m.sh.ClearDeleteBotDialogForWindow("standalone:" + id)
		}
	}
	for _, h := range handles {
		h.Close()
	}
	if m.sh != nil && m.sh.App != nil {
		for _, id := range closedIDs {
			m.sh.App.ClearMemoryConflictForWindow("standalone:" + id)
		}
	}
}

// HasOpen reports whether botID currently has an active standalone window.
// Safe to call from background SSE goroutines without touching native window handles.
func (m *StandaloneWindowManager) HasOpen(botID string) bool {
	if m == nil || botID == "" {
		return false
	}
	m.mu.Lock()
	defer m.mu.Unlock()
	entry, ok := m.windows[botID]
	return ok && !entry.closed && entry.handle != nil
}

// OpenBotIDs returns sorted botIDs of currently open standalone windows.
func (m *StandaloneWindowManager) OpenBotIDs() []string {
	if m == nil {
		return nil
	}
	m.mu.Lock()
	defer m.mu.Unlock()
	ids := make([]string, 0, len(m.windows))
	for id, entry := range m.windows {
		if !entry.closed && entry.handle != nil {
			ids = append(ids, id)
		}
	}
	sort.Strings(ids)
	return ids
}

func buildStandaloneWindowOptions(
	sh *ShellUI,
	botID, botName string,
	inspectorOpen *ui.Signal[bool],
	inspectorTab *ui.Signal[int],
	chatSearchOpen *ui.Signal[bool],
	windowFocused *ui.Signal[bool],
	lightbox *lightboxState,
	onTitleChange func(string),
) mygo.WindowOptions {
	title := botName
	if title == "" {
		title = "Fairy"
	}
	opts := mygo.WindowOptions{
		Title:           title,
		Width:           standaloneDefaultWidth,
		Height:          standaloneDefaultHeight,
		MinWidth:        standaloneMinWidth,
		MinHeight:       standaloneMinHeight,
		Vibrancy:        mygo.VibrancyNone,
		BackgroundColor: "light-dark(#ffffff, #141414)",
		Content: ui.View(func() {
			renderStandaloneBotViewWithFocus(sh, botID, inspectorOpen, inspectorTab, chatSearchOpen, windowFocused, lightbox, onTitleChange)
		}),
	}
	if sh.IsMacOS() {
		opts.TitleBarStyle = mygo.TitleBarHiddenInset
		opts.TitleBarHeight = 52
	} else {
		opts.TitleBarStyle = mygo.TitleBarHidden
		opts.TitleBarHeight = 44
		opts.AutoHideMenuBar = true
	}
	return opts
}

// renderStandaloneBotView builds the V4.5 focused single-bot secondary window UI:
//   - ZERO left sidebar; full pure-white chat canvas + floating Bot capsule header + composer.
//   - Window width >= 1080px: Inspector docks on the right with 248-420px drag resizing.
//   - Window width < 1080px (including default 760px): Inspector opens as a right-docked floating
//     overlay drawer (width min(282, 82% winW), soft left shadow) without squeezing chat timeline.
func renderStandaloneBotView(
	sh *ShellUI,
	botID string,
	inspectorOpen *ui.Signal[bool],
	inspectorTab *ui.Signal[int],
	chatSearchOpen *ui.Signal[bool],
	onTitleChange func(string),
) {
	renderStandaloneBotViewWithLightbox(sh, botID, inspectorOpen, inspectorTab, chatSearchOpen, nil, onTitleChange)
}

func renderStandaloneBotViewWithLightbox(
	sh *ShellUI,
	botID string,
	inspectorOpen *ui.Signal[bool],
	inspectorTab *ui.Signal[int],
	chatSearchOpen *ui.Signal[bool],
	lightbox *lightboxState,
	onTitleChange func(string),
) {
	renderStandaloneBotViewWithFocus(sh, botID, inspectorOpen, inspectorTab, chatSearchOpen, nil, lightbox, onTitleChange)
}

func renderStandaloneBotViewWithFocus(
	sh *ShellUI,
	botID string,
	inspectorOpen *ui.Signal[bool],
	inspectorTab *ui.Signal[int],
	chatSearchOpen *ui.Signal[bool],
	windowFocused *ui.Signal[bool],
	lightbox *lightboxState,
	onTitleChange func(string),
) {
	ctx := ui.Current()
	if inspectorOpen == nil {
		inspectorOpen = ui.NewSignal(false)
	}
	if inspectorTab == nil {
		inspectorTab = ui.NewSignal(InspectorTabMemory)
	}
	if chatSearchOpen == nil {
		chatSearchOpen = ui.NewSignal(false)
	}
	if lightbox == nil {
		lightbox = newLightboxState()
	}

	ui.Effect(func() {
		if ctx != nil {
			applyAppearanceTheme(sh)
		}
	})

	winWidthMemo := ui.NewMemo(func() float32 {
		if ctx == nil {
			return standaloneDefaultWidth
		}
		w := ctx.Size().Get().Width
		if w <= 0 {
			return standaloneDefaultWidth
		}
		return w
	})
	zeroLeftMemo := ui.NewMemo(func() float32 { return 0 })
	dockedModeMemo := ui.NewMemo(func() bool {
		return winWidthMemo.Get() >= inspectorAutoCollapseWidth
	})

	// Auto-collapse Inspector when narrowing from >=1080px down to <1080px.
	dockInit := false
	ui.Watch(dockedModeMemo.Get, func(docked, prev bool) {
		if !dockInit {
			dockInit = true
			return
		}
		if !docked && prev {
			inspectorOpen.Set(false)
		}
	})

	// Sync OS window title whenever the Bot is renamed from any window or remote SSE.
	titleInit := false
	ui.Watch(func() string {
		for _, b := range sh.App.Bots.Get() {
			if b.ID == botID {
				return b.Name
			}
		}
		return ""
	}, func(name, prev string) {
		if !titleInit {
			titleInit = true
			return
		}
		if name != "" && name != prev && onTitleChange != nil {
			onTitleChange(name)
		}
	})

	// Keyboard shortcuts scoped to this standalone window.
	ui.Shortcut(ui.Cmd|ui.Shift, ui.KeyBackslash, func() {
		inspectorOpen.Set(!inspectorOpen.Peek())
	})
	ui.Shortcut(ui.Cmd, ui.KeyF, func() {
		chatSearchOpen.Set(!chatSearchOpen.Peek())
	})
	ui.Shortcut(0, ui.KeyEscape, func() {
		if chatSearchOpen.Peek() {
			chatSearchOpen.Set(false)
			return
		}
		if inspectorOpen.Peek() && !dockedModeMemo.Peek() {
			inspectorOpen.Set(false)
		}
	})

	renderFairyToastViewport(sh)

	if ctx != nil {
		ctx.Root().Style(s.Background(canvasSurfaceColor()))
	}

	botIDMemo := ui.NewMemo(func() string {
		for _, b := range sh.App.Bots.Get() {
			if b.ID == botID {
				return b.ID
			}
		}
		return ""
	})

	bindings := standaloneChatBindings(sh, botID, inspectorOpen, inspectorTab, chatSearchOpen, winWidthMemo, lightbox)
	bindings.WindowFocused = windowFocused
	standaloneHugeModal := newHugeMessageModalState()
	bindings.HugeMsgModal = standaloneHugeModal
	inspectorDragging := ui.NewSignal(false)

	dockedWidthMemo := ui.NewMemo(func() float32 {
		return model.ClampInspectorWidthForWindow(sh.App.InspectorWidth.Get(), winWidthMemo.Get(), 0)
	})
	drawerWidthMemo := ui.NewMemo(func() float32 {
		winW := winWidthMemo.Get()
		maxW := winW * 0.82
		if maxW <= 0 {
			return model.DefaultInspectorWidth
		}
		if maxW < model.DefaultInspectorWidth {
			return maxW
		}
		return model.DefaultInspectorWidth
	})

	ui.Dynamic(func() {
		_ = activeUILang(sh)
		ui.Box().Label(tr(sh, "a11y.standalone_window")).Style(
			s.Width(s.Fill),
			s.Height(s.Fill),
			s.Background(canvasSurfaceColor()),
			s.Overflow(s.Clip),
		).Children(func() {
			// Main horizontal layout: pure single-bot chat canvas + optional docked right Inspector (when >= 1080px).
			ui.Row().Style(
				s.Width(s.Fill),
				s.Height(s.Fill),
			).Children(func() {
				renderChatCanvas(sh, botIDMemo, bindings)

				ui.Show(func() bool {
					return inspectorOpen.Get() && dockedModeMemo.Get()
				}, func() {
					renderInspectorResizer(sh, winWidthMemo, zeroLeftMemo, inspectorDragging)
					renderInspectorForBot(sh, botIDMemo, bindings, dockedWidthMemo, true, false, inspectorDragging)
				})
			})

			// Overlay right-docked drawer when window width < 1080px (does NOT squeeze chat timeline!).
			ui.Show(func() bool {
				return inspectorOpen.Get() && !dockedModeMemo.Get()
			}, func() {
				ui.Box().Label(tr(sh, "a11y.drawer_backdrop")).Style(
					s.Position(s.Absolute),
					s.Top(0), s.Left(0), s.Right(0), s.Bottom(0),
					s.ZIndex(30),
					s.Background(s.LightDark(s.RGBA(0, 0, 0, 0.06), s.RGBA(0, 0, 0, 0.24))),
				).OnClick(func() {
					inspectorOpen.Set(false)
				})

				ui.Box().Label(tr(sh, "a11y.drawer_container")).Style(
					s.Position(s.Absolute),
					s.Top(0), s.Right(0), s.Bottom(0),
					s.ZIndex(31),
				).Children(func() {
					renderInspectorForBot(sh, botIDMemo, bindings, drawerWidthMemo, true, true, inspectorDragging)
				})
			})
		})
	})

	// P1-2: Standalone 409 Memory Conflict modal, unified Delete Bot alert, V2.1 Lightbox & P1-3 Huge Message modal scoped strictly to this standalone window.
	ui.Dynamic(func() {
		_ = activeUILang(sh)
		renderDeleteBotDialog(sh, bindings.SourceWindowID)
		renderMemoryConflictDialog(sh, bindings.SourceWindowID)
		renderLightboxOverlay(sh, lightbox)
		renderHugeMessageModalWithState(sh, standaloneHugeModal)
	})
}
