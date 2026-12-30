package main

import (
	"context"
	"fmt"
	"sort"
	"strconv"
	"strings"
	"sync"
	"sync/atomic"
	"time"

	s "github.com/egoist/mygo/style"
	"github.com/egoist/mygo/ui"

	"github.com/eloxt/fairy/desktop/model"
	"github.com/eloxt/fairy/shared/protocol"
	"github.com/eloxt/fairy/shared/textutil"
)

const searchModalDebounce = 200 * time.Millisecond

type paletteItemKind uint8

const (
	paletteItemHeader paletteItemKind = iota
	paletteItemBot
	paletteItemMessage
	paletteItemAction
)

type paletteItem struct {
	ID           string
	Kind         paletteItemKind
	Title        string
	Subtitle     string // stripped preview / message snippet
	Meta         string // right-aligned time or shortcut chip
	Keywords     string
	Group        string // "bots" | "messages" | "commands"
	IsHeader     bool
	IsFirstGroup bool
	BotID        string
	AvatarIcon   string
	AvatarColor  string
	ActionSVG    *ui.SVG
	ActionSF     string
}

func matchesPaletteQuery(it paletteItem, query string) bool {
	q := strings.ToLower(strings.TrimSpace(query))
	if q == "" {
		return true
	}
	hay := strings.ToLower(it.Title + " " + it.Subtitle + " " + it.Meta + " " + it.Keywords)
	for _, term := range strings.Fields(q) {
		if !strings.Contains(hay, term) {
			return false
		}
	}
	return true
}

func sortBotsByRecentActivity(bots []protocol.BotDTO) []protocol.BotDTO {
	out := make([]protocol.BotDTO, len(bots))
	copy(out, bots)
	sort.SliceStable(out, func(i, j int) bool {
		ti := out[i].LastMessageAt
		tj := out[j].LastMessageAt
		switch {
		case ti != nil && tj != nil:
			if !ti.Equal(*tj) {
				return ti.After(*tj)
			}
		case ti != nil && tj == nil:
			return true
		case ti == nil && tj != nil:
			return false
		}
		if out[i].IsPinned != out[j].IsPinned {
			return out[i].IsPinned
		}
		return out[i].SortOrder < out[j].SortOrder
	})
	return out
}

func renderCommandPalette(sh *ShellUI) {
	ctx := ui.Current()

	// Cmd/Ctrl+K opens the independent Search modal
	ui.Shortcut(ui.Cmd, ui.KeyK, func() {
		if sh.App.Gate.Peek() != model.GateReady {
			return
		}
		sh.PaletteState.Open.Set(!sh.PaletteState.Open.Peek())
	})

	searching := ui.NewSignal(false)
	var searchMu sync.Mutex
	var debounceCancel func()
	var reqCancel context.CancelFunc
	var searchGen atomic.Uint64

	cancelPendingSearch := func() {
		searchGen.Add(1)
		searchMu.Lock()
		dc := debounceCancel
		debounceCancel = nil
		rc := reqCancel
		reqCancel = nil
		searchMu.Unlock()
		if dc != nil {
			dc()
		}
		if rc != nil {
			rc()
		}
	}

	ui.OnCleanup(func() {
		cancelPendingSearch()
	})

	// Clear palette query and cancel pending search when closed.
	openInit := false
	ui.Watch(sh.PaletteState.Open.Get, func(open, _ bool) {
		if !openInit {
			openInit = true
			return
		}
		if !open {
			cancelPendingSearch()
			searching.Set(false)
			sh.GlobalSearchHits.Set(nil)
			sh.PaletteState.Query.Set("")
		}
	})

	// Watch palette query with 200ms debounce and monotonic generation guard to execute
	// live backend global message search without stale overwrites.
	ui.Watch(func() string {
		if !sh.PaletteState.Open.Get() {
			return ""
		}
		return strings.TrimSpace(sh.PaletteState.Query.Get())
	}, func(q, _ string) {
		cancelPendingSearch()
		if len([]rune(q)) < 2 {
			searching.Set(false)
			sh.GlobalSearchHits.Set(nil)
			return
		}
		gen := searchGen.Add(1)
		searching.Set(true)

		runFetch := func() {
			if searchGen.Load() != gen || !sh.PaletteState.Open.Peek() || strings.TrimSpace(sh.PaletteState.Query.Peek()) != q {
				return
			}
			baseCtx := sh.App.SessionContext()
			if baseCtx == nil {
				baseCtx = context.Background()
			}
			reqCtx, cancel := context.WithCancel(baseCtx)
			searchMu.Lock()
			if searchGen.Load() != gen {
				searchMu.Unlock()
				cancel()
				return
			}
			reqCancel = cancel
			searchMu.Unlock()

			go func(query string, expectedGen uint64, c context.Context, cf context.CancelFunc) {
				defer cf()
				resp, err := sh.App.Client.SearchMessages(c, query, nil, 12)
				sh.App.RunOnUI(func() {
					if searchGen.Load() != expectedGen {
						return
					}
					if !sh.PaletteState.Open.Peek() || strings.TrimSpace(sh.PaletteState.Query.Peek()) != query {
						return
					}
					searching.Set(false)
					if err == nil {
						sh.GlobalSearchHits.Set(resp.Hits)
					} else {
						sh.GlobalSearchHits.Set(nil)
					}
				})
			}(q, gen, reqCtx, cancel)
		}

		var dc func()
		if ctx != nil {
			dc = ctx.After(searchModalDebounce, runFetch)
		} else {
			timer := time.AfterFunc(searchModalDebounce, func() {
				sh.App.RunOnUI(runFetch)
			})
			dc = func() { timer.Stop() }
		}
		searchMu.Lock()
		if searchGen.Load() == gen {
			debounceCancel = dc
		} else if dc != nil {
			dc()
		}
		searchMu.Unlock()
	})

	botLookupMemo := ui.NewMemoFunc(func() map[string]protocol.BotDTO {
		all := sh.App.Bots.Get()
		m := make(map[string]protocol.BotDTO, len(all))
		for _, b := range all {
			m[b.ID] = b
		}
		return m
	}, nil)

	filteredItems := ui.NewMemoFunc(func() []paletteItem {
		_ = activeUILang(sh)
		q := strings.TrimSpace(sh.PaletteState.Query.Get())
		allBots := sh.App.Bots.Get()
		botMap := botLookupMemo.Get()
		hits := sh.GlobalSearchHits.Get()

		// Build quick actions (V6.2 core 5 + sidebar/inspector quick commands)
		actions := []paletteItem{
			{
				ID:        "action:new_bot",
				Kind:      paletteItemAction,
				Title:     tr(sh, "sidebar.new_bot"),
				Meta:      sh.ShortcutLabel("⌘N", "Ctrl+N"),
				Keywords:  "new create bot assistant",
				Group:     "commands",
				ActionSVG: svgPlus,
				ActionSF:  "plus",
			},
			{
				ID:        "action:connections",
				Kind:      paletteItemAction,
				Title:     tr(sh, "sidebar.connections"),
				Keywords:  "connections oauth mcp external services",
				Group:     "commands",
				ActionSVG: svgLayoutGrid,
				ActionSF:  "square.grid.2x2",
			},
			{
				ID:        "action:settings",
				Kind:      paletteItemAction,
				Title:     tr(sh, "sidebar.settings"),
				Meta:      sh.ShortcutLabel("⌘,", "Ctrl+,"),
				Keywords:  "settings general account memory usage permissions language",
				Group:     "commands",
				ActionSVG: svgSettings,
				ActionSF:  "gearshape",
			},
			{
				ID:        "action:find",
				Kind:      paletteItemAction,
				Title:     tr(sh, "palette.act.find"),
				Meta:      sh.ShortcutLabel("⌘F", "Ctrl+F"),
				Keywords:  "find search chat messages",
				Group:     "commands",
				ActionSVG: svgSearch,
				ActionSF:  "magnifyingglass",
			},
			{
				ID:        "action:toggle_sidebar",
				Kind:      paletteItemAction,
				Title:     tr(sh, "palette.act.toggle_sidebar"),
				Meta:      sh.ShortcutLabel("⌘\\", "Ctrl+\\"),
				Keywords:  "sidebar compact rail icon",
				Group:     "commands",
				ActionSVG: svgLayoutGrid,
				ActionSF:  "sidebar.left",
			},
			{
				ID:        "action:toggle_inspector",
				Kind:      paletteItemAction,
				Title:     tr(sh, "palette.act.toggle_inspector"),
				Meta:      sh.ShortcutLabel("⌘⇧\\", "Ctrl+Shift+\\"),
				Keywords:  "inspector memory reminders panel",
				Group:     "commands",
				ActionSVG: svgSparkles,
				ActionSF:  "sidebar.right",
			},
		}
		if u := sh.App.CurrentUser.Get(); u != nil && u.Role.IsAdmin() {
			actions = append(actions, paletteItem{
				ID:        "action:admin",
				Kind:      paletteItemAction,
				Title:     tr(sh, "sidebar.admin"),
				Keywords:  "admin owner console models users connections",
				Group:     "commands",
				ActionSVG: svgShield,
				ActionSF:  "shield",
			})
		}

		// Empty query state: Recent Assistants (up to 6) + Quick Actions
		if q == "" {
			recent := sortBotsByRecentActivity(allBots)
			if len(recent) > 6 {
				recent = recent[:6]
			}
			out := make([]paletteItem, 0, len(recent)+len(actions)+2)
			firstGroup := true
			if len(recent) > 0 {
				out = append(out, paletteItem{
					ID:           "hdr:recent_bots",
					Kind:         paletteItemHeader,
					Title:        tr(sh, "palette.hdr.recent_bots"),
					IsHeader:     true,
					IsFirstGroup: firstGroup,
				})
				firstGroup = false
				for _, b := range recent {
					preview := textutil.StripMarkdownForPreview(b.LastMessagePreview)
					out = append(out, paletteItem{
						ID:          "bot:" + b.ID,
						Kind:        paletteItemBot,
						Title:       b.Name,
						Subtitle:    preview,
						Keywords:    b.Name + " " + preview + " bot " + tr(sh, "common.assistant"),
						Group:       "bots",
						BotID:       b.ID,
						AvatarIcon:  protocol.NormalizeBotAvatarIcon(b.AvatarIcon),
						AvatarColor: protocol.NormalizeBotAvatarColor(b.AvatarColor),
					})
				}
			}
			if len(actions) > 0 {
				out = append(out, paletteItem{
					ID:           "hdr:commands",
					Kind:         paletteItemHeader,
					Title:        tr(sh, "palette.hdr.commands"),
					IsHeader:     true,
					IsFirstGroup: firstGroup,
				})
				out = append(out, actions...)
			}
			return out
		}

		// Non-empty query state: Assistants + Messages + Quick Actions
		var matchedBots, matchedMsgs, matchedCmds []paletteItem
		for _, b := range allBots {
			preview := textutil.StripMarkdownForPreview(b.LastMessagePreview)
			it := paletteItem{
				ID:          "bot:" + b.ID,
				Kind:        paletteItemBot,
				Title:       b.Name,
				Subtitle:    preview,
				Keywords:    b.Name + " " + preview + " bot " + tr(sh, "common.assistant"),
				Group:       "bots",
				BotID:       b.ID,
				AvatarIcon:  protocol.NormalizeBotAvatarIcon(b.AvatarIcon),
				AvatarColor: protocol.NormalizeBotAvatarColor(b.AvatarColor),
			}
			if matchesPaletteQuery(it, q) {
				matchedBots = append(matchedBots, it)
			}
		}

		for _, hit := range hits {
			snippet := textutil.StripMarkdownForPreview(hit.Snippet)
			if snippet == "" {
				snippet = textutil.StripMarkdownForPreview(hit.Message.Content)
			}
			botName := strings.TrimSpace(hit.BotName)
			iconID := protocol.DefaultBotAvatarIcon
			colorID := protocol.DefaultBotAvatarColor
			if b, ok := botMap[hit.Message.BotID]; ok {
				if botName == "" {
					botName = b.Name
				}
				iconID = protocol.NormalizeBotAvatarIcon(b.AvatarIcon)
				colorID = protocol.NormalizeBotAvatarColor(b.AvatarColor)
			}
			if botName == "" {
				botName = tr(sh, "common.assistant")
			}
			matchedMsgs = append(matchedMsgs, paletteItem{
				ID:          fmt.Sprintf("msg:%s:%d", hit.Message.BotID, hit.Message.Seq),
				Kind:        paletteItemMessage,
				Title:       botName,
				Subtitle:    snippet,
				Meta:        formatShortTime(hit.Message.CreatedAt),
				Keywords:    snippet + " " + botName,
				Group:       "messages",
				BotID:       hit.Message.BotID,
				AvatarIcon:  iconID,
				AvatarColor: colorID,
			})
		}

		for _, act := range actions {
			if matchesPaletteQuery(act, q) {
				matchedCmds = append(matchedCmds, act)
			}
		}

		out := make([]paletteItem, 0, len(matchedBots)+len(matchedMsgs)+len(matchedCmds)+3)
		firstGroup := true
		if len(matchedBots) > 0 {
			out = append(out, paletteItem{
				ID:           "hdr:bots",
				Kind:         paletteItemHeader,
				Title:        tr(sh, "palette.hdr.bots"),
				IsHeader:     true,
				IsFirstGroup: firstGroup,
			})
			firstGroup = false
			out = append(out, matchedBots...)
		}
		if len(matchedMsgs) > 0 {
			out = append(out, paletteItem{
				ID:           "hdr:messages",
				Kind:         paletteItemHeader,
				Title:        tr(sh, "palette.hdr.messages"),
				IsHeader:     true,
				IsFirstGroup: firstGroup,
			})
			firstGroup = false
			out = append(out, matchedMsgs...)
		}
		if len(matchedCmds) > 0 {
			out = append(out, paletteItem{
				ID:           "hdr:commands",
				Kind:         paletteItemHeader,
				Title:        tr(sh, "palette.hdr.commands"),
				IsHeader:     true,
				IsFirstGroup: firstGroup,
			})
			out = append(out, matchedCmds...)
		}
		return out
	}, nil)

	chooseItem := func(id string) {
		sh.PaletteState.Open.Set(false)
		switch {
		case strings.HasPrefix(id, "bot:"):
			botID := strings.TrimPrefix(id, "bot:")
			sh.ActiveRoute.Set(RouteChat)
			go func() { _ = sh.App.SelectBot(context.Background(), botID) }()
		case strings.HasPrefix(id, "msg:"):
			parts := strings.Split(id, ":")
			if len(parts) == 3 {
				botID := parts[1]
				if seq, err := strconv.ParseInt(parts[2], 10, 64); err == nil {
					sh.ActiveRoute.Set(RouteChat)
					go func() { _ = sh.App.JumpToMessage(context.Background(), botID, seq) }()
				}
			}
		case id == "action:new_bot":
			sh.NewBotDialogOpen.Set(true)
		case id == "action:connections":
			sh.OpenConnectionsModal()
		case id == "action:find":
			if sh.ActiveRoute.Peek() != RouteChat {
				return
			}
			sh.ChatSearchOpen.Set(!sh.ChatSearchOpen.Peek())
		case id == "action:toggle_sidebar":
			if sh.ActiveRoute.Peek() != RouteChat {
				return
			}
			sh.ToggleSidebar()
		case id == "action:toggle_inspector":
			if sh.ActiveRoute.Peek() != RouteChat {
				return
			}
			sh.InspectorOpen.Set(!sh.InspectorOpen.Peek())
		case id == "action:settings":
			sh.ActiveRoute.Set(RouteSettings)
			go func() {
				sessCtx := sh.App.SessionContext()
				_ = sh.App.LoadMemoryScope(sessCtx, protocol.MemoryScopeGlobal, nil)
				_ = sh.App.LoadMyUsage(sessCtx)
			}()
		case id == "action:admin":
			sh.ActiveRoute.Set(RouteAdmin)
			sessCtx := sh.App.SessionContext()
			go func() { _ = sh.App.LoadAdminAll(sessCtx) }()
		}
	}

	labelFn := func() string {
		label := sh.PaletteState.Label
		if label == "" || label == trLang(model.LangZhHans, "palette.label") || label == trLang(model.LangEn, "palette.label") {
			return trLive(sh, "palette.label")
		}
		return label
	}
	placeholderFn := func() string {
		placeholder := sh.PaletteState.Placeholder
		if placeholder == "" || placeholder == trLang(model.LangZhHans, "palette.placeholder") || placeholder == trLang(model.LangEn, "palette.placeholder") {
			return trLive(sh, "palette.placeholder")
		}
		return placeholder
	}
	baseListHeight := sh.PaletteState.Height
	if baseListHeight <= 0 {
		baseListHeight = 420
	}

	// V6.2 Independent Search Modal (620px width, 420px list max height / 60vh clamp, 16% top golden anchor)
	fairyModal(sh, ModalSpec{
		Open:          sh.PaletteState.Open,
		Size:          ModalSizeSearch,
		A11yLabel:     labelFn,
		NoHeader:      true,
		HideClose:     true,
		NoBodyPadding: true,
		BackdropStyle: []s.Attr{
			s.Justify(s.Start),
			s.Align(s.Center),
			s.Dynamic(func() s.Attr {
				c := ui.Current()
				topPad := float32(110)
				if c != nil {
					if winH := c.Size().Get().Height; winH > 0 {
						topPad = winH * 0.16
						if topPad < 24 {
							topPad = 24
						}
						if topPad > 180 {
							topPad = 180
						}
					}
				}
				return s.Padding(topPad, 16, 24, 16)
			}),
		},
		Body: func(_ ui.Element) {
			selectedID := ui.NewSignal("")
			activeIDMemo := ui.NewMemo(func() string {
				items := filteredItems.Get()
				if len(items) == 0 {
					return ""
				}
				cur := selectedID.Get()
				for _, it := range items {
					if !it.IsHeader && it.ID == cur {
						return cur
					}
				}
				for _, it := range items {
					if !it.IsHeader {
						return it.ID
					}
				}
				return ""
			})

			scrollState := ui.NewScrollState()
			var scrollEl ui.Element
			var inputEl ui.Element
			var rowMu sync.Mutex
			rowEls := make(map[string]ui.Element)

			scrollActiveIntoView := func(id string) {
				if !scrollEl.Valid() || id == "" {
					return
				}
				rowMu.Lock()
				el := rowEls[id]
				rowMu.Unlock()
				if !el.Valid() {
					return
				}
				svRect := scrollEl.Bounds()
				elRect := el.Bounds()
				if svRect.H <= 0 || elRect.H <= 0 {
					return
				}
				curY := scrollState.Y()
				if elRect.Y < svRect.Y {
					nextY := curY - (svRect.Y - elRect.Y) - 6
					if nextY < 0 {
						nextY = 0
					}
					scrollState.ScrollTo(0, nextY)
				} else if elRect.Y+elRect.H > svRect.Y+svRect.H {
					nextY := curY + ((elRect.Y + elRect.H) - (svRect.Y + svRect.H)) + 6
					if maxY := scrollState.MaxY(); nextY > maxY {
						nextY = maxY
					}
					scrollState.ScrollTo(0, nextY)
				}
			}

			step := func(delta int) {
				items := filteredItems.Peek()
				if len(items) == 0 {
					return
				}
				cur := activeIDMemo.Peek()
				idx := -1
				for i, it := range items {
					if !it.IsHeader && it.ID == cur {
						idx = i
						break
					}
				}
				if idx < 0 {
					for _, it := range items {
						if !it.IsHeader {
							selectedID.Set(it.ID)
							scrollActiveIntoView(it.ID)
							return
						}
					}
					return
				}
				next := idx + delta
				if next < 0 {
					next = 0
				}
				if next >= len(items) {
					next = len(items) - 1
				}
				dir := 1
				if delta < 0 {
					dir = -1
				}
				for next >= 0 && next < len(items) && items[next].IsHeader {
					next += dir
				}
				if next < 0 || next >= len(items) || items[next].IsHeader {
					next = idx + delta
					if next < 0 {
						next = 0
					}
					if next >= len(items) {
						next = len(items) - 1
					}
					for next >= 0 && next < len(items) && items[next].IsHeader {
						next -= dir
					}
				}
				if next >= 0 && next < len(items) && !items[next].IsHeader {
					selectedID.Set(items[next].ID)
					scrollActiveIntoView(items[next].ID)
				}
			}

			// Top search input row (52px height, 16px h-pad, 10px gap, 0.5dip bottom hairline)
			field := ui.Row().Style(
				s.Width(s.Fill),
				s.Height(52),
				s.Padding(0, 16),
				s.Align(s.Center),
				s.Gap(10),
				s.BorderWidth(0, 0, 0.5, 0),
				s.BorderColor(hairlineSubtleColor()),
				s.NoShrink(true),
			)
			field.Children(func() {
				renderIcon(sh, "magnifyingglass", svgSearch, 16, s.Palette.TextMuted)
				in := ui.TextInput(sh.PaletteState.Query).
					Placeholder(placeholderFn).
					OnSubmit(func() {
						if id := activeIDMemo.Peek(); id != "" {
							chooseItem(id)
						}
					})
				in.FocusRing(false)
				in.Label(labelFn).Style(
					s.Grow(1),
					s.MinWidth(0),
					s.Height(s.Fill),
					s.Background(s.Transparent),
					s.BorderWidth(0),
					s.Radius(0),
					s.Padding(0),
					s.FontSize(15),
					s.Hover(s.Background(s.Transparent)),
					s.Focused(s.BorderWidth(0), s.Background(s.Transparent), s.Shadow(s.BoxShadow{})),
				).Focus()
				inputEl = in.Element

				// Right dynamic slot: searching indicator OR 20x20 clear button
				ui.Dynamic(func() {
					if searching.Get() {
						ui.Text(trFn(sh, "palette.searching")).Style(
							s.FontSize(12),
							s.TextColor(s.Palette.TextMuted),
							s.NoShrink(true),
						)
						return
					}
					if sh.PaletteState.Query.Get() != "" {
						ui.ButtonBase().
							Label(trFn(sh, "palette.clear_search")).
							Tooltip(trFn(sh, "palette.clear_search")).
							Style(
								s.Size(20),
								s.Radius(999),
								s.Background(subtleFillColor()),
								s.Align(s.Center),
								s.Justify(s.Center),
								s.NoShrink(true),
								s.Hover(s.Background(hoverSurfaceColor())),
								pressScaleAttr(),
								ui.Animate(&ui.Transition{Colors: true, Pose: true, Animation: animPress120}),
							).
							OnClick(func() {
								cancelPendingSearch()
								searching.Set(false)
								sh.GlobalSearchHits.Set(nil)
								sh.PaletteState.Query.Set("")
								if inputEl.Valid() {
									inputEl.Focus()
								}
							}).
							Children(func() {
								renderIcon(sh, "xmark", svgClose, 11, s.Palette.TextMuted)
							})
					}
				})
			})
			field.OnKey(func(k ui.KeyEvent) bool {
				if k.Mods != 0 {
					return false
				}
				switch k.Key {
				case ui.KeyDown:
					step(1)
				case ui.KeyUp:
					step(-1)
				case ui.KeyPageDown:
					step(8)
				case ui.KeyPageUp:
					step(-8)
				default:
					return false
				}
				return true
			})

			isShortcutChip := func(meta string) bool {
				return strings.Contains(meta, "⌘") || strings.HasPrefix(meta, "Ctrl+")
			}

			// List stage: max height min(420, 60vh)
			listStageHeightAttr := s.Dynamic(func() s.Attr {
				maxH := baseListHeight
				if c := ui.Current(); c != nil {
					if winH := c.Size().Get().Height; winH > 0 {
						if capH := winH * 0.60; capH < maxH {
							maxH = capH
						}
					}
				}
				if maxH < 160 {
					maxH = 160
				}
				return s.MaxHeight(maxH)
			})

			// Empty / async loading stage centered cleanly (zero 340px hole)
			ui.Show(func() bool { return len(filteredItems.Get()) == 0 }, func() {
				ui.Column().Label(trFn(sh, "palette.empty_a11y")).Style(
					s.Width(s.Fill),
					s.Height(180),
					s.Align(s.Center),
					s.Justify(s.Center),
					s.Gap(8),
					s.Padding(16),
				).Children(func() {
					ui.Dynamic(func() {
						_ = activeUILang(sh)
						if searching.Get() {
							ui.Text(tr(sh, "palette.searching_messages")).Role(ui.RoleStatus).Style(
								s.TextColor(s.Palette.TextMuted),
								s.FontSize(12.5),
							)
							return
						}
						renderIcon(sh, "magnifyingglass", svgSearch, 20, textTertiaryColor())
						q := strings.TrimSpace(sh.PaletteState.Query.Get())
						msg := tr(sh, "palette.empty")
						if q != "" {
							msg = trf(sh, "palette.empty_for_query", q)
						}
						ui.Text(msg).Role(ui.RoleStatus).Style(
							s.TextColor(s.Palette.TextMuted),
							s.FontSize(12.5),
							s.TextAlign(s.Center),
						)
					})
				})
			}, func() {
				sv := ui.ScrollView().TrackScroll(scrollState).Label(trFn(sh, "palette.list_a11y")).Style(
					s.Width(s.Fill),
					s.Grow(1),
					s.MinHeight(0),
					listStageHeightAttr,
				)
				scrollEl = sv
				ui.OnCleanup(func() { scrollEl = ui.Element{} })
				sv.Children(func() {
					ui.Column().Style(
						s.Width(s.Fill),
						s.Padding(6, 8),
						s.Align(s.Stretch),
					).Children(func() {
						ui.For(filteredItems, func(it paletteItem) string { return it.ID }, func(it paletteItem) {
							if it.IsHeader {
								topMargin := float32(4)
								if it.IsFirstGroup {
									topMargin = 0
								}
								ui.Row().Style(
									s.Width(s.Fill),
									s.Height(28),
									s.MarginTop(topMargin),
									s.Padding(8, 10, 4, 10),
									s.Align(s.Center),
									s.NoShrink(true),
								).Children(func() {
									ui.Text(it.Title).Style(
										s.FontSize(11.5),
										s.FontWeight(s.Semibold),
										s.TextColor(s.Palette.TextMuted),
										s.LetterSpacing(0.04),
									)
								})
								return
							}

							var rowHeight float32
							var rowPad s.Attr
							switch it.Kind {
							case paletteItemBot:
								rowHeight = 48
								rowPad = s.Padding(6, 10)
							case paletteItemMessage:
								rowHeight = 52
								rowPad = s.Padding(7, 10)
							default:
								rowHeight = 36
								rowPad = s.Padding(0, 10)
							}

							row := ui.Row().
								Label(it.Title).
								Style(
									s.Width(s.Fill),
									s.Height(rowHeight),
									rowPad,
									s.Gap(10),
									s.Radius(8),
									s.Align(s.Center),
									s.NoShrink(true),
									s.Hover(s.Background(hoverSurfaceColor())),
									s.Dynamic(func() s.Attr {
										if activeIDMemo.Get() == it.ID {
											return s.Background(sidebarSelectedBg())
										}
										return s.Background(s.Transparent)
									}),
								).
								OnClick(func() { chooseItem(it.ID) })

							rowMu.Lock()
							rowEls[it.ID] = row
							rowMu.Unlock()
							ui.OnCleanup(func() {
								rowMu.Lock()
								delete(rowEls, it.ID)
								rowMu.Unlock()
							})

							row.Children(func() {
								switch it.Kind {
								case paletteItemBot:
									renderBotAvatarView(BotAvatarProps{
										BotID:    it.BotID,
										IconID:   it.AvatarIcon,
										ColorID:  it.AvatarColor,
										BoxSize:  32,
										IconSize: 32,
										Scene:    AvatarScenePalette,
									})
									ui.Column().Style(s.Grow(1), s.MinWidth(0), s.Gap(2)).Children(func() {
										ui.Text(it.Title).Style(
											s.FontSize(13.5),
											s.FontWeight(s.Medium),
											s.TextColor(s.Palette.Text),
											s.SingleLine(true),
											s.MinWidth(0),
										)
										if it.Subtitle != "" {
											ui.Text(it.Subtitle).Style(
												s.FontSize(12),
												s.TextColor(s.Palette.TextMuted),
												s.SingleLine(true),
												s.MinWidth(0),
											)
										}
									})
								case paletteItemMessage:
									renderBotAvatarView(BotAvatarProps{
										BotID:    it.BotID,
										IconID:   it.AvatarIcon,
										ColorID:  it.AvatarColor,
										BoxSize:  28,
										IconSize: 28,
										Scene:    AvatarScenePalette,
									})
									ui.Column().Style(s.Grow(1), s.MinWidth(0), s.Gap(2)).Children(func() {
										ui.Row().Style(s.Width(s.Fill), s.Align(s.Center), s.Justify(s.SpaceBetween), s.Gap(8)).Children(func() {
											ui.Text(it.Title).Style(
												s.FontSize(12.5),
												s.FontWeight(s.Medium),
												s.TextColor(s.Palette.Text),
												s.SingleLine(true),
												s.Grow(1),
												s.MinWidth(0),
											)
											if it.Meta != "" {
												ui.Text(it.Meta).Style(
													s.FontSize(11.5),
													s.TextColor(s.Palette.TextMuted),
													s.SingleLine(true),
													s.NoShrink(true),
													tnumAttr(),
												)
											}
										})
										if it.Subtitle != "" {
											ui.Text(it.Subtitle).Style(
												s.FontSize(12.5),
												s.TextColor(s.Palette.TextMuted),
												s.SingleLine(true),
												s.MinWidth(0),
											)
										}
									})
								default:
									// Quick action row: 24x24 r6 modalWell icon box + 13px Medium title + shortcut chip
									ui.Box().Style(
										s.Size(24),
										s.Radius(6),
										s.Background(modalWellBgColor()),
										s.Align(s.Center),
										s.Justify(s.Center),
										s.NoShrink(true),
									).Children(func() {
										ic := it.ActionSVG
										if ic == nil {
											ic = svgSparkles
										}
										renderIcon(sh, it.ActionSF, ic, 13, s.Palette.TextMuted)
									})
									ui.Text(it.Title).Style(
										s.Grow(1),
										s.MinWidth(0),
										s.FontSize(13),
										s.FontWeight(s.Medium),
										s.TextColor(s.Palette.Text),
										s.SingleLine(true),
									)
									if it.Meta != "" {
										if isShortcutChip(it.Meta) {
											ui.Box().Style(
												s.Height(20),
												s.Padding(0, 6),
												s.Radius(5),
												s.Background(subtleFillColor()),
												s.BorderWidth(0.5),
												s.BorderColor(hairlineSubtleColor()),
												s.Align(s.Center),
												s.Justify(s.Center),
												s.NoShrink(true),
											).Children(func() {
												ui.Text(it.Meta).Style(
													s.Font("monospace"),
													s.FontSize(11),
													s.FontWeight(s.Medium),
													s.TextColor(s.Palette.TextMuted),
													tnumAttr(),
												)
											})
										} else {
											ui.Text(it.Meta).Style(
												s.FontSize(11.5),
												s.TextColor(textTertiaryColor()),
												s.SingleLine(true),
												s.NoShrink(true),
												tnumAttr(),
											)
										}
									}
								}
							})
						})
					})
				})
			})

			// 28px keyboard shortcut hint footer bar
			ui.Row().Style(
				s.Width(s.Fill),
				s.Height(28),
				s.Padding(0, 14),
				s.Align(s.Center),
				s.Justify(s.SpaceBetween),
				s.Background(modalWellBgColor()),
				s.BorderWidth(0.5, 0, 0, 0),
				s.BorderColor(hairlineSubtleColor()),
				s.NoShrink(true),
			).Children(func() {
				ui.Text(trFn(sh, "palette.footer_hint")).Style(
					s.FontSize(11),
					s.TextColor(s.Palette.TextMuted),
				)
				ui.Text(sh.ShortcutLabel("⌘K · ⌘⇧F", "Ctrl+K · Ctrl+Shift+F")).Style(
					s.Font("monospace"),
					s.FontSize(11),
					s.TextColor(s.Palette.TextMuted),
					tnumAttr(),
				)
			})
		},
	})
}
