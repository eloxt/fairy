package main

import (
	"context"
	"slices"
	"strings"
	"unicode/utf8"

	s "github.com/egoist/mygo/style"
	"github.com/egoist/mygo/ui"

	"github.com/eloxt/fairy/desktop/model"
	"github.com/eloxt/fairy/shared/protocol"
)

func renderSidebar(sh *ShellUI) {
	ctx := ui.Current()
	isMac := sh.IsMacOS()
	var searchInputEl ui.Element
	dnd := newSidebarDragTracker()

	sh.CancelSidebarDrag = func() bool {
		if dnd.State.Peek().Active {
			dnd.cancelDrag()
			return true
		}
		return false
	}

	ui.OnCleanup(func() {
		sh.CancelSidebarDrag = nil
		dnd.cancelDrag()
	})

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
		dnd.cancelDrag()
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
			sessCtx := sh.App.SessionContext()
			_ = sh.App.LoadMemoryScope(sessCtx, protocol.MemoryScopeGlobal, nil)
			_, _ = sh.App.LoadConnectionsOverview(sessCtx)
			_ = sh.App.LoadMyUsage(sessCtx)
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
	dnd.setSidebarEl(col)

	col.Children(func() {
		// Top Header:
		// - Compact rail (88px): ZERO buttons at top; macOS keeps 46px draggable traffic-light safe area, Windows keeps 14px top breathing space.
		// - Expanded (180..340px): ONLY Search & New Bot circular buttons.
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
					Placeholder("搜索助手名称…").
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

		// Shared reactive lookup maps for fine-grained row/tile updates
		botMapMemo := ui.NewMemoFunc(func() map[string]protocol.BotDTO {
			all := sh.App.Bots.Get()
			m := make(map[string]protocol.BotDTO, len(all))
			for _, b := range all {
				m[b.ID] = b
			}
			return m
		}, nil)

		layoutMemo := ui.NewMemoFunc(func() sidebarLayoutData {
			return buildSidebarLayout(
				sh.App.Bots.Get(),
				sh.App.BotSections.Get(),
				sh.App.BotSearchQuery.Get(),
			)
		}, nil)

		compactEntriesMemo := ui.NewMemoFunc(func() []compactRailEntry {
			return buildCompactRailEntries(sh.App.Bots.Get(), sh.App.BotSections.Get())
		}, slices.Equal)

		scrollState := ui.NewScrollState()
		sv := ui.ScrollView().TrackScroll(scrollState).Style(s.Grow(1), s.Width(s.Fill), s.MinHeight(0))
		dnd.setScrollContainer(sv, scrollState)
		ui.OnCleanup(func() { dnd.setScrollContainer(ui.Element{}, nil) })
		sv.Children(func() {
			ui.Show(compactMemo, func() {
				// 92px Icon-Only Compact Rail: optional 0-pinned dropzone + centered 54x54 capsules + 36px/30px hairlines
				ui.Column().Style(
					s.Width(s.Fill),
					s.Padding(4, 0, 10, 0),
					s.Gap(8),
					s.Align(s.Center),
				).Children(func() {
					// P2-1: 0-pinned dropzone in 92px compact rail when user drags a bot
					ui.Show(func() bool {
						return len(layoutMemo.Get().PinnedIDs) == 0 && dnd.State.Get().Active
					}, func() {
						dz := ui.Box().Label("置顶落区").Tooltip("拖到此处置顶").Style(
							s.Size(56, 48),
							s.Radius(16),
							s.BorderWidth(1.5),
							s.BorderStyle(s.Dashed),
							s.Align(s.Center),
							s.Justify(s.Center),
							s.NoShrink(true),
							ui.Animate(&ui.Transition{Colors: true, Opacity: true, Animation: animDropzone160}),
							s.Enter(s.Collapse(true), s.Opacity(0)),
							s.Exit(s.Collapse(true), s.Opacity(0)),
							s.Dynamic(func() s.Attr {
								if dnd.State.Get().Target.Kind == dropZoneEmptyPin {
									return s.Of(
										s.BorderColor(dragAccentBlueColor()),
										s.Background(dragDropTintColor()),
									)
								}
								return s.Of(
									s.BorderColor(dragDashedBorderColor()),
									s.Background(s.Transparent),
								)
							}),
						)
						dnd.setEmptyPinEl(dz)
						ui.OnCleanup(func() { dnd.setEmptyPinEl(ui.Element{}) })
						dz.Children(func() {
							ui.Text("置顶").Style(
								s.FontSize(11),
								s.FontWeight(s.Medium),
								s.Dynamic(func() s.Attr {
									if dnd.State.Get().Target.Kind == dropZoneEmptyPin {
										return s.TextColor(dragAccentBlueColor())
									}
									return s.TextColor(sectionHeaderTextColor())
								}),
							)
						})
					})
					ui.For(compactEntriesMemo, func(e compactRailEntry) string { return e.Key }, func(e compactRailEntry) {
						if e.IsDivider {
							ui.Box().Style(
								s.Width(e.DividerWidth),
								s.Height(1),
								s.Margin(6, 0),
								s.Background(compactRailHairlineColor()),
								s.AlignSelf(s.Center),
								s.NoShrink(true),
							)
							return
						}
						renderCompactRailBotItem(sh, e.BotID, botMapMemo, layoutMemo, dnd, compactMemo)
					})
				})
			}, func() {
				// Expanded Sidebar: Empty Pin Dropzone (when 0 pinned + dragging) -> Pinned 2-3 Col Icon Grid -> Custom Sections -> Ungrouped
				renderExpandedSidebarBody(sh, botMapMemo, layoutMemo, dnd, compactMemo, effectiveWidth)
			})
		})

		// Bottom Footer — ZERO top divider border in both expanded & 92px compact rail modes!
		ui.Show(compactMemo, func() {
			// Compact 92px rail footer: vertical minimalist borderless stack: + -> 🔍 -> ⊞ (Admin/Owner only) -> 32px user avatar
			ui.Column().Style(
				s.Width(s.Fill),
				s.Padding(6, 0, 14, 0),
				s.Align(s.Center),
				s.Gap(6),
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
							sessCtx := sh.App.SessionContext()
							go func() { _ = sh.App.LoadAdminAll(sessCtx) }()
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
				ui.Box().Style(s.NoShrink(true)).Children(func() {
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
							renderUserAvatarCircle(sh, 32, 13, "侧栏用户头像")
						})
					ui.Show(func() bool {
						return sh.Updater != nil && sh.Updater.State.Get().HasUpdateBadge
					}, func() {
						ui.Box().Label("有新版本可用").Style(
							s.Position(s.Absolute),
							s.Top(2),
							s.Right(2),
							s.Size(6),
							s.Radius(999),
							s.Background(s.Palette.Danger),
							s.BorderWidth(1.5),
							s.BorderColor(sidebarSurfaceColor()),
						).PassThrough(true)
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
						ui.Box().Style(s.NoShrink(true)).Children(func() {
							renderUserAvatarCircle(sh, 30, 12, "侧栏用户头像")
							ui.Show(func() bool {
								return sh.Updater != nil && sh.Updater.State.Get().HasUpdateBadge
							}, func() {
								ui.Box().Label("有新版本可用").Style(
									s.Position(s.Absolute),
									s.Top(-1),
									s.Right(-1),
									s.Size(6),
									s.Radius(999),
									s.Background(s.Palette.Danger),
									s.BorderWidth(1.5),
									s.BorderColor(sidebarSurfaceColor()),
								).PassThrough(true)
							})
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
								sessCtx := sh.App.SessionContext()
								go func() { _ = sh.App.LoadAdminAll(sessCtx) }()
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

		// Floating lightweight drag ghost (strictly zero black count badges)
		renderSidebarDragGhost(dnd)
	})
}

func renderExpandedSidebarBody(
	sh *ShellUI,
	botMapMemo *ui.Memo[map[string]protocol.BotDTO],
	layoutMemo *ui.Memo[sidebarLayoutData],
	dnd *sidebarDragTracker,
	compactMemo *ui.Memo[bool],
	effectiveWidth *ui.Memo[float32],
) {
	pinnedIDsMemo := ui.NewMemoFunc(func() []string {
		l := layoutMemo.Get()
		if l.Searching {
			return nil
		}
		return l.PinnedIDs
	}, slices.Equal)

	sectionIDsMemo := ui.NewMemoFunc(func() []string {
		l := layoutMemo.Get()
		if l.Searching {
			return nil
		}
		out := make([]string, len(l.Sections))
		for i, b := range l.Sections {
			out[i] = b.Section.ID
		}
		return out
	}, slices.Equal)

	ungroupedIDsMemo := ui.NewMemoFunc(func() []string {
		l := layoutMemo.Get()
		if l.Searching {
			return nil
		}
		return l.UngroupedIDs
	}, slices.Equal)

	searchMatchIDsMemo := ui.NewMemoFunc(func() []string {
		l := layoutMemo.Get()
		if !l.Searching {
			return nil
		}
		return l.SearchMatchIDs
	}, slices.Equal)

	ui.Column().Style(
		s.Width(s.Fill),
		s.Padding(4, 0, 12, 0),
		s.Align(s.Stretch),
	).Children(func() {
		// Search Filter Mode: flatten all matching bots (ignoring collapse state)
		ui.Show(func() bool { return layoutMemo.Get().Searching }, func() {
			ui.Column().Style(s.Width(s.Fill), s.Padding(0, 10), s.Gap(4)).Children(func() {
				ui.For(searchMatchIDsMemo, func(id string) string { return id }, func(botID string) {
					renderSidebarBotRow(sh, botID, botMapMemo, dnd, compactMemo)
				})
				ui.Show(func() bool { return len(searchMatchIDsMemo.Get()) == 0 }, func() {
					ui.Text("没有匹配的助手").Style(
						s.FontSize(12),
						s.TextColor(textTertiaryColor()),
						s.Padding(20, 10),
						s.TextAlign(s.Center),
						s.Width(s.Fill),
					)
				})
			})
		}, func() {
			// 1. Empty Pin Dropzone: slides in smoothly (64px dashed) when 0 pinned bots exist and user drags a bot
			ui.Show(func() bool {
				return len(pinnedIDsMemo.Get()) == 0 && dnd.State.Get().Active
			}, func() {
				dzWrap := ui.Box().Style(
					s.Width(s.Fill),
					s.Padding(2, 12, 14, 12),
					ui.Animate(&ui.Transition{Opacity: true, Animation: animDropzone160}),
					s.Enter(s.Collapse(true), s.Opacity(0)),
					s.Exit(s.Collapse(true), s.Opacity(0)),
				)
				dzWrap.Children(func() {
					dz := ui.Box().Label("置顶落区").Style(
						s.Width(s.Fill),
						s.Height(64),
						s.Radius(15),
						s.BorderWidth(1.5),
						s.BorderStyle(s.Dashed),
						s.Align(s.Center),
						s.Justify(s.Center),
						ui.Animate(&ui.Transition{Colors: true, Animation: animHover150}),
						s.Dynamic(func() s.Attr {
							if dnd.State.Get().Target.Kind == dropZoneEmptyPin {
								return s.Of(
									s.BorderColor(dragAccentBlueColor()),
									s.Background(dragDropTintColor()),
								)
							}
							return s.Of(
								s.BorderColor(dragDashedBorderColor()),
								s.Background(s.Transparent),
							)
						}),
					)
					dnd.setEmptyPinEl(dz)
					ui.OnCleanup(func() { dnd.setEmptyPinEl(ui.Element{}) })
					dz.Children(func() {
						ui.Text("拖到此处置顶").Style(
							s.FontSize(12),
							s.FontWeight(s.Medium),
							s.Dynamic(func() s.Attr {
								if dnd.State.Get().Target.Kind == dropZoneEmptyPin {
									return s.TextColor(dragAccentBlueColor())
								}
								return s.TextColor(sectionHeaderTextColor())
							}),
						)
					})
				})
			})

			// 2. Top Independent Pinned Large-Icon Grid (ZERO title, ZERO bottom divider, 14px bottom gap)
			ui.Show(func() bool { return len(pinnedIDsMemo.Get()) > 0 }, func() {
				renderPinnedIconGrid(sh, pinnedIDsMemo, botMapMemo, dnd, compactMemo, effectiveWidth)
			})

			// 3. Cloud-Synced Custom Sections (ordered by sort_order)
			ui.For(sectionIDsMemo, func(secID string) string { return secID }, func(secID string) {
				renderSidebarSectionGroup(sh, secID, botMapMemo, layoutMemo, dnd, compactMemo)
			})

			// 4. Ungrouped Bots Area (NO redundant title; subtle 1px inset hairline only when custom sections exist)
			ungroupedContainer := ui.Column().Label("未分组区域").Style(
				s.Width(s.Fill),
				s.Radius(10),
				s.Dynamic(func() s.Attr {
					if dnd.State.Get().Active && dnd.State.Get().Target.Kind == dropZoneUngrouped {
						return s.Background(dragSectionTintColor())
					}
					return s.Background(s.Transparent)
				}),
			)
			dnd.setUngroupedEl(ungroupedContainer)
			ui.OnCleanup(func() { dnd.setUngroupedEl(ui.Element{}) })
			ungroupedContainer.Children(func() {
				ui.Show(func() bool {
					return len(sectionIDsMemo.Get()) > 0 && (len(ungroupedIDsMemo.Get()) > 0 || dnd.State.Get().Active)
				}, func() {
					ui.Box().Style(
						s.Width(s.Fill),
						s.Padding(12, 14, 8, 14),
					).Children(func() {
						ui.Box().Style(
							s.Width(s.Fill),
							s.Height(1),
							s.Background(ungroupedHairlineColor()),
						)
					})
				})
				ui.Column().Style(
					s.Width(s.Fill),
					s.Padding(0, 10),
					s.Gap(4),
					s.Dynamic(func() s.Attr {
						if len(ungroupedIDsMemo.Get()) == 0 && dnd.State.Get().Active {
							return s.MinHeight(36)
						}
						return s.MinHeight(0)
					}),
				).Children(func() {
					ui.For(ungroupedIDsMemo, func(id string) string { return id }, func(botID string) {
						renderSidebarBotRow(sh, botID, botMapMemo, dnd, compactMemo)
					})
				})
			})

			// Empty state only when zero bots exist at all
			ui.Show(func() bool { return len(sh.App.Bots.Get()) == 0 }, func() {
				ui.Text("暂无助手").Style(
					s.FontSize(12),
					s.TextColor(textTertiaryColor()),
					s.Padding(20, 10),
					s.TextAlign(s.Center),
					s.Width(s.Fill),
				)
			})
		})
	})
}

func renderPinnedIconGrid(
	sh *ShellUI,
	pinnedIDsMemo *ui.Memo[[]string],
	botMapMemo *ui.Memo[map[string]protocol.BotDTO],
	dnd *sidebarDragTracker,
	compactMemo *ui.Memo[bool],
	effectiveWidth *ui.Memo[float32],
) {
	gridMeta := ui.NewMemo(func() int {
		cols, _ := pinnedGridLayout(effectiveWidth.Get(), len(pinnedIDsMemo.Get()))
		return cols
	})
	tileWidthMemo := ui.NewMemo(func() float32 {
		return pinnedGridTileWidth(effectiveWidth.Get(), gridMeta.Get())
	})

	ui.Box().Label("置顶助手网格").Style(
		s.Width(s.Fill),
		s.Padding(2, pinnedGridHorizontalPadPx, 14, pinnedGridHorizontalPadPx),
		s.Radius(15),
		s.Dynamic(func() s.Attr {
			if dnd.State.Get().Active && dnd.State.Get().Target.Kind == dropZonePinned {
				return s.Of(s.BorderWidth(pinnedGridBorderPx), s.BorderColor(dragAccentBlueColor()))
			}
			return s.Of(s.BorderWidth(pinnedGridBorderPx), s.BorderColor(s.Transparent))
		}),
	).Children(func() {
		ui.Dynamic(func() {
			ids := pinnedIDsMemo.Get()
			cols := gridMeta.Get()
			if cols < 2 {
				cols = 2
			}
			ui.Column().Style(s.Width(s.Fill), s.Gap(pinnedGridGapPx)).Children(func() {
				for start := 0; start < len(ids); start += cols {
					end := start + cols
					if end > len(ids) {
						end = len(ids)
					}
					rowIDs := ids[start:end]
					ui.Row().Style(
						s.Width(s.Fill),
						s.Gap(pinnedGridGapPx),
						s.Align(s.Stretch),
						s.Justify(s.Center),
					).Children(func() {
						for _, id := range rowIDs {
							renderPinnedBotTile(sh, id, botMapMemo, dnd, compactMemo, effectiveWidth, pinnedIDsMemo, tileWidthMemo)
						}
					})
				}
			})
		})
	})
}

func renderPinnedBotTile(
	sh *ShellUI,
	botID string,
	botMapMemo *ui.Memo[map[string]protocol.BotDTO],
	dnd *sidebarDragTracker,
	compactMemo *ui.Memo[bool],
	effectiveWidth *ui.Memo[float32],
	pinnedIDsMemo *ui.Memo[[]string],
	tileWidthMemo *ui.Memo[float32],
) {
	metaMemo := newSidebarBotRowMetaMemo(botID, botMapMemo)
	selectedMemo := ui.NewMemo(func() bool {
		return sh.ActiveRoute.Get() == RouteChat && sh.App.SelectedBotID.Get() == botID
	})
	streamingMemo := ui.NewMemo(func() bool {
		return sh.App.StreamingBotIDs.Get()[botID]
	})

	tile := ui.Column().Group().
		Label(func() string { return "置顶助手 " + metaMemo.Get().Name }).
		Style(
			s.NoShrink(true),
			s.Radius(15),
			s.Padding(11, 6, 9, 6),
			s.Align(s.Center),
			s.Justify(s.Center),
			s.Gap(7),
			s.BorderWidth(1),
			s.Pressed(s.Scale(0.97)),
			ui.Animate(&ui.Transition{Colors: true, Shadow: true, Pose: true, Opacity: true, Animation: animBotSwitch180}),
			s.Dynamic(func() s.Attr {
				w := tileWidthMemo.Get()
				dragSt := dnd.State.Get()
				op := float32(1)
				if dragSt.Active && dragSt.BotID == botID {
					op = 0.30
				}
				if selectedMemo.Get() {
					return s.Of(
						s.Width(w),
						s.Opacity(op),
						sidebarSelectedStyle(),
						s.Hover(s.Background(sidebarSelectedBg())),
					)
				}
				return s.Of(
					s.Width(w),
					s.Opacity(op),
					s.Background(s.Transparent),
					s.BorderColor(s.Transparent),
					s.Shadow(s.BoxShadow{}),
					s.Hover(s.Background(sidebarHoverColor())),
				)
			}),
		)

	dnd.registerPinnedEl(botID, tile)
	ui.OnCleanup(func() { dnd.unregisterPinnedEl(botID) })
	attachSidebarDragPointer(tile, sh, dnd, botID, metaMemo.Peek, compactMemo)

	tile.OnClick(func() {
		if dnd.consumeSuppressedClick(botID) {
			return
		}
		sh.ActiveRoute.Set(RouteChat)
		go func() { _ = sh.App.SelectBot(context.Background(), botID) }()
	}).ContextMenu(func(m *ui.Menu) {
		buildBotContextMenu(sh, m, botID)
	}).Children(func() {
		// Vertical 2px rounded blue insertion hairline during pinned reorder
		ui.Show(func() bool {
			st := dnd.State.Get()
			return st.Active && st.Target.Kind == dropZonePinned && st.Target.AnchorBotID == botID
		}, func() {
			ui.Dynamic(func() {
				renderVerticalDropLine(dnd.State.Get().Target.InsertAfter)
			})
		})

		// Large scene-symbol avatar (52px in 2-col [SVG 44], 48px in 3-col [SVG 40]) via unified renderBotAvatarView
		isThreeColMemo := ui.NewMemo(func() bool {
			cols, _ := pinnedGridLayout(effectiveWidth.Get(), len(pinnedIDsMemo.Get()))
			return cols >= 3
		})
		ui.Box().Style(
			s.Align(s.Center),
			s.Justify(s.Center),
			s.NoShrink(true),
			s.GroupHover(s.Scale(1.05)),
			ui.Animate(&ui.Transition{Pose: true, Animation: animBotSwitch180}),
			s.Dynamic(func() s.Attr {
				if isThreeColMemo.Get() {
					return s.Size(48)
				}
				return s.Size(52)
			}),
		).Children(func() {
			ui.Show(isThreeColMemo, func() {
				renderBotAvatarView(BotAvatarProps{
					BotID:         botID,
					Scene:         AvatarSceneSidebarPinned,
					ReactiveIcon:  func() string { return metaMemo.Get().AvatarIcon },
					ReactiveColor: func() string { return metaMemo.Get().AvatarColor },
					IsWorking:     streamingMemo.Get,
					BoxSize:       48,
					IconSize:      40,
				})
			}, func() {
				renderBotAvatarView(BotAvatarProps{
					BotID:         botID,
					Scene:         AvatarSceneSidebarPinned,
					ReactiveIcon:  func() string { return metaMemo.Get().AvatarIcon },
					ReactiveColor: func() string { return metaMemo.Get().AvatarColor },
					IsWorking:     streamingMemo.Get,
					BoxSize:       52,
					IconSize:      44,
				})
			})
			// Top-right badge: streaming takes priority over unread; cutout border dynamically tracks card fill
			ui.Show(streamingMemo, func() {
				ui.Box().Label("生成中").Tooltip("生成中").Style(
					s.Position(s.Absolute),
					s.Top(-1),
					s.Right(-1),
					s.Size(10),
					s.Radius(999),
					s.BorderWidth(2),
					s.Dynamic(func() s.Attr {
						border := sidebarSurfaceColor()
						if selectedMemo.Get() {
							border = sidebarSelectedBg()
						}
						return s.Of(
							s.BorderColor(border),
							s.Background(s.Palette.Accent),
						)
					}),
				).PassThrough(true)
			})
			ui.Show(func() bool {
				return !streamingMemo.Get() && metaMemo.Get().UnreadCount > 0
			}, func() {
				ui.Box().Label("未读").Style(
					s.Position(s.Absolute),
					s.Top(-1),
					s.Right(-1),
					s.Size(10),
					s.Radius(999),
					s.BorderWidth(2),
					s.Dynamic(func() s.Attr {
						border := sidebarSurfaceColor()
						if selectedMemo.Get() {
							border = sidebarSelectedBg()
						}
						return s.Of(
							s.BorderColor(border),
							s.Background(s.Palette.Accent),
						)
					}),
				).PassThrough(true)
			})
		})

		// Single-line centered short Bot Name (12px Medium, ZERO message preview!)
		ui.Text(func() string {
			return metaMemo.Get().Name
		}).Style(
			s.FontSize(12),
			s.FontWeight(s.Medium),
			s.TextColor(s.LightDark(s.Hex("#171717"), s.Hex("#F2F2F2"))),
			s.SingleLine(true),
			s.TextAlign(s.Center),
			s.Width(s.Fill),
		)
	})
}

func renderSidebarSectionGroup(
	sh *ShellUI,
	secID string,
	botMapMemo *ui.Memo[map[string]protocol.BotDTO],
	layoutMemo *ui.Memo[sidebarLayoutData],
	dnd *sidebarDragTracker,
	compactMemo *ui.Memo[bool],
) {
	secMemo := ui.NewMemo(func() protocol.BotSectionDTO {
		for _, sec := range sh.App.BotSections.Get() {
			if sec.ID == secID {
				return sec
			}
		}
		return protocol.BotSectionDTO{ID: secID}
	})

	memberIDsMemo := ui.NewMemoFunc(func() []string {
		for _, bucket := range layoutMemo.Get().Sections {
			if bucket.Section.ID == secID {
				return bucket.BotIDs
			}
		}
		return nil
	}, slices.Equal)

	collapsedMemo := ui.NewMemo(func() bool {
		return sh.App.CollapsedSectionIDs.Get()[secID]
	})

	secContainer := ui.Column().Style(
		s.Width(s.Fill),
		s.MarginTop(14),
		s.Radius(10),
		s.Dynamic(func() s.Attr {
			st := dnd.State.Get()
			if st.Active && st.Target.Kind == dropZoneSection && st.Target.SectionID == secID {
				return s.Background(dragSectionTintColor())
			}
			return s.Background(s.Transparent)
		}),
	)
	dnd.registerSectionBoxEl(secID, secContainer)
	ui.OnCleanup(func() { dnd.unregisterSectionBoxEl(secID) })

	secContainer.Children(func() {
		// Minimalist Section Header (30px height, 14px h-pad, 10px chevron + 6px gap + 12px Medium name, NO count/+/edit buttons)
		hdr := ui.Row().Group().
			Label(func() string { return "分组 " + secMemo.Get().Name }).
			Style(
				s.Width(s.Fill),
				s.Height(30),
				s.Padding(0, 14),
				s.Align(s.Center),
				s.Gap(6),
				s.Radius(8),
				s.Cursor(s.CursorPointer),
			)
		dnd.registerSectionHeaderEl(secID, hdr)
		ui.OnCleanup(func() { dnd.unregisterSectionHeaderEl(secID) })

		hdr.OnClick(func() {
			_ = sh.App.ToggleSectionCollapsed(secID)
		}).ContextMenu(func(m *ui.Menu) {
			snap := secMemo.Peek()
			m.Item("重命名分组…").OnClick(func() {
				sh.OpenRenameSectionDialog(snap)
			})
			m.Item("删除分组").Danger().OnClick(func() {
				sh.OpenDeleteSectionDialog(snap)
			})
		}).Children(func() {
			ui.Icon(func() *ui.SVG {
				if collapsedMemo.Get() {
					return svgChevronRight
				}
				return svgChevronDown
			}).Style(
				s.Size(10),
				s.NoShrink(true),
				s.TextColor(sectionHeaderTextColor()),
				s.GroupHover(s.TextColor(sectionHeaderHoverColor())),
			)
			ui.Text(func() string { return secMemo.Get().Name }).Style(
				s.FontSize(12),
				s.FontWeight(s.Medium),
				s.TextColor(sectionHeaderTextColor()),
				s.GroupHover(s.TextColor(sectionHeaderHoverColor())),
				s.SingleLine(true),
				s.Grow(1),
			)
		})

		// Section Members (hidden when collapsed)
		ui.Show(func() bool { return !collapsedMemo.Get() }, func() {
			ui.Column().Style(
				s.Width(s.Fill),
				s.Padding(2, 10, 2, 10),
				s.Gap(4),
			).Children(func() {
				ui.For(memberIDsMemo, func(id string) string { return id }, func(botID string) {
					renderSidebarBotRow(sh, botID, botMapMemo, dnd, compactMemo)
				})
			})
		})
	})
}

func renderSidebarBotRow(
	sh *ShellUI,
	botID string,
	botMapMemo *ui.Memo[map[string]protocol.BotDTO],
	dnd *sidebarDragTracker,
	compactMemo *ui.Memo[bool],
) {
	isMac := sh.IsMacOS()
	metaMemo := newSidebarBotRowMetaMemo(botID, botMapMemo)
	selectedMemo := ui.NewMemo(func() bool {
		return sh.ActiveRoute.Get() == RouteChat && sh.App.SelectedBotID.Get() == botID
	})
	streamingMemo := ui.NewMemo(func() bool {
		return sh.App.StreamingBotIDs.Get()[botID]
	})

	row := ui.Row().Group().
		Style(
			s.Width(s.Fill),
			s.Padding(10, 12),
			s.Gap(12),
			s.Radius(13),
			s.Align(s.Center),
			s.Justify(s.Start),
			s.BorderWidth(1),
			s.Pressed(s.Scale(0.985)),
			ui.Animate(&ui.Transition{Colors: true, Shadow: true, Pose: true, Opacity: true, Animation: animBotSwitch180}),
			s.Dynamic(func() s.Attr {
				dragSt := dnd.State.Get()
				op := float32(1)
				if dragSt.Active && dragSt.BotID == botID {
					op = 0.30
				}
				if selectedMemo.Get() {
					return s.Of(
						s.Opacity(op),
						sidebarSelectedStyle(),
						s.Hover(s.Background(sidebarSelectedBg())),
					)
				}
				return s.Of(
					s.Opacity(op),
					s.Background(s.Transparent),
					s.BorderColor(s.Transparent),
					s.Shadow(s.BoxShadow{}),
					s.Hover(s.Background(sidebarHoverColor())),
				)
			}),
		)

	dnd.registerRowEl(botID, row)
	ui.OnCleanup(func() { dnd.unregisterRowEl(botID) })
	attachSidebarDragPointer(row, sh, dnd, botID, metaMemo.Peek, compactMemo)

	row.OnClick(func() {
		if dnd.consumeSuppressedClick(botID) {
			return
		}
		sh.ActiveRoute.Set(RouteChat)
		go func() { _ = sh.App.SelectBot(context.Background(), botID) }()
	}).ContextMenu(func(m *ui.Menu) {
		buildBotContextMenu(sh, m, botID)
	}).Children(func() {
		// 2px horizontal blue insertion hairline with 5px left dot during drag
		ui.Show(func() bool {
			st := dnd.State.Get()
			return st.Active && (st.Target.Kind == dropZoneSection || st.Target.Kind == dropZoneUngrouped) && st.Target.AnchorBotID == botID
		}, func() {
			ui.Dynamic(func() {
				renderHorizontalDropLine(!dnd.State.Get().Target.InsertAfter)
			})
		})

		// Windows 11 3px left accent indicator bar on selected item
		if !isMac {
			ui.Box().Style(
				s.Position(s.Absolute),
				s.Left(2),
				s.Width(3),
				s.Height(22),
				s.Radius(99),
				s.NoShrink(true),
				s.Dynamic(func() s.Attr {
					if selectedMemo.Get() {
						return s.Background(s.Palette.Accent)
					}
					return s.Background(s.Transparent)
				}),
			).PassThrough(true)
		}

		// 40x40 avatar container (28x28 scene-symbol icon) via unified renderBotAvatarView
		ui.Box().Style(
			s.Size(40),
			s.Align(s.Center),
			s.Justify(s.Center),
			s.NoShrink(true),
			s.GroupHover(s.Scale(1.05)),
			ui.Animate(&ui.Transition{Pose: true, Animation: animBotSwitch180}),
		).Children(func() {
			renderBotAvatarView(BotAvatarProps{
				BotID:         botID,
				Scene:         AvatarSceneSidebarRow,
				ReactiveIcon:  func() string { return metaMemo.Get().AvatarIcon },
				ReactiveColor: func() string { return metaMemo.Get().AvatarColor },
				IsWorking:     streamingMemo.Get,
				BoxSize:       40,
				IconSize:      28,
			})
		})

		ui.Column().Style(s.Grow(1), s.MinWidth(0), s.Gap(3)).Children(func() {
			ui.Row().Style(s.Align(s.Center), s.Justify(s.SpaceBetween), s.Gap(6)).Children(func() {
				ui.Text(func() string {
					return metaMemo.Get().Name
				}).Style(
					s.FontSize(14),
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
						s.Background(s.Palette.Accent),
					).Tooltip("生成中")
				})
				ui.Show(func() bool {
					return !streamingMemo.Get() && metaMemo.Get().UnreadCount > 0
				}, func() {
					ui.Box().Style(
						s.Size(6.5),
						s.Radius(999),
						s.NoShrink(true),
						s.Background(s.Palette.Accent),
					).Label("未读")
				})
			})
			ui.Show(func() bool { return strings.TrimSpace(metaMemo.Get().LastMessagePreview) != "" }, func() {
				ui.Text(func() string {
					return truncateText(metaMemo.Get().LastMessagePreview, 24)
				}).Style(
					s.FontSize(12),
					s.TextColor(s.Palette.TextMuted),
					s.SingleLine(true),
					s.Width(s.Fill),
				)
			})
		})
	})
}

func renderCompactRailBotItem(
	sh *ShellUI,
	botID string,
	botMapMemo *ui.Memo[map[string]protocol.BotDTO],
	layoutMemo *ui.Memo[sidebarLayoutData],
	dnd *sidebarDragTracker,
	compactMemo *ui.Memo[bool],
) {
	isMac := sh.IsMacOS()
	metaMemo := newSidebarBotRowMetaMemo(botID, botMapMemo)
	selectedMemo := ui.NewMemo(func() bool {
		return sh.ActiveRoute.Get() == RouteChat && sh.App.SelectedBotID.Get() == botID
	})
	streamingMemo := ui.NewMemo(func() bool {
		return sh.App.StreamingBotIDs.Get()[botID]
	})

	row := ui.Row().Group().
		Label(func() string { return metaMemo.Get().Name }).
		Tooltip(func() string {
			m := metaMemo.Get()
			if m.SectionID != "" {
				if secName := layoutMemo.Get().SectionNameByID[m.SectionID]; secName != "" {
					return m.Name + " · " + secName
				}
			}
			return m.Name
		}).
		Style(
			s.Size(54),
			s.Radius(16),
			s.Align(s.Center),
			s.Justify(s.Center),
			s.BorderWidth(1),
			s.Pressed(s.Scale(0.96)),
			ui.Animate(&ui.Transition{Colors: true, Shadow: true, Pose: true, Opacity: true, Animation: animBotSwitch180}),
			s.Dynamic(func() s.Attr {
				dragSt := dnd.State.Get()
				op := float32(1)
				if dragSt.Active && dragSt.BotID == botID {
					op = 0.30
				}
				if selectedMemo.Get() {
					return s.Of(
						s.Opacity(op),
						sidebarSelectedStyle(),
						s.Hover(s.Background(sidebarSelectedBg())),
					)
				}
				return s.Of(
					s.Opacity(op),
					s.Background(s.Transparent),
					s.BorderColor(s.Transparent),
					s.Shadow(s.BoxShadow{}),
					s.Hover(s.Background(sidebarHoverColor())),
				)
			}),
		)

	dnd.registerRowEl(botID, row)
	ui.OnCleanup(func() { dnd.unregisterRowEl(botID) })
	attachSidebarDragPointer(row, sh, dnd, botID, metaMemo.Peek, compactMemo)

	row.OnClick(func() {
		if dnd.consumeSuppressedClick(botID) {
			return
		}
		sh.ActiveRoute.Set(RouteChat)
		go func() { _ = sh.App.SelectBot(context.Background(), botID) }()
	}).ContextMenu(func(m *ui.Menu) {
		buildBotContextMenu(sh, m, botID)
	}).Children(func() {
		ui.Show(func() bool {
			st := dnd.State.Get()
			return st.Active && st.Target.AnchorBotID == botID
		}, func() {
			ui.Dynamic(func() {
				renderHorizontalDropLine(!dnd.State.Get().Target.InsertAfter)
			})
		})

		if !isMac {
			ui.Box().Style(
				s.Position(s.Absolute),
				s.Left(2),
				s.Width(3),
				s.Height(22),
				s.Radius(99),
				s.NoShrink(true),
				s.Dynamic(func() s.Attr {
					if selectedMemo.Get() {
						return s.Background(s.Palette.Accent)
					}
					return s.Background(s.Transparent)
				}),
			).PassThrough(true)
		}

		ui.Box().Style(
			s.Size(42),
			s.Align(s.Center),
			s.Justify(s.Center),
			s.NoShrink(true),
			s.GroupHover(s.Scale(1.05)),
			ui.Animate(&ui.Transition{Pose: true, Animation: animBotSwitch180}),
		).Children(func() {
			renderBotAvatarView(BotAvatarProps{
				BotID:         botID,
				Scene:         AvatarSceneSidebarCompact,
				ReactiveIcon:  func() string { return metaMemo.Get().AvatarIcon },
				ReactiveColor: func() string { return metaMemo.Get().AvatarColor },
				IsWorking:     streamingMemo.Get,
				BoxSize:       42,
				IconSize:      34,
			})
			ui.Show(func() bool {
				return streamingMemo.Get() || metaMemo.Get().UnreadCount > 0
			}, func() {
				ui.Box().Style(
					s.Position(s.Absolute),
					s.Top(0),
					s.Right(0),
					s.Size(7),
					s.Radius(999),
					s.BorderWidth(1.5),
					s.Dynamic(func() s.Attr {
						border := sidebarSurfaceColor()
						if selectedMemo.Get() {
							border = sidebarSelectedBg()
						}
						return s.Of(
							s.BorderColor(border),
							s.Background(s.Palette.Accent),
						)
					}),
				).PassThrough(true)
			})
		})
	})
}

// buildBotContextMenu builds the unified V4.5 5-item native context menu for any Bot across
// pinned grid, sections, ungrouped list, and 88px compact rail WITHOUT switching SelectedBotID.
func buildBotContextMenu(sh *ShellUI, m *ui.Menu, botID string) {
	bot := sh.App.BotByID(botID)
	if bot == nil {
		return
	}
	b := *bot
	curSecID := ""
	if b.SectionID != nil {
		curSecID = *b.SectionID
	}

	// 1. 置顶 / 取消置顶 (preserves section_id on both pin & unpin!)
	pinLabel := "置顶"
	if b.IsPinned {
		pinLabel = "取消置顶"
	}
	m.Item(pinLabel).OnClick(func() {
		next := !b.IsPinned
		_, _ = sh.App.EnqueueOrganizeBot(context.Background(), b.ID, protocol.OrganizeBotRequest{
			IsPinned: &next,
		}, nil)
	})

	// 2. 标记为已读 (disabled when unread == 0; NEVER switches SelectedBotID)
	m.Item("标记为已读").Disabled(b.UnreadCount == 0).OnClick(func() {
		go func() {
			_, _ = sh.App.MarkBotRead(context.Background(), b.ID)
		}()
	})

	// 3. 移动到分组 ▸ (preserves IsPinned when updating section_id!)
	sections := sh.App.BotSections.Peek()
	m.Submenu("移动到分组", func(sub *ui.Menu) {
		for _, sec := range sections {
			secCopy := sec
			sub.Item(secCopy.Name).Checked(curSecID == secCopy.ID).OnClick(func() {
				targetID := secCopy.ID
				_, _ = sh.App.EnqueueOrganizeBot(context.Background(), b.ID, protocol.OrganizeBotRequest{
					SectionID: &targetID,
				}, nil)
			})
		}
		if curSecID != "" {
			if len(sections) > 0 {
				sub.Separator()
			}
			sub.Item("移出分组").OnClick(func() {
				clearSec := true
				_, _ = sh.App.EnqueueOrganizeBot(context.Background(), b.ID, protocol.OrganizeBotRequest{
					ClearSection: &clearSec,
				}, nil)
			})
		}
		if len(sections) > 0 || curSecID != "" {
			sub.Separator()
		}
		sub.Item("新建分组…").OnClick(func() {
			sh.OpenCreateSectionDialog(b.ID)
		})
	})

	// 4. 在新窗口打开
	m.Separator()
	m.Item("在新窗口打开").OnClick(func() {
		sh.OpenStandaloneBotWindow(b.ID)
	})

	// 5. 删除 (strictly hidden along with its separator for default Fairy)
	if !b.IsDefault {
		m.Separator()
		m.Item("删除").Danger().OnClick(func() {
			sh.OpenDeleteBotDialog(b)
		})
	}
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
// overlaid with an 8px invisible col-resize drag hotzone, 2px centered highlight on hover/drag,
// threshold snap into 88px icon-only rail (<148px) and restore (>132px), and double-click reset to 240px.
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

	ui.Box().Style(
		s.Width(1),
		s.Height(s.Fill),
		s.NoShrink(true),
		s.Background(s.Palette.Border),
		s.ZIndex(25),
	).Children(func() {
		// 8px centered invisible hit area (-3.5px left, +3.5px right of the 1px hairline)
		grip := ui.Box().
			Label("调整侧边栏宽度").
			Tooltip("拖拽调整宽度（<156px 切仅图标 · 双击复位 260px）").
			Style(
				s.Position(s.Absolute),
				s.Top(0),
				s.Bottom(0),
				s.Left(-3.5),
				s.Width(8),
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
					// Started from expanded state: single threshold at 148px (zero oscillation).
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
				// Started from 88px compact rail: single threshold at 132px (zero oscillation).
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
			// Centered 2px highlight indicator line: neutral on hover, theme blue on drag (100% parity with right Inspector resizer)
			ui.Box().Style(
				s.Position(s.Absolute),
				s.Top(0),
				s.Bottom(0),
				s.Left(3),
				s.Width(2),
				s.Dynamic(func() s.Attr {
					if sh.SidebarDragging.Get() {
						return s.Background(resizerDragBlueColor())
					}
					if hovered.Get() {
						return s.Background(resizerHoverColor())
					}
					return s.Background(s.Transparent)
				}),
				ui.Animate(&ui.Transition{Colors: true, Animation: animHover150}),
			).PassThrough(true)
		})
	})
}

type sidebarBotRowMeta struct {
	ID                 string
	Name               string
	AvatarIcon         string
	AvatarColor        string
	SectionID          string
	LastMessagePreview string
	IsDefault          bool
	IsPinned           bool
	UnreadCount        int64
}

func newSidebarBotRowMetaMemo(botID string, botMapMemo *ui.Memo[map[string]protocol.BotDTO]) *ui.Memo[sidebarBotRowMeta] {
	return ui.NewMemo(func() sidebarBotRowMeta {
		if b, ok := botMapMemo.Get()[botID]; ok {
			secID := ""
			if b.SectionID != nil {
				secID = *b.SectionID
			}
			return sidebarBotRowMeta{
				ID:                 b.ID,
				Name:               b.Name,
				AvatarIcon:         protocol.NormalizeBotAvatarIcon(b.AvatarIcon),
				AvatarColor:        protocol.NormalizeBotAvatarColor(b.AvatarColor),
				SectionID:          secID,
				LastMessagePreview: b.LastMessagePreview,
				IsDefault:          b.IsDefault,
				IsPinned:           b.IsPinned,
				UnreadCount:        b.UnreadCount,
			}
		}
		return sidebarBotRowMeta{
			ID:          botID,
			AvatarIcon:  protocol.DefaultBotAvatarIcon,
			AvatarColor: protocol.DefaultBotAvatarColor,
		}
	})
}

// renderSectionDialogs renders the minimalist 340px Create/Rename Section modal and Delete Section confirmation dialog.
func renderSectionDialogs(sh *ShellUI) {
	ctx := ui.Current()
	errMsg := ui.NewSignal("")
	saving := ui.NewSignal(false)
	var nameInput *ui.TextInputElement

	openInit := false
	ui.Watch(sh.SectionDialogOpen.Get, func(open, prev bool) {
		if !openInit {
			openInit = true
			return
		}
		if open && !prev {
			errMsg.Set("")
			if ctx != nil {
				ctx.Post(func() {
					if nameInput != nil && nameInput.Valid() {
						nameInput.Focus()
						if sh.SectionDialogMode.Peek() == "rename" {
							if n := utf8.RuneCountInString(sh.SectionDialogName.Peek()); n > 0 {
								nameInput.SetTextSelection(0, n)
							}
						}
					}
				})
			}
		}
	})

	submitDisabled := ui.NewMemo(func() bool {
		if saving.Get() {
			return true
		}
		trimmed := strings.TrimSpace(sh.SectionDialogName.Get())
		return trimmed == "" || utf8.RuneCountInString(trimmed) > protocol.MaxBotSectionNameRunes
	})

	submit := func() {
		if saving.Peek() {
			return
		}
		trimmed := strings.TrimSpace(sh.SectionDialogName.Peek())
		if trimmed == "" {
			errMsg.Set("请输入分组名称")
			return
		}
		if utf8.RuneCountInString(trimmed) > protocol.MaxBotSectionNameRunes {
			errMsg.Set("分组名称不能超过 30 个字符")
			return
		}
		errMsg.Set("")
		saving.Set(true)
		mode := sh.SectionDialogMode.Peek()
		targetID := sh.SectionDialogTargetID.Peek()
		moveBotID := sh.SectionDialogMoveBotID.Peek()

		go func() {
			var err error
			if mode == "rename" && targetID != "" {
				n := trimmed
				_, err = sh.App.UpdateBotSection(context.Background(), targetID, protocol.UpdateBotSectionRequest{Name: &n})
			} else if moveBotID != "" {
				_, err = sh.App.CreateBotSectionAndMoveBot(context.Background(), trimmed, moveBotID)
			} else {
				_, err = sh.App.CreateBotSection(context.Background(), trimmed)
			}
			sh.App.RunOnUI(func() {
				saving.Set(false)
				if err != nil {
					errMsg.Set(err.Error())
					return
				}
				sh.SectionDialogName.Set("")
				sh.SectionDialogMoveBotID.Set("")
				sh.SectionDialogTargetID.Set("")
				sh.SectionDialogOpen.Set(false)
			})
		}()
	}

	ui.Dialog(sh.SectionDialogOpen, func(panel ui.Element) {
		panel.Label("分组编辑弹窗").Style(modalPanelStyle(340, 260))
		ui.Text(func() string {
			if sh.SectionDialogMode.Get() == "rename" {
				return "重命名分组"
			}
			return "新建分组"
		}).Style(s.FontSize(15), s.FontWeight(s.Semibold), s.TextColor(s.Palette.Text))

		ui.Show(func() bool { return errMsg.Get() != "" }, func() {
			flatInlineNoticeSig(s.Palette.Danger, dangerSoftColor(), errMsg)
		})

		ui.Field("分组名称", func() {
			inp := ui.TextInput(sh.SectionDialogName).
				Placeholder("例如：工作、学习").
				OnSubmit(submit)
			inp.Label("分组名称").Style(s.Width(s.Fill))
			nameInput = inp
		})

		dialogFooter(sh,
			func() {
				ghostActionBtn(sh, "取消", func() {
					errMsg.Set("")
					sh.SectionDialogOpen.Set(false)
				})
			},
			func() {
				ui.Dynamic(func() {
					btnLabel := "创建"
					if sh.SectionDialogMode.Get() == "rename" {
						btnLabel = "确定"
					}
					primaryActionBtn(sh, btnLabel, submitDisabled, submit)
				})
			},
		)
	})

	// Delete Section Confirmation Dialog: explicitly reassures that bots are NOT deleted!
	platformAlertDialog(
		sh,
		sh.DeleteSectionConfirmOpen,
		func() string {
			if target := sh.DeleteSectionTarget.Get(); target != nil {
				return "删除分组『" + target.Name + "』？"
			}
			return "删除分组？"
		},
		func() string {
			name := ""
			if target := sh.DeleteSectionTarget.Get(); target != nil {
				name = target.Name
			}
			return "删除分组『" + name + "』不会删除其中的助手，组内所有助手将自动移回未分组列表。"
		},
		ui.AlertButton{Label: "取消"},
		ui.AlertButton{
			Label:       "删除分组",
			Destructive: true,
			OnClick: func() {
				target := sh.DeleteSectionTarget.Peek()
				sh.DeleteSectionTarget.Set(nil)
				if target != nil {
					go func() {
						_, _ = sh.App.DeleteBotSection(context.Background(), target.ID)
					}()
				}
			},
		},
	)
}

// renderSidebarDeleteBotDialog handles deleting a custom Bot from sidebar right-click without switching SelectedBotID.
func renderSidebarDeleteBotDialog(sh *ShellUI) {
	platformAlertDialog(
		sh,
		sh.DeleteBotConfirmOpen,
		func() string {
			if target := sh.DeleteBotTarget.Get(); target != nil {
				return "删除助手“" + target.Name + "”？"
			}
			return "删除助手？"
		},
		"删除该助手将同时永久清空其所有聊天记录、该助手专属记忆与该助手专属外部连接（不影响您的全局个人画像、通用外部连接与其他助手）。此操作不可撤销。",
		ui.AlertButton{Label: "取消"},
		ui.AlertButton{
			Label:       "确认删除",
			Destructive: true,
			OnClick: func() {
				target := sh.DeleteBotTarget.Peek()
				sh.DeleteBotTarget.Set(nil)
				if target != nil && !target.IsDefault {
					go func() {
						_ = sh.App.DeleteBot(context.Background(), target.ID)
					}()
				}
			},
		},
	)
}

// renderNewBotDialog implements the V4.4 ultra-minimal 408px zero-scroll Create Bot dialog:
// Strictly ONLY Name, 11-Color single-row swatches, 8x2 16-Icon scene-symbol grid, and Cancel/Create buttons.
func renderNewBotDialog(sh *ShellUI) {
	ctx := ui.Current()
	name := ui.NewSignal("")
	avatarColor := ui.NewSignal(protocol.DefaultBotAvatarColor)
	avatarIcon := ui.NewSignal(protocol.DefaultBotAvatarIcon)
	errMsg := ui.NewSignal("")
	saving := ui.NewSignal(false)
	var nameInputEl ui.Element

	resetForm := func() {
		name.Set("")
		avatarColor.Set(protocol.DefaultBotAvatarColor)
		avatarIcon.Set(protocol.DefaultBotAvatarIcon)
		errMsg.Set("")
	}

	openInit := false
	ui.Watch(sh.NewBotDialogOpen.Get, func(open, prev bool) {
		if !openInit {
			openInit = true
			return
		}
		if open != prev {
			resetForm()
		}
		if open && !prev {
			if ctx != nil {
				ctx.Post(func() {
					if nameInputEl.Valid() {
						nameInputEl.Focus()
					}
				})
			}
		}
	})

	createDisabled := ui.NewMemo(func() bool {
		if saving.Get() {
			return true
		}
		trimmed := strings.TrimSpace(name.Get())
		return trimmed == "" || utf8.RuneCountInString(trimmed) > 50
	})

	submitCreate := func() {
		if saving.Peek() {
			return
		}
		trimmed := strings.TrimSpace(name.Peek())
		if trimmed == "" {
			errMsg.Set("请输入助手名称")
			return
		}
		if utf8.RuneCountInString(trimmed) > 50 {
			errMsg.Set("助手名称不能超过 50 个字符")
			return
		}
		errMsg.Set("")
		saving.Set(true)
		req := protocol.CreateBotRequest{
			Name:        trimmed,
			AvatarIcon:  protocol.NormalizeBotAvatarIcon(avatarIcon.Peek()),
			AvatarColor: protocol.NormalizeBotAvatarColor(avatarColor.Peek()),
		}
		go func() {
			_, err := sh.App.CreateBot(context.Background(), req)
			sh.App.RunOnUI(func() {
				saving.Set(false)
				if err != nil {
					errMsg.Set(err.Error())
					return
				}
				resetForm()
				sh.NewBotDialogOpen.Set(false)
				sh.ActiveRoute.Set(RouteChat)
			})
		}()
	}

	ui.Dialog(sh.NewBotDialogOpen, func(panel ui.Element) {
		panel.Label("新建助手弹窗").Style(modalPanelStyle(408, 600))
		ui.Text("新建助手").Style(s.FontSize(15), s.FontWeight(s.Semibold), s.TextColor(s.Palette.Text))

		ui.Show(func() bool { return errMsg.Get() != "" }, func() {
			flatInlineNoticeSig(s.Palette.Danger, dangerSoftColor(), errMsg)
		})

		ui.Column().Style(s.Width(s.Fill), s.Gap(14)).Children(func() {
			// 1. Name (max 50 chars, auto-focus)
			ui.Field("名称", func() {
				inp := ui.TextInput(name).
					Placeholder("例如：代码助手").
					OnSubmit(submitCreate)
				inp.Label("名称").Style(s.Width(s.Fill))
				nameInputEl = inp.Element
			})

			// 2. 11-Color Single-Row Swatches (22px circles, gap 8px)
			ui.Column().Style(s.Width(s.Fill), s.Gap(6)).Children(func() {
				ui.Text("颜色").Style(s.FontSize(12), s.FontWeight(s.Medium), s.TextColor(s.Palette.TextMuted))
				renderBotColorSwatches(
					avatarColor,
					22,
					8,
					[][]botColorPreset{botColorPresets},
					elevatedSurfaceColor(),
					nil,
				)
			})

			// 3. 8x2 Grid of 16 Style B Scene-Symbol Icons (40x40 cells, 26x26 icons, zero scroll)
			ui.Column().Style(s.Width(s.Fill), s.Gap(6)).Children(func() {
				ui.Text("头像").Style(s.FontSize(12), s.FontWeight(s.Medium), s.TextColor(s.Palette.TextMuted))
				renderBotAvatarGrid(
					avatarIcon,
					avatarColor,
					8,
					40,
					40,
					26,
					6,
					nil,
				)
			})
		})

		dialogFooter(sh,
			func() {
				ghostActionBtn(sh, "取消", func() {
					resetForm()
					sh.NewBotDialogOpen.Set(false)
				})
			},
			func() {
				primaryActionBtn(sh, "创建", createDisabled, submitCreate)
			},
		)
	})
}
