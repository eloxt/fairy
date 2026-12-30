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
	"github.com/eloxt/fairy/shared/textutil"
)

func renderSidebar(sh *ShellUI) {
	ctx := ui.Current()
	isMac := sh.IsMacOS()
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

	// Cancel active drag when switching between expanded sidebar and 92px compact rail.
	compactInit := false
	ui.Watch(compactMemo.Get, func(_, _ bool) {
		if !compactInit {
			compactInit = true
			return
		}
		dnd.cancelDrag()
	})

	openSettings := func() {
		sh.ActiveRoute.Set(RouteSettings)
		go func() {
			sessCtx := sh.App.SessionContext()
			_ = sh.App.LoadMemoryScope(sessCtx, protocol.MemoryScopeGlobal, nil)
			_ = sh.App.LoadMyUsage(sessCtx)
		}()
	}

	col := ui.Column().Label(trFn(sh, "sidebar.panel_a11y")).Style(
		s.Width(effectiveWidth),
		s.NoShrink(true),
		s.Height(s.Fill),
		sidebarSurfaceAttr(),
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

		// Exception state: Offline banner only when offline & expanded
		ui.Show(func() bool { return !compactMemo.Get() && sh.App.OfflineMode.Get() }, func() {
			ui.Box().Style(s.Padding(0, 10, 8, 10), s.NoShrink(true)).Children(func() {
				flatInlineNotice(s.Palette.Warning, warnSoftColor(), trFn(sh, "sidebar.offline_readonly"))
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
						dz := ui.Box().Label(trFn(sh, "sidebar.pin_drop_a11y")).Tooltip(trFn(sh, "sidebar.pin_drop_tip")).Style(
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
							ui.Text(trFn(sh, "sidebar.pinned")).Style(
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
								s.Height(0),
								s.BorderWidth(0.5, 0, 0, 0),
								s.BorderColor(compactRailHairlineColor()),
								s.Margin(6, 0),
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
			// V6.2 Compact 92px rail footer:
			// Normal user (4 items): + 新建助手 -> 🔍 搜索 (opens Search modal without expanding rail) -> ⊞ 连接 -> 36x36 avatar
			// Admin/Owner (5 items): + 新建助手 -> 🔍 搜索 -> ⊞ 连接 -> 🛡 管理后台 (amber pending dot) -> 36x36 avatar
			ui.Column().Style(
				s.Width(s.Fill),
				s.Padding(6, 0, 12, 0),
				s.Align(s.Center),
				s.Gap(4),
				s.NoShrink(true),
			).Children(func() {
				renderRailIconBtn(sh, trFn(sh, "sidebar.new_bot"), trfFn(sh, "sidebar.new_bot_tip", sh.ShortcutLabel("⌘N", "Ctrl+N")), "plus", svgPlus, 16, func() {
					sh.NewBotDialogOpen.Set(true)
				})
				renderRailIconBtn(sh, trFn(sh, "common.search"), trfFn(sh, "sidebar.search_tip", sh.ShortcutLabel("⌘K", "Ctrl+K")), "magnifyingglass", svgSearch, 15, func() {
					sh.PaletteState.Open.Set(true)
				})
				renderRailIconBtn(sh, trFn(sh, "sidebar.connections"), trFn(sh, "sidebar.connections"), "square.grid.2x2", svgLayoutGrid, 15, func() {
					sh.OpenConnectionsModal()
				})
				ui.Dynamic(func() {
					u := sh.App.CurrentUser.Get()
					if u == nil || !u.Role.IsAdmin() {
						return
					}
					pending := pendingUserCount(sh.App.AdminUsers.Get())
					ui.Box().Style(s.NoShrink(true)).Children(func() {
						renderRailIconBtn(sh, trFn(sh, "sidebar.admin"), trFn(sh, "sidebar.admin"), "shield", svgShield, 15, func() {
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
						Label(trFn(sh, "sidebar.settings")).
						Tooltip(trfFn(sh, "sidebar.open_settings_tip", sh.ShortcutLabel("⌘,", "Ctrl+,"))).
						Style(
							s.Size(36),
							s.Radius(999),
							s.Align(s.Center),
							s.Justify(s.Center),
							s.Hover(s.Background(sidebarHoverColor())),
							pressScaleAttr(),
							ui.Animate(&ui.Transition{Colors: true, Pose: true, Animation: animPress120}),
						).
						OnClick(openSettings).
						Children(func() {
							renderUserAvatarCircle(sh, 32, 13, trFn(sh, "sidebar.user_avatar_a11y"))
						})
					ui.Show(func() bool {
						return sh.Updater != nil && sh.Updater.State.Get().HasUpdateBadge
					}, func() {
						ui.Box().Label(trFn(sh, "sidebar.update_badge_a11y")).Style(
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
					Label(trFn(sh, "sidebar.settings")).
					Tooltip(trfFn(sh, "sidebar.open_settings_tip", sh.ShortcutLabel("⌘,", "Ctrl+,"))).
					Style(
						s.Grow(1),
						s.MinWidth(0),
						s.Padding(5, 8, 5, 4),
						s.Radius(8),
						s.Align(s.Center),
						s.Justify(s.Start),
						s.Gap(9),
						s.Hover(s.Background(sidebarHoverColor())),
						pressScaleAttr(),
						ui.Animate(&ui.Transition{Colors: true, Pose: true, Animation: animPress120}),
					).
					OnClick(openSettings).
					Children(func() {
						ui.Box().Style(s.NoShrink(true)).Children(func() {
							renderUserAvatarCircle(sh, 30, 12, trFn(sh, "sidebar.user_avatar_a11y"))
							ui.Show(func() bool {
								return sh.Updater != nil && sh.Updater.State.Get().HasUpdateBadge
							}, func() {
								ui.Box().Label(trFn(sh, "sidebar.update_badge_a11y")).Style(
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
							_ = activeUILang(sh)
							nick := tr(sh, "sidebar.settings")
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

				// Right: V6.2 RBAC action cluster (Gap 4)
				// Normal user: 1 button -> ⊞ 连接 (no redundant gear; clicking left avatar/nickname opens Settings)
				// Admin/Owner: 2 buttons -> ① 🛡 管理后台 (7x7 amber dot) + ② ⊞ 连接
				ui.Dynamic(func() {
					u := sh.App.CurrentUser.Get()
					if u != nil && u.Role.IsAdmin() {
						pending := pendingUserCount(sh.App.AdminUsers.Get())
						ui.Row().Style(s.Align(s.Center), s.Gap(4), s.NoShrink(true)).Children(func() {
							ui.Box().Style(s.NoShrink(true)).Children(func() {
								renderSquareIconBtn(sh, trFn(sh, "sidebar.admin"), trFn(sh, "sidebar.admin"), "shield", svgShield, 14, func() {
									sh.ActiveRoute.Set(RouteAdmin)
									sessCtx := sh.App.SessionContext()
									go func() { _ = sh.App.LoadAdminAll(sessCtx) }()
								})
								if pending > 0 {
									ui.Box().Style(
										s.Position(s.Absolute),
										s.Top(2),
										s.Right(2),
										s.Size(7),
										s.Radius(999),
										s.Background(s.Palette.Warning),
										s.BorderWidth(1.5),
										s.BorderColor(sidebarSurfaceColor()),
									).PassThrough(true)
								}
							})
							renderSquareIconBtn(sh, trFn(sh, "sidebar.connections"), trFn(sh, "sidebar.connections"), "square.grid.2x2", svgLayoutGrid, 14, func() {
								sh.OpenConnectionsModal()
							})
						})
						return
					}
					renderSquareIconBtn(sh, trFn(sh, "sidebar.connections"), trFn(sh, "sidebar.connections"), "square.grid.2x2", svgLayoutGrid, 14, func() {
						sh.OpenConnectionsModal()
					})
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
		return layoutMemo.Get().PinnedIDs
	}, slices.Equal)

	sectionIDsMemo := ui.NewMemoFunc(func() []string {
		l := layoutMemo.Get()
		out := make([]string, len(l.Sections))
		for i, b := range l.Sections {
			out[i] = b.Section.ID
		}
		return out
	}, slices.Equal)

	ungroupedIDsMemo := ui.NewMemoFunc(func() []string {
		return layoutMemo.Get().UngroupedIDs
	}, slices.Equal)

	ui.Column().Style(
		s.Width(s.Fill),
		s.Padding(4, 0, 12, 0),
		s.Align(s.Stretch),
	).Children(func() {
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
				dz := ui.Box().Label(trFn(sh, "sidebar.pin_drop_a11y")).Style(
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
					ui.Text(trFn(sh, "sidebar.pin_drop_tip")).Style(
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
		ungroupedContainer := ui.Column().Label(trFn(sh, "sidebar.ungrouped_a11y")).Style(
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
						s.Height(0),
						s.BorderWidth(0.5, 0, 0, 0),
						s.BorderColor(ungroupedHairlineColor()),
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
			ui.Text(trFn(sh, "sidebar.no_bots")).Style(
				s.FontSize(12),
				s.TextColor(textTertiaryColor()),
				s.Padding(20, 10),
				s.TextAlign(s.Center),
				s.Width(s.Fill),
			)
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

	ui.Box().Label(trFn(sh, "sidebar.pinned_grid_a11y")).Style(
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

	tile := ui.Column().Group().
		Label(func() string { return trfLive(sh, "sidebar.pinned_bot_a11y", metaMemo.Get().Name) }).
		Style(
			s.NoShrink(true),
			s.Radius(11),
			s.Padding(10, 6, 8, 6),
			s.Align(s.Center),
			s.Justify(s.Center),
			s.Gap(6),
			s.BorderWidth(0),
			pressScaleAttr(),
			ui.Animate(&ui.Transition{Colors: true, Pose: true, Opacity: true, Animation: animBotSwitch180}),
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
					s.Hover(s.Background(sidebarHoverColor())),
				)
			}),
		)

	dnd.registerPinnedEl(botID, tile)
	ui.OnCleanup(func() { dnd.unregisterPinnedEl(botID) })
	gaze := newBotAvatarGazeHandle(48)
	attachSidebarDragPointer(tile, sh, dnd, botID, metaMemo.Peek, compactMemo, gaze)
	gaze.AttachHotzone(tile)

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

		// V5.9 relaxed size (52px in 2-col, 48px in 3-col >=248px) + V2.17 rim-free Live 3D Bot avatar
		// via unified renderBotAvatarView (redundant static streaming dot removed; unread dot independent).
		isThreeColMemo := ui.NewMemo(func() bool {
			cols, _ := pinnedGridLayout(effectiveWidth.Get(), len(pinnedIDsMemo.Get()))
			return cols >= 3
		})
		ui.Box().Style(
			s.Align(s.Center),
			s.Justify(s.Center),
			s.NoShrink(true),
			s.Dynamic(func() s.Attr {
				if isThreeColMemo.Get() {
					return s.Size(54)
				}
				return s.Size(58)
			}),
		).Children(func() {
			renderBotAvatarView(BotAvatarProps{
				BotID:         botID,
				Scene:         AvatarSceneSidebarPinned,
				ReactiveIcon:  func() string { return metaMemo.Get().AvatarIcon },
				ReactiveColor: func() string { return metaMemo.Get().AvatarColor },
				IsWorking:     func() bool { return sh.App.StreamingBotIDs.Get()[botID] },
				BoxSize:       58,
				IconSize:      58,
				Shell:         sh,
				GetDipSize: func() float32 {
					_, sz := pinnedGridLayout(effectiveWidth.Get(), len(pinnedIDsMemo.Get()))
					return sz
				},
				Gaze:   gaze,
				MaxFPS: 30,
			})
			ui.Show(func() bool {
				return metaMemo.Get().UnreadCount > 0
			}, func() {
				ui.Box().Label(trFn(sh, "sidebar.unread_a11y")).Style(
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

		// Single-line centered short Bot Name (V6.2 12.5px Medium, ZERO message preview!)
		ui.Text(func() string {
			return metaMemo.Get().Name
		}).Style(
			s.FontSize(12.5),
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
			Label(func() string { return trfLive(sh, "sidebar.section_a11y", secMemo.Get().Name) }).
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
			m.Item(trPeek(sh, "sidebar.rename_section_menu")).OnClick(func() {
				sh.OpenRenameSectionDialog(snap)
			})
			m.Item(trPeek(sh, "sidebar.delete_section")).Danger().OnClick(func() {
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
				s.FontSize(12.5),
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

	row := ui.Row().Group().
		Style(
			s.Width(s.Fill),
			s.Padding(8, 10),
			s.Gap(11),
			s.Radius(10),
			s.Align(s.Center),
			s.Justify(s.Start),
			s.BorderWidth(0),
			pressScaleAttr(),
			ui.Animate(&ui.Transition{Colors: true, Pose: true, Opacity: true, Animation: animBotSwitch180}),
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
					s.Hover(s.Background(sidebarHoverColor())),
				)
			}),
		)

	dnd.registerRowEl(botID, row)
	ui.OnCleanup(func() { dnd.unregisterRowEl(botID) })
	rowGaze := newBotAvatarGazeHandle(84)
	attachSidebarDragPointer(row, sh, dnd, botID, metaMemo.Peek, compactMemo, rowGaze)
	rowGaze.AttachHotzone(row)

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

		// V6.2 44x44 + V2.17 rim-free Live 3D Bot avatar via unified renderBotAvatarView (30 FPS active, outer row gaze)
		renderBotAvatarView(BotAvatarProps{
			BotID:         botID,
			Scene:         AvatarSceneSidebarRow,
			ReactiveIcon:  func() string { return metaMemo.Get().AvatarIcon },
			ReactiveColor: func() string { return metaMemo.Get().AvatarColor },
			IsWorking:     func() bool { return sh.App.StreamingBotIDs.Get()[botID] },
			BoxSize:       44,
			IconSize:      44,
			Shell:         sh,
			Gaze:          rowGaze,
			MaxFPS:        30,
		})

		ui.Column().Style(s.Grow(1), s.MinWidth(0), s.Gap(3)).Children(func() {
			ui.Row().Style(s.Align(s.Center), s.Justify(s.SpaceBetween), s.Gap(6)).Children(func() {
				ui.Text(func() string {
					return metaMemo.Get().Name
				}).Style(
					s.FontSize(14),
					s.FontWeight(s.Medium),
					s.LetterSpacing(-0.08),
					s.TextColor(s.Palette.Text),
					s.SingleLine(true),
					s.Grow(1),
					s.MinWidth(0),
				)
				ui.Show(func() bool {
					return metaMemo.Get().UnreadCount > 0
				}, func() {
					ui.Box().Style(
						s.Size(7),
						s.Radius(999),
						s.NoShrink(true),
						s.Background(s.Palette.Accent),
					).Label(trFn(sh, "sidebar.unread_a11y"))
				})
			})
			ui.Show(func() bool { return textutil.StripMarkdownForPreview(metaMemo.Get().LastMessagePreview) != "" }, func() {
				// V6.2: Pure-text preview via StripMarkdownForPreview; native SingleLine ellipsis adapts to sidebar width.
				ui.Text(func() string {
					return localizeSidebarPreview(activeUILang(sh), textutil.StripMarkdownForPreview(metaMemo.Get().LastMessagePreview))
				}).Style(
					s.FontSize(12.5),
					s.TextColor(s.Palette.TextMuted),
					s.SingleLine(true),
					s.MinWidth(0),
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
			s.Size(58),
			s.Radius(13),
			s.Align(s.Center),
			s.Justify(s.Center),
			s.BorderWidth(0),
			pressScaleAttr(),
			ui.Animate(&ui.Transition{Colors: true, Pose: true, Opacity: true, Animation: animBotSwitch180}),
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
					s.Hover(s.Background(sidebarHoverColor())),
				)
			}),
		)

	dnd.registerRowEl(botID, row)
	ui.OnCleanup(func() { dnd.unregisterRowEl(botID) })
	railGaze := newBotAvatarGazeHandle(48)
	attachSidebarDragPointer(row, sh, dnd, botID, metaMemo.Peek, compactMemo, railGaze)
	railGaze.AttachHotzone(row)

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
			s.Size(46),
			s.Align(s.Center),
			s.Justify(s.Center),
			s.NoShrink(true),
		).Children(func() {
			renderBotAvatarView(BotAvatarProps{
				BotID:         botID,
				Scene:         AvatarSceneSidebarCompact,
				ReactiveIcon:  func() string { return metaMemo.Get().AvatarIcon },
				ReactiveColor: func() string { return metaMemo.Get().AvatarColor },
				IsWorking:     func() bool { return sh.App.StreamingBotIDs.Get()[botID] },
				BoxSize:       46,
				IconSize:      46,
				Shell:         sh,
				Gaze:          railGaze,
				MaxFPS:        30,
			})
			ui.Show(func() bool {
				return metaMemo.Get().UnreadCount > 0
			}, func() {
				ui.Box().Label(trFn(sh, "sidebar.unread_a11y")).Style(
					s.Position(s.Absolute),
					s.Top(0),
					s.Right(0),
					s.Size(7.5),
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
	pinLabel := trPeek(sh, "sidebar.pinned")
	if b.IsPinned {
		pinLabel = trPeek(sh, "sidebar.unpin")
	}
	m.Item(pinLabel).OnClick(func() {
		next := !b.IsPinned
		_, _ = sh.App.EnqueueOrganizeBot(context.Background(), b.ID, protocol.OrganizeBotRequest{
			IsPinned: &next,
		}, nil)
	})

	// 2. 标记为已读 (disabled when unread == 0; NEVER switches SelectedBotID)
	m.Item(trPeek(sh, "sidebar.mark_read")).Disabled(b.UnreadCount == 0).OnClick(func() {
		go func() {
			_, _ = sh.App.MarkBotRead(context.Background(), b.ID)
		}()
	})

	// 3. 移动到分组 ▸ (preserves IsPinned when updating section_id!)
	sections := sh.App.BotSections.Peek()
	m.Submenu(trPeek(sh, "sidebar.move_to_section"), func(sub *ui.Menu) {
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
			sub.Item(trPeek(sh, "sidebar.remove_from_section")).OnClick(func() {
				clearSec := true
				_, _ = sh.App.EnqueueOrganizeBot(context.Background(), b.ID, protocol.OrganizeBotRequest{
					ClearSection: &clearSec,
				}, nil)
			})
		}
		if len(sections) > 0 || curSecID != "" {
			sub.Separator()
		}
		sub.Item(trPeek(sh, "sidebar.new_section_menu")).OnClick(func() {
			sh.OpenCreateSectionDialog(b.ID)
		})
	})

	// 4. 在新窗口打开
	m.Separator()
	m.Item(trPeek(sh, "sidebar.open_in_new_window")).OnClick(func() {
		sh.OpenStandaloneBotWindow(b.ID)
	})

	// 5. 删除 (strictly hidden along with its separator for default Fairy)
	if !b.IsDefault {
		m.Separator()
		m.Item(trPeek(sh, "common.delete")).Danger().OnClick(func() {
			sh.OpenDeleteBotDialog(b)
		})
	}
}

func renderSidebarTopActions(sh *ShellUI) {
	ui.Dynamic(func() {
		searchOpen := sh.PaletteState.Open.Get()
		renderCircleIconBtn(sh, trFn(sh, "common.search"), trfFn(sh, "sidebar.search_tip", sh.ShortcutLabel("⌘K", "Ctrl+K")), "magnifyingglass", svgSearch, 14, searchOpen, false, func() {
			sh.PaletteState.Open.Set(true)
		})
	})
	renderCircleIconBtn(sh, trFn(sh, "sidebar.new_bot"), trfFn(sh, "sidebar.new_bot_tip", sh.ShortcutLabel("⌘N", "Ctrl+N")), "plus", svgPlus, 14, false, false, func() {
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
		s.Width(0),
		s.BorderWidth(0, 0, 0, 0.5),
		s.BorderColor(hairlineSubtleColor()),
		s.Height(s.Fill),
		s.NoShrink(true),
		s.ZIndex(25),
	).Children(func() {
		// 8px centered invisible hit area (-4px left, +4px right of the 0.5dip hairline)
		grip := ui.Box().
			Label(trFn(sh, "sidebar.resize_a11y")).
			Tooltip(trFn(sh, "sidebar.resize_tip")).
			Style(
				s.Position(s.Absolute),
				s.Top(0),
				s.Bottom(0),
				s.Left(-4),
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
			// Centered 1.5px soft translucent highlight line on hover/drag (100% parity with Inspector resizer)
			ui.Box().Style(
				s.Position(s.Absolute),
				s.Top(0),
				s.Bottom(0),
				s.Left(3.25),
				s.Width(1.5),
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
			errMsg.Set(trPeek(sh, "sidebar.err_section_empty"))
			return
		}
		if utf8.RuneCountInString(trimmed) > protocol.MaxBotSectionNameRunes {
			errMsg.Set(trPeek(sh, "sidebar.err_section_too_long"))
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

	fairyModal(sh, ModalSpec{
		Open:      sh.SectionDialogOpen,
		Size:      ModalSizeSM,
		Saving:    saving,
		A11yLabel: trFn(sh, "sidebar.section_modal_a11y"),
		Title: func() string {
			if sh.SectionDialogMode.Get() == "rename" {
				return trLive(sh, "sidebar.rename_section_title")
			}
			return trLive(sh, "sidebar.new_section_title")
		},
		Subtitle: func() string {
			if sh.SectionDialogMode.Get() != "rename" {
				if moveID := sh.SectionDialogMoveBotID.Get(); moveID != "" {
					return trfLive(sh, "sidebar.section_move_sub", botSyncedName(sh, moveID, trLive(sh, "sidebar.selected_bot")))
				}
			}
			return ""
		},
		Body: func(_ ui.Element) {
			modalField(trFn(sh, "sidebar.section_name_label"), func() {
				inp := ui.TextInput(sh.SectionDialogName).
					Placeholder(trFn(sh, "sidebar.section_name_ph")).
					OnSubmit(submit)
				inp.Label(trFn(sh, "sidebar.section_name_label")).Style(modalInputStyle())
				inp.Focus()
				nameInput = inp
			})
		},
		Banners: func() {
			ui.Show(func() bool { return errMsg.Get() != "" }, func() {
				flatInlineNoticeSig(s.Palette.Danger, dangerSoftColor(), errMsg)
			})
		},
		FooterSecondary: func() {
			ghostActionBtnDisabled(sh, trFn(sh, "common.cancel"), nil, saving, func() {
				if saving.Peek() {
					return
				}
				errMsg.Set("")
				sh.SectionDialogOpen.Set(false)
			})
		},
		FooterPrimary: func() {
			ui.Dynamic(func() {
				_ = activeUILang(sh)
				isRename := sh.SectionDialogMode.Get() == "rename"
				idleLbl := tr(sh, "common.create")
				busyLbl := tr(sh, "common.creating")
				if isRename {
					idleLbl = tr(sh, "common.save")
					busyLbl = tr(sh, "common.saving")
				}
				primaryActionBtnDyn(sh, idleLbl, func() string {
					if saving.Get() {
						return busyLbl
					}
					return idleLbl
				}, submitDisabled, submit)
			})
		},
	})

	// A-03: Delete Section Confirmation Alert (V6.1 fairyAlert Destructive)
	fairyAlert(sh, AlertSpec{
		Open:     sh.DeleteSectionConfirmOpen,
		Severity: AlertDestructive,
		Icon:     svgTrash,
		Title: func() string {
			if target := sh.DeleteSectionTarget.Get(); target != nil {
				return trfLive(sh, "sidebar.del_sec_title_named", target.Name)
			}
			return trLive(sh, "sidebar.del_sec_title")
		},
		Message: func() string {
			name := ""
			if target := sh.DeleteSectionTarget.Get(); target != nil {
				name = target.Name
			}
			return trfLive(sh, "sidebar.del_sec_msg", name)
		},
		CancelLabelFn:  trFn(sh, "common.cancel"),
		PrimaryLabelFn: trFn(sh, "sidebar.delete_section"),
		OnPrimary: func() {
			target := sh.DeleteSectionTarget.Peek()
			sh.DeleteSectionTarget.Set(nil)
			if target != nil {
				go func() {
					_, _ = sh.App.DeleteBotSection(context.Background(), target.ID)
				}()
			}
		},
	})
}

// renderDeleteBotDialog is the unified root-level Delete Bot confirmation alert (merging A-04 sidebar + A-05 inspector),
// scoped to sourceWindowID ("" = main window, "standalone:<botID>" = standalone window).
func renderDeleteBotDialog(sh *ShellUI, sourceWindowID string) {
	matchesWin := func() bool {
		if !sh.DeleteBotConfirmOpen.Get() {
			return false
		}
		if sh.DeleteBotSourceWindow == nil {
			return sourceWindowID == ""
		}
		return sh.DeleteBotSourceWindow.Get() == sourceWindowID
	}
	initOpen := false
	if sh.DeleteBotConfirmOpen.Peek() {
		if sh.DeleteBotSourceWindow == nil {
			initOpen = sourceWindowID == ""
		} else {
			initOpen = sh.DeleteBotSourceWindow.Peek() == sourceWindowID
		}
	}
	winOpen := ui.NewSignal(initOpen)
	ui.Watch(matchesWin, func(on, _ bool) {
		winOpen.Set(on)
	})
	syncInit := false
	ui.Watch(winOpen.Get, func(on, _ bool) {
		if !syncInit {
			syncInit = true
			return
		}
		if !on && sh.DeleteBotConfirmOpen.Peek() {
			sh.ClearDeleteBotDialogForWindow(sourceWindowID)
		}
	})
	ui.OnCleanup(func() {
		sh.ClearDeleteBotDialogForWindow(sourceWindowID)
	})

	fairyAlert(sh, AlertSpec{
		Open:      winOpen,
		Severity:  AlertDestructive,
		Icon:      svgTrash,
		A11yLabel: trFn(sh, "sidebar.del_bot_modal_a11y"),
		Title: func() string {
			if target := sh.DeleteBotTarget.Get(); target != nil {
				return trfLive(sh, "sidebar.del_bot_title_named", botSyncedName(sh, target.ID, target.Name))
			}
			return trLive(sh, "sidebar.del_bot_title")
		},
		Message:        trFn(sh, "sidebar.del_bot_msg"),
		CancelLabelFn:  trFn(sh, "common.cancel"),
		PrimaryLabelFn: trFn(sh, "inspector.delete_bot"),
		OnPrimary: func() {
			target := sh.DeleteBotTarget.Peek()
			sh.ClearDeleteBotDialogForWindow(sourceWindowID)
			if target != nil && !target.IsDefault {
				if cur := sh.App.BotByID(target.ID); cur != nil && cur.IsDefault {
					return
				}
				go func() {
					_ = sh.App.DeleteBot(context.Background(), target.ID)
				}()
			}
		},
	})
}

// renderSidebarDeleteBotDialog delegates to the unified root-level Delete Bot alert for the main window.
func renderSidebarDeleteBotDialog(sh *ShellUI) {
	renderDeleteBotDialog(sh, "")
}

// renderNewBotDialog implements the V6.1 MD 480px Create Bot dialog with small-screen scroll fallback:
// Centered 96px Live 3D preview (dialog-wide hover gaze), Name input, unified 2x7 14-shape + 11-color picker,
// saving refusable guard, and Cancel / Create buttons.
func renderNewBotDialog(sh *ShellUI) {
	ctx := ui.Current()
	name := ui.NewSignal("")
	initShape, initColor := pickRandomBot3DAppearance()
	avatarColor := ui.NewSignal(initColor)
	avatarIcon := ui.NewSignal(initShape)
	errMsg := ui.NewSignal("")
	saving := ui.NewSignal(false)
	var nameInputEl ui.Element

	resetForm := func(randomize bool) {
		name.Set("")
		if randomize {
			shID, colID := pickRandomBot3DAppearance()
			avatarIcon.Set(shID)
			avatarColor.Set(colID)
		}
		errMsg.Set("")
	}

	openInit := false
	ui.Watch(sh.NewBotDialogOpen.Get, func(open, prev bool) {
		if !openInit {
			openInit = true
			return
		}
		if open && !prev {
			resetForm(true)
			if ctx != nil {
				ctx.Post(func() {
					if nameInputEl.Valid() {
						nameInputEl.Focus()
					}
				})
			}
		} else if !open && prev && !saving.Peek() {
			resetForm(false)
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
			errMsg.Set(trPeek(sh, "sidebar.err_bot_name_empty"))
			return
		}
		if utf8.RuneCountInString(trimmed) > 50 {
			errMsg.Set(trPeek(sh, "inspector.bot_name_too_long"))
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
				resetForm(false)
				sh.NewBotDialogOpen.Set(false)
				sh.ActiveRoute.Set(RouteChat)
			})
		}()
	}

	fairyModal(sh, ModalSpec{
		Open:       sh.NewBotDialogOpen,
		Size:       ModalSizeMD,
		Title:      trFn(sh, "sidebar.new_bot"),
		A11yLabel:  trFn(sh, "sidebar.new_bot_modal_a11y"),
		Scrollable: true,
		Saving:     saving,
		OnClose: func() {
			resetForm(false)
			sh.NewBotDialogOpen.Set(false)
		},
		Body: func(panel ui.Element) {
			dialogGaze := newBotAvatarGazeHandle(124)
			dialogGaze.AttachHotzone(panel)

			// 1. Centered 96x96 Live 3D Hero Preview (zero Flex overflow, dialog-wide 60fps gaze)
			ui.Row().Style(s.Width(s.Fill), s.Justify(s.Center), s.Align(s.Center), s.Height(104), s.Overflow(s.Visible)).Children(func() {
				renderBotAvatarLive(botAvatarLiveOpts{
					Shell:    sh,
					Scene:    AvatarSceneModal,
					GetIcon:  avatarIcon.Get,
					GetColor: avatarColor.Get,
					DipSize:  96,
					Gaze:     dialogGaze,
					MaxFPS:   60,
				})
			})

			// 2. Name (max 50 chars, auto-focus)
			modalField(trFn(sh, "sidebar.bot_name_label"), func() {
				inp := ui.TextInput(name).
					Placeholder(trFn(sh, "sidebar.bot_name_ph")).
					OnSubmit(submitCreate)
				inp.Label(trFn(sh, "sidebar.bot_name_label")).Style(modalInputStyle())
				inp.Focus()
				nameInputEl = inp.Element
			})

			// 3. Unified V5.10 3D Appearance Picker (0.5dip outer border & divider)
			ui.Dynamic(func() {
				_ = activeUILang(sh)
				renderBot3DAppearancePicker(
					avatarIcon,
					avatarColor,
					false,
					nil,
					bot3DPickerSurfaceBg(),
					nil,
				)
			})
		},
		Banners: func() {
			ui.Show(func() bool { return errMsg.Get() != "" }, func() {
				flatInlineNoticeSig(s.Palette.Danger, dangerSoftColor(), errMsg)
			})
		},
		FooterSecondary: func() {
			ghostActionBtnDisabled(sh, trFn(sh, "common.cancel"), nil, saving, func() {
				if saving.Peek() {
					return
				}
				resetForm(false)
				sh.NewBotDialogOpen.Set(false)
			})
		},
		FooterPrimary: func() {
			primaryActionBtnDyn(sh, trFn(sh, "common.create"), func() string {
				if saving.Get() {
					return trLive(sh, "common.creating")
				}
				return trLive(sh, "common.create")
			}, createDisabled, submitCreate)
		},
	})
}
