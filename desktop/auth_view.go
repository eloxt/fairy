package main

import (
	"context"
	"strings"

	s "github.com/egoist/mygo/style"
	"github.com/egoist/mygo/ui"

	"github.com/eloxt/fairy/desktop/model"
	"github.com/eloxt/fairy/shared/protocol"
)

const (
	authViewLogin    = "login"
	authViewRegister = "register"
	authViewReset    = "reset"
)

func renderAuthGateView(sh *ShellUI) {
	ui.Dynamic(func() {
		gate := sh.App.Gate.Get()
		switch gate {
		case model.GatePending:
			renderPendingGateView(sh)
		case model.GateDisabled, model.GateRejected:
			renderBlockedGateView(sh, gate)
		default:
			renderLoginRegisterView(sh)
		}
	})
}

// renderAuthCanvas renders the V4.7 zero-card, zero-border, zero-shadow pure flat canvas
// with a macOS draggable titlebar safe area and a centered comfortable form column.
func renderAuthCanvas(sh *ShellUI, colWidth float32, content func()) {
	isMac := sh.IsMacOS()
	ui.Box().Style(
		s.Width(s.Fill),
		s.Height(s.Fill),
		s.Background(canvasSurfaceColor()),
	).Children(func() {
		if isMac {
			ui.Box().Style(
				s.Position(s.Absolute),
				s.Top(0), s.Left(0), s.Right(0),
				s.Height(52),
			).DragWindow()
		}

		ui.Column().Style(
			s.Width(s.Fill),
			s.Height(s.Fill),
			s.Align(s.Center),
			s.Justify(s.Center),
			s.Padding(24, 24, 44, 24),
		).Children(func() {
			ui.Column().Style(
				s.Width(colWidth),
				s.MaxWidth(s.Fill),
			).Children(content)
		})
	})
}

func authInputStyle() s.Attr {
	return s.Of(
		s.Width(s.Fill),
		s.Height(40),
		s.Radius(10),
		s.Padding(0, 13),
		s.FontSize(13.5),
		s.Background(elevatedSurfaceColor()),
		s.BorderWidth(1),
		s.BorderColor(s.LightDark(s.Hex("#DCDFE6"), s.Hex("#363642"))),
	)
}

func authBrandPrimaryBtn[V ui.StringValue](label V, disabled any, onClick func()) ui.Element {
	btn := ui.ButtonBase().
		Label(label).
		Style(
			s.Width(s.Fill),
			s.Height(40),
			s.Radius(10),
			s.Align(s.Center),
			s.Justify(s.Center),
			s.Background(botIconColorForID(protocol.DefaultBotAvatarColor)),
			s.Hover(s.Opacity(0.90)),
			s.Pressed(s.Scale(0.985)),
			s.Disabled(s.Opacity(0.42)),
			ui.Animate(&ui.Transition{Colors: true, Opacity: true, Pose: true, Animation: animPress120}),
		).
		OnClick(onClick)
	switch d := disabled.(type) {
	case *ui.Signal[bool]:
		if d != nil {
			btn.Disabled(d)
		}
	case *ui.Memo[bool]:
		if d != nil {
			btn.Disabled(d)
		}
	case func() bool:
		if d != nil {
			btn.Disabled(d)
		}
	}
	return btn.Children(func() {
		ui.Text(label).Style(s.FontSize(14), s.FontWeight(s.Semibold), s.TextColor(s.Hex("#FFFFFF")))
	})
}

func renderFairySparkMark(size float32) {
	ui.Icon(botAvatarSVG(protocol.DefaultBotAvatarIcon)).Style(
		s.Size(size),
		s.NoShrink(true),
		s.TextColor(botIconColorForID(protocol.DefaultBotAvatarColor)),
	)
}

func renderAuthBackLink(onClick func()) {
	ui.ButtonBase().
		Label("返回登录").
		Style(
			s.AlignSelf(s.Start),
			s.Padding(2, 0),
			s.MarginBottom(14),
			s.Radius(5),
			s.Hover(s.Opacity(0.75)),
			ui.Animate(&ui.Transition{Opacity: true, Animation: animPress120}),
		).
		OnClick(onClick).
		Children(func() {
			ui.Text("← 返回登录").Style(s.FontSize(12.5), s.FontWeight(s.Medium), s.TextColor(s.Palette.TextMuted))
		})
}

func renderAuthErrorNotice(sh *ShellUI) {
	ui.Row().Style(
		s.Width(s.Fill),
		s.Padding(9, 12),
		s.Radius(8),
		s.Background(dangerSoftColor()),
	).Children(func() {
		ui.Text(func() string { return friendlyAuthError(sh.App.AuthError.Get()) }).Style(
			s.FontSize(12.5),
			s.TextColor(s.Palette.Danger),
			s.LineHeight(1.45),
		)
	})
}

func renderLoginRegisterView(sh *ShellUI) {
	ctx := ui.Current()
	subView := ui.NewSignal(authViewLogin) // "login" | "register" | "reset"
	email := ui.NewSignal("")
	password := ui.NewSignal("")
	showLoginPwd := ui.NewSignal(false)
	nickname := ui.NewSignal("")
	regPassword := ui.NewSignal("")
	regConfirmPassword := ui.NewSignal("")
	resetCode := ui.NewSignal("")
	newPassword := ui.NewSignal("")
	confirmNewPassword := ui.NewSignal("")
	busy := ui.NewSignal(false)
	var loginEmailEl ui.Element

	// Auto-focus email field on initial login view mount.
	if ctx != nil {
		ctx.Post(func() {
			if loginEmailEl.Valid() {
				loginEmailEl.Focus()
			}
		})
	}

	var authViewGen uint64
	var authCancel context.CancelFunc
	ui.OnCleanup(func() {
		authViewGen++
		if authCancel != nil {
			authCancel()
			authCancel = nil
		}
	})
	switchSubView := func(next string) {
		authViewGen++
		if authCancel != nil {
			authCancel()
			authCancel = nil
		}
		busy.Set(false)
		sh.App.AuthError.Set("")
		if next != authViewLogin {
			sh.App.AuthInfo.Set("")
		}
		password.Set("")
		showLoginPwd.Set(false)
		regPassword.Set("")
		regConfirmPassword.Set("")
		resetCode.Set("")
		newPassword.Set("")
		confirmNewPassword.Set("")
		subView.Set(next)
		if next == authViewLogin && ctx != nil {
			ctx.Post(func() {
				if loginEmailEl.Valid() {
					loginEmailEl.Focus()
				}
			})
		}
	}

	loginDisabled := ui.NewMemo(func() bool {
		return busy.Get() || strings.TrimSpace(email.Get()) == "" || password.Get() == ""
	})
	registerDisabled := ui.NewMemo(func() bool {
		return busy.Get() ||
			strings.TrimSpace(nickname.Get()) == "" ||
			strings.TrimSpace(email.Get()) == "" ||
			regPassword.Get() == "" ||
			regConfirmPassword.Get() == ""
	})
	resetDisabled := ui.NewMemo(func() bool {
		return busy.Get() ||
			strings.TrimSpace(email.Get()) == "" ||
			strings.TrimSpace(resetCode.Get()) == "" ||
			newPassword.Get() == "" ||
			confirmNewPassword.Get() == ""
	})

	submitLogin := func() {
		if busy.Peek() {
			return
		}
		em := strings.TrimSpace(email.Peek())
		pw := password.Peek()
		if em == "" || pw == "" {
			sh.App.AuthError.Set("请输入邮箱和密码")
			return
		}
		authViewGen++
		gen := authViewGen
		if authCancel != nil {
			authCancel()
		}
		reqCtx, cancel := context.WithCancel(context.Background())
		authCancel = cancel
		busy.Set(true)
		go func() {
			defer cancel()
			defer sh.App.RunOnUI(func() {
				if authViewGen == gen {
					authCancel = nil
					busy.Set(false)
				}
			})
			_ = sh.App.Login(reqCtx, em, pw)
		}()
	}

	submitRegister := func() {
		if busy.Peek() {
			return
		}
		nick := strings.TrimSpace(nickname.Peek())
		em := strings.TrimSpace(email.Peek())
		pw := regPassword.Peek()
		cpw := regConfirmPassword.Peek()
		if nick == "" {
			sh.App.AuthError.Set("请输入昵称")
			return
		}
		if em == "" {
			sh.App.AuthError.Set("请输入邮箱")
			return
		}
		if len(pw) < 8 {
			sh.App.AuthError.Set("密码长度至少 8 位")
			return
		}
		if len(pw) > 128 {
			sh.App.AuthError.Set("密码长度不能超过 128 位")
			return
		}
		if pw != cpw {
			sh.App.AuthError.Set("两次输入的密码不一致")
			return
		}
		sh.App.AuthError.Set("")
		authViewGen++
		gen := authViewGen
		if authCancel != nil {
			authCancel()
		}
		reqCtx, cancel := context.WithCancel(context.Background())
		authCancel = cancel
		busy.Set(true)
		req := protocol.RegisterRequest{
			Email:    em,
			Password: pw,
			Nickname: nick,
		}
		go func() {
			defer cancel()
			defer sh.App.RunOnUI(func() {
				if authViewGen == gen {
					authCancel = nil
					busy.Set(false)
				}
			})
			_, _ = sh.App.Register(reqCtx, req)
		}()
	}

	submitReset := func() {
		if busy.Peek() {
			return
		}
		em := strings.TrimSpace(email.Peek())
		code := strings.TrimSpace(resetCode.Peek())
		npw := newPassword.Peek()
		cnpw := confirmNewPassword.Peek()
		if em == "" || code == "" {
			sh.App.AuthError.Set("请填写邮箱和一次性重置口令")
			return
		}
		if len(npw) < 8 {
			sh.App.AuthError.Set("新密码长度至少 8 位")
			return
		}
		if len(npw) > 128 {
			sh.App.AuthError.Set("新密码长度不能超过 128 位")
			return
		}
		if npw != cnpw {
			sh.App.AuthError.Set("两次输入的新密码不一致")
			return
		}
		sh.App.AuthError.Set("")
		authViewGen++
		gen := authViewGen
		if authCancel != nil {
			authCancel()
		}
		reqCtx, cancel := context.WithCancel(context.Background())
		authCancel = cancel
		busy.Set(true)
		req := protocol.ResetPasswordRequest{
			Email:       em,
			Code:        code,
			NewPassword: npw,
		}
		go func() {
			defer cancel()
			defer sh.App.RunOnUI(func() {
				if authViewGen == gen {
					authCancel = nil
					busy.Set(false)
				}
			})
			if err := sh.App.ResetPassword(reqCtx, req); err == nil {
				sh.App.RunOnUI(func() {
					if authViewGen != gen {
						return
					}
					resetCode.Set("")
					newPassword.Set("")
					confirmNewPassword.Set("")
					password.Set("")
					sh.App.AuthInfo.Set("密码已重置，请使用新密码登录")
					subView.Set(authViewLogin)
				})
			}
		}()
	}

	renderAuthCanvas(sh, 332, func() {
		ui.Dynamic(func() {
			switch subView.Get() {
			case authViewRegister:
				// View B: Standalone Register View (zero card, zero tabs, zero server URL)
				renderAuthBackLink(func() { switchSubView(authViewLogin) })
				ui.Text("创建账号").Style(
					s.FontSize(22),
					s.FontWeight(s.Semibold),
					s.TextColor(s.Palette.Text),
					s.MarginBottom(22),
				)

				ui.Show(func() bool { return sh.App.AuthError.Get() != "" }, func() {
					ui.Box().Style(s.MarginBottom(12)).Children(func() {
						renderAuthErrorNotice(sh)
					})
				})

				ui.Column().Style(s.Width(s.Fill), s.Gap(12)).Children(func() {
					ui.TextInput(nickname).Placeholder("如何称呼你").Label("昵称").Style(authInputStyle())
					ui.TextInput(email).Placeholder("邮箱").Label("邮箱").Style(authInputStyle())
					ui.TextInput(regPassword).Password(true).Placeholder("密码（至少 8 位字符）").Label("密码").Style(authInputStyle())
					ui.TextInput(regConfirmPassword).Password(true).Placeholder("确认密码").OnSubmit(submitRegister).Label("确认密码").Style(authInputStyle())

					ui.Box().Style(s.Width(s.Fill), s.MarginTop(6)).Children(func() {
						authBrandPrimaryBtn(func() string {
							if busy.Get() {
								return "提交中…"
							}
							return "提交注册"
						}, registerDisabled, submitRegister)
					})
				})

				ui.Row().Style(s.Width(s.Fill), s.Justify(s.Center), s.Align(s.Center), s.Gap(2), s.MarginTop(22)).Children(func() {
					ui.Text("已有账号？").Style(s.FontSize(12.5), s.TextColor(s.Palette.TextMuted))
					textLinkBtn("返回登录", s.Palette.Accent, func() { switchSubView(authViewLogin) })
				})

			case authViewReset:
				// View C: Standalone Reset Password View (zero card, zero tabs, zero server URL)
				renderAuthBackLink(func() { switchSubView(authViewLogin) })
				ui.Text("重置密码").Style(
					s.FontSize(22),
					s.FontWeight(s.Semibold),
					s.TextColor(s.Palette.Text),
					s.MarginBottom(22),
				)

				ui.Show(func() bool { return sh.App.AuthError.Get() != "" }, func() {
					ui.Box().Style(s.MarginBottom(12)).Children(func() {
						renderAuthErrorNotice(sh)
					})
				})

				ui.Column().Style(s.Width(s.Fill), s.Gap(12)).Children(func() {
					ui.TextInput(email).Placeholder("邮箱").Label("邮箱").Style(authInputStyle())
					ui.TextInput(resetCode).Placeholder("请输入管理员提供的一次性口令").Label("一次性重置口令").Style(authInputStyle(), s.Font("monospace"))
					ui.TextInput(newPassword).Password(true).Placeholder("新密码（至少 8 位）").Label("新密码").Style(authInputStyle())
					ui.TextInput(confirmNewPassword).Password(true).Placeholder("确认新密码").OnSubmit(submitReset).Label("确认新密码").Style(authInputStyle())

					ui.Box().Style(s.Width(s.Fill), s.MarginTop(6)).Children(func() {
						authBrandPrimaryBtn(func() string {
							if busy.Get() {
								return "提交中…"
							}
							return "重置密码"
						}, resetDisabled, submitReset)
					})
				})

			default:
				// View A: Standalone Login View (default entry; zero card, zero tabs, zero server URL)
				ui.Column().Style(s.Width(s.Fill), s.Align(s.Center), s.Gap(12), s.MarginBottom(28)).Children(func() {
					renderFairySparkMark(44)
					ui.Text("登录 Fairy").Style(
						s.FontSize(22),
						s.FontWeight(s.Semibold),
						s.TextColor(s.Palette.Text),
					)
				})

				ui.Show(func() bool { return sh.App.AuthInfo.Get() != "" }, func() {
					ui.Box().Style(s.MarginBottom(12)).Children(func() {
						flatInlineNoticeSig(emeraldBadgeTextColor(), emeraldBadgeBgColor(), sh.App.AuthInfo)
					})
				})

				ui.Column().Style(s.Width(s.Fill), s.Gap(12)).Children(func() {
					loginEmailEl = ui.TextInput(email).Placeholder("邮箱").Label("邮箱").Style(authInputStyle())

					// Password field with trailing minimalist visibility toggle
					ui.Box().Style(s.Width(s.Fill)).Children(func() {
						ui.TextInput(password).
							Password(func() bool { return !showLoginPwd.Get() }).
							Placeholder("密码").
							OnSubmit(submitLogin).
							Label("密码").
							Style(authInputStyle(), s.Padding(0, 38, 0, 13))

						ui.ButtonBase().
							Label(func() string {
								if showLoginPwd.Get() {
									return "隐藏密码"
								}
								return "显示密码"
							}).
							Style(
								s.Position(s.Absolute),
								s.Right(6),
								s.Top(6),
								s.Size(28),
								s.Radius(7),
								s.Align(s.Center),
								s.Justify(s.Center),
								s.Hover(s.Background(hoverSurfaceColor())),
								ui.Animate(&ui.Transition{Colors: true, Animation: animPress120}),
							).
							OnClick(func() {
								showLoginPwd.Set(!showLoginPwd.Peek())
							}).
							Children(func() {
								ui.Icon(func() *ui.SVG {
									if showLoginPwd.Get() {
										return svgEyeOff
									}
									return svgEye
								}).Style(s.Size(15), s.TextColor(s.Palette.TextMuted))
							})
					})

					ui.Show(func() bool { return sh.App.AuthError.Get() != "" }, func() {
						ui.Text(func() string { return friendlyAuthError(sh.App.AuthError.Get()) }).Style(
							s.FontSize(12.5),
							s.TextColor(s.Palette.Danger),
							s.LineHeight(1.45),
						)
					})

					ui.Box().Style(s.Width(s.Fill), s.MarginTop(6)).Children(func() {
						authBrandPrimaryBtn(func() string {
							if busy.Get() {
								return "登录中…"
							}
							return "登录"
						}, loginDisabled, submitLogin)
					})
				})

				ui.Column().Style(s.Width(s.Fill), s.Align(s.Center), s.Gap(8), s.MarginTop(22)).Children(func() {
					ui.Row().Style(s.Align(s.Center), s.Gap(2)).Children(func() {
						ui.Text("还没有账号？").Style(s.FontSize(12.5), s.TextColor(s.Palette.TextMuted))
						textLinkBtn("去注册", s.Palette.Accent, func() { switchSubView(authViewRegister) })
					})
					ui.Row().Style(s.Align(s.Center), s.Gap(2)).Children(func() {
						ui.Text("忘记密码？").Style(s.FontSize(12.5), s.TextColor(s.Palette.TextMuted))
						textLinkBtn("使用重置口令", s.Palette.Accent, func() { switchSubView(authViewReset) })
					})
				})
			}
		})
	})
}

func renderPendingGateView(sh *ShellUI) {
	refreshing := ui.NewSignal(false)

	renderAuthCanvas(sh, 340, func() {
		ui.Column().Style(s.Width(s.Fill), s.Align(s.Center), s.Gap(12)).Children(func() {
			renderFairySparkMark(44)
			ui.Text("等待管理员审核").Style(
				s.FontSize(20),
				s.FontWeight(s.Semibold),
				s.TextColor(s.Palette.Text),
			)
			ui.Dynamic(func() {
				user := sh.App.CurrentUser.Get()
				if user == nil {
					return
				}
				accountLine := user.Nickname
				if user.Email != "" {
					accountLine += " · " + user.Email
				}
				if accountLine != "" {
					ui.Text(accountLine).Style(s.FontSize(12.5), s.TextColor(textTertiaryColor()))
				}
			})
			ui.Text("你的账号正在等待管理员通过，审核通过后即可开始使用。").Style(
				s.FontSize(13.5),
				s.TextColor(s.Palette.TextMuted),
				s.TextAlign(s.Center),
				s.LineHeight(1.6),
				s.MarginBottom(8),
			)

			ui.Show(func() bool { return sh.App.AuthError.Get() != "" }, func() {
				renderAuthErrorNotice(sh)
			})

			authBrandPrimaryBtn(func() string {
				if refreshing.Get() {
					return "刷新中…"
				}
				return "刷新状态"
			}, refreshing, func() {
				refreshing.Set(true)
				go func() {
					defer sh.App.RunOnUI(func() { refreshing.Set(false) })
					_ = sh.App.RefreshAccountStatus(context.Background())
				}()
			})

			ui.Box().Style(s.MarginTop(10)).Children(func() {
				textLinkBtn("退出并返回登录", s.Palette.Accent, func() {
					go sh.App.Logout(context.Background(), false)
				})
			})
		})
	})
}

func renderBlockedGateView(sh *ShellUI, gate model.AuthGate) {
	title := "账号已停用"
	desc := "你的账号已被管理员停用，本地缓存已清除。如有疑问请联系管理员恢复。"
	if gate == model.GateRejected {
		title = "注册申请未通过"
		desc = "你的注册申请未通过审核，如需开通请联系管理员处理，或更换其他账号重新登录。"
	}

	renderAuthCanvas(sh, 340, func() {
		ui.Column().Style(s.Width(s.Fill), s.Align(s.Center), s.Gap(12)).Children(func() {
			ui.Icon(svgAlert).Style(s.Size(44), s.TextColor(s.Palette.Danger))
			ui.Text(title).Style(
				s.FontSize(20),
				s.FontWeight(s.Semibold),
				s.TextColor(s.Palette.Text),
			)
			ui.Text(desc).Style(
				s.FontSize(13.5),
				s.TextColor(s.Palette.TextMuted),
				s.TextAlign(s.Center),
				s.LineHeight(1.6),
				s.MarginBottom(8),
			)
			ui.Show(func() bool { return sh.App.AuthError.Get() != "" }, func() {
				renderAuthErrorNotice(sh)
			})
			authBrandPrimaryBtn("返回登录", nil, func() {
				sh.App.AuthError.Set("")
				sh.App.SetGate(model.GateLogin)
			})
		})
	})
}
