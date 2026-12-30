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
		s.Height(36),
		s.Radius(8),
		s.Padding(0, 12),
		s.FontSize(13.5),
		s.Background(elevatedSurfaceColor()),
		s.BorderWidth(0.5),
		s.BorderColor(hairlineStrongColor()),
		fairyHairlineInputFocusAttr(),
	)
}

func authBrandPrimaryBtn[V ui.StringValue](label V, disabled any, onClick func()) ui.Element {
	btn := ui.ButtonBase().
		Label(label).
		Style(
			s.Width(s.Fill),
			s.Height(36),
			s.Radius(8),
			s.Align(s.Center),
			s.Justify(s.Center),
			s.Background(s.Palette.Accent),
			elevation1Shadow(),
			s.Hover(s.Background(s.Palette.AccentHover)),
			s.Pressed(s.Background(s.Palette.AccentPressed)),
			pressScaleAttr(),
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
		ui.Text(label).Style(s.FontSize(13.5), s.FontWeight(s.Semibold), s.TextColor(s.Palette.AccentText))
	})
}

func renderAuthBackLink(sh *ShellUI, onClick func()) {
	ui.ButtonBase().
		Label(trFn(sh, "auth.back_to_login")).
		Style(
			s.AlignSelf(s.Start),
			s.Padding(4, 6),
			s.MarginBottom(12),
			s.Radius(6),
			s.Align(s.Center),
			s.Gap(5),
			s.Hover(s.Background(hoverSurfaceColor())),
			pressScaleAttr(),
			ui.Animate(&ui.Transition{Colors: true, Pose: true, Animation: animPress120}),
		).
		OnClick(onClick).
		Children(func() {
			renderIcon(sh, "arrow.left", svgArrowLeft, 13.5, s.Palette.TextMuted)
			ui.Text(trFn(sh, "auth.back_to_login")).Style(s.FontSize(12.5), s.FontWeight(s.Medium), s.TextColor(s.Palette.TextMuted))
		})
}

func renderAuthErrorNotice(sh *ShellUI) {
	ui.Row().Style(
		s.Width(s.Fill),
		s.Padding(9, 12),
		s.Radius(8),
		s.Background(dangerSoftColor()),
	).Children(func() {
		ui.Text(func() string {
			return localizeAuthErrorMessage(activeUILang(sh), sh.App.AuthError.Get())
		}).Style(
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
			sh.App.AuthError.Set(trPeek(sh, "auth.err_email_pwd_req"))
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
			sh.App.AuthError.Set(trPeek(sh, "auth.err_nickname_req"))
			return
		}
		if em == "" {
			sh.App.AuthError.Set(trPeek(sh, "auth.err_email_req"))
			return
		}
		if len(pw) < 8 {
			sh.App.AuthError.Set(trPeek(sh, "auth.err_pwd_min"))
			return
		}
		if len(pw) > 128 {
			sh.App.AuthError.Set(trPeek(sh, "auth.err_pwd_max"))
			return
		}
		if pw != cpw {
			sh.App.AuthError.Set(trPeek(sh, "auth.err_pwd_mismatch"))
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
			sh.App.AuthError.Set(trPeek(sh, "auth.err_email_code_req"))
			return
		}
		if len(npw) < 8 {
			sh.App.AuthError.Set(trPeek(sh, "auth.err_new_pwd_min"))
			return
		}
		if len(npw) > 128 {
			sh.App.AuthError.Set(trPeek(sh, "auth.err_new_pwd_max"))
			return
		}
		if npw != cnpw {
			sh.App.AuthError.Set(trPeek(sh, "auth.err_new_pwd_mismatch"))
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
					sh.App.AuthInfo.Set(trPeek(sh, "auth.reset_success"))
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
				renderAuthBackLink(sh, func() { switchSubView(authViewLogin) })
				ui.Text(trFn(sh, "auth.register_title")).Style(
					typoDisplay(),
					s.TextColor(s.Palette.Text),
					s.MarginBottom(22),
				)

				ui.Show(func() bool { return sh.App.AuthError.Get() != "" }, func() {
					ui.Box().Style(s.MarginBottom(12)).Children(func() {
						renderAuthErrorNotice(sh)
					})
				})

				ui.Column().Style(s.Width(s.Fill), s.Gap(12)).Children(func() {
					ui.TextInput(nickname).Placeholder(trFn(sh, "auth.nickname_placeholder")).Label(trFn(sh, "auth.nickname_label")).Style(authInputStyle())
					ui.TextInput(email).Placeholder(trFn(sh, "auth.email_label")).Label(trFn(sh, "auth.email_label")).Style(authInputStyle())
					ui.TextInput(regPassword).Password(true).Placeholder(trFn(sh, "auth.password_placeholder")).Label(trFn(sh, "auth.password_label")).Style(authInputStyle())
					ui.TextInput(regConfirmPassword).Password(true).Placeholder(trFn(sh, "auth.confirm_pwd_label")).OnSubmit(submitRegister).Label(trFn(sh, "auth.confirm_pwd_label")).Style(authInputStyle())

					ui.Box().Style(s.Width(s.Fill), s.MarginTop(6)).Children(func() {
						authBrandPrimaryBtn(func() string {
							if busy.Get() {
								return trLive(sh, "auth.submitting")
							}
							return trLive(sh, "auth.submit_register")
						}, registerDisabled, submitRegister)
					})
				})

				ui.Row().Style(s.Width(s.Fill), s.Justify(s.Center), s.Align(s.Center), s.Gap(2), s.MarginTop(22)).Children(func() {
					ui.Text(trFn(sh, "auth.have_account")).Style(s.FontSize(12.5), s.TextColor(s.Palette.TextMuted))
					textLinkBtn(trFn(sh, "auth.back_to_login"), s.Palette.Accent, func() { switchSubView(authViewLogin) })
				})

			case authViewReset:
				// View C: Standalone Reset Password View (zero card, zero tabs, zero server URL)
				renderAuthBackLink(sh, func() { switchSubView(authViewLogin) })
				ui.Text(trFn(sh, "auth.reset_title")).Style(
					typoDisplay(),
					s.TextColor(s.Palette.Text),
					s.MarginBottom(22),
				)

				ui.Show(func() bool { return sh.App.AuthError.Get() != "" }, func() {
					ui.Box().Style(s.MarginBottom(12)).Children(func() {
						renderAuthErrorNotice(sh)
					})
				})

				ui.Column().Style(s.Width(s.Fill), s.Gap(12)).Children(func() {
					ui.TextInput(email).Placeholder(trFn(sh, "auth.email_label")).Label(trFn(sh, "auth.email_label")).Style(authInputStyle())
					ui.TextInput(resetCode).Placeholder(trFn(sh, "auth.reset_code_placeholder")).Label(trFn(sh, "auth.reset_code_label")).Style(authInputStyle(), s.Font("monospace"))
					ui.TextInput(newPassword).Password(true).Placeholder(trFn(sh, "auth.new_pwd_placeholder")).Label(trFn(sh, "auth.new_pwd_label")).Style(authInputStyle())
					ui.TextInput(confirmNewPassword).Password(true).Placeholder(trFn(sh, "auth.confirm_new_pwd_label")).OnSubmit(submitReset).Label(trFn(sh, "auth.confirm_new_pwd_label")).Style(authInputStyle())

					ui.Box().Style(s.Width(s.Fill), s.MarginTop(6)).Children(func() {
						authBrandPrimaryBtn(func() string {
							if busy.Get() {
								return trLive(sh, "auth.submitting")
							}
							return trLive(sh, "auth.reset_title")
						}, resetDisabled, submitReset)
					})
				})

			default:
				// View A: Standalone Login View (default entry; zero card, zero tabs, zero server URL)
				ui.Column().Style(s.Width(s.Fill), s.Align(s.Center), s.Gap(12), s.MarginBottom(28)).Children(func() {
					renderObsidianCloverMark(48, sh)
					ui.Text(trFn(sh, "auth.login_title")).Style(
						typoDisplay(),
						s.TextColor(s.Palette.Text),
					)
				})

				ui.Show(func() bool { return sh.App.AuthInfo.Get() != "" }, func() {
					ui.Box().Style(s.MarginBottom(12)).Children(func() {
						flatInlineNotice(emeraldBadgeTextColor(), emeraldBadgeBgColor(), func() string {
							return localizeAuthInfoMessage(activeUILang(sh), sh.App.AuthInfo.Get())
						})
					})
				})

				ui.Column().Style(s.Width(s.Fill), s.Gap(12)).Children(func() {
					loginEmailEl = ui.TextInput(email).Placeholder(trFn(sh, "auth.email_label")).Label(trFn(sh, "auth.email_label")).Style(authInputStyle())

					// Password field with trailing minimalist visibility toggle
					ui.Box().Style(s.Width(s.Fill)).Children(func() {
						ui.TextInput(password).
							Password(func() bool { return !showLoginPwd.Get() }).
							Placeholder(trFn(sh, "auth.password_label")).
							OnSubmit(submitLogin).
							Label(trFn(sh, "auth.password_label")).
							Style(authInputStyle(), s.Padding(0, 38, 0, 13))

						ui.ButtonBase().
							Label(func() string {
								if showLoginPwd.Get() {
									return trLive(sh, "auth.hide_password")
								}
								return trLive(sh, "auth.show_password")
							}).
							Style(
								s.Position(s.Absolute),
								s.Right(6),
								s.Top(4),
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
						ui.Text(func() string {
							return localizeAuthErrorMessage(activeUILang(sh), sh.App.AuthError.Get())
						}).Style(
							s.FontSize(12.5),
							s.TextColor(s.Palette.Danger),
							s.LineHeight(1.45),
						)
					})

					ui.Box().Style(s.Width(s.Fill), s.MarginTop(6)).Children(func() {
						authBrandPrimaryBtn(func() string {
							if busy.Get() {
								return trLive(sh, "auth.logging_in")
							}
							return trLive(sh, "auth.login_btn")
						}, loginDisabled, submitLogin)
					})
				})

				ui.Column().Style(s.Width(s.Fill), s.Align(s.Center), s.Gap(8), s.MarginTop(22)).Children(func() {
					ui.Row().Style(s.Align(s.Center), s.Gap(2)).Children(func() {
						ui.Text(trFn(sh, "auth.no_account")).Style(s.FontSize(12.5), s.TextColor(s.Palette.TextMuted))
						textLinkBtn(trFn(sh, "auth.go_register"), s.Palette.Accent, func() { switchSubView(authViewRegister) })
					})
					ui.Row().Style(s.Align(s.Center), s.Gap(2)).Children(func() {
						ui.Text(trFn(sh, "auth.forgot_pwd")).Style(s.FontSize(12.5), s.TextColor(s.Palette.TextMuted))
						textLinkBtn(trFn(sh, "auth.use_reset_code"), s.Palette.Accent, func() { switchSubView(authViewReset) })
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
			renderObsidianCloverMark(48, sh)
			ui.Text(trFn(sh, "auth.pending_title")).Style(
				typoDisplay(),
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
			ui.Text(trFn(sh, "auth.pending_desc")).Style(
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
					return trLive(sh, "common.refreshing")
				}
				return trLive(sh, "auth.refresh_status")
			}, refreshing, func() {
				refreshing.Set(true)
				go func() {
					defer sh.App.RunOnUI(func() { refreshing.Set(false) })
					_ = sh.App.RefreshAccountStatus(context.Background())
				}()
			})

			ui.Box().Style(s.MarginTop(10)).Children(func() {
				textLinkBtn(trFn(sh, "auth.sign_out_to_login"), s.Palette.Accent, func() {
					go sh.App.Logout(context.Background(), false)
				})
			})
		})
	})
}

func renderBlockedGateView(sh *ShellUI, gate model.AuthGate) {
	titleKey := "auth.disabled_title"
	descKey := "auth.disabled_desc"
	if gate == model.GateRejected {
		titleKey = "auth.rejected_title"
		descKey = "auth.rejected_desc"
	}

	renderAuthCanvas(sh, 340, func() {
		ui.Column().Style(s.Width(s.Fill), s.Align(s.Center), s.Gap(12)).Children(func() {
			ui.Icon(svgAlert).Style(s.Size(44), s.TextColor(s.Palette.Danger))
			ui.Text(trFn(sh, titleKey)).Style(
				typoDisplay(),
				s.TextColor(s.Palette.Text),
			)
			ui.Text(trFn(sh, descKey)).Style(
				s.FontSize(13.5),
				s.TextColor(s.Palette.TextMuted),
				s.TextAlign(s.Center),
				s.LineHeight(1.6),
				s.MarginBottom(8),
			)
			ui.Show(func() bool { return sh.App.AuthError.Get() != "" }, func() {
				renderAuthErrorNotice(sh)
			})
			authBrandPrimaryBtn(trFn(sh, "auth.back_to_login"), nil, func() {
				sh.App.AuthError.Set("")
				sh.App.SetGate(model.GateLogin)
			})
		})
	})
}
