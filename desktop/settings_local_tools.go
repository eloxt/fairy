package main

import (
	"slices"

	"github.com/egoist/mygo"
	s "github.com/egoist/mygo/style"
	"github.com/egoist/mygo/ui"

	"github.com/eloxt/fairy/desktop/clienttools"
	"github.com/eloxt/fairy/desktop/model"
	"github.com/eloxt/fairy/desktop/quickchat"
	"github.com/eloxt/fairy/shared/protocol"
)

// Test hook (nil in production) to observe Section 3 AuthorizedDirs rebuild count (P1-9).
var onLocalToolsAuthorizedDirsRenderHook func()

func defaultPickAuthorizedDirs() ([]string, error) {
	paths, err := mygo.Dialog.Open(mygo.OpenDialogOptions{
		Title:       tUI("local_tools.pick_dir_title"),
		ButtonLabel: tUI("local_tools.pick_dir_btn"),
		Directory:   true,
		Multiple:    true,
	})
	if err != nil {
		return nil, err
	}
	return paths, nil
}

// renderLocalToolsSettingsTab implements V6.2 "设置 → 权限" (4 macOS Inset Groups, centered 720px).
// All preferences persist per-account/device in desktop SQLite; zero absolute paths are uploaded to the cloud.
func renderLocalToolsSettingsTab(sh *ShellUI) {
	ctx := ui.Current()
	initial := sh.App.LocalTools.Peek()

	confirmHighRiskSig := ui.NewSignal(initial.ConfirmHighRiskShell)
	allowScreenSig := ui.NewSignal(initial.AllowScreenCapture)
	allowClipboardSig := ui.NewSignal(initial.AllowClipboard)
	actionsUnifiedSig := ui.NewSignal(initial.ActionsUnifiedEnabled())
	quickChatAutoCtxSig := ui.NewSignal(initial.QuickChatAutoContext)

	allowAllConfirmOpen := ui.NewSignal(false)
	actionsConfirmOpen := ui.NewSignal(false)
	openedScreenSettings := ui.NewSignal(false)
	pageErr := ui.NewSignal("")

	checkScreenStatus := func() clienttools.ScreenRecordingStatus {
		if !sh.IsMacOS() {
			return clienttools.ScreenRecordingStatus{Supported: false, Granted: true}
		}
		if sh.CheckScreenRecording != nil {
			return sh.CheckScreenRecording()
		}
		return clienttools.CheckScreenRecordingPermission("darwin")
	}
	screenStatusSig := ui.NewSignal(checkScreenStatus())

	checkAccStatus := func() quickchat.AccessibilityStatus {
		if !sh.IsMacOS() {
			return quickchat.AccessibilityStatus{Supported: false, Granted: true}
		}
		if sh.CheckAccessibility != nil {
			return sh.CheckAccessibility()
		}
		return quickchat.NewNativeProber().CheckAccessibility()
	}
	accStatusSig := ui.NewSignal(checkAccStatus())

	alive := true
	ui.OnCleanup(func() {
		alive = false
	})

	// P1-9: Fine-grained per-field Memos prevent toggling one switch from rebuilding unrelated groups.
	permModeMemo := ui.NewMemo(func() protocol.ClientPermissionMode {
		return sh.App.LocalTools.Get().PermissionMode.Normalize()
	})
	authorizedDirsMemo := ui.NewMemoFunc(func() []string {
		return sh.App.LocalTools.Get().AuthorizedDirs
	}, slices.Equal)
	actionsEnabledMemo := ui.NewMemo(func() bool {
		return sh.App.LocalTools.Get().ActionsUnifiedEnabled()
	})
	legacyPartialMemo := ui.NewMemo(func() bool {
		return sh.App.LocalTools.Get().HasLegacyPartialActions()
	})

	// Keep switch signals synchronized with AppState.LocalTools (e.g., on account switch or programmatic update).
	type localToolsBoolSnap struct {
		confirmHighRisk  bool
		allowScreen      bool
		allowClipboard   bool
		actionsUnified   bool
		quickChatAutoCtx bool
	}
	boolSnapMemo := ui.NewMemo(func() localToolsBoolSnap {
		cur := sh.App.LocalTools.Get()
		return localToolsBoolSnap{
			confirmHighRisk:  cur.ConfirmHighRiskShell,
			allowScreen:      cur.AllowScreenCapture,
			allowClipboard:   cur.AllowClipboard,
			actionsUnified:   cur.ActionsUnifiedEnabled(),
			quickChatAutoCtx: cur.QuickChatAutoContext,
		}
	})
	syncInit := false
	ui.Watch(boolSnapMemo.Get, func(cur, _ localToolsBoolSnap) {
		if !syncInit {
			syncInit = true
			return
		}
		if confirmHighRiskSig.Peek() != cur.confirmHighRisk {
			confirmHighRiskSig.Set(cur.confirmHighRisk)
		}
		if allowScreenSig.Peek() != cur.allowScreen {
			allowScreenSig.Set(cur.allowScreen)
		}
		if allowClipboardSig.Peek() != cur.allowClipboard {
			allowClipboardSig.Set(cur.allowClipboard)
		}
		if actionsUnifiedSig.Peek() != cur.actionsUnified {
			actionsUnifiedSig.Set(cur.actionsUnified)
		}
		if quickChatAutoCtxSig.Peek() != cur.quickChatAutoCtx {
			quickChatAutoCtxSig.Set(cur.quickChatAutoCtx)
		}
	})

	// Close confirmation modals ONLY on real account change / logout (uid change),
	// never on same-account CurrentUser pointer refresh (SSE reconnect / user_updated).
	currentAccountID := func() string {
		if u := sh.App.CurrentUser.Peek(); u != nil {
			return u.ID
		}
		return ""
	}
	lastObservedUserID := currentAccountID()
	ui.Watch(sh.App.CurrentUser.Get, func(cur, _ *protocol.UserDTO) {
		uid := ""
		if cur != nil {
			uid = cur.ID
		}
		if uid == lastObservedUserID {
			return
		}
		lastObservedUserID = uid
		allowAllConfirmOpen.Set(false)
		actionsConfirmOpen.Set(false)
		openedScreenSettings.Set(false)
		pageErr.Set("")
	})

	saveConfig := func(mutate func(*model.LocalToolsConfig)) {
		if err := sh.App.UpdateLocalToolsConfig(mutate); err != nil {
			pageErr.Set(trfPeek(sh, "local_tools.save_failed", err.Error()))
			return
		}
		pageErr.Set("")
	}

	watchBoolToggle := func(sig *ui.Signal[bool], current func(model.LocalToolsConfig) bool, apply func(*model.LocalToolsConfig, bool)) {
		inited := false
		ui.Watch(sig.Get, func(on, prev bool) {
			if !inited {
				inited = true
				return
			}
			if on == prev || on == current(sh.App.LocalTools.Peek()) {
				return
			}
			saveConfig(func(cfg *model.LocalToolsConfig) {
				apply(cfg, on)
			})
		})
	}

	watchBoolToggle(confirmHighRiskSig, func(c model.LocalToolsConfig) bool { return c.ConfirmHighRiskShell }, func(c *model.LocalToolsConfig, v bool) { c.ConfirmHighRiskShell = v })
	watchBoolToggle(allowScreenSig, func(c model.LocalToolsConfig) bool { return c.AllowScreenCapture }, func(c *model.LocalToolsConfig, v bool) { c.AllowScreenCapture = v })
	watchBoolToggle(allowClipboardSig, func(c model.LocalToolsConfig) bool { return c.AllowClipboard }, func(c *model.LocalToolsConfig, v bool) { c.AllowClipboard = v })
	watchBoolToggle(quickChatAutoCtxSig, func(c model.LocalToolsConfig) bool { return c.QuickChatAutoContext }, func(c *model.LocalToolsConfig, v bool) { c.QuickChatAutoContext = v })

	// Unified "打开文件和运行任务" toggle requires one-time confirmation when enabling from an
	// unmigrated state (ActionsUnifiedV220 == false), preventing silent escalation of AllowShellExec.
	actionsInit := false
	ui.Watch(actionsUnifiedSig.Get, func(on, prev bool) {
		if !actionsInit {
			actionsInit = true
			return
		}
		curCfg := sh.App.LocalTools.Peek()
		curOn := curCfg.ActionsUnifiedEnabled()
		if on == prev || on == curOn {
			return
		}
		if on && !curOn {
			if !curCfg.ActionsUnifiedV220 {
				revert := func() {
					if !sh.App.LocalTools.Peek().ActionsUnifiedEnabled() && actionsUnifiedSig.Peek() {
						actionsUnifiedSig.Set(false)
					}
					actionsConfirmOpen.Set(true)
				}
				if ctx != nil {
					ctx.Post(revert)
				} else {
					revert()
				}
				return
			}
			saveConfig(func(cfg *model.LocalToolsConfig) {
				cfg.AllowFileWrite = true
				cfg.AllowOpenResource = true
				cfg.AllowShellExec = true
				cfg.ActionsUnifiedV220 = true
			})
			return
		}
		saveConfig(func(cfg *model.LocalToolsConfig) {
			cfg.AllowFileWrite = false
			cfg.AllowOpenResource = false
			cfg.AllowShellExec = false
			cfg.ActionsUnifiedV220 = true
		})
	})

	doPickDirs := func() {
		picker := sh.PickAuthorizedDirs
		if picker == nil {
			picker = defaultPickAuthorizedDirs
		}
		go func() {
			dirs, err := picker()
			if err != nil || len(dirs) == 0 {
				return
			}
			sh.App.RunOnUI(func() {
				if !alive {
					return
				}
				if addErr := sh.App.AddAuthorizedDirs(dirs); addErr != nil {
					pageErr.Set(trfPeek(sh, "local_tools.add_dir_failed", addErr.Error()))
					return
				}
				pageErr.Set("")
			})
		}()
	}

	ui.Column().Label(trFn(sh, "local_tools.page_a11y")).Style(s.Width(s.Fill), s.Gap(24)).Children(func() {
		ui.Text(trFn(sh, "settings.tab.permissions")).Style(s.FontSize(20), s.FontWeight(s.Semibold), s.TextColor(s.Palette.Text))

		ui.Show(func() bool { return pageErr.Get() != "" }, func() {
			flatInlineNoticeSig(s.Palette.Danger, dangerSoftColor(), pageErr)
		})

		// Section 1: 授权模式 (0 internal dividers)
		ui.Column().Style(s.Width(s.Fill)).Children(func() {
			sectionHeader(trFn(sh, "local_tools.sec_mode"), nil)
			insetGroup(func() {
				ui.Column().Style(s.Width(s.Fill), s.Padding(12), s.Gap(10)).Children(func() {
					ui.Row().Style(s.Width(s.Fill), s.Wrap(true), s.Gap(10)).Children(func() {
						renderPermissionModeOption(
							trFn(sh, "local_tools.mode_tiered_title"),
							trFn(sh, "local_tools.mode_tiered_desc"),
							func() bool { return permModeMemo.Get() == protocol.ClientPermissionTiered },
							func() {
								if sh.App.LocalTools.Peek().PermissionMode.Normalize() != protocol.ClientPermissionTiered {
									saveConfig(func(cfg *model.LocalToolsConfig) {
										cfg.PermissionMode = protocol.ClientPermissionTiered
									})
								}
							},
						)
						renderPermissionModeOption(
							trFn(sh, "local_tools.mode_allow_all_title"),
							trFn(sh, "local_tools.mode_allow_all_desc"),
							func() bool { return permModeMemo.Get() == protocol.ClientPermissionAllowAll },
							func() {
								if sh.App.LocalTools.Peek().PermissionMode.Normalize() != protocol.ClientPermissionAllowAll {
									allowAllConfirmOpen.Set(true)
								}
							},
						)
					})

					// Conditional sub-switch shown only in allow_all mode
					ui.Show(func() bool {
						return permModeMemo.Get() == protocol.ClientPermissionAllowAll
					}, func() {
						ui.Row().Style(
							s.Width(s.Fill),
							s.Padding(8, 6, 2, 6),
							s.Align(s.Center),
							s.Justify(s.SpaceBetween),
							s.Gap(12),
						).Children(func() {
							ui.Column().Style(s.Grow(1), s.MinWidth(0), s.Gap(2)).Children(func() {
								ui.Text(trFn(sh, "local_tools.high_risk_title")).Style(
									s.FontSize(13),
									s.FontWeight(s.Medium),
									s.TextColor(s.Palette.Text),
								)
								ui.Text(trFn(sh, "local_tools.high_risk_sub")).Style(
									s.FontSize(11.5),
									s.TextColor(s.Palette.TextMuted),
								)
							})
							fairySwitch(confirmHighRiskSig, "").Label(trFn(sh, "local_tools.high_risk_title"))
						})
					})
				})
			})
		})

		// Section 1.5: 瞬时悬浮问感知 (V2.5-B)
		ui.Column().Style(s.Width(s.Fill)).Children(func() {
			sectionHeader(trFn(sh, "local_tools.sec_quickchat"), nil)
			insetGroup(func() {
				ui.Column().Style(s.Width(s.Fill)).Children(func() {
					ui.Row().Style(
						s.Width(s.Fill),
						s.MinHeight(54),
						s.Padding(12, 16),
						s.Align(s.Center),
						s.Justify(s.SpaceBetween),
						s.Gap(14),
					).Children(func() {
						ui.Column().Style(s.Grow(1), s.MinWidth(0), s.Gap(4)).Children(func() {
							ui.Text(trFn(sh, "local_tools.qc_auto_title")).Style(
								s.FontSize(13.5),
								s.FontWeight(s.Medium),
								s.TextColor(s.Palette.Text),
							)
							ui.Text(trFn(sh, "local_tools.qc_auto_sub")).Style(
								s.FontSize(11.5),
								s.TextColor(s.Palette.TextMuted),
								s.LineHeight(1.45),
							)
							if sh.IsMacOS() {
								ui.Show(quickChatAutoCtxSig, func() {
									ui.Dynamic(func() {
										st := accStatusSig.Get()
										if !st.Supported || st.Granted {
											return
										}
										ui.Row().Style(s.Padding(2, 0, 0, 0), s.Align(s.Center), s.Wrap(true), s.Gap(8)).Children(func() {
											statusPill(trFn(sh, "local_tools.ax_not_granted"), reauthBadgeTextColor(), reauthBadgeBgColor())
											ghostActionBtn(sh, trFn(sh, "quickchat.open_sys_settings"), func() {
												opener := sh.OpenAccessibilitySettings
												if opener == nil {
													opener = quickchat.NewNativeProber().OpenAccessibilitySettings
												}
												_ = opener()
												accStatusSig.Set(checkAccStatus())
											})
										})
									})
								})
							}
						})
						fairySwitch(quickChatAutoCtxSig, "").Label(trFn(sh, "local_tools.qc_auto_title"))
					})
				})
			})
		})

		// Section 2: 屏幕与剪贴板
		ui.Column().Style(s.Width(s.Fill)).Children(func() {
			sectionHeader(trFn(sh, "local_tools.sec_screen_clip"), nil)
			insetGroup(func() {
				ui.Column().Style(s.Width(s.Fill)).Children(func() {
					ui.Row().Style(
						s.Width(s.Fill),
						s.MinHeight(50),
						s.Padding(12, 16),
						s.Align(s.Center),
						s.Justify(s.SpaceBetween),
						s.Gap(14),
					).Children(func() {
						ui.Column().Style(s.Grow(1), s.MinWidth(0), s.Gap(4)).Children(func() {
							ui.Text(trFn(sh, "local_tools.allow_screen_title")).Style(
								s.FontSize(13.5),
								s.FontWeight(s.Medium),
								s.TextColor(s.Palette.Text),
							)
							if sh.IsMacOS() {
								ui.Dynamic(func() {
									st := screenStatusSig.Get()
									opened := openedScreenSettings.Get()
									if !st.Supported {
										return
									}
									ui.Column().Style(s.Gap(4)).Children(func() {
										ui.Row().Style(s.Align(s.Center), s.Wrap(true), s.Gap(8)).Children(func() {
											if st.Granted {
												statusPill(trFn(sh, "local_tools.screen_granted"), activeNeutralBadgeTextColor(), activeNeutralBadgeBgColor())
											} else {
												statusPill(trFn(sh, "local_tools.screen_not_granted"), reauthBadgeTextColor(), reauthBadgeBgColor())
												ghostActionBtn(sh, trFn(sh, "quickchat.open_sys_settings"), func() {
													openedScreenSettings.Set(true)
													opener := sh.OpenScreenRecordingSettings
													if opener == nil {
														opener = clienttools.OpenScreenRecordingSettings
													}
													_ = opener()
													screenStatusSig.Set(checkScreenStatus())
												})
											}
										})
										if !st.Granted || opened {
											ui.Text(trFn(sh, "local_tools.screen_restart_hint")).Style(
												s.FontSize(11.5),
												s.TextColor(textTertiaryColor()),
												s.LineHeight(1.4),
											)
										}
									})
								})
							}
						})
						fairySwitch(allowScreenSig, "").Label(trFn(sh, "local_tools.allow_screen_title"))
					})

					insetGroupDivider()

					insetRow(trFn(sh, "local_tools.allow_clip_title"), trFn(sh, "local_tools.allow_clip_sub"), false, func() {
						fairySwitch(allowClipboardSig, "").Label(trFn(sh, "local_tools.allow_clip_title"))
					})
				})
			})
		})

		// Section 4: 操作 (V6.2 unified "打开文件和运行任务" + 授权文件夹 in a single insetGroup)
		ui.Column().Style(s.Width(s.Fill)).Children(func() {
			sectionHeader(trFn(sh, "local_tools.sec_actions"), nil)
			insetGroup(func() {
				ui.Column().Style(s.Width(s.Fill)).Children(func() {
					// Top row: unified master switch
					ui.Row().Style(
						s.Width(s.Fill),
						s.MinHeight(58),
						s.Padding(14, 16),
						s.Align(s.Center),
						s.Justify(s.SpaceBetween),
						s.Gap(14),
					).Children(func() {
						ui.Column().Style(s.Grow(1), s.MinWidth(0), s.Gap(3)).Children(func() {
							ui.Text(trFn(sh, "local_tools.actions_title")).Style(
								s.FontSize(13.5),
								s.FontWeight(s.Medium),
								s.TextColor(s.Palette.Text),
							)
							ui.Text(trFn(sh, "local_tools.actions_sub")).Style(
								s.FontSize(12),
								s.TextColor(s.Palette.TextMuted),
								s.LineHeight(1.45),
							)
							ui.Show(legacyPartialMemo, func() {
								ui.Row().Style(
									s.MarginTop(6),
									s.Align(s.Center),
									s.Wrap(true),
									s.Gap(8),
								).Children(func() {
									ui.Text(trFn(sh, "local_tools.legacy_partial_note")).Style(
										s.FontSize(11.5),
										s.TextColor(textTertiaryColor()),
										s.LineHeight(1.4),
									)
									ghostActionBtn(sh, trFn(sh, "local_tools.legacy_disable_btn"), func() {
										if err := sh.App.DisableAllActions(); err != nil {
											pageErr.Set(trfPeek(sh, "local_tools.save_failed", err.Error()))
											return
										}
										pageErr.Set("")
									})
								})
							})
						})
						fairySwitch(actionsUnifiedSig, "").Label(trFn(sh, "local_tools.actions_title"))
					})

					insetGroupDivider()

					// Bottom area: 授权文件夹 sub-header + folder list / empty state
					ui.Row().Style(
						s.Width(s.Fill),
						s.Padding(12, 16, 8, 16),
						s.Align(s.Center),
						s.Justify(s.SpaceBetween),
						s.Gap(12),
					).Children(func() {
						ui.Text(trFn(sh, "local_tools.auth_dirs_header")).Style(
							s.FontSize(12.5),
							s.FontWeight(s.Semibold),
							s.TextColor(s.Palette.TextMuted),
						)
						ghostActionBtn(sh, trFn(sh, "local_tools.add_dir_btn"), doPickDirs)
					})

					ui.Dynamic(func() {
						dirs := authorizedDirsMemo.Get()
						if onLocalToolsAuthorizedDirsRenderHook != nil {
							onLocalToolsAuthorizedDirsRenderHook()
						}
						if len(dirs) == 0 {
							ui.Dynamic(func() {
								if actionsEnabledMemo.Get() {
									ui.Box().Style(s.Width(s.Fill), s.Padding(4, 16, 14, 16)).Children(func() {
										ui.Box().Style(
											s.Width(s.Fill),
											s.Background(modalWellBgColor()),
											s.BorderWidth(0.5),
											s.BorderColor(modalWellBorderColor()),
											s.Radius(8),
											s.Padding(10, 12),
										).Children(func() {
											ui.Text(trFn(sh, "local_tools.dirs_empty_enabled")).Style(
												s.FontSize(12),
												s.TextColor(s.Palette.TextMuted),
												s.LineHeight(1.5),
											)
										})
									})
									return
								}
								ui.Box().Style(s.Width(s.Fill), s.Padding(12, 16, 16, 16), s.Align(s.Center)).Children(func() {
									ui.Text(trFn(sh, "local_tools.dirs_empty_disabled")).Style(
										s.FontSize(12),
										s.TextColor(textTertiaryColor()),
										s.LineHeight(1.5),
									)
								})
							})
							return
						}
						ui.Column().Style(s.Width(s.Fill)).Children(func() {
							for i, dir := range dirs {
								if i > 0 {
									insetGroupDivider()
								}
								d := dir
								display := model.FormatLocalDirDisplay(d)
								ui.Row().Style(
									s.Width(s.Fill),
									s.MinHeight(42),
									s.Padding(8, 16),
									s.Align(s.Center),
									s.Justify(s.SpaceBetween),
									s.Gap(10),
								).Children(func() {
									ui.Row().Style(s.Grow(1), s.MinWidth(0), s.Align(s.Center), s.Gap(9)).Children(func() {
										ui.Icon(svgFolder).Style(
											s.Size(15),
											s.TextColor(s.Palette.TextMuted),
											s.NoShrink(true),
										)
										ui.Text(display).Style(
											s.Grow(1),
											s.MinWidth(0),
											s.FontSize(13),
											s.TextColor(s.Palette.Text),
											s.SingleLine(true),
										)
									})
									textLinkBtn(trFn(sh, "common.remove"), s.Palette.Danger, func() {
										if err := sh.App.RemoveAuthorizedDir(d); err != nil {
											pageErr.Set(trfPeek(sh, "local_tools.remove_dir_failed", err.Error()))
										}
									})
								})
							}
						})
					})
				})
			})
		})
	})

	// Modal 1: First-time "全部允许" risk confirmation alert (B-08, auto BindBlockingModal)
	fairyAlert(sh, AlertSpec{
		Open:           allowAllConfirmOpen,
		Severity:       AlertConfirm,
		Icon:           svgShield,
		A11yLabel:      trFn(sh, "local_tools.allow_all_modal_a11y"),
		Title:          trFn(sh, "local_tools.allow_all_title"),
		Message:        trFn(sh, "local_tools.allow_all_msg"),
		CancelLabelFn:  trFn(sh, "common.cancel"),
		PrimaryLabelFn: trFn(sh, "local_tools.confirm_enable"),
		OnPrimary: func() {
			saveConfig(func(cfg *model.LocalToolsConfig) {
				cfg.PermissionMode = protocol.ClientPermissionAllowAll
			})
		},
	})

	// Modal 2: First-time "打开文件和运行任务" warning confirmation alert (V6.2, default focus on Cancel)
	resetActionsSwitch := func() {
		if !sh.App.LocalTools.Peek().ActionsUnifiedEnabled() && actionsUnifiedSig.Peek() {
			actionsUnifiedSig.Set(false)
		}
	}
	fairyAlert(sh, AlertSpec{
		Open:           actionsConfirmOpen,
		Severity:       AlertWarning,
		Icon:           svgAlert,
		A11yLabel:      trFn(sh, "local_tools.actions_modal_a11y"),
		Title:          trFn(sh, "local_tools.actions_modal_title"),
		Message:        trFn(sh, "local_tools.actions_modal_msg"),
		CancelLabelFn:  trFn(sh, "common.cancel"),
		PrimaryLabelFn: trFn(sh, "local_tools.confirm_enable"),
		OnCancel:       resetActionsSwitch,
		OnDismiss:      resetActionsSwitch,
		OnPrimary: func() {
			saveConfig(func(cfg *model.LocalToolsConfig) {
				cfg.AllowFileWrite = true
				cfg.AllowOpenResource = true
				cfg.AllowShellExec = true
				cfg.ActionsUnifiedV220 = true
			})
		},
	})
}

func renderPermissionModeOption[V ui.StringValue](title, desc V, selected func() bool, onSelect func()) {
	ui.ButtonBase().
		Label(title).
		Style(
			s.Grow(1),
			s.MinWidth(240),
			s.Radius(10),
			s.Padding(12, 14),
			s.Align(s.Start),
			s.Gap(10),
			s.Dynamic(func() s.Attr {
				if selected() {
					return s.Of(
						s.Background(canvasSurfaceColor()),
						s.BorderWidth(1.5),
						s.BorderColor(s.Palette.Accent),
					)
				}
				return s.Of(
					s.Background(canvasSurfaceColor()),
					s.BorderWidth(1),
					s.BorderColor(insetGroupBorderColor()),
				)
			}),
			s.Hover(s.BorderColor(s.Palette.Accent)),
		).
		OnClick(onSelect).
		Children(func() {
			ui.Box().Style(
				s.Size(16),
				s.Radius(999),
				s.MarginTop(2),
				s.Align(s.Center),
				s.Justify(s.Center),
				s.NoShrink(true),
				s.Dynamic(func() s.Attr {
					if selected() {
						return s.Of(s.Background(s.Palette.Accent), s.BorderWidth(0))
					}
					return s.Of(s.Background(s.Transparent), s.BorderWidth(1.5), s.BorderColor(s.Palette.BorderStrong))
				}),
			).Children(func() {
				ui.Show(selected, func() {
					ui.Box().Style(s.Size(6), s.Radius(999), s.Background(s.Palette.AccentText))
				})
			})
			ui.Column().Style(s.Grow(1), s.MinWidth(0), s.Gap(3)).Children(func() {
				ui.Text(title).Style(
					s.FontSize(13.5),
					s.FontWeight(s.Semibold),
					s.TextColor(s.Palette.Text),
				)
				ui.Text(desc).Style(
					s.FontSize(12),
					s.TextColor(s.Palette.TextMuted),
					s.LineHeight(1.45),
				)
			})
		})
}
