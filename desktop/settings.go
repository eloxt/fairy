package main

import (
	"context"
	"fmt"
	"log"
	"strings"
	"sync/atomic"
	"time"
	"unicode/utf8"

	"github.com/egoist/mygo"
	s "github.com/egoist/mygo/style"
	"github.com/egoist/mygo/ui"

	"github.com/eloxt/fairy/desktop/buildinfo"
	"github.com/eloxt/fairy/desktop/model"
	"github.com/eloxt/fairy/desktop/quickchat"
	"github.com/eloxt/fairy/shared/protocol"
)

var (
	pwdSuccessDismissDelay        = 1500 * time.Millisecond
	diagExportSuccessDismissDelay = 1500 * time.Millisecond
	shortcutStatusDismissDelay    = 3000 * time.Millisecond
)

func defaultSaveDiagnosticLogFile(defaultName string) (string, error) {
	if strings.TrimSpace(defaultName) == "" {
		defaultName = "fairy-diagnostics.txt"
	}
	return mygo.Dialog.Save(mygo.SaveDialogOptions{
		Title:       tUI("settings.diag.save_title"),
		DefaultPath: defaultName,
		Filters: []mygo.FileFilter{
			{Name: tUI("settings.diag.filter_txt"), Extensions: []string{"txt"}},
		},
	})
}

func renderSettingsView(sh *ShellUI) {
	ctx := ui.Current()
	isMac := sh.IsMacOS()

	ui.Row().Style(s.Width(s.Fill), s.Height(s.Fill)).Children(func() {
		// Left 208px Settings Navigation Rail (vibrancy-aware with opaque fallback)
		ui.Column().Style(
			s.Width(208),
			s.NoShrink(true),
			s.Height(s.Fill),
			sidebarSurfaceAttr(),
		).Children(func() {
			if isMac {
				ui.Row().Style(s.Dynamic(func() s.Attr {
					left := float32(78)
					if ctx != nil {
						if tb := ctx.TitleBar().Get(); tb.Left > 0 {
							left = tb.Left + 10
						}
					}
					return s.Of(s.Width(s.Fill), s.Height(52), s.NoShrink(true), s.Padding(0, 12, 0, left), s.Align(s.Center))
				})).DragWindow()
			}

			ui.Dynamic(func() {
				_ = activeUILang(sh)
				ui.Row().Style(
					s.Width(s.Fill),
					s.Padding(6, 12, 12, 12),
					s.Align(s.Center),
					s.Gap(10),
				).Children(func() {
					renderBorderlessIconBtn(sh, tr(sh, "common.back"), tr(sh, "settings.back_to_chat"), "arrow.left", svgArrowLeft, 26, 7, 14, false, func() {
						sh.ActiveRoute.Set(RouteChat)
					})
					ui.Text(tr(sh, "sidebar.settings")).Style(typoSubheadline(), s.FontWeight(s.Semibold), s.TextColor(s.Palette.Text))
				})
			})

			ui.Column().Style(s.Width(s.Fill), s.Padding(2, 10), s.Gap(3)).Children(func() {
				ui.Dynamic(func() {
					_ = activeUILang(sh)
					active := sh.SettingsTab.Get()
					renderNavSidebarItem(sh, tr(sh, "settings.tab.general"), active == SettingsTabGeneral, 0, func() {
						sh.SettingsTab.Set(SettingsTabGeneral)
					})
					renderNavSidebarItem(sh, tr(sh, "settings.tab.account"), active == SettingsTabAccount, 0, func() {
						sh.SettingsTab.Set(SettingsTabAccount)
					})
					renderNavSidebarItem(sh, tr(sh, "settings.tab.memory"), active == SettingsTabProfile, 0, func() {
						sh.SettingsTab.Set(SettingsTabProfile)
						go func() { _ = sh.App.LoadMemoryScope(context.Background(), protocol.MemoryScopeGlobal, nil) }()
					})
					renderNavSidebarItem(sh, tr(sh, "settings.tab.usage"), active == SettingsTabUsage, 0, func() {
						sh.SettingsTab.Set(SettingsTabUsage)
						go func() { _ = sh.App.LoadMyUsage(context.Background()) }()
					})
					renderNavSidebarItem(sh, tr(sh, "settings.tab.permissions"), active == SettingsTabLocalTools, 0, func() {
						sh.SettingsTab.Set(SettingsTabLocalTools)
					})
				})
			})
		})

		// Right Pure Opaque Content Surface (Centered 720px Inset Grouped Canvas)
		renderMainSurface(sh, func() {
			ui.ScrollView().Style(s.Grow(1), s.Width(s.Fill), s.Height(s.Fill)).Children(func() {
				ui.Column().Style(s.Width(s.Fill), s.Align(s.Center), s.Padding(28, 36, 48, 36)).Children(func() {
					ui.Column().Style(s.Width(s.Fill), s.MaxWidth(720), s.AlignSelf(s.Center)).Children(func() {
						ui.Dynamic(func() {
							switch sh.SettingsTab.Get() {
							case SettingsTabAccount:
								renderAccountTab(sh)
							case SettingsTabProfile:
								renderGlobalMemoryTab(sh)
							case SettingsTabUsage:
								renderPersonalUsageTab(sh)
							case SettingsTabLocalTools:
								renderLocalToolsSettingsTab(sh)
							default:
								renderPersonalPrefsTab(sh)
							}
						})
					})
				})
			})
		})
	})
}

func appearanceModeToIndex(mode string) int {
	switch mode {
	case "light":
		return 1
	case "dark":
		return 2
	default:
		return 0
	}
}

func appearanceIndexToMode(idx int) string {
	switch idx {
	case 1:
		return "light"
	case 2:
		return "dark"
	default:
		return "auto"
	}
}

func userAvatarInitial(nickname, email string) string {
	src := strings.TrimSpace(nickname)
	if src == "" {
		src = strings.TrimSpace(email)
	}
	if src == "" {
		return "U"
	}
	r, _ := utf8.DecodeRuneInString(src)
	return strings.ToUpper(string(r))
}

// renderAccountTab implements V4.7 "设置 → 账号" using macOS Inset Grouped primitives:
//  1. 个人资料 (64px circular avatar preview + upload/replace/remove synced live with sidebar)
//  2. 登录安全 (修改密码… -> 360px modal with validation & automatic secret clearing on open/close)
//  3. 设备会话 (退出当前设备 + 退出全部设备 secondary confirmation)
func renderAccountTab(sh *ShellUI) {
	ctx := ui.Current()
	avatarBusy := ui.NewSignal(false)
	statusMsg := ui.NewSignal("")
	errMsg := ui.NewSignal("")

	changePwdOpen := ui.NewSignal(false)
	curPwd := ui.NewSignal("")
	newPwd := ui.NewSignal("")
	confirmPwd := ui.NewSignal("")
	pwdSaving := ui.NewSignal(false)
	pwdErr := ui.NewSignal("")
	var curPwdEl ui.Element

	logoutCurrentConfirm := ui.NewSignal(false)
	logoutAllConfirm := ui.NewSignal(false)
	var pwdModalGen uint64
	var avatarOpGen uint64
	var statusMsgGen uint64
	var statusDismissTimer *time.Timer

	clearTransientStatusTimer := func() {
		if statusDismissTimer != nil {
			statusDismissTimer.Stop()
			statusDismissTimer = nil
		}
	}
	setTransientStatus := func(msg string, autoDismiss time.Duration) {
		statusMsgGen++
		gen := statusMsgGen
		clearTransientStatusTimer()
		statusMsg.Set(msg)
		if msg != "" && autoDismiss > 0 {
			statusDismissTimer = time.AfterFunc(autoDismiss, func() {
				sh.App.RunOnUI(func() {
					if statusMsgGen == gen {
						statusMsg.Set("")
						statusDismissTimer = nil
					}
				})
			})
		}
	}
	ui.OnCleanup(func() {
		avatarOpGen++
		pwdModalGen++
		statusMsgGen++
		clearTransientStatusTimer()
	})

	currentAccountID := func() string {
		if u := sh.App.CurrentUser.Peek(); u != nil {
			return u.ID
		}
		return ""
	}

	clearPwdForm := func() {
		curPwd.Set("")
		newPwd.Set("")
		confirmPwd.Set("")
		pwdErr.Set("")
		pwdSaving.Set(false)
	}

	// Always invalidate in-flight submissions and clear password inputs whenever the Change Password dialog opens or closes.
	pwdOpenInit := false
	ui.Watch(changePwdOpen.Get, func(open, prev bool) {
		if !pwdOpenInit {
			pwdOpenInit = true
			return
		}
		if !open && prev && pwdSaving.Peek() {
			return
		}
		if open != prev {
			pwdModalGen++
			clearPwdForm()
			if open && ctx != nil {
				ctx.Post(func() {
					if curPwdEl.Valid() {
						curPwdEl.Focus()
					}
				})
			}
		}
	})

	handlePickAndUploadAvatar := func() {
		if avatarBusy.Peek() {
			return
		}
		picker := sh.PickAvatarFile
		if picker == nil {
			picker = defaultPickAvatarFile
		}
		avatarOpGen++
		gen := avatarOpGen
		startUID := currentAccountID()
		errMsg.Set("")
		setTransientStatus("", 0)
		avatarBusy.Set(true)
		go func() {
			path, pickErr := picker()
			if pickErr != nil {
				sh.App.RunOnUI(func() {
					if avatarOpGen != gen || currentAccountID() != startUID {
						return
					}
					avatarBusy.Set(false)
					errMsg.Set(trfPeek(sh, "settings.account.pick_avatar_failed", friendlyAuthErrorLang(pickErr.Error(), peekUILang(sh))))
				})
				return
			}
			if strings.TrimSpace(path) == "" {
				sh.App.RunOnUI(func() {
					if avatarOpGen != gen || currentAccountID() != startUID {
						return
					}
					avatarBusy.Set(false)
				})
				return
			}
			data, readErr := readAndValidateAvatarFile(path)
			if readErr != nil {
				sh.App.RunOnUI(func() {
					if avatarOpGen != gen || currentAccountID() != startUID {
						return
					}
					avatarBusy.Set(false)
					errMsg.Set(readErr.Error())
				})
				return
			}
			_, upErr := sh.App.UploadMyAvatar(context.Background(), data)
			sh.App.RunOnUI(func() {
				if avatarOpGen != gen || currentAccountID() != startUID {
					return
				}
				avatarBusy.Set(false)
				if upErr != nil {
					errMsg.Set(friendlyAuthErrorLang(upErr.Error(), peekUILang(sh)))
					return
				}
				setTransientStatus(trPeek(sh, "settings.account.avatar_updated"), 0)
			})
		}()
	}

	handleRemoveAvatar := func() {
		if avatarBusy.Peek() {
			return
		}
		avatarOpGen++
		gen := avatarOpGen
		startUID := currentAccountID()
		errMsg.Set("")
		setTransientStatus("", 0)
		avatarBusy.Set(true)
		go func() {
			_, delErr := sh.App.DeleteMyAvatar(context.Background())
			sh.App.RunOnUI(func() {
				if avatarOpGen != gen || currentAccountID() != startUID {
					return
				}
				avatarBusy.Set(false)
				if delErr != nil {
					errMsg.Set(friendlyAuthErrorLang(delErr.Error(), peekUILang(sh)))
					return
				}
				setTransientStatus(trPeek(sh, "settings.account.avatar_removed"), 0)
			})
		}()
	}

	submitChangePwd := func() {
		if pwdSaving.Peek() {
			return
		}
		cur := curPwd.Peek()
		next := newPwd.Peek()
		conf := confirmPwd.Peek()
		if cur == "" {
			pwdErr.Set(trPeek(sh, "settings.account.err_cur_pwd_req"))
			return
		}
		if len(next) < 8 {
			pwdErr.Set(trPeek(sh, "auth.err_new_pwd_min"))
			return
		}
		if len(next) > 128 {
			pwdErr.Set(trPeek(sh, "auth.err_new_pwd_max"))
			return
		}
		if next != conf {
			pwdErr.Set(trPeek(sh, "auth.err_new_pwd_mismatch"))
			return
		}
		pwdModalGen++
		gen := pwdModalGen
		startUID := currentAccountID()
		pwdErr.Set("")
		pwdSaving.Set(true)
		go func() {
			_, err := sh.App.ChangePassword(context.Background(), cur, next)
			sh.App.RunOnUI(func() {
				if pwdModalGen != gen || currentAccountID() != startUID {
					return
				}
				pwdSaving.Set(false)
				if err != nil {
					pwdErr.Set(friendlyAuthErrorLang(err.Error(), peekUILang(sh)))
					return
				}
				clearPwdForm()
				changePwdOpen.Set(false)
				errMsg.Set("")
				setTransientStatus(trPeek(sh, "settings.account.pwd_updated"), pwdSuccessDismissDelay)
			})
		}()
	}

	resetOverlays := func() {
		avatarOpGen++
		pwdModalGen++
		statusMsgGen++
		clearTransientStatusTimer()
		avatarBusy.Set(false)
		clearPwdForm()
		changePwdOpen.Set(false)
		logoutCurrentConfirm.Set(false)
		logoutAllConfirm.Set(false)
		sh.ActiveRoute.Set(RouteChat)
		sh.PaletteState.Open.Set(false)
		sh.NewBotDialogOpen.Set(false)
		sh.ChatSearchOpen.Set(false)
	}

	hasCustomAvatar := ui.NewMemo(func() bool {
		if u := sh.App.CurrentUser.Get(); u != nil && strings.TrimSpace(u.AvatarURL) != "" {
			return true
		}
		return len(sh.App.UserAvatar.Get().Data) > 0
	})

	ui.Column().Style(s.Width(s.Fill), s.Gap(24)).Children(func() {
		ui.Text(trFn(sh, "settings.tab.account")).Style(s.FontSize(20), s.FontWeight(s.Semibold), s.TextColor(s.Palette.Text))

		ui.Show(func() bool { return errMsg.Get() != "" }, func() {
			flatInlineNoticeSig(s.Palette.Danger, dangerSoftColor(), errMsg)
		})
		ui.Show(func() bool { return statusMsg.Get() != "" }, func() {
			flatInlineNoticeSig(emeraldBadgeTextColor(), emeraldBadgeBgColor(), statusMsg)
		})

		// Section 1: 个人资料 (64px circular avatar + upload/replace/remove)
		ui.Column().Style(s.Width(s.Fill)).Children(func() {
			sectionHeader(trFn(sh, "settings.account.sec_profile"), nil)
			insetGroup(func() {
				ui.Row().Style(
					s.Width(s.Fill),
					s.Padding(16),
					s.Align(s.Center),
					s.Justify(s.SpaceBetween),
					s.Gap(14),
				).Children(func() {
					ui.Row().Style(s.Align(s.Center), s.Gap(14), s.Grow(1), s.MinWidth(0)).Children(func() {
						renderUserAvatarCircle(sh, 64, 24, trFn(sh, "settings.account.avatar_preview"))
						ui.Dynamic(func() {
							_ = activeUILang(sh)
							u := sh.App.CurrentUser.Get()
							nick := tr(sh, "settings.account.not_signed_in")
							email := ""
							role := protocol.RoleUser
							if u != nil {
								if strings.TrimSpace(u.Nickname) != "" {
									nick = u.Nickname
								}
								email = u.Email
								role = u.Role
							}
							ui.Column().Style(s.Grow(1), s.MinWidth(0), s.Gap(4)).Children(func() {
								ui.Row().Style(s.Align(s.Center), s.Gap(8)).Children(func() {
									ui.Text(nick).Style(
										typoHeadline(),
										s.TextColor(s.Palette.Text),
										s.SingleLine(true),
									)
									if u != nil {
										statusPill(roleLabel(role), s.Palette.TextMuted, subtleFillColor())
									}
								})
								if email != "" {
									ui.Text(email).Style(
										s.FontSize(12.5),
										s.TextColor(s.Palette.TextMuted),
										s.SingleLine(true),
									)
								}
							})
						})
					})

					ui.Row().Style(s.Align(s.Center), s.Gap(8), s.NoShrink(true)).Children(func() {
						ui.ButtonBase().
							Label(func() string {
								if avatarBusy.Get() {
									return trLive(sh, "settings.account.uploading")
								}
								if hasCustomAvatar.Get() {
									return trLive(sh, "settings.account.change_avatar")
								}
								return trLive(sh, "settings.account.upload_avatar")
							}).
							Disabled(avatarBusy).
							Style(
								s.MinHeight(28),
								s.Padding(5, 12),
								s.Radius(7),
								s.Align(s.Center),
								s.Justify(s.Center),
								s.Background(elevatedSurfaceColor()),
								s.BorderWidth(0.5),
								s.BorderColor(btnBorderColor()),
								elevation1Shadow(),
								s.Hover(s.Background(hoverSurfaceColor())),
								pressScaleAttr(),
								s.Disabled(s.Opacity(0.45)),
								ui.Animate(&ui.Transition{Colors: true, Opacity: true, Pose: true, Animation: animPress120}),
							).
							OnClick(handlePickAndUploadAvatar).
							Children(func() {
								ui.Text(func() string {
									if avatarBusy.Get() {
										return trLive(sh, "settings.account.uploading")
									}
									if hasCustomAvatar.Get() {
										return trLive(sh, "settings.account.change_avatar")
									}
									return trLive(sh, "settings.account.upload_avatar")
								}).Style(s.FontSize(12.5), s.FontWeight(s.Medium), s.TextColor(s.Palette.Text))
							})

						ui.Show(hasCustomAvatar, func() {
							ui.ButtonBase().
								Label(trFn(sh, "settings.account.remove_avatar")).
								Disabled(avatarBusy).
								Style(
									s.Padding(5, 9),
									s.Radius(7),
									s.Hover(s.Background(hoverSurfaceColor())),
									pressScaleAttr(),
									s.Disabled(s.Opacity(0.45)),
									ui.Animate(&ui.Transition{Colors: true, Opacity: true, Pose: true, Animation: animPress120}),
								).
								OnClick(handleRemoveAvatar).
								Children(func() {
									ui.Text(trFn(sh, "settings.account.remove_avatar")).Style(s.FontSize(12.5), s.FontWeight(s.Medium), s.TextColor(s.Palette.TextMuted))
								})
						})
					})
				})
			})
		})

		// Section 2: 登录安全 (0 internal dividers)
		ui.Column().Style(s.Width(s.Fill)).Children(func() {
			sectionHeader(trFn(sh, "settings.account.sec_security"), nil)
			insetGroup(func() {
				insetRow(trFn(sh, "settings.account.login_pwd"), "", false, func() {
					ghostActionBtn(sh, trFn(sh, "settings.account.change_pwd_btn"), func() {
						clearPwdForm()
						changePwdOpen.Set(true)
					})
				})
			})
		})

		// Section 3: 设备会话 (2 rows separated by indented subtle hairline)
		ui.Column().Style(s.Width(s.Fill)).Children(func() {
			sectionHeader(trFn(sh, "settings.account.sec_sessions"), nil)
			insetGroup(func() {
				insetRow(trFn(sh, "settings.account.logout_cur"), "", true, func() {
					ghostActionBtn(sh, trFn(sh, "settings.account.logout_btn"), func() {
						logoutCurrentConfirm.Set(true)
					})
				})
				insetGroupDivider()
				insetRow(trFn(sh, "settings.account.logout_all"), trFn(sh, "settings.account.logout_all_sub"), true, func() {
					dangerSoftBtn(sh, trFn(sh, "settings.account.logout_all_btn"), func() {
						logoutAllConfirm.Set(true)
					})
				})
			})
		})
	})

	// V6.1 SM (400px) Change Password Modal (Escape / Cancel / Save wipe password inputs; saving guards close)
	fairyModal(sh, ModalSpec{
		Open:      changePwdOpen,
		Size:      ModalSizeSM,
		Title:     trFn(sh, "settings.account.pwd_modal_title"),
		A11yLabel: trFn(sh, "settings.account.pwd_modal_a11y"),
		Saving:    pwdSaving,
		OnClose: func() {
			clearPwdForm()
			changePwdOpen.Set(false)
		},
		Body: func(_ ui.Element) {
			ui.Column().Style(s.Width(s.Fill), s.Gap(12)).Children(func() {
				modalField(trFn(sh, "settings.account.cur_pwd_label"), func() {
					curPwdEl = ui.TextInput(curPwd).Password(true).Placeholder(trFn(sh, "settings.account.cur_pwd_ph")).Label(trFn(sh, "settings.account.cur_pwd_label")).Style(modalInputStyle())
					curPwdEl.Focus()
				})
				modalField(trFn(sh, "auth.new_pwd_label"), func() {
					ui.TextInput(newPwd).Password(true).Placeholder(trFn(sh, "settings.account.new_pwd_ph")).Label(trFn(sh, "auth.new_pwd_label")).Style(modalInputStyle())
				})
				modalField(trFn(sh, "auth.confirm_new_pwd_label"), func() {
					ui.TextInput(confirmPwd).Password(true).Placeholder(trFn(sh, "settings.account.confirm_pwd_ph")).OnSubmit(submitChangePwd).Label(trFn(sh, "auth.confirm_new_pwd_label")).Style(modalInputStyle())
				})
			})
		},
		Banners: func() {
			ui.Show(func() bool { return pwdErr.Get() != "" }, func() {
				flatInlineNoticeSig(s.Palette.Danger, dangerSoftColor(), pwdErr)
			})
		},
		FooterSecondary: func() {
			ghostActionBtnDisabled(sh, trFn(sh, "common.cancel"), nil, pwdSaving, func() {
				clearPwdForm()
				changePwdOpen.Set(false)
			})
		},
		FooterPrimary: func() {
			primaryActionBtnDyn(sh, trFn(sh, "common.save"), func() string {
				if pwdSaving.Get() {
					return trLive(sh, "common.saving")
				}
				return trLive(sh, "common.save")
			}, pwdSaving, submitChangePwd)
		},
	})

	// Destructive confirmation for Logout Current Device
	fairyAlert(sh, AlertSpec{
		Open:           logoutCurrentConfirm,
		Severity:       AlertDestructive,
		Icon:           svgLogout,
		Title:          trFn(sh, "settings.account.logout_cur_title"),
		Message:        trFn(sh, "settings.account.logout_cur_msg"),
		CancelLabelFn:  trFn(sh, "common.cancel"),
		PrimaryLabelFn: trFn(sh, "settings.account.logout_btn"),
		OnPrimary: func() {
			resetOverlays()
			go sh.App.Logout(context.Background(), false)
		},
	})

	// Destructive confirmation for Logout All Devices
	fairyAlert(sh, AlertSpec{
		Open:           logoutAllConfirm,
		Severity:       AlertDestructive,
		Icon:           svgLogout,
		Title:          trFn(sh, "settings.account.logout_all_title"),
		Message:        trFn(sh, "settings.account.logout_all_msg"),
		CancelLabelFn:  trFn(sh, "common.cancel"),
		PrimaryLabelFn: trFn(sh, "settings.account.logout_all_btn"),
		OnPrimary: func() {
			resetOverlays()
			go sh.App.Logout(context.Background(), true)
		},
	})
}

// renderPersonalPrefsTab implements "设置 → 通用" with 4 Inset Groups (V5.2):
// 1. 外观
// 2. 通知 (V2.5-A 本地安静时段)
// 3. 快捷键 (V2.5-B 瞬时悬浮问 QuickChat + 全局唤起 Fairy)
// 4. 关于与更新 (V2.5-C 方案 A+ 内嵌更新卡片)
// Plus a subtle bottom row for privacy-first local diagnostic log export.
func renderPersonalPrefsTab(sh *ShellUI) {
	appearanceIdx := ui.NewSignal(appearanceModeToIndex(sh.App.Appearance.Peek()))
	initUILang := model.UILanguageSystem
	if sh.App != nil && sh.App.UILanguagePref != nil {
		initUILang = model.NormalizeUILanguagePref(sh.App.UILanguagePref.Peek())
	}
	uiLangSig := ui.NewSignal(initUILang)
	autoUpdate := ui.NewSignal(sh.App.AutoUpdate.Peek())
	initQHEnabled, initQHStart, initQHEnd := sh.App.QuietHoursPrefs()
	quietEnabled := ui.NewSignal(initQHEnabled)
	quietClockDate := time.Date(2000, time.January, 1, 0, 0, 0, 0, time.Local)
	quietStartSig := ui.NewSignal(quietClockDate.Add(time.Duration(initQHStart) * time.Hour))
	quietEndSig := ui.NewSignal(quietClockDate.Add(time.Duration(initQHEnd) * time.Hour))
	platformName := strings.TrimSpace(sh.PlatformOS)
	if platformName == "" {
		if sh.IsMacOS() {
			platformName = "darwin"
		} else {
			platformName = "windows"
		}
	}
	defaultShortcut := defaultMainKeyShortcutForPlatform(platformName)
	initialKey, err := parseShortcutForPlatform(sh.App.GlobalShortcut.Peek(), platformName)
	if err != nil {
		initialKey = defaultShortcut
	}
	shortcutSig := ui.NewSignal(initialKey)

	defaultQCShortcut := defaultQuickChatKeyShortcutForPlatform(platformName)
	initialQCKey, qcErr := parseShortcutForPlatform(sh.App.QuickChatShortcut.Peek(), platformName)
	if qcErr != nil {
		initialQCKey = defaultQCShortcut
	}
	qcShortcutSig := ui.NewSignal(initialQCKey)
	activeRecorder := ui.NewSignal("")
	qcConflictMsg := ui.NewSignal("")
	mainConflictMsg := ui.NewSignal("")
	statusMsg := ui.NewSignal("")
	errMsg := ui.NewSignal("")
	diagExportBusy := ui.NewSignal(false)
	diagStatusMsg := ui.NewSignal("")
	var tabClosed atomic.Bool
	var diagStatusGen atomic.Uint64
	var diagTimerMu atomic.Pointer[time.Timer]
	var statusMsgGen atomic.Uint64
	var statusTimerMu atomic.Pointer[time.Timer]
	var pausedByTab bool
	setTabShortcutsPaused := func(want bool) {
		if pausedByTab == want {
			return
		}
		pausedByTab = want
		setShellShortcutsPaused(sh, want)
	}

	ui.OnCleanup(func() {
		tabClosed.Store(true)
		setTabShortcutsPaused(false)
		if t := diagTimerMu.Swap(nil); t != nil {
			t.Stop()
		}
		if t := statusTimerMu.Swap(nil); t != nil {
			t.Stop()
		}
	})

	handleExportDiagnostics := func() {
		if diagExportBusy.Peek() {
			return
		}
		saver := sh.SaveDiagnosticLogFile
		if saver == nil {
			saver = defaultSaveDiagnosticLogFile
		}
		diagExportBusy.Set(true)
		errMsg.Set("")
		diagStatusMsg.Set("")
		go func() {
			dest, saveErr := saver("fairy-diagnostics.txt")
			if saveErr != nil {
				sh.App.RunOnUI(func() {
					if tabClosed.Load() {
						return
					}
					diagExportBusy.Set(false)
					errMsg.Set(trPeek(sh, "settings.general.diag_failed"))
				})
				return
			}
			if strings.TrimSpace(dest) == "" {
				sh.App.RunOnUI(func() {
					if tabClosed.Load() {
						return
					}
					diagExportBusy.Set(false)
				})
				return
			}
			var writeErr error
			if sh.Rearview != nil {
				writeErr = sh.Rearview.ExportToFile(dest)
			}
			sh.App.RunOnUI(func() {
				if tabClosed.Load() {
					return
				}
				diagExportBusy.Set(false)
				if writeErr != nil {
					errMsg.Set(trPeek(sh, "settings.general.diag_failed"))
					return
				}
				gen := diagStatusGen.Add(1)
				diagStatusMsg.Set(trPeek(sh, "settings.general.diag_exported"))
				if old := diagTimerMu.Swap(nil); old != nil {
					old.Stop()
				}
				t := time.AfterFunc(diagExportSuccessDismissDelay, func() {
					if tabClosed.Load() {
						return
					}
					sh.App.RunOnUI(func() {
						if !tabClosed.Load() && diagStatusGen.Load() == gen {
							diagStatusMsg.Set("")
						}
					})
				})
				diagTimerMu.Store(t)
			})
		}()
	}

	persistQuietHours := func(enabled bool, start, end time.Time) {
		startH := model.NormalizeQuietHour(start.Hour(), model.DefaultQuietHoursStart)
		endH := model.NormalizeQuietHour(end.Hour(), model.DefaultQuietHoursEnd)
		errMsg.Set("")
		if err := sh.App.SetQuietHours(enabled, startH, endH); err != nil {
			errMsg.Set(trfPeek(sh, "settings.general.qh_save_failed", err.Error()))
		}
	}

	// Persist Appearance immediately when Segmented changes (skip initial mount callback)
	appearanceInit := false
	ui.Watch(appearanceIdx.Get, func(idx, prev int) {
		if !appearanceInit {
			appearanceInit = true
			return
		}
		if idx == prev {
			return
		}
		_ = sh.App.SetAppearance(appearanceIndexToMode(idx))
	})
	// Persist UI Language immediately when Select changes (zero-restart hot switch across all 5 surfaces)
	syncingUILangFromApp := false
	uiLangInit := false
	ui.Watch(uiLangSig.Get, func(val, prev string) {
		if !uiLangInit {
			uiLangInit = true
			return
		}
		if syncingUILangFromApp || val == prev {
			return
		}
		if err := sh.App.SetUILanguage(val); err != nil {
			errMsg.Set(trfPeek(sh, "inspector.save_failed", err.Error()))
		}
	})
	if sh.App != nil && sh.App.UILanguagePref != nil {
		ui.Watch(sh.App.UILanguagePref.Get, func(pref, _ string) {
			norm := model.NormalizeUILanguagePref(pref)
			if syncingUILangFromApp || uiLangSig.Peek() == norm {
				return
			}
			syncingUILangFromApp = true
			uiLangSig.Set(norm)
			syncingUILangFromApp = false
		})
	}
	// Persist Quiet Hours immediately when toggled or hour bounds change (skip initial mount callback)
	syncingQuietFromApp := false
	quietEnabledInit := false
	ui.Watch(quietEnabled.Get, func(on, prev bool) {
		if !quietEnabledInit {
			quietEnabledInit = true
			return
		}
		if syncingQuietFromApp || on == prev {
			return
		}
		persistQuietHours(on, quietStartSig.Peek(), quietEndSig.Peek())
	})
	quietStartInit := false
	ui.Watch(quietStartSig.Get, func(val, prev time.Time) {
		if !quietStartInit {
			quietStartInit = true
			return
		}
		if syncingQuietFromApp || val == prev {
			return
		}
		if val.Minute() != 0 || val.Second() != 0 || val.Nanosecond() != 0 {
			quietStartSig.Set(time.Date(quietClockDate.Year(), quietClockDate.Month(), quietClockDate.Day(), val.Hour(), 0, 0, 0, quietClockDate.Location()))
			return
		}
		persistQuietHours(quietEnabled.Peek(), val, quietEndSig.Peek())
	})
	quietEndInit := false
	ui.Watch(quietEndSig.Get, func(val, prev time.Time) {
		if !quietEndInit {
			quietEndInit = true
			return
		}
		if syncingQuietFromApp || val == prev {
			return
		}
		if val.Minute() != 0 || val.Second() != 0 || val.Nanosecond() != 0 {
			quietEndSig.Set(time.Date(quietClockDate.Year(), quietClockDate.Month(), quietClockDate.Day(), val.Hour(), 0, 0, 0, quietClockDate.Location()))
			return
		}
		persistQuietHours(quietEnabled.Peek(), quietStartSig.Peek(), val)
	})
	// Keep local quiet-hours controls in sync if AppState quiet hours are updated externally (e.g. cache hydration).
	ui.Watch(sh.App.QuietHoursEnabled.Get, func(on, _ bool) {
		if syncingQuietFromApp || quietEnabled.Peek() == on {
			return
		}
		syncingQuietFromApp = true
		quietEnabled.Set(on)
		syncingQuietFromApp = false
	})
	ui.Watch(sh.App.QuietHoursStart.Get, func(h, _ int) {
		h = model.NormalizeQuietHour(h, model.DefaultQuietHoursStart)
		next := quietClockDate.Add(time.Duration(h) * time.Hour)
		if syncingQuietFromApp || quietStartSig.Peek().Hour() == h {
			return
		}
		syncingQuietFromApp = true
		quietStartSig.Set(next)
		syncingQuietFromApp = false
	})
	ui.Watch(sh.App.QuietHoursEnd.Get, func(h, _ int) {
		h = model.NormalizeQuietHour(h, model.DefaultQuietHoursEnd)
		next := quietClockDate.Add(time.Duration(h) * time.Hour)
		if syncingQuietFromApp || quietEndSig.Peek().Hour() == h {
			return
		}
		syncingQuietFromApp = true
		quietEndSig.Set(next)
		syncingQuietFromApp = false
	})
	// Persist AutoUpdate immediately when Switch changes (skip initial mount callback)
	autoUpdateInit := false
	autoUpdateReverting := false
	ui.Watch(autoUpdate.Get, func(on, prev bool) {
		if !autoUpdateInit {
			autoUpdateInit = true
			return
		}
		if autoUpdateReverting {
			autoUpdateReverting = false
			return
		}
		if on == prev {
			return
		}
		if err := sh.App.SetAutoUpdate(on); err != nil {
			errMsg.Set(trfPeek(sh, "inspector.save_failed", err.Error()))
			autoUpdateReverting = true
			autoUpdate.Set(prev)
			return
		}
		if sh.OnAutoUpdateSet != nil {
			sh.OnAutoUpdateSet(on)
		}
	})
	// Auto-dismiss transient shortcut success status notice after 3s.
	statusWatchInit := false
	ui.Watch(statusMsg.Get, func(msg, _ string) {
		if !statusWatchInit {
			statusWatchInit = true
			return
		}
		gen := statusMsgGen.Add(1)
		if old := statusTimerMu.Swap(nil); old != nil {
			old.Stop()
		}
		if msg == "" || shortcutStatusDismissDelay <= 0 {
			return
		}
		t := time.AfterFunc(shortcutStatusDismissDelay, func() {
			if tabClosed.Load() {
				return
			}
			sh.App.RunOnUI(func() {
				if !tabClosed.Load() && statusMsgGen.Load() == gen {
					statusMsg.Set("")
				}
			})
		})
		statusTimerMu.Store(t)
	})
	// Persist QuickChat Global Hotkey immediately when recorded, cleared, or reset.
	watchShortcutRecorder(
		qcShortcutSig,
		quickchat.DefaultShortcutForPlatform(platformName),
		func() string { return sh.App.GlobalShortcut.Peek() },
		platformName,
		sh.OnQuickChatShortcutChanged,
		sh.App.UpdateQuickChatShortcut,
		qcConflictMsg,
		errMsg,
		statusMsg,
	)

	// Persist Global Hotkey immediately when recorded, cleared, or reset (skip initial mount callback).
	watchShortcutRecorder(
		shortcutSig,
		quickchat.DefaultMainShortcut,
		func() string { return sh.App.QuickChatShortcut.Peek() },
		platformName,
		sh.OnShortcutChanged,
		sh.App.UpdateGlobalShortcut,
		mainConflictMsg,
		errMsg,
		statusMsg,
	)
	// Suspend/resume OS global hotkeys & recording-safe menu strictly around active recording
	// (registered after shortcut watchers so clearing a shortcut while recording updates OS state
	// before remaining hotkeys resume). Entering recording also clears transient green status notices
	// so the sectionHeader trailing slot shows only one mutually exclusive message.
	recorderPauseInit := false
	ui.Watch(activeRecorder.Get, func(cur, _ string) {
		if !recorderPauseInit {
			recorderPauseInit = true
			return
		}
		if cur != "" {
			statusMsg.Set("")
		}
		setTabShortcutsPaused(cur != "")
	})
	if ctx := ui.Current(); ctx != nil {
		winActiveInit := false
		ui.Watch(ctx.WindowActive().Get, func(active, _ bool) {
			if !winActiveInit {
				winActiveInit = true
				return
			}
			if !active && activeRecorder.Peek() != "" {
				activeRecorder.Set("")
			}
		})
	}

	ui.Column().Style(s.Width(s.Fill), s.Gap(24)).Children(func() {
		ui.Text(trFn(sh, "settings.tab.general")).Style(s.FontSize(20), s.FontWeight(s.Semibold), s.TextColor(s.Palette.Text))

		ui.Show(func() bool { return errMsg.Get() != "" }, func() {
			flatInlineNoticeSig(s.Palette.Danger, dangerSoftColor(), errMsg)
		})

		// Section 1: 外观 & 语言 (V3.2 Appearance + Language insetGroup)
		ui.Column().Style(s.Width(s.Fill)).Children(func() {
			sectionHeader(trFn(sh, "settings.general.sec_appearance"), nil)
			insetGroup(func() {
				insetRow(trFn(sh, "settings.general.sec_appearance"), "", false, func() {
					ui.Dynamic(func() {
						lang := activeUILang(sh)
						ui.Segmented(
							appearanceIdx,
							trLang(lang, "settings.general.appearance_auto"),
							trLang(lang, "settings.general.appearance_light"),
							trLang(lang, "settings.general.appearance_dark"),
						).Label(trLang(lang, "settings.general.sec_appearance"))
					})
				})
				insetGroupDivider()
				insetRow(trFn(sh, "lang.label"), "", false, func() {
					ui.Dynamic(func() {
						lang := activeUILang(sh)
						ui.SelectNamed(uiLangSig, languagePrefValues(), func(v string) string {
							return languagePrefLabel(lang, v)
						}).
							Label(trLang(lang, "lang.label")).
							Style(s.MinWidth(160), s.Height(30), s.Radius(7))
					})
				})
			})
		})

		// Section 2: 通知 (V2.5-A 本地安静时段)
		ui.Column().Style(s.Width(s.Fill)).Children(func() {
			sectionHeader(trFn(sh, "settings.general.sec_notifications"), nil)
			insetGroup(func() {
				insetRow(
					trFn(sh, "settings.general.qh_title"),
					trFn(sh, "settings.general.qh_sub"),
					false,
					func() {
						fairySwitch(quietEnabled, "").Label(trFn(sh, "settings.general.qh_title"))
					},
				)
				ui.Show(quietEnabled, func() {
					insetGroupDivider()
					insetRow(trFn(sh, "settings.general.qh_range_label"), "", false, func() {
						ui.Row().Style(s.Align(s.Center), s.Gap(8)).Children(func() {
							ui.TimeInput(quietStartSig).
								Label(trFn(sh, "settings.general.qh_start_a11y")).
								Style(s.Width(112), tnumAttr())
							ui.Text(trFn(sh, "settings.general.qh_to")).Style(s.FontSize(12.5), s.TextColor(s.Palette.TextMuted))
							ui.Show(func() bool {
								shVal := quietStartSig.Get().Hour()
								ehVal := quietEndSig.Get().Hour()
								return !isEnglishUI(sh) && model.QuietHoursCrossesMidnight(shVal, ehVal)
							}, func() {
								ui.Text(trFn(sh, "settings.general.qh_next_day")).Style(s.FontSize(12), s.TextColor(s.Palette.TextMuted))
							})
							ui.TimeInput(quietEndSig).
								Label(trFn(sh, "settings.general.qh_end_a11y")).
								Style(s.Width(112), tnumAttr())
							ui.Show(func() bool {
								shVal := quietStartSig.Get().Hour()
								ehVal := quietEndSig.Get().Hour()
								return isEnglishUI(sh) && model.QuietHoursCrossesMidnight(shVal, ehVal)
							}, func() {
								ui.Text(trFn(sh, "settings.general.qh_next_day")).Style(s.FontSize(12), s.TextColor(s.Palette.TextMuted))
							})
						})
					})
				})
			})
		})

		// Section 3: 快捷键 (V6.0 瞬时悬浮问 + 全局唤起 Fairy，支持删除置空与双语录制胶囊)
		ui.Column().Style(s.Width(s.Fill)).Children(func() {
			sectionHeader(trFn(sh, "settings.general.sec_shortcuts"), func() {
				ui.Show(func() bool { return activeRecorder.Get() != "" }, func() {
					ui.Text(trFn(sh, "shortcut.recording_hint")).Style(s.FontSize(11.5), s.TextColor(s.Palette.TextMuted))
				})
				ui.Show(func() bool { return activeRecorder.Get() == "" && statusMsg.Get() != "" }, func() {
					ui.Text(statusMsg).Style(s.FontSize(11.5), s.FontWeight(s.Medium), s.TextColor(emeraldBadgeTextColor()))
				})
			})
			insetGroup(func() {
				renderShortcutSettingRow(shortcutSettingRowOpts{
					sh:              sh,
					id:              "quickchat",
					titleKey:        "settings.general.sc_quickchat_title",
					subKey:          "settings.general.sc_quickchat_sub",
					sig:             qcShortcutSig,
					defaultShortcut: defaultQCShortcut,
					defaultAcc:      quickchat.DefaultShortcutForPlatform(platformName),
					platformName:    platformName,
					activeRecorder:  activeRecorder,
				})
				ui.Show(func() bool { return qcConflictMsg.Get() != "" }, func() {
					ui.Box().Style(s.Width(s.Fill), s.Padding(0, 16, 10, 16)).Children(func() {
						flatInlineNoticeSig(reauthBadgeTextColor(), reauthBadgeBgColor(), qcConflictMsg)
					})
				})
				insetGroupDivider()
				renderShortcutSettingRow(shortcutSettingRowOpts{
					sh:              sh,
					id:              "global",
					titleKey:        "settings.general.sc_main_title",
					sig:             shortcutSig,
					defaultShortcut: defaultShortcut,
					defaultAcc:      quickchat.DefaultMainShortcut,
					platformName:    platformName,
					activeRecorder:  activeRecorder,
				})
				ui.Show(func() bool { return mainConflictMsg.Get() != "" }, func() {
					ui.Box().Style(s.Width(s.Fill), s.Padding(0, 16, 10, 16)).Children(func() {
						flatInlineNoticeSig(reauthBadgeTextColor(), reauthBadgeBgColor(), mainConflictMsg)
					})
				})
			})
		})

		// Section 4: 关于与更新 (V2.5-C 方案 A+ 内嵌更新卡片)
		renderAboutAndUpdatesSection(sh, autoUpdate)

		// Subtle bottom row: 导出诊断日志 (V2.5-C 本地脱敏诊断轨迹，仅用户主动导出)
		ui.Column().Style(s.Width(s.Fill)).Children(func() {
			insetGroup(func() {
				insetRow(
					trFn(sh, "settings.diag.save_title"),
					trFn(sh, "settings.general.diag_sub"),
					false,
					func() {
						ui.ButtonBase().
							Label(func() string {
								if diagExportBusy.Get() {
									return trLive(sh, "settings.general.exporting")
								}
								return trLive(sh, "settings.general.export_btn")
							}).
							Disabled(diagExportBusy).
							Style(
								s.MinHeight(28),
								s.Padding(5, 12),
								s.Radius(7),
								s.Align(s.Center),
								s.Justify(s.Center),
								s.Background(elevatedSurfaceColor()),
								s.BorderWidth(0.5),
								s.BorderColor(btnBorderColor()),
								elevation1Shadow(),
								s.Hover(s.Background(hoverSurfaceColor())),
								pressScaleAttr(),
								s.Disabled(s.Opacity(0.45)),
								ui.Animate(&ui.Transition{Colors: true, Opacity: true, Pose: true, Animation: animPress120}),
							).
							OnClick(handleExportDiagnostics).
							Children(func() {
								ui.Text(func() string {
									if diagExportBusy.Get() {
										return trLive(sh, "settings.general.exporting")
									}
									return trLive(sh, "settings.general.export_btn")
								}).Style(s.FontSize(12.5), s.FontWeight(s.Medium), s.TextColor(s.Palette.Text))
							})
					},
				)
				ui.Show(func() bool { return diagStatusMsg.Get() != "" }, func() {
					ui.Box().Style(s.Width(s.Fill), s.Padding(0, 16, 12, 16)).Children(func() {
						flatInlineNoticeSig(emeraldBadgeTextColor(), emeraldBadgeBgColor(), diagStatusMsg)
					})
				})
			})
		})
	})
}

func watchShortcutRecorder(
	sig *ui.Signal[ui.KeyShortcut],
	_ string,
	otherAccFn func() string,
	platformName string,
	onRegister func(acc string) error,
	onPersist func(acc string) error,
	conflictMsg *ui.Signal[string],
	errMsg *ui.Signal[string],
	statusMsg *ui.Signal[string],
) {
	initDone := false
	reverting := false
	ui.Watch(sig.Get, func(ks, prev ui.KeyShortcut) {
		if !initDone {
			initDone = true
			return
		}
		if reverting {
			reverting = false
			return
		}
		if ks == prev {
			return
		}
		acc := strings.TrimSpace(ks.Accelerator())
		errMsg.Set("")
		statusMsg.Set("")
		conflictMsg.Set("")
		if acc != "" {
			if menuLabel, blocked := appMenuShortcutName(acc, platformName); blocked {
				conflictMsg.Set(formatAppMenuConflictNotice(menuLabel))
				reverting = true
				sig.Set(prev)
				return
			}
			if otherAccFn != nil && quickchat.ShortcutsConflict(acc, otherAccFn(), platformName) {
				conflictMsg.Set(tUI("shortcut.conflict_notice"))
				reverting = true
				sig.Set(prev)
				return
			}
		}
		if onRegister != nil {
			if err := onRegister(acc); err != nil {
				conflictMsg.Set(tUI("shortcut.conflict_notice"))
				reverting = true
				sig.Set(prev)
				return
			}
		}
		if onPersist != nil {
			if err := onPersist(acc); err != nil {
				prevAcc := strings.TrimSpace(prev.Accelerator())
				if onRegister != nil {
					if rbErr := onRegister(prevAcc); rbErr != nil {
						log.Printf("desktop: rollback OS shortcut to %q failed after persist error: %v", prevAcc, rbErr)
					}
				}
				errMsg.Set(tUIf("inspector.save_failed", err.Error()))
				reverting = true
				sig.Set(prev)
				return
			}
		}
		if acc == "" {
			statusMsg.Set(tUI("shortcut.cleared_notice"))
			return
		}
		statusMsg.Set(tUI("shortcut.updated_notice"))
	})
}

func updateRowSubtitle(snap UpdateSnapshot, autoOn bool) string {
	switch snap.Status {
	case UpdateStatusChecking:
		return tUI("updater.checking")
	case UpdateStatusUpToDate:
		return tUI("updater.up_to_date")
	case UpdateStatusUnconfigured:
		return tUI("updater.unconfigured")
	case UpdateStatusAvailable:
		if snap.AvailableVersion != "" {
			return tUIf("updater.available_ver", snap.AvailableVersion)
		}
		return tUI("updater.available")
	case UpdateStatusMandatoryRequired:
		return tUI("updater.mandatory_subtitle")
	case UpdateStatusDownloading:
		return tUIf("updater.downloading_pct", snap.DownloadPercent)
	case UpdateStatusVerifying:
		return tUI("updater.verifying")
	case UpdateStatusReadyToRelaunch:
		return tUI("updater.ready_to_relaunch")
	case UpdateStatusVerifyFailed:
		return tUI("updater.verify_failed")
	case UpdateStatusFallbackFolderOpened:
		return tUI("settings.updates.fallback_sub")
	case UpdateStatusCheckFailed:
		if snap.Message == msgUpdateSyncDefer || snap.Message == trLang(model.LangEn, "updater.sync_defer") {
			return tUI("updater.sync_defer")
		}
		return tUI("updater.check_failed")
	case UpdateStatusError:
		return tUI("updater.download_failed")
	default:
		if autoOn {
			return tUI("settings.updates.auto_on")
		}
		return tUI("settings.updates.auto_off")
	}
}

func shouldShowEmbeddedUpdateCard(st UpdateStatus) bool {
	switch st {
	case UpdateStatusUnconfigured,
		UpdateStatusAvailable,
		UpdateStatusMandatoryRequired,
		UpdateStatusDownloading,
		UpdateStatusVerifying,
		UpdateStatusReadyToRelaunch,
		UpdateStatusVerifyFailed,
		UpdateStatusFallbackFolderOpened,
		UpdateStatusCheckFailed,
		UpdateStatusError:
		return true
	default:
		return false
	}
}

func renderAboutAndUpdatesSection(sh *ShellUI, autoUpdate *ui.Signal[bool]) {
	getSnap := func() UpdateSnapshot {
		if sh.Updater == nil {
			return UpdateSnapshot{Status: UpdateStatusIdle}
		}
		return sh.Updater.State.Get()
	}
	checkBusyMemo := ui.NewMemo(func() bool {
		st := getSnap().Status
		return st == UpdateStatusChecking || st == UpdateStatusDownloading || st == UpdateStatusVerifying
	})
	triggerManualCheck := func() {
		if sh.OnCheckUpdates != nil {
			sh.OnCheckUpdates()
			return
		}
		if sh.Updater != nil {
			sh.Updater.CheckNow(true)
		}
	}

	ui.Column().Style(s.Width(s.Fill)).Children(func() {
		sectionHeader(trFn(sh, "settings.updates.sec_title"), nil)
		insetGroup(func() {
			// Primary row: 40px Obsidian Clover brand mark + Fairy <version> + subtitle | 检查更新 + 自动检查更新 Switch
			ui.Row().Style(
				s.Width(s.Fill),
				s.Padding(13, 16),
				s.Align(s.Center),
				s.Justify(s.SpaceBetween),
				s.Gap(16),
			).Children(func() {
				ui.Row().Style(s.Grow(1), s.MinWidth(0), s.Align(s.Center), s.Gap(12)).Children(func() {
					renderObsidianCloverMark(40, sh)
					ui.Column().Style(s.Grow(1), s.MinWidth(0), s.Gap(2)).Children(func() {
						ui.Text("Fairy "+buildinfo.DisplayVersion()).Style(
							s.FontSize(13.5),
							s.FontWeight(s.Semibold),
							s.TextColor(s.Palette.Text),
						)
						ui.Text(func() string {
							_ = activeUILang(sh)
							return updateRowSubtitle(getSnap(), autoUpdate.Get())
						}).Style(
							s.FontSize(12),
							s.TextColor(s.Palette.TextMuted),
							tnumAttr(),
						)
					})
				})
				ui.Row().Style(s.Align(s.Center), s.Gap(12), s.NoShrink(true)).Children(func() {
					ui.ButtonBase().
						Label(trFn(sh, "settings.updates.check_btn")).
						Disabled(checkBusyMemo).
						Style(
							s.MinHeight(28),
							s.Padding(5, 12),
							s.Radius(7),
							s.Align(s.Center),
							s.Justify(s.Center),
							s.Background(elevatedSurfaceColor()),
							s.BorderWidth(0.5),
							s.BorderColor(btnBorderColor()),
							elevation1Shadow(),
							s.Hover(s.Background(hoverSurfaceColor())),
							pressScaleAttr(),
							s.Disabled(s.Opacity(0.45)),
							ui.Animate(&ui.Transition{Colors: true, Opacity: true, Pose: true, Animation: animPress120}),
						).
						OnClick(triggerManualCheck).
						Children(func() {
							ui.Text(func() string {
								if getSnap().Status == UpdateStatusChecking {
									return trLive(sh, "settings.updates.checking_btn")
								}
								return trLive(sh, "settings.updates.check_btn")
							}).Style(s.FontSize(12.5), s.FontWeight(s.Medium), s.TextColor(s.Palette.Text))
						})
					ui.Row().Style(s.Align(s.Center), s.Gap(6)).Children(func() {
						ui.Text(trFn(sh, "settings.updates.auto_label")).Style(s.FontSize(12), s.TextColor(s.Palette.TextMuted))
						fairySwitch(autoUpdate, "").Label(trFn(sh, "settings.updates.auto_a11y"))
					})
				})
			})

			// Non-intrusive embedded update card (V5.2)
			ui.Show(func() bool { return shouldShowEmbeddedUpdateCard(getSnap().Status) }, func() {
				insetGroupDivider()
				ui.Box().Label(trFn(sh, "settings.updates.card_a11y")).Style(
					s.Width(s.Fill),
					s.Padding(14, 16),
				).Children(func() {
					ui.Dynamic(func() {
						_ = activeUILang(sh)
						snap := getSnap()
						switch snap.Status {
						case UpdateStatusUnconfigured:
							// Owner + UI&UX requirement: gentle neutral inline notice, zero red box, zero technical terms.
							flatInlineNotice(s.Palette.TextMuted, subtleFillColor(), tr(sh, "updater.unconfigured"))

						case UpdateStatusCheckFailed:
							msg := localizeUpdateSnapshotMessage(sh, snap)
							ui.Column().Style(s.Width(s.Fill), s.Gap(10)).Children(func() {
								flatInlineNotice(reauthBadgeTextColor(), reauthBadgeBgColor(), msg)
								ui.Row().Style(s.Align(s.Center), s.Gap(8)).Children(func() {
									ghostActionBtn(sh, tr(sh, "common.retry"), triggerManualCheck)
								})
							})

						case UpdateStatusError:
							msg := localizeUpdateSnapshotMessage(sh, snap)
							ui.Column().Style(s.Width(s.Fill), s.Gap(10)).Children(func() {
								flatInlineNotice(reauthBadgeTextColor(), reauthBadgeBgColor(), msg)
								ui.Row().Style(s.Align(s.Center), s.Gap(8)).Children(func() {
									ghostActionBtn(sh, tr(sh, "common.retry"), func() {
										if sh.Updater != nil {
											if snap.AvailableVersion != "" {
												sh.Updater.StartUpdate()
											} else {
												sh.Updater.CheckNow(true)
											}
										}
									})
								})
							})

						case UpdateStatusVerifyFailed:
							ui.Column().Style(s.Width(s.Fill), s.Gap(10)).Children(func() {
								flatInlineNotice(reauthBadgeTextColor(), reauthBadgeBgColor(), tr(sh, "updater.verify_failed"))
								ui.Row().Style(s.Align(s.Center), s.Gap(8)).Children(func() {
									ghostActionBtn(sh, tr(sh, "common.retry"), func() {
										if sh.Updater != nil {
											if snap.AvailableVersion != "" {
												sh.Updater.StartUpdate()
											} else {
												sh.Updater.CheckNow(true)
											}
										}
									})
								})
							})

						case UpdateStatusAvailable, UpdateStatusMandatoryRequired:
							ui.Column().Style(s.Width(s.Fill), s.Gap(10)).Children(func() {
								ui.Row().Style(s.Width(s.Fill), s.Align(s.Center), s.Justify(s.SpaceBetween), s.Gap(8)).Children(func() {
									ui.Row().Style(s.Align(s.Center), s.Gap(8)).Children(func() {
										ui.Text(trf(sh, "updater.available_ver", snap.AvailableVersion)).Style(
											s.FontSize(13.5),
											s.FontWeight(s.Semibold),
											s.TextColor(s.Palette.Text),
										)
										if snap.Mandatory {
											statusPill(tr(sh, "settings.updates.mandatory_pill"), reauthBadgeTextColor(), reauthBadgeBgColor())
										}
									})
									if snap.ReleasedAt != "" {
										ui.Text(snap.ReleasedAt).Style(s.FontSize(12), s.TextColor(textTertiaryColor()), tnumAttr())
									}
								})
								if snap.Mandatory {
									ui.Text(tr(sh, "updater.mandatory_subtitle")).Style(
										s.FontSize(12.5),
										s.TextColor(reauthBadgeTextColor()),
									)
								}
								if len(snap.ReleaseNotes) > 0 {
									ui.Column().Style(s.Width(s.Fill), s.Gap(4)).Children(func() {
										maxNotes := len(snap.ReleaseNotes)
										if maxNotes > 4 {
											maxNotes = 4
										}
										for i := 0; i < maxNotes; i++ {
											ui.Text("• "+snap.ReleaseNotes[i]).Style(
												s.FontSize(12.5),
												s.TextColor(s.Palette.TextMuted),
											)
										}
									})
								}
								ui.Row().Style(s.Align(s.Center), s.Gap(10)).Children(func() {
									primaryActionBtn(sh, tr(sh, "settings.updates.update_now"), nil, func() {
										if sh.Updater != nil {
											sh.Updater.StartUpdate()
										}
									})
									if !snap.Mandatory {
										ghostActionBtn(sh, tr(sh, "settings.updates.remind_later"), func() {
											if sh.Updater != nil {
												sh.Updater.RemindLater()
											}
										})
										textLinkBtn(tr(sh, "settings.updates.skip_version"), s.Palette.TextMuted, func() {
											if sh.Updater != nil {
												sh.Updater.SkipAvailableVersion()
											}
										})
									}
								})
							})

						case UpdateStatusDownloading, UpdateStatusVerifying:
							pct := float32(snap.DownloadPercent)
							if pct < 0 {
								pct = 0
							}
							if pct > 100 {
								pct = 100
							}
							label := localizeUpdateSnapshotMessage(sh, snap)
							if snap.Status == UpdateStatusVerifying {
								pct = 100
							}
							ui.Column().Style(s.Width(s.Fill), s.Gap(8)).Children(func() {
								ui.Text(label).Style(
									s.FontSize(12.5),
									s.FontWeight(s.Medium),
									s.TextColor(s.Palette.Text),
									tnumAttr(),
								)
								ui.Box().Style(
									s.Width(s.Fill),
									s.Height(3),
									s.Radius(99),
									s.Background(subtleFillColor()),
									s.Overflow(s.Clip),
								).Children(func() {
									if pct > 0 {
										ui.Box().Style(
											s.Width(s.Percent(pct)),
											s.Height(s.Fill),
											s.Radius(99),
											s.Background(s.Palette.Accent),
										)
									}
								})
							})

						case UpdateStatusReadyToRelaunch:
							title := tr(sh, "updater.ready_to_relaunch")
							if snap.AvailableVersion != "" {
								title = trf(sh, "settings.updates.ready_ver", snap.AvailableVersion)
							}
							ui.Column().Style(s.Width(s.Fill), s.Gap(10)).Children(func() {
								flatInlineNotice(emeraldBadgeTextColor(), emeraldBadgeBgColor(), title)
								ui.Row().Style(s.Align(s.Center), s.Gap(10)).Children(func() {
									primaryActionBtn(sh, tr(sh, "settings.updates.relaunch_now"), nil, func() {
										if sh.Updater != nil {
											sh.Updater.RelaunchNow()
										}
									})
									if !snap.Mandatory {
										ghostActionBtn(sh, tr(sh, "settings.updates.relaunch_later"), func() {
											if sh.Updater != nil {
												sh.Updater.RemindLater()
											}
										})
									}
								})
							})

						case UpdateStatusFallbackFolderOpened:
							ui.Column().Style(s.Width(s.Fill), s.Gap(10)).Children(func() {
								flatInlineNotice(reauthBadgeTextColor(), reauthBadgeBgColor(), tr(sh, "updater.fallback_readonly"))
								ui.Row().Style(s.Align(s.Center), s.Gap(8)).Children(func() {
									ghostActionBtn(sh, tr(sh, "settings.updates.open_folder"), func() {
										if sh.Updater != nil {
											sh.Updater.RevealFallbackInstaller()
										}
									})
								})
							})
						}
					})
				})
			})
		})
	})
}

func renderGlobalMemoryTab(sh *ShellUI) {
	renderMemoryPanel(sh, protocol.MemoryScopeGlobal, nil, sh.App.GlobalMemory, false, "")
}

func renderPersonalUsageTab(sh *ShellUI) {
	periodIdx := ui.NewSignal(1) // 0=今日, 1=本月, 2=累计

	ui.Column().Style(s.Width(s.Fill), s.Gap(24)).Children(func() {
		ui.Row().Style(s.Width(s.Fill), s.Align(s.Center), s.Justify(s.SpaceBetween)).Children(func() {
			ui.Text(trFn(sh, "settings.tab.usage")).Style(s.FontSize(20), s.FontWeight(s.Semibold), s.TextColor(s.Palette.Text))
			renderIconButton(sh, trFn(sh, "settings.usage.refresh_a11y"), trFn(sh, "settings.usage.refresh_a11y"), "arrow.clockwise", svgRefresh, 14, false, func() {
				go func() { _ = sh.App.LoadMyUsage(context.Background()) }()
			})
		})

		ui.Dynamic(func() {
			_ = activeUILang(sh)
			usage := sh.App.MyUsage.Get()
			bots := sh.App.Bots.Get()
			curPeriod := periodIdx.Get()
			if usage == nil {
				insetGroup(func() {
					ui.Row().Style(
						s.Width(s.Fill),
						s.Padding(28, 16),
						s.Align(s.Center),
						s.Justify(s.Center),
						s.Gap(12),
					).Children(func() {
						ui.Text(tr(sh, "settings.usage.empty")).Style(s.FontSize(13), s.TextColor(s.Palette.TextMuted))
						ghostActionBtn(sh, tr(sh, "settings.usage.load_btn"), func() {
							go func() { _ = sh.App.LoadMyUsage(context.Background()) }()
						})
					})
				})
				return
			}

			// Section 1: Pure USD 3-Column Overview inside Inset Group (ZERO CNY, ZERO technical terms)
			ui.Column().Style(s.Width(s.Fill)).Children(func() {
				sectionHeader(tr(sh, "settings.usage.cost_overview"), nil)
				renderInsetCostSelector([]metricCellData{
					{
						Label:    tr(sh, "settings.usage.today"),
						Value:    formatUSDMicros(usage.Today.Total.CostUSDMicros),
						Selected: curPeriod == 0,
						OnClick:  func() { periodIdx.Set(0) },
					},
					{
						Label:    tr(sh, "settings.usage.this_month"),
						Value:    formatUSDMicros(usage.ThisMonth.Total.CostUSDMicros),
						Selected: curPeriod == 1,
						OnClick:  func() { periodIdx.Set(1) },
					},
					{
						Label:    tr(sh, "settings.usage.all_time"),
						Value:    formatUSDMicros(usage.AllTime.Total.CostUSDMicros),
						Selected: curPeriod == 2,
						OnClick:  func() { periodIdx.Set(2) },
					},
				})
			})

			var active protocol.UsagePeriodSummary
			switch curPeriod {
			case 0:
				active = usage.Today
			case 2:
				active = usage.AllTime
			default:
				active = usage.ThisMonth
			}

			// Section 2: Per-bot pure USD distribution inside Inset Group
			ui.Column().Style(s.Width(s.Fill)).Children(func() {
				sectionHeader(tr(sh, "settings.usage.by_bot"), nil)
				insetGroup(func() {
					if len(active.ByBot) == 0 {
						ui.Row().Style(s.Width(s.Fill), s.Padding(28, 16), s.Justify(s.Center)).Children(func() {
							ui.Text(tr(sh, "settings.usage.empty")).Style(s.FontSize(12.5), s.TextColor(textTertiaryColor()))
						})
						return
					}
					renderInsetUsageBotRows(active.ByBot, bots)
				})
			})
		})
	})
}

type metricCellData struct {
	Label    string
	Value    string
	Sub      string
	Selected bool
	OnClick  func()
}

func renderInsetCostSelector(cells []metricCellData) {
	insetGroup(func() {
		ui.Row().Style(s.Width(s.Fill), s.Padding(6), s.Gap(4)).Children(func() {
			for _, item := range cells {
				cell := item
				btn := ui.ButtonBase().
					Label(cell.Label).
					Style(
						s.Grow(1),
						s.MinWidth(0),
						s.Padding(14, 16),
						s.Radius(9),
						s.Background(s.Transparent),
						s.Align(s.Start),
						s.Justify(s.Start),
						s.Hover(s.Background(insetRowHoverColor())),
						ui.Animate(&ui.Transition{Colors: true, Shadow: true, Animation: animPress120}),
					)
				if cell.Selected {
					btn.Style(insetSelectedStyle(), s.Hover(s.Background(insetSelectedBgColor())))
				}
				if cell.OnClick != nil {
					btn.OnClick(cell.OnClick)
				}
				btn.Children(func() {
					ui.Column().Style(s.Width(s.Fill), s.Gap(4), s.Align(s.Start)).Children(func() {
						ui.Text(cell.Label).Style(s.FontSize(12), s.TextColor(s.Palette.TextMuted))
						ui.Text(cell.Value).Style(s.FontSize(22), s.FontWeight(s.Semibold), s.TextColor(s.Palette.Text), tnumAttr())
						if cell.Sub != "" {
							ui.Text(cell.Sub).Style(s.FontSize(11.5), s.TextColor(textTertiaryColor()), tnumAttr())
						}
					})
				})
			}
		})
	})
}

func renderProportionBarRow(label string, pct float32, barColor s.Color, val string, sub string) {
	if pct < 0 {
		pct = 0
	}
	if pct > 100 {
		pct = 100
	}
	ui.Row().Style(s.Width(s.Fill), s.Align(s.Center), s.Gap(12)).Children(func() {
		ui.Text(label).Style(s.Width(84), s.FontSize(12.5), s.TextColor(s.Palette.TextMuted), s.NoShrink(true))
		ui.Box().Style(
			s.Grow(1),
			s.Height(6),
			s.Radius(99),
			s.Background(subtleFillColor()),
			s.Overflow(s.Clip),
		).Children(func() {
			if pct > 0 {
				ui.Box().Style(
					s.Width(s.Percent(pct)),
					s.Height(s.Fill),
					s.Radius(99),
					s.Background(barColor),
				)
			}
		})
		ui.Text(val).Style(
			s.Width(76),
			s.FontSize(12.5),
			s.FontWeight(s.Medium),
			s.TextAlign(s.End),
			s.TextColor(s.Palette.Text),
			tnumAttr(),
			s.NoShrink(true),
		)
		if sub != "" {
			ui.Text(sub).Style(
				s.Width(72),
				s.FontSize(12),
				s.TextAlign(s.End),
				s.TextColor(s.Palette.TextMuted),
				tnumAttr(),
				s.NoShrink(true),
			)
		}
	})
}

func renderInsetUsageBotRows(rows []protocol.BotUsageSummary, bots []protocol.BotDTO) {
	var totalMicros int64
	for _, r := range rows {
		totalMicros += r.Summary.CostUSDMicros
	}

	botsByID := make(map[string]protocol.BotDTO, len(bots))
	for _, b := range bots {
		botsByID[b.ID] = b
	}

	for idx, r := range rows {
		if idx > 0 {
			insetGroupDivider()
		}
		iconID := protocol.DefaultBotAvatarIcon
		colorID := protocol.DefaultBotAvatarColor
		if r.BotID != nil && *r.BotID != "" {
			if found, ok := botsByID[*r.BotID]; ok {
				iconID = protocol.NormalizeBotAvatarIcon(found.AvatarIcon)
				colorID = protocol.NormalizeBotAvatarColor(found.AvatarColor)
			}
		}

		pctText := ""
		if totalMicros > 0 {
			pct := float64(r.Summary.CostUSDMicros) * 100.0 / float64(totalMicros)
			pctText = fmt.Sprintf("%.0f%%", pct)
		}

		ui.Row().Style(
			s.Width(s.Fill),
			s.Padding(13, 16),
			s.Align(s.Center),
			s.Justify(s.SpaceBetween),
			s.Gap(12),
			s.Hover(s.Background(insetRowHoverColor())),
			ui.Animate(&ui.Transition{Colors: true, Animation: animPress120}),
		).Children(func() {
			ui.Row().Style(s.Align(s.Center), s.Gap(10), s.Grow(1), s.MinWidth(0)).Children(func() {
				renderBotAvatar(iconID, colorID, 22, 20)
				ui.Text(r.BotName).Style(s.FontSize(13.5), s.FontWeight(s.Medium), s.TextColor(s.Palette.Text), s.SingleLine(true))
			})
			ui.Row().Style(s.Align(s.Center), s.Gap(10), s.NoShrink(true)).Children(func() {
				if pctText != "" {
					ui.Text(pctText).Style(s.FontSize(12), s.TextColor(textTertiaryColor()), tnumAttr())
				}
				ui.Text(formatUSDMicros(r.Summary.CostUSDMicros)).Style(
					s.FontSize(13.5),
					s.FontWeight(s.Medium),
					s.TextColor(s.Palette.Text),
					tnumAttr(),
				)
			})
		})
	}
}
