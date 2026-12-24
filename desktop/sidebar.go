package main

import (
	"context"
	"slices"
	"strings"

	s "github.com/egoist/mygo/style"
	"github.com/egoist/mygo/ui"

	"github.com/eloxt/fairy/desktop/model"
	"github.com/eloxt/fairy/shared/protocol"
)

func renderSidebar(sh *ShellUI) {
	ctx := ui.Current()
	isMac := sh.IsMacOS()
	var searchInputEl ui.Element

	compactMemo := ui.NewMemo(func() bool {
		return sh.App.SidebarCompact.Get()
	})
	effectiveWidth := ui.NewMemo(func() float32 {
		if compactMemo.Get() {
			return model.CompactSidebarWidth
		}
		return sh.App.SidebarWidth.Get()
	})

	// Entering compact icon-only rail mode always closes inline search and clears query.
	compactInit := false
	ui.Watch(compactMemo.Get, func(compact, _ bool) {
		if !compactInit {
			compactInit = true
			return
		}
		if compact {
			sh.SidebarSearchOpen.Set(false)
			sh.App.BotSearchQuery.Set("")
		}
	})

	// Focus inline search input whenever search bar becomes visible (including click from compact rail 🔍).
	searchVisibleInit := false
	ui.Watch(func() bool {
		return !compactMemo.Get() && sh.SidebarSearchOpen.Get()
	}, func(visible, _ bool) {
		if !searchVisibleInit {
			searchVisibleInit = true
			return
		}
		if visible && ctx != nil {
			ctx.Post(func() {
				if searchInputEl.Valid() {
					searchInputEl.Focus()
				}
			})
		}
	})

	openSettings := func() {
		sh.ActiveRoute.Set(RouteSettings)
		go func() {
			_ = sh.App.LoadMemoryScope(context.Background(), protocol.MemoryScopeGlobal, nil)
			_ = sh.App.LoadMyUsage(context.Background())
		}()
	}

	col := ui.Column().Label("左侧边栏").Style(
		s.Width(effectiveWidth),
		s.NoShrink(true),
		s.Height(s.Fill),
		s.Background(sidebarSurfaceColor()),
		s.Overflow(s.Clip),
		// Disable Width transition during pointer drag for 1:1 tracking; keep smooth glide on snap/reset/Cmd+\.
		s.Dynamic(func() s.Attr {
			if sh.SidebarDragging.Get() {
				return ui.Animate(&ui.Transition{Colors: true, Opacity: true, Animation: animSidebar240})
			}
			return ui.Animate(&ui.Transition{Width: true, Colors: true, Opacity: true, Animation: animSidebar240})
		}),
	)
	col.Children(func() {
		// V4.2 Top Header:
		// - Compact rail (72px): ZERO buttons at top; macOS keeps 46px draggable traffic-light safe area, Windows keeps 14px top breathing space.
		// - Expanded (180..340px): ONLY Search & New Bot circular buttons (NO collapse button, NO Fairy brand centerpiece below).
		ui.Show(compactMemo, func() {
			if isMac {
				ui.Box().Style(
					s.Width(s.Fill),
					s.Height(46),
					s.NoShrink(true),
				).DragWindow()
			} else {
				ui.Box().Style(
					s.Width(s.Fill),
					s.Height(14),
					s.NoShrink(true),
				)
			}
		}, func() {
			if isMac {
				ui.Row().Style(s.Dynamic(func() s.Attr {
					left := float32(74)
					if ctx != nil {
						if tb := ctx.TitleBar().Get(); tb.Left > 0 {
							left = tb.Left + 6
						}
					}
					return s.Of(
						s.Width(s.Fill),
						s.Height(52),
						s.NoShrink(true),
						s.Padding(0, 10, 0, left),
						s.Align(s.Center),
						s.Justify(s.End),
						s.Gap(6),
					)
				})).DragWindow().Children(func() {
					renderSidebarTopActions(sh)
				})
			} else {
				ui.Row().Style(
					s.Width(s.Fill),
					s.Height(48),
					s.NoShrink(true),
					s.Padding(0, 10, 0, 14),
					s.Align(s.Center),
					s.Justify(s.End),
					s.Gap(6),
				).Children(func() {
					renderSidebarTopActions(sh)
				})
			}
		})

		// Inline Animated Search Bar (expanded mode only; 200ms smooth collapse/expand)
		ui.Show(func() bool { return !compactMemo.Get() && sh.SidebarSearchOpen.Get() }, func() {
			ui.Box().Style(
				s.Width(s.Fill),
				s.Padding(0, 10, 8, 10),
				s.NoShrink(true),
				ui.Animate(&ui.Transition{Opacity: true, Animation: animSearch200}),
				s.Enter(s.Collapse(true), s.Opacity(0)),
				s.Exit(s.Collapse(true), s.Opacity(0)),
			).Children(func() {
				inp := ui.TextInput(sh.App.BotSearchQuery).
					Placeholder("搜索助手名称或简介…").
					OnTextKey(func(k ui.TextKey) bool {
						if k.Key == ui.KeyEscape {
							sh.App.BotSearchQuery.Set("")
							sh.SidebarSearchOpen.Set(false)
							return true
						}
						return false
					})
				inp.Label("搜索助手输入框").
					Style(
						s.Width(s.Fill),
						s.Height(32),
						s.Radius(10),
						s.Background(elevatedSurfaceColor()),
						s.BorderWidth(1),
						s.BorderColor(btnBorderColor()),
						s.Padding(0, 10),
						s.FontSize(12.5),
					)
				searchInputEl = inp.Element
			})
		})

		// Exception state: Offline banner only when offline & expanded
		ui.Show(func() bool { return !compactMemo.Get() && sh.App.OfflineMode.Get() }, func() {
			ui.Box().Style(s.Padding(0, 10, 8, 10), s.NoShrink(true)).Children(func() {
				flatInlineNotice(s.Palette.Warning, warnSoftColor(), "离线只读模式")
			})
		})

		// Scrollable Multi-Color Geometric Bot List (starts directly below top bar; keyed ui.For -> zero row rebuilds on bot switch)
		botMapMemo := ui.NewMemoFunc(func() map[string]protocol.BotDTO {
			all := sh.App.Bots.Get()
			m := make(map[string]protocol.BotDTO, len(all))
			for _, b := range all {
				m[b.ID] = b
			}
			return m
		}, nil)

		sidebarEntriesMemo := ui.NewMemoFunc(func() []sidebarListEntry {
			allBots := sh.App.Bots.Get()
			query := strings.ToLower(strings.TrimSpace(sh.App.BotSearchQuery.Get()))

			var pinned, regular []string
			for _, b := range allBots {
				if query != "" {
					hay := strings.ToLower(b.Name + " " + b.LastMessagePreview + " " + b.Bio)
					if !strings.Contains(hay, query) {
						continue
					}
				}
				if b.IsPinned {
					pinned = append(pinned, b.ID)
				} else {
					regular = append(regular, b.ID)
				}
			}

			entries := make([]sidebarListEntry, 0, len(pinned)+len(regular)+1)
			for _, id := range pinned {
				entries = append(entries, sidebarListEntry{Key: "bot:" + id, BotID: id})
			}
			if len(pinned) > 0 && len(regular) > 0 {
				entries = append(entries, sidebarListEntry{Key: "divider", IsDivider: true})
			}
			for _, id := range regular {
				entries = append(entries, sidebarListEntry{Key: "bot:" + id, BotID: id})
			}
			return entries
		}, slices.Equal)

		ui.ScrollView().Style(s.Grow(1), s.Width(s.Fill), s.MinHeight(0)).Children(func() {
			ui.Column().Style(
				s.Width(s.Fill),
				s.Dynamic(func() s.Attr {
					if compactMemo.Get() {
						return s.Of(s.Padding(4, 10, 10, 10), s.Gap(4), s.Align(s.Center))
					}
					return s.Of(s.Padding(4, 8, 10, 8), s.Gap(2), s.Align(s.Stretch))
				}),
			).Children(func() {
				ui.For(sidebarEntriesMemo, func(e sidebarListEntry) string { return e.Key }, func(e sidebarListEntry) {
					if e.IsDivider {
						ui.Box().Style(s.Dynamic(func() s.Attr {
							if compactMemo.Get() {
								return s.Of(s.Width(28), s.Padding(4, 0), s.AlignSelf(s.Center))
							}
							return s.Of(s.Width(s.Fill), s.Padding(6, 10))
						})).Children(func() {
							hairlineDivider()
						})
						return
					}
					renderSidebarBotItem(sh, e.BotID, botMapMemo, compactMemo)
				})
				ui.Show(func() bool { return len(sidebarEntriesMemo.Get()) == 0 && !compactMemo.Get() }, func() {
					ui.Text(func() string {
						if strings.TrimSpace(sh.App.BotSearchQuery.Get()) != "" {
							return "没有匹配的助手"
						}
						return "暂无助手"
					}).Style(
						s.FontSize(12),
						s.TextColor(textTertiaryColor()),
						s.Padding(20, 10),
						s.TextAlign(s.Center),
						s.Width(s.Fill),
					)
				})
			})
		})

		// V4.2 Bottom Footer — ZERO top divider border in both expanded & 72px compact rail modes!
		ui.Show(compactMemo, func() {
			// Compact 72px rail footer: vertical minimalist borderless stack: + -> 🔍 -> ⊞ (Admin/Owner only) -> 32px user avatar
			ui.Column().Style(
				s.Width(s.Fill),
				s.Padding(6, 0, 14, 0),
				s.Align(s.Center),
				s.Gap(4),
				s.NoShrink(true),
			).Children(func() {
				renderRailIconBtn(sh, "新建助手", "新建助手 ("+sh.ShortcutLabel("⌘N", "Ctrl+N")+")", "plus", svgPlus, 17, func() {
					sh.NewBotDialogOpen.Set(true)
				})
				renderRailIconBtn(sh, "搜索助手", "搜索助手", "magnifyingglass", svgSearch, 16, func() {
					_ = sh.App.SetSidebarCompact(false)
					sh.SidebarSearchOpen.Set(true)
				})
				ui.Dynamic(func() {
					u := sh.App.CurrentUser.Get()
					if u == nil || !u.Role.IsAdmin() {
						return
					}
					pending := pendingUserCount(sh.App.AdminUsers.Get())
					ui.Box().Style(s.NoShrink(true)).Children(func() {
						renderRailIconBtn(sh, "管理后台", "管理后台", "square.grid.2x2", svgLayoutGrid, 16, func() {
							sh.ActiveRoute.Set(RouteAdmin)
							go func() { _ = sh.App.LoadAdminAll(context.Background()) }()
						})
						if pending > 0 {
							ui.Box().Style(
								s.Position(s.Absolute),
								s.Top(4),
								s.Right(4),
								s.Size(7),
								s.Radius(999),
								s.Background(s.Palette.Warning),
								s.BorderWidth(1.5),
								s.BorderColor(sidebarSurfaceColor()),
							).PassThrough(true)
						}
					})
				})
				ui.ButtonBase().
					Label("设置").
					Tooltip("打开设置 (" + sh.ShortcutLabel("⌘,", "Ctrl+,") + ")").
					Style(
						s.Size(36),
						s.Radius(999),
						s.Align(s.Center),
						s.Justify(s.Center),
						s.Hover(s.Background(sidebarHoverColor())),
						s.Pressed(s.Scale(0.93)),
						ui.Animate(&ui.Transition{Colors: true, Pose: true, Animation: animPress120}),
					).
					OnClick(openSettings).
					Children(func() {
						ui.Box().Style(
							s.Size(32),
							s.Radius(999),
							s.Background(s.LightDark(s.Hex("#D3DAE2"), s.Hex("#2F333A"))),
							s.Align(s.Center),
							s.Justify(s.Center),
							s.NoShrink(true),
						).Children(func() {
							ui.Icon(svgUser).Style(
								s.Size(16),
								s.TextColor(s.LightDark(s.Hex("#5B6673"), s.Hex("#9BA5B4"))),
							)
						})
					})
			})
		}, func() {
			// Expanded footer (NO top border divider)
			ui.Row().Style(
				s.Width(s.Fill),
				s.Padding(8, 10, 12, 12),
				s.Align(s.Center),
				s.Justify(s.SpaceBetween),
				s.Gap(8),
				s.NoShrink(true),
			).Children(func() {
				// Left: User avatar + nickname trigger -> opens Settings
				ui.ButtonBase().
					Label("设置").
					Tooltip("打开设置 (" + sh.ShortcutLabel("⌘,", "Ctrl+,") + ")").
					Style(
						s.Grow(1),
						s.MinWidth(0),
						s.Padding(5, 8, 5, 4),
						s.Radius(10),
						s.Align(s.Center),
						s.Justify(s.Start),
						s.Gap(9),
						s.Hover(s.Background(sidebarHoverColor())),
						ui.Animate(&ui.Transition{Colors: true, Animation: animPress120}),
					).
					OnClick(openSettings).
					Children(func() {
						ui.Box().Style(
							s.Size(28),
							s.Radius(999),
							s.Background(s.LightDark(s.Hex("#D3DAE2"), s.Hex("#2F333A"))),
							s.Align(s.Center),
							s.Justify(s.Center),
							s.NoShrink(true),
						).Children(func() {
							ui.Icon(svgUser).Style(
								s.Size(15),
								s.TextColor(s.LightDark(s.Hex("#5B6673"), s.Hex("#9BA5B4"))),
							)
						})
						ui.Dynamic(func() {
							nick := "设置"
							if u := sh.App.CurrentUser.Get(); u != nil && strings.TrimSpace(u.Nickname) != "" {
								nick = u.Nickname
							}
							ui.Text(nick).Style(
								s.FontSize(13),
								s.FontWeight(s.Medium),
								s.TextColor(s.Palette.Text),
								s.SingleLine(true),
								s.Grow(1),
							)
						})
					})

				// Right: Rounded-square button (RBAC: Admin Console for Owner/Admin; Settings for normal User)
				ui.Dynamic(func() {
					u := sh.App.CurrentUser.Get()
					if u != nil && u.Role.IsAdmin() {
						pending := pendingUserCount(sh.App.AdminUsers.Get())
						ui.Box().Style(s.NoShrink(true)).Children(func() {
							renderSquareIconBtn(sh, "管理后台", "管理后台", "square.grid.2x2", svgLayoutGrid, 14, func() {
								sh.ActiveRoute.Set(RouteAdmin)
								go func() { _ = sh.App.LoadAdminAll(context.Background()) }()
							})
							if pending > 0 {
								ui.Box().Style(
									s.Position(s.Absolute),
									s.Top(-2),
									s.Right(-2),
									s.Size(8),
									s.Radius(999),
									s.Background(s.Palette.Warning),
									s.BorderWidth(1.5),
									s.BorderColor(sidebarSurfaceColor()),
								).PassThrough(true)
							}
						})
						return
					}
					renderSquareIconBtn(sh, "打开设置", "打开设置 ("+sh.ShortcutLabel("⌘,", "Ctrl+,")+")", "gearshape", svgSettings, 14, openSettings)
				})
			})
		})
	})
}

func renderSidebarTopActions(sh *ShellUI) {
	ui.Dynamic(func() {
		searchOpen := sh.SidebarSearchOpen.Get()
		renderCircleIconBtn(sh, "搜索助手", "搜索助手", "magnifyingglass", svgSearch, 14, searchOpen, false, func() {
			next := !sh.SidebarSearchOpen.Peek()
			sh.SidebarSearchOpen.Set(next)
			if !next {
				sh.App.BotSearchQuery.Set("")
			}
		})
	})
	renderCircleIconBtn(sh, "新建助手", "新建助手 ("+sh.ShortcutLabel("⌘N", "Ctrl+N")+")", "plus", svgPlus, 14, false, false, func() {
		sh.NewBotDialogOpen.Set(true)
	})
}

// renderSidebarResizer renders the 1px hairline divider between Left Sidebar and Chat Canvas
// overlaid with a 7px invisible col-resize drag hotzone, 2px centered accent highlight on hover/drag,
// threshold snap into 72px icon-only rail (<148px) and restore (>120px), live pixel badge, and double-click reset to 240px.
func renderSidebarResizer(sh *ShellUI) {
	ctx := ui.Current()
	hovered := ui.NewSignal(false)
	var dragging bool
	var startedCompact bool
	var startX, startW float32

	// If route leaves RouteChat mid-drag before pointer release, always clear SidebarDragging
	// and persist both current width and compact rail state so state never gets stuck.
	ui.OnCleanup(func() {
		if !dragging && !sh.SidebarDragging.Peek() {
			return
		}
		dragging = false
		w := model.ClampSidebarWidth(sh.App.SidebarWidth.Peek())
		compact := sh.App.SidebarCompact.Peek()
		finish := func() {
			sh.SidebarDragging.Set(false)
			_ = sh.App.SetSidebarState(w, compact)
		}
		if ctx != nil {
			ctx.Post(finish)
		} else {
			finish()
		}
	})

	accentCol := func() s.Color {
		if bot := sh.App.SelectedBot(); bot != nil {
			return botAccentColor(sh, bot.ID, bot.IsDefault)
		}
		return s.Palette.Accent
	}

	ui.Box().Style(
		s.Width(1),
		s.Height(s.Fill),
		s.NoShrink(true),
		s.Background(s.Palette.Border),
		s.ZIndex(25),
	).Children(func() {
		// 7px centered invisible hit area (-3px left, +3px right of the 1px hairline)
		grip := ui.Box().
			Label("调整侧边栏宽度").
			Tooltip("拖拽调整宽度（<148px 切仅图标 · 双击复位 240px）").
			Style(
				s.Position(s.Absolute),
				s.Top(0),
				s.Bottom(0),
				s.Left(-3),
				s.Width(7),
				s.Cursor(s.CursorResizeColumn),
			)
		grip.OnHover(func(in bool) {
			hovered.Set(in)
		})
		grip.OnPointer(func(ev ui.PointerEvent) {
			switch ev.Kind {
			case ui.PointerPress:
				if ev.Button != 0 {
					return
				}
				if ev.Clicks >= 2 {
					dragging = false
					sh.SidebarDragging.Set(false)
					sh.ResetSidebarWidth()
					return
				}
				dragging = true
				startedCompact = sh.App.SidebarCompact.Peek()
				startX = ev.Window.X
				if startedCompact {
					startW = model.CompactSidebarWidth
				} else {
					startW = sh.App.SidebarWidth.Peek()
				}
				sh.SidebarDragging.Set(true)
			case ui.PointerMove:
				if !dragging || !sh.SidebarDragging.Peek() {
					dragging = false
					return
				}
				raw := startW + (ev.Window.X - startX)
				if !startedCompact {
					// Started from expanded state: single threshold at 148px for this drag gesture (zero oscillation in 121..147px).
					if raw < model.SidebarCompactCollapseThreshold {
						if !sh.App.SidebarCompact.Peek() {
							sh.SidebarSearchOpen.Set(false)
							sh.App.BotSearchQuery.Set("")
							sh.App.SidebarCompact.Set(true)
						}
						return
					}
					if sh.App.SidebarCompact.Peek() {
						sh.App.SidebarCompact.Set(false)
					}
					sh.App.SidebarWidth.Set(model.ClampSidebarWidth(raw))
					return
				}
				// Started from 72px compact rail: single threshold at 120px for this drag gesture (zero oscillation in 121..147px).
				if raw > model.SidebarCompactExpandThreshold {
					if sh.App.SidebarCompact.Peek() {
						sh.App.SidebarCompact.Set(false)
					}
					sh.App.SidebarWidth.Set(model.ClampSidebarWidth(raw))
					return
				}
				if !sh.App.SidebarCompact.Peek() {
					sh.SidebarSearchOpen.Set(false)
					sh.App.BotSearchQuery.Set("")
					sh.App.SidebarCompact.Set(true)
				}
			case ui.PointerRelease, ui.PointerCancel:
				if !dragging {
					return
				}
				dragging = false
				sh.SidebarDragging.Set(false)
				_ = sh.App.SetSidebarState(sh.App.SidebarWidth.Peek(), sh.App.SidebarCompact.Peek())
			}
		})
		grip.Children(func() {
			// Centered 2px highlight indicator line visible on hover or active drag
			ui.Box().Style(
				s.Position(s.Absolute),
				s.Top(0),
				s.Bottom(0),
				s.Left(2.5),
				s.Width(2),
				s.Dynamic(func() s.Attr {
					if hovered.Get() || sh.SidebarDragging.Get() {
						return s.Background(accentCol())
					}
					return s.Background(s.Transparent)
				}),
				ui.Animate(&ui.Transition{Colors: true, Animation: animHover150}),
			).PassThrough(true)
		})

		// Compact pixel-width feedback pill while actively dragging
		ui.Show(sh.SidebarDragging, func() {
			ui.Box().Style(
				s.Position(s.Absolute),
				s.Top(s.Percent(48)),
				s.Left(10),
				s.Padding(3, 7),
				s.Radius(6),
				s.Background(s.LightDark(s.Hex("#171717"), s.Hex("#F2F2F5"))),
				ui.Animate(&ui.Transition{Opacity: true, Pose: true, Animation: animPress120}),
				s.Enter(s.Opacity(0), s.Scale(0.92)),
				s.Exit(s.Opacity(0), s.Scale(0.92)),
			).PassThrough(true).Children(func() {
				ui.Text(func() string {
					if sh.App.SidebarCompact.Get() {
						return "72 px · 仅图标"
					}
					return formatPxWidth(sh.App.SidebarWidth.Get())
				}).Style(
					s.FontSize(11),
					s.FontWeight(s.Medium),
					s.TextColor(s.LightDark(s.Hex("#FFFFFF"), s.Hex("#131316"))),
					tnumAttr(),
					s.SingleLine(true),
				)
			})
		})
	})
}

func formatPxWidth(w float32) string {
	return truncateText(
		strings.TrimSpace(
			func() string {
				n := int(model.ClampSidebarWidth(w))
				return itoaSimple(n) + " px"
			}(),
		),
		12,
	)
}

func itoaSimple(n int) string {
	if n == 0 {
		return "0"
	}
	var buf [12]byte
	i := len(buf)
	for n > 0 {
		i--
		buf[i] = byte('0' + n%10)
		n /= 10
	}
	return string(buf[i:])
}

type sidebarListEntry struct {
	Key       string
	BotID     string
	IsDivider bool
}

type sidebarBotRowMeta struct {
	ID                 string
	Name               string
	Avatar             string
	Bio                string
	LastMessagePreview string
	IsDefault          bool
	IsPinned           bool
	UnreadCount        int64
}

func renderSidebarBotItem(sh *ShellUI, botID string, botMapMemo *ui.Memo[map[string]protocol.BotDTO], compactMemo *ui.Memo[bool]) {
	isMac := sh.IsMacOS()

	metaMemo := ui.NewMemo(func() sidebarBotRowMeta {
		if b, ok := botMapMemo.Get()[botID]; ok {
			return sidebarBotRowMeta{
				ID:                 b.ID,
				Name:               b.Name,
				Avatar:             b.Avatar,
				Bio:                b.Bio,
				LastMessagePreview: b.LastMessagePreview,
				IsDefault:          b.IsDefault,
				IsPinned:           b.IsPinned,
				UnreadCount:        b.UnreadCount,
			}
		}
		return sidebarBotRowMeta{ID: botID}
	})
	selectedMemo := ui.NewMemo(func() bool {
		return sh.ActiveRoute.Get() == RouteChat && sh.App.SelectedBotID.Get() == botID
	})
	streamingMemo := ui.NewMemo(func() bool {
		return sh.App.StreamingBotIDs.Get()[botID]
	})
	isDefaultMemo := ui.NewMemo(func() bool {
		return metaMemo.Get().IsDefault
	})

	row := ui.Row().Group().
		Tooltip(func() string {
			if compactMemo.Get() {
				return metaMemo.Get().Name
			}
			return ""
		}).
		Style(
			s.Radius(12),
			s.Align(s.Center),
			s.BorderWidth(1),
			s.Pressed(s.Scale(0.985)),
			ui.Animate(&ui.Transition{Colors: true, Shadow: true, Pose: true, Animation: animBotSwitch180}),
			s.Dynamic(func() s.Attr {
				if compactMemo.Get() {
					return s.Of(s.Size(46), s.Padding(0), s.Gap(0), s.Justify(s.Center))
				}
				return s.Of(s.Width(s.Fill), s.Padding(8, 10), s.Gap(10), s.Justify(s.Start))
			}),
			s.Dynamic(func() s.Attr {
				if selectedMemo.Get() {
					return s.Of(
						sidebarSelectedStyle(),
						s.Hover(s.Background(sidebarSelectedBg())),
					)
				}
				return s.Of(
					s.Background(s.Transparent),
					s.BorderColor(s.Transparent),
					s.Shadow(s.BoxShadow{}),
					s.Hover(s.Background(sidebarHoverColor())),
				)
			}),
		)

	row.OnClick(func() {
		sh.ActiveRoute.Set(RouteChat)
		go func() { _ = sh.App.SelectBot(context.Background(), botID) }()
	}).ContextMenu(func(m *ui.Menu) {
		snap := metaMemo.Peek()
		pinLabel := "置顶助手"
		if snap.IsPinned {
			pinLabel = "取消置顶"
		}
		m.Item(pinLabel).OnClick(func() {
			next := !snap.IsPinned
			go func() {
				_, _ = sh.App.UpdateBot(context.Background(), botID, protocol.UpdateBotRequest{IsPinned: &next})
			}()
		})
		m.Item("记忆与设置").OnClick(func() {
			sh.ActiveRoute.Set(RouteChat)
			sh.InspectorOpen.Set(true)
			go func() { _ = sh.App.SelectBot(context.Background(), botID) }()
		})
	}).Children(func() {
		// Windows 11 3px left accent indicator bar on selected item (absolute-positioned so compact avatar stays centered)
		if !isMac {
			ui.Box().Style(
				s.Position(s.Absolute),
				s.Left(2),
				s.Width(3),
				s.Height(18),
				s.Radius(99),
				s.NoShrink(true),
				s.Dynamic(func() s.Attr {
					if selectedMemo.Get() {
						return s.Background(botAccentColor(sh, botID, isDefaultMemo.Get()))
					}
					return s.Background(s.Transparent)
				}),
			).PassThrough(true)
		}

		// Multi-color geometric SVG Bot avatar with hover micro-pop + compact-rail top-right unread/streaming dot
		ui.Box().Style(
			s.Size(34),
			s.Align(s.Center),
			s.Justify(s.Center),
			s.NoShrink(true),
			s.GroupHover(s.Scale(1.05)),
			ui.Animate(&ui.Transition{Pose: true, Animation: animBotSwitch180}),
		).Children(func() {
			ui.Dynamic(func() {
				isDef := isDefaultMemo.Get()
				renderBotAvatar(sh, botID, "", "", isDef, 34)
			})
			ui.Show(func() bool {
				return compactMemo.Get() && (streamingMemo.Get() || metaMemo.Get().UnreadCount > 0)
			}, func() {
				ui.Box().Style(
					s.Position(s.Absolute),
					s.Top(1),
					s.Right(1),
					s.Size(7),
					s.Radius(999),
					s.BorderWidth(1.5),
					s.BorderColor(sidebarSurfaceColor()),
					s.Dynamic(func() s.Attr {
						return s.Background(botAccentColor(sh, botID, isDefaultMemo.Get()))
					}),
				).PassThrough(true)
			})
		})

		ui.Show(func() bool { return !compactMemo.Get() }, func() {
			ui.Column().Style(s.Grow(1), s.MinWidth(0), s.Gap(2)).Children(func() {
				ui.Row().Style(s.Align(s.Center), s.Justify(s.SpaceBetween), s.Gap(6)).Children(func() {
					ui.Text(func() string {
						return metaMemo.Get().Name
					}).Style(
						s.FontSize(13.5),
						s.FontWeight(s.Semibold),
						s.TextColor(s.Palette.Text),
						s.SingleLine(true),
						s.Grow(1),
					)
					ui.Show(streamingMemo, func() {
						ui.Box().Style(
							s.Size(6.5),
							s.Radius(999),
							s.NoShrink(true),
							s.Dynamic(func() s.Attr {
								return s.Background(botAccentColor(sh, botID, isDefaultMemo.Get()))
							}),
						).Tooltip("生成中")
					})
					ui.Show(func() bool {
						return !streamingMemo.Get() && metaMemo.Get().UnreadCount > 0
					}, func() {
						ui.Box().Style(
							s.Size(6.5),
							s.Radius(999),
							s.NoShrink(true),
							s.Dynamic(func() s.Attr {
								return s.Background(botAccentColor(sh, botID, isDefaultMemo.Get()))
							}),
						).Label("未读")
					})
				})
				ui.Text(func() string {
					m := metaMemo.Get()
					if p := truncateText(m.LastMessagePreview, 24); p != "" {
						return p
					}
					return truncateText(m.Bio, 24)
				}).Style(
					s.FontSize(11.8),
					s.TextColor(s.Palette.TextMuted),
					s.SingleLine(true),
					s.Width(s.Fill),
				)
			})
		})
	})
}

func renderNewBotDialog(sh *ShellUI) {
	name := ui.NewSignal("")
	avatar := ui.NewSignal("")
	bio := ui.NewSignal("")
	sysPrompt := ui.NewSignal("")
	selectedModelID := ui.NewSignal("")
	autoMemory := ui.NewSignal(true)
	pinned := ui.NewSignal(false)
	errMsg := ui.NewSignal("")
	saving := ui.NewSignal(false)

	ui.Dialog(sh.NewBotDialogOpen, func(panel ui.Element) {
		panel.Style(modalPanelStyle(440, 560))
		ui.Text("新建助手").Style(s.FontSize(15.5), s.FontWeight(s.Semibold))

		ui.Show(func() bool { return errMsg.Get() != "" }, func() {
			flatInlineNoticeSig(s.Palette.Danger, dangerSoftColor(), errMsg)
		})

		ui.ScrollView().Style(s.Width(s.Fill), s.MaxHeight(410)).Children(func() {
			ui.Column().Style(s.Width(s.Fill), s.Gap(12), s.Padding(2, 0)).Children(func() {
				ui.Form(func() {
					ui.Field("名称", func() {
						ui.TextInput(name).Placeholder("例如：英语教练 / Go 架构助手").Style(s.Width(s.Fill))
					})
					ui.Field("头像字符", func() {
						ui.TextInput(avatar).Placeholder("留空则取名称首字").Style(s.Width(s.Fill))
					})
					ui.Field("简介", func() {
						ui.TextInput(bio).Placeholder("选填").Style(s.Width(s.Fill))
					})
					ui.Field("模型", func() {
						ui.Dynamic(func() {
							models := sh.App.Models.Get()
							ids := []string{""}
							idToLabel := map[string]string{"": "跟随平台默认"}
							for _, m := range models {
								if m.IsEnabled && m.Provider != protocol.ProviderEmbedding {
									ids = append(ids, m.ID)
									idToLabel[m.ID] = m.DisplayName
								}
							}
							ui.SelectNamed(selectedModelID, ids, func(v string) string {
								if lbl, ok := idToLabel[v]; ok {
									return lbl
								}
								return "跟随平台默认"
							}).Style(s.Width(s.Fill))
						})
					})
					ui.Field("System Prompt", func() {
						ui.TextArea(sysPrompt).Lines(3, 6).Placeholder("人设、语气或输出偏好").Style(s.Width(s.Fill))
					})
				})

				kvRow("自动记住重要信息", func() {
					ui.Switch(autoMemory, "")
				})
				kvRow("侧栏置顶", func() {
					ui.Switch(pinned, "")
				})
			})
		})

		dialogFooter(sh,
			func() {
				ghostActionBtn(sh, "取消", func() {
					errMsg.Set("")
					sh.NewBotDialogOpen.Set(false)
				})
			},
			func() {
				primaryActionBtn(sh, "创建", saving, func() {
					trimmed := strings.TrimSpace(name.Peek())
					if trimmed == "" {
						errMsg.Set("请输入助手名称")
						return
					}
					errMsg.Set("")
					saving.Set(true)
					auto := autoMemory.Peek()
					req := protocol.CreateBotRequest{
						Name:              trimmed,
						Avatar:            strings.TrimSpace(avatar.Peek()),
						Bio:               strings.TrimSpace(bio.Peek()),
						SystemPrompt:      sysPrompt.Peek(),
						AutoMemoryEnabled: &auto,
						IsPinned:          pinned.Peek(),
					}
					if mid := strings.TrimSpace(selectedModelID.Peek()); mid != "" {
						req.ModelID = &mid
					}
					go func() {
						_, err := sh.App.CreateBot(context.Background(), req)
						sh.App.RunOnUI(func() {
							saving.Set(false)
							if err != nil {
								errMsg.Set(err.Error())
								return
							}
							name.Set("")
							avatar.Set("")
							bio.Set("")
							sysPrompt.Set("")
							selectedModelID.Set("")
							sh.NewBotDialogOpen.Set(false)
							sh.ActiveRoute.Set(RouteChat)
						})
					}()
				})
			},
		)
	})
}
