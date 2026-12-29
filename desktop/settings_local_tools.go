package main

import (
	"slices"
	"strings"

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
		Title:       "选择授权文件夹",
		ButtonLabel: "添加",
		Directory:   true,
		Multiple:    true,
	})
	if err != nil {
		return nil, err
	}
	return paths, nil
}

// renderLocalToolsSettingsTab implements V5.1 "设置 → 本机工具" (5 macOS Inset Groups, centered 720px).
// All preferences persist per-account/device in desktop SQLite; zero absolute paths are uploaded to the cloud.
func renderLocalToolsSettingsTab(sh *ShellUI) {
	ctx := ui.Current()
	initial := sh.App.LocalTools.Peek()

	confirmHighRiskSig := ui.NewSignal(initial.ConfirmHighRiskShell)
	allowScreenSig := ui.NewSignal(initial.AllowScreenCapture)
	allowClipboardSig := ui.NewSignal(initial.AllowClipboard)
	allowFileWriteSig := ui.NewSignal(initial.AllowFileWrite)
	allowOpenResSig := ui.NewSignal(initial.AllowOpenResource)
	allowShellExecSig := ui.NewSignal(initial.AllowShellExec)
	quickChatAutoCtxSig := ui.NewSignal(initial.QuickChatAutoContext)

	allowAllConfirmOpen := ui.NewSignal(false)
	shellConfirmOpen := ui.NewSignal(false)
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

	// Keep switch signals synchronized with AppState.LocalTools (e.g., on account switch or programmatic update).
	type localToolsBoolSnap struct {
		confirmHighRisk  bool
		allowScreen      bool
		allowClipboard   bool
		allowFileWrite   bool
		allowOpenRes     bool
		allowShellExec   bool
		quickChatAutoCtx bool
	}
	boolSnapMemo := ui.NewMemo(func() localToolsBoolSnap {
		cur := sh.App.LocalTools.Get()
		return localToolsBoolSnap{
			confirmHighRisk:  cur.ConfirmHighRiskShell,
			allowScreen:      cur.AllowScreenCapture,
			allowClipboard:   cur.AllowClipboard,
			allowFileWrite:   cur.AllowFileWrite,
			allowOpenRes:     cur.AllowOpenResource,
			allowShellExec:   cur.AllowShellExec,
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
		if allowFileWriteSig.Peek() != cur.allowFileWrite {
			allowFileWriteSig.Set(cur.allowFileWrite)
		}
		if allowOpenResSig.Peek() != cur.allowOpenRes {
			allowOpenResSig.Set(cur.allowOpenRes)
		}
		if allowShellExecSig.Peek() != cur.allowShellExec {
			allowShellExecSig.Set(cur.allowShellExec)
		}
		if quickChatAutoCtxSig.Peek() != cur.quickChatAutoCtx {
			quickChatAutoCtxSig.Set(cur.quickChatAutoCtx)
		}
	})

	// Close confirmation modals on account change / logout.
	userWatchInit := false
	ui.Watch(sh.App.CurrentUser.Get, func(_, _ *protocol.UserDTO) {
		if !userWatchInit {
			userWatchInit = true
			return
		}
		allowAllConfirmOpen.Set(false)
		shellConfirmOpen.Set(false)
		openedScreenSettings.Set(false)
		pageErr.Set("")
	})

	saveConfig := func(mutate func(*model.LocalToolsConfig)) {
		if err := sh.App.UpdateLocalToolsConfig(mutate); err != nil {
			pageErr.Set("保存本机工具设置失败：" + err.Error())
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
	watchBoolToggle(allowFileWriteSig, func(c model.LocalToolsConfig) bool { return c.AllowFileWrite }, func(c *model.LocalToolsConfig, v bool) { c.AllowFileWrite = v })
	watchBoolToggle(allowOpenResSig, func(c model.LocalToolsConfig) bool { return c.AllowOpenResource }, func(c *model.LocalToolsConfig, v bool) { c.AllowOpenResource = v })
	watchBoolToggle(quickChatAutoCtxSig, func(c model.LocalToolsConfig) bool { return c.QuickChatAutoContext }, func(c *model.LocalToolsConfig, v bool) { c.QuickChatAutoContext = v })

	// Shell exec requires explicit risk confirmation modal when enabling.
	shellInit := false
	ui.Watch(allowShellExecSig.Get, func(on, prev bool) {
		if !shellInit {
			shellInit = true
			return
		}
		cur := sh.App.LocalTools.Peek().AllowShellExec
		if on == prev || on == cur {
			return
		}
		if on && !cur {
			revert := func() {
				if !sh.App.LocalTools.Peek().AllowShellExec && allowShellExecSig.Peek() {
					allowShellExecSig.Set(false)
				}
				shellConfirmOpen.Set(true)
			}
			if ctx != nil {
				ctx.Post(revert)
			} else {
				revert()
			}
			return
		}
		saveConfig(func(cfg *model.LocalToolsConfig) {
			cfg.AllowShellExec = on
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
					pageErr.Set("添加授权文件夹失败：" + addErr.Error())
					return
				}
				pageErr.Set("")
			})
		}()
	}

	ui.Column().Label("本机工具设置页").Style(s.Width(s.Fill), s.Gap(24)).Children(func() {
		ui.Text("本机工具").Style(s.FontSize(20), s.FontWeight(s.Semibold), s.TextColor(s.Palette.Text))

		ui.Show(func() bool { return pageErr.Get() != "" }, func() {
			flatInlineNoticeSig(s.Palette.Danger, dangerSoftColor(), pageErr)
		})

		// Section 1: 授权模式 (0 internal dividers)
		ui.Column().Style(s.Width(s.Fill)).Children(func() {
			sectionHeader("授权模式", nil)
			insetGroup(func() {
				ui.Column().Style(s.Width(s.Fill), s.Padding(12), s.Gap(10)).Children(func() {
					ui.Row().Style(s.Width(s.Fill), s.Wrap(true), s.Gap(10)).Children(func() {
						renderPermissionModeOption(
							"分级授权（推荐）",
							"只读操作静默执行；修改文件、写剪贴板或打开外部资源前先向你确认",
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
							"全部允许（信任模式）",
							"已开启的本机能力免确认自动执行，并在消息流留下可折叠回执",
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
								ui.Text("高危删除或系统级命令仍需确认").Style(
									s.FontSize(13),
									s.FontWeight(s.Medium),
									s.TextColor(s.Palette.Text),
								)
								ui.Text("保持开启可防止误删文件或误执行高风险系统命令").Style(
									s.FontSize(11.5),
									s.TextColor(s.Palette.TextMuted),
								)
							})
							fairySwitch(confirmHighRiskSig, "").Label("高危删除或系统级命令仍需确认")
						})
					})
				})
			})
		})

		// Section 1.5: 瞬时悬浮问感知 (V2.5-B)
		ui.Column().Style(s.Width(s.Fill)).Children(func() {
			sectionHeader("瞬时悬浮问感知", nil)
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
							ui.Text("呼出瞬时悬浮问时自动感知当前上下文").Style(
								s.FontSize(13.5),
								s.FontWeight(s.Medium),
								s.TextColor(s.Palette.Text),
							)
							ui.Text("自动感知当前应用、窗口标题与选中文字（最多 4,000 字），发送前可一键移除，且不会写入聊天记录或记忆").Style(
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
											statusPill("尚未开启辅助功能权限（当前仅感知应用名）", reauthBadgeTextColor(), reauthBadgeBgColor())
											ghostActionBtn(sh, "前往系统设置", func() {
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
						fairySwitch(quickChatAutoCtxSig, "").Label("呼出瞬时悬浮问时自动感知当前上下文")
					})
				})
			})
		})

		// Section 2: 屏幕与剪贴板
		ui.Column().Style(s.Width(s.Fill)).Children(func() {
			sectionHeader("屏幕与剪贴板", nil)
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
							ui.Text("允许截屏查看当前画面").Style(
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
												statusPill("已授权", activeNeutralBadgeTextColor(), activeNeutralBadgeBgColor())
											} else {
												statusPill("未开启屏幕录制权限", reauthBadgeTextColor(), reauthBadgeBgColor())
												ghostActionBtn(sh, "前往系统设置", func() {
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
											ui.Text(clienttools.MacOSScreenPermissionRestartHint).Style(
												s.FontSize(11.5),
												s.TextColor(textTertiaryColor()),
												s.LineHeight(1.4),
											)
										}
									})
								})
							}
						})
						fairySwitch(allowScreenSig, "").Label("允许截屏查看当前画面")
					})

					insetGroupDivider()

					insetRow("允许读写剪贴板", "允许助手读取剪贴板内容或将结果复制到剪贴板", false, func() {
						fairySwitch(allowClipboardSig, "").Label("允许读写剪贴板")
					})
				})
			})
		})

		// Section 3: 本机文件
		ui.Column().Style(s.Width(s.Fill)).Children(func() {
			sectionHeader("本机文件", func() {
				ghostActionBtn(sh, "+ 添加文件夹", doPickDirs)
			})
			insetGroup(func() {
				ui.Column().Style(s.Width(s.Fill)).Children(func() {
					ui.Dynamic(func() {
						dirs := authorizedDirsMemo.Get()
						if onLocalToolsAuthorizedDirsRenderHook != nil {
							onLocalToolsAuthorizedDirsRenderHook()
						}
						if len(dirs) == 0 {
							ui.Box().Style(s.Width(s.Fill), s.Padding(18, 16), s.Align(s.Center)).Children(func() {
								ui.Text("尚未添加授权文件夹，添加后助手仅可访问这些目录内的文件").Style(
									s.FontSize(12.5),
									s.TextColor(s.Palette.TextMuted),
									s.LineHeight(1.5),
								)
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
									s.MinHeight(44),
									s.Padding(9, 16),
									s.Align(s.Center),
									s.Justify(s.SpaceBetween),
									s.Gap(12),
								).Children(func() {
									ui.Row().Style(s.Grow(1), s.MinWidth(0), s.Align(s.Center), s.Gap(9)).Children(func() {
										ui.Icon(svgFolder).Style(
											s.Size(16),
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
									textLinkBtn("移除", s.Palette.Danger, func() {
										if err := sh.App.RemoveAuthorizedDir(d); err != nil {
											pageErr.Set("移除授权文件夹失败：" + err.Error())
										}
									})
								})
							}
						})
					})

					insetGroupDivider()

					insetRow(
						"允许新建和修改授权目录内的文件",
						"始终自动拦截 .ssh、.env、私钥等敏感凭证文件",
						false,
						func() {
							fairySwitch(allowFileWriteSig, "").Label("允许新建和修改授权目录内的文件")
						},
					)
				})
			})
		})

		// Section 4: 快捷操作
		ui.Column().Style(s.Width(s.Fill)).Children(func() {
			sectionHeader("快捷操作", nil)
			insetGroup(func() {
				insetRow("允许打开网页、本地文件和应用", "允许助手在你的电脑上打开网页链接、定位文件或启动应用", false, func() {
					fairySwitch(allowOpenResSig, "").Label("允许打开网页、本地文件和应用")
				})
			})
		})

		// Section 5: 进阶能力 (bottom visually isolated)
		ui.Column().Style(s.Width(s.Fill), s.PaddingTop(4)).Children(func() {
			sectionHeader("进阶能力", nil)
			insetGroup(func() {
				insetRow("允许执行本机命令", "允许助手在授权目录内运行终端命令或脚本，请谨慎开启", false, func() {
					fairySwitch(allowShellExecSig, "").Label("允许执行本机命令")
				})
			})
		})
	})

	// Modal 1: First-time "全部允许" risk confirmation modal (400px, radius 18px)
	ui.Dialog(allowAllConfirmOpen, func(panel ui.Element) {
		panel.Label("开启全部允许模式确认弹窗").Style(modalPanelStyle(400, 420))
		ui.Text("开启「全部允许」模式？").Style(
			s.FontSize(15),
			s.FontWeight(s.Semibold),
			s.TextColor(s.Palette.Text),
		)
		ui.Text("开启后，已启用的本机能力（如读写授权目录文件、剪贴板和打开应用）将直接执行，不再逐次弹窗确认，但会在对话中保留清晰操作回执。授权目录边界与敏感密钥拦截仍持续生效。").Style(
			s.FontSize(12.5),
			s.TextColor(s.Palette.TextMuted),
			s.LineHeight(1.55),
		)
		dialogFooter(
			sh,
			func() {
				ghostActionBtn(sh, "取消", func() {
					allowAllConfirmOpen.Set(false)
				})
			},
			func() {
				primaryActionBtn(sh, "确认开启", false, func() {
					allowAllConfirmOpen.Set(false)
					saveConfig(func(cfg *model.LocalToolsConfig) {
						cfg.PermissionMode = protocol.ClientPermissionAllowAll
					})
				})
			},
		)
	})

	// Modal 2: "允许执行本机命令" risk confirmation modal (400px, radius 18px)
	ui.Dialog(shellConfirmOpen, func(panel ui.Element) {
		panel.Label("开启本机命令风险确认弹窗").Style(modalPanelStyle(400, 420))
		ui.Text("开启「允许执行本机命令」？").Style(
			s.FontSize(15),
			s.FontWeight(s.Semibold),
			s.TextColor(s.Palette.Text),
		)
		ui.Text("开启后，助手可在授权目录内请求运行终端命令或脚本。默认每次执行前都会弹出完整命令确认卡片，你也可以在运行中随时点击停止。请确认你了解相关风险。").Style(
			s.FontSize(12.5),
			s.TextColor(s.Palette.TextMuted),
			s.LineHeight(1.55),
		)
		dialogFooter(
			sh,
			func() {
				ghostActionBtn(sh, "取消", func() {
					shellConfirmOpen.Set(false)
					if allowShellExecSig.Peek() {
						allowShellExecSig.Set(false)
					}
				})
			},
			func() {
				dangerSolidBtn(sh, "了解风险并开启", false, func() {
					shellConfirmOpen.Set(false)
					saveConfig(func(cfg *model.LocalToolsConfig) {
						cfg.AllowShellExec = true
					})
				})
			},
		)
	})
}

func renderPermissionModeOption(title, desc string, selected func() bool, onSelect func()) {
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
				ui.Text(strings.TrimSpace(title)).Style(
					s.FontSize(13.5),
					s.FontWeight(s.Semibold),
					s.TextColor(s.Palette.Text),
				)
				ui.Text(strings.TrimSpace(desc)).Style(
					s.FontSize(12),
					s.TextColor(s.Palette.TextMuted),
					s.LineHeight(1.45),
				)
			})
		})
}
