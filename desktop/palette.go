package main

import (
	"context"
	"fmt"
	"strconv"
	"strings"

	s "github.com/egoist/mygo/style"
	"github.com/egoist/mygo/ui"

	"github.com/eloxt/fairy/desktop/model"
	"github.com/eloxt/fairy/shared/protocol"
)

type paletteItem struct {
	ID          string
	Title       string
	Detail      string
	Keywords    string
	Group       string // "bots" | "messages" | "commands"
	IsHeader    bool
	IsBot       bool
	AvatarIcon  string
	AvatarColor string
}

func matchesPaletteQuery(it paletteItem, query string) bool {
	q := strings.ToLower(strings.TrimSpace(query))
	if q == "" {
		return true
	}
	hay := strings.ToLower(it.Title + " " + it.Detail + " " + it.Keywords)
	for _, term := range strings.Fields(q) {
		if !strings.Contains(hay, term) {
			return false
		}
	}
	return true
}

func renderCommandPalette(sh *ShellUI) {
	// Cmd/Ctrl+K opens the quick switcher & global message search palette
	ui.Shortcut(ui.Cmd, ui.KeyK, func() {
		if sh.App.Gate.Peek() != model.GateReady {
			return
		}
		sh.PaletteState.Open.Set(!sh.PaletteState.Open.Peek())
	})

	// Clear palette query when closed.
	openInit := false
	ui.Watch(sh.PaletteState.Open.Get, func(open, _ bool) {
		if !openInit {
			openInit = true
			return
		}
		if !open {
			sh.PaletteState.Query.Set("")
		}
	})

	searching := ui.NewSignal(false)

	// Watch palette query to execute live backend global message search
	ui.Watch(func() string {
		if !sh.PaletteState.Open.Get() {
			return ""
		}
		return strings.TrimSpace(sh.PaletteState.Query.Get())
	}, func(q, _ string) {
		if len([]rune(q)) < 2 {
			searching.Set(false)
			sh.GlobalSearchHits.Set(nil)
			return
		}
		searching.Set(true)
		go func(query string) {
			resp, err := sh.App.Client.SearchMessages(context.Background(), query, nil, 12)
			sh.App.RunOnUI(func() {
				if strings.TrimSpace(sh.PaletteState.Query.Peek()) == query {
					searching.Set(false)
					if err == nil {
						sh.GlobalSearchHits.Set(resp.Hits)
					}
				}
			})
		}(q)
	})

	allItems := ui.NewMemoFunc(func() []paletteItem {
		var out []paletteItem
		for _, b := range sh.App.Bots.Get() {
			out = append(out, paletteItem{
				ID:          "bot:" + b.ID,
				Title:       b.Name,
				Detail:      "切换到助手对话",
				Keywords:    b.Name + " bot 助手",
				Group:       "bots",
				IsBot:       true,
				AvatarIcon:  protocol.NormalizeBotAvatarIcon(b.AvatarIcon),
				AvatarColor: protocol.NormalizeBotAvatarColor(b.AvatarColor),
			})
		}

		for _, hit := range sh.GlobalSearchHits.Get() {
			out = append(out, paletteItem{
				ID:       fmt.Sprintf("msg:%s:%d", hit.Message.BotID, hit.Message.Seq),
				Title:    fmt.Sprintf("消息 [%s #%d] %s", hit.BotName, hit.Message.Seq, truncateText(hit.Snippet, 42)),
				Detail:   formatShortTime(hit.Message.CreatedAt),
				Keywords: hit.Snippet + " " + hit.BotName + " " + hit.Message.Content,
				Group:    "messages",
			})
		}

		out = append(out,
			paletteItem{
				ID:       "action:new_bot",
				Title:    "新建助手",
				Detail:   sh.ShortcutLabel("⌘N", "Ctrl+N"),
				Keywords: "new create bot 新建 助手",
				Group:    "commands",
			},
			paletteItem{
				ID:       "action:find",
				Title:    "在当前对话中查找",
				Detail:   sh.ShortcutLabel("⌘F", "Ctrl+F"),
				Keywords: "find search chat 查找 搜索 对话",
				Group:    "commands",
			},
			paletteItem{
				ID:       "action:toggle_sidebar",
				Title:    "切换左栏图标模式",
				Detail:   sh.ShortcutLabel("⌘\\", "Ctrl+\\"),
				Keywords: "sidebar compact rail 左侧栏 仅图标 展开",
				Group:    "commands",
			},
			paletteItem{
				ID:       "action:toggle_inspector",
				Title:    "切换右侧栏",
				Detail:   sh.ShortcutLabel("⌘⇧\\", "Ctrl+Shift+\\"),
				Keywords: "inspector memory 记忆 面板",
				Group:    "commands",
			},
			paletteItem{
				ID:       "action:settings",
				Title:    "打开设置",
				Detail:   sh.ShortcutLabel("⌘,", "Ctrl+,"),
				Keywords: "settings usage profile 设置 用量 画像",
				Group:    "commands",
			},
		)
		if u := sh.App.CurrentUser.Get(); u != nil && u.Role.IsAdmin() {
			out = append(out, paletteItem{
				ID:       "action:admin",
				Title:    "打开管理后台",
				Detail:   "模型、用户、系统与全站用量",
				Keywords: "admin owner 管理 后台 审核 模型",
				Group:    "commands",
			})
		}
		return out
	}, nil)

	filteredItems := ui.NewMemoFunc(func() []paletteItem {
		q := sh.PaletteState.Query.Get()
		src := allItems.Get()
		var bots, msgs, cmds []paletteItem
		for _, it := range src {
			if !matchesPaletteQuery(it, q) {
				continue
			}
			switch it.Group {
			case "bots":
				bots = append(bots, it)
			case "messages":
				msgs = append(msgs, it)
			default:
				cmds = append(cmds, it)
			}
		}
		out := make([]paletteItem, 0, len(bots)+len(msgs)+len(cmds)+3)
		if len(bots) > 0 {
			out = append(out, paletteItem{ID: "hdr:bots", Title: "助手", IsHeader: true})
			out = append(out, bots...)
		}
		if len(msgs) > 0 {
			out = append(out, paletteItem{ID: "hdr:messages", Title: "历史消息", IsHeader: true})
			out = append(out, msgs...)
		}
		if len(cmds) > 0 {
			out = append(out, paletteItem{ID: "hdr:commands", Title: "快捷命令", IsHeader: true})
			out = append(out, cmds...)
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
				_, _ = sh.App.LoadConnectionsOverview(sessCtx)
				_ = sh.App.LoadMyUsage(sessCtx)
			}()
		case id == "action:admin":
			sh.ActiveRoute.Set(RouteAdmin)
			sessCtx := sh.App.SessionContext()
			go func() { _ = sh.App.LoadAdminAll(sessCtx) }()
		}
	}

	label := sh.PaletteState.Label
	if label == "" {
		label = "快速切换与全局消息搜索"
	}
	placeholder := sh.PaletteState.Placeholder
	if placeholder == "" {
		placeholder = "搜索助手、命令或历史消息…"
	}
	emptyText := sh.PaletteState.EmptyText
	if emptyText == "" {
		emptyText = "未找到匹配的助手或消息"
	}
	listHeight := sh.PaletteState.Height
	if listHeight <= 0 {
		listHeight = 340
	}

	// A-14: V6.1 Spotlight Command Palette (LG 560, 16% top golden anchor, 200ms motion,
	// section headers, centered empty state with zero 340px hole, 28px keyboard hint bar)
	fairyModal(sh, ModalSpec{
		Open:          sh.PaletteState.Open,
		Size:          ModalSizeLG,
		A11yLabel:     label,
		NoHeader:      true,
		HideClose:     true,
		NoBodyPadding: true,
		BackdropStyle: []s.Attr{
			s.Justify(s.Start),
			s.Align(s.Center),
			s.Dynamic(func() s.Attr {
				ctx := ui.Current()
				topPad := float32(110)
				if ctx != nil {
					if winH := ctx.Size().Get().Height; winH > 0 {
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

			var list *ui.ListElement[paletteItem, string]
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
					for i, it := range items {
						if !it.IsHeader {
							selectedID.Set(it.ID)
							if list != nil {
								list.ScrollTo(i, 0)
							}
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
					// Fallback reverse scan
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
					if list != nil {
						list.ScrollTo(next, 0)
					}
				}
			}

			// Spotlight-grade borderless top search header + 0.5dip bottom hairline
			field := ui.Row().Style(
				s.Width(s.Fill),
				s.Height(46),
				s.Padding(0, 14),
				s.Align(s.Center),
				s.Gap(10),
				s.BorderWidth(0, 0, 0.5, 0),
				s.BorderColor(hairlineSubtleColor()),
				s.NoShrink(true),
			)
			field.Children(func() {
				renderIcon(sh, "magnifyingglass", svgSearch, 15, textTertiaryColor())
				in := ui.TextInput(sh.PaletteState.Query).
					Placeholder(placeholder).
					OnSubmit(func() {
						if id := activeIDMemo.Peek(); id != "" {
							chooseItem(id)
						}
					})
				in.FocusRing(false)
				in.Label(label).Style(
					s.Grow(1),
					s.MinWidth(0),
					s.Height(s.Fill),
					s.Background(s.Transparent),
					s.BorderWidth(0),
					s.Radius(0),
					s.Padding(0),
					s.FontSize(14),
					s.Hover(s.Background(s.Transparent)),
					s.Focused(s.BorderWidth(0), s.Background(s.Transparent)),
				).Focus()

				ui.Show(searching, func() {
					ui.Text("搜索中…").Style(
						s.FontSize(11.5),
						s.TextColor(textTertiaryColor()),
						s.NoShrink(true),
					)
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

			isShortcutChip := func(detail string) bool {
				return strings.Contains(detail, "⌘") || strings.HasPrefix(detail, "Ctrl+")
			}

			// Fix 340px empty-hole bug: swap list with centered compact empty state when 0 matches
			ui.Show(func() bool { return len(filteredItems.Get()) == 0 }, func() {
				ui.Column().Label("命令面板空态").Style(
					s.Width(s.Fill),
					s.Height(140),
					s.Align(s.Center),
					s.Justify(s.Center),
					s.Gap(8),
					s.Padding(16),
				).Children(func() {
					renderIcon(sh, "magnifyingglass", svgSearch, 20, textTertiaryColor())
					ui.Text(emptyText).Role(ui.RoleStatus).Style(
						s.TextColor(s.Palette.TextMuted),
						s.FontSize(12.5),
					)
				})
			}, func() {
				list = ui.List(filteredItems, func(it paletteItem) string { return it.ID }, func(it paletteItem, row ui.ListRow) {
					if it.IsHeader {
						row.Element().Style(
							s.Background(s.Transparent),
							s.Hover(s.Background(s.Transparent)),
							s.Padding(6, 10, 2, 10),
						)
						ui.Text(it.Title).Style(
							s.FontSize(11),
							s.FontWeight(s.Semibold),
							s.TextColor(textTertiaryColor()),
							s.LetterSpacing(0.04),
						)
						return
					}
					row.Element().OnClick(func() { chooseItem(it.ID) }).Style(
						s.Dynamic(func() s.Attr {
							if activeIDMemo.Get() == it.ID {
								return s.Background(sidebarSelectedBg())
							}
							return s.Background(s.Transparent)
						}),
					)
					if it.IsBot {
						renderBotAvatarView(BotAvatarProps{
							BotID:    strings.TrimPrefix(it.ID, "bot:"),
							IconID:   it.AvatarIcon,
							ColorID:  it.AvatarColor,
							BoxSize:  20,
							IconSize: 20,
							Scene:    AvatarScenePalette,
						})
					}
					ui.Text(it.Title).Style(
						s.Grow(1),
						s.MinWidth(0),
						s.FontSize(13),
						s.FontWeight(s.Medium),
						s.TextColor(s.Palette.Text),
						s.SingleLine(true),
					)
					if it.Detail != "" {
						if isShortcutChip(it.Detail) {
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
								ui.Text(it.Detail).Style(
									s.Font("monospace"),
									s.FontSize(11),
									s.FontWeight(s.Medium),
									s.TextColor(s.Palette.TextMuted),
									tnumAttr(),
								)
							})
						} else {
							ui.Text(it.Detail).Style(
								s.FontSize(11.5),
								s.TextColor(textTertiaryColor()),
								s.SingleLine(true),
								s.NoShrink(true),
								tnumAttr(),
							)
						}
					}
				}).
					RowHeight(34).
					RowLabel(func(it paletteItem) string { return it.Title }).
					RowStyle(s.Of(
						s.Direction(s.Horizontal),
						s.Align(s.Center),
						s.Gap(9),
						s.Padding(0, 10),
						s.Radius(7),
						s.Hover(s.Background(hoverSurfaceColor())),
					))
				list.KeepFocus()
				list.Label(label).Style(s.Width(s.Fill), s.Grow(1), s.MaxHeight(listHeight), s.MinHeight(0), s.Padding(6))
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
				ui.Text("↑↓ 选择 · ↵ 打开 · Esc 关闭").Style(
					s.FontSize(11),
					s.TextColor(textTertiaryColor()),
				)
			})
		},
	})
}
