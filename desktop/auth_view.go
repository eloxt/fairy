package main

import (
	"context"
	"net/url"
	"strings"

	"github.com/egoist/mygo/plugins/glass"
	s "github.com/egoist/mygo/style"
	"github.com/egoist/mygo/ui"

	"github.com/eloxt/fairy/desktop/model"
	"github.com/eloxt/fairy/shared/protocol"
)

func renderAuthGateView(sh *ShellUI) {
	gate := sh.App.Gate.Get()
	switch gate {
	case model.GatePending:
		renderPendingGateView(sh)
	case model.GateDisabled, model.GateRejected:
		renderBlockedGateView(sh, gate)
	default:
		renderLoginRegisterView(sh)
	}
}

func renderAuthBackdropPanel(sh *ShellUI, content func()) {
	ctx := ui.Current()
	isMac := sh.IsMacOS()
	ui.Box().Style(s.Width(s.Fill), s.Height(s.Fill)).Children(func() {
		// Top draggable region on macOS so traffic lights area can drag the window
		if isMac {
			ui.Box().Style(
				s.Position(s.Absolute),
				s.Top(0), s.Left(0), s.Right(0),
				s.Height(48),
			).DragWindow()
		}

		ui.Column().Style(
			s.Width(s.Fill),
			s.Height(s.Fill),
			s.Align(s.Center),
			s.Justify(s.Center),
			s.Padding(24),
		).Children(func() {
			panel := ui.Column().Style(
				s.Width(368),
				s.MaxWidth(s.Fill),
				s.Padding(26, 24, 22, 24),
				s.Gap(14),
			)
			if isMac {
				vibrant := ctx != nil && ctx.Vibrancy().Get()
				nativeGlass := ctx != nil && ctx.NativeGlassSupported()
				panel.Style(s.Radius(20), liquidGlassCapsuleStyle())
				switch {
				case vibrant && nativeGlass:
					// macOS 26+: native NSGlassEffectView refracting the NSVisualEffectView vibrancy behind the window
					panel.Material(glass.Glass{
						Native: true,
						Tint:   s.LightDark(s.RGBA(255, 255, 255, 0.34), s.RGBA(28, 30, 38, 0.38)),
					})
				case vibrant:
					// Pre-macOS 26 vibrancy fallback: translucent frosted card (shader glass over transparent root would sample empty black)
					panel.Style(s.Background(s.LightDark(s.RGBA(255, 255, 255, 0.84), s.RGBA(30, 32, 40, 0.82))))
				default:
					panel.Material(glass.Glass{Tint: liquidGlassTint()})
				}
			} else {
				panel.Style(
					s.Radius(8),
					s.Background(s.Palette.Background),
					s.BorderWidth(1),
					s.BorderColor(s.Palette.BorderStrong),
				)
			}
			panel.Children(content)
		})
	})
}

func shortServerHost(raw string) string {
	trimmed := strings.TrimSpace(raw)
	if trimmed == "" {
		return "未配置服务器"
	}
	if u, err := url.Parse(trimmed); err == nil && u.Host != "" {
		return u.Host
	}
	return trimmed
}

func renderLoginRegisterView(sh *ShellUI) {
	modeIdx := ui.NewSignal(0) // 0=登录, 1=注册, 2=重置
	serverURL := ui.NewSignal(sh.App.ServerURL.Peek())
	serverExpanded := ui.NewSignal(false)
	email := ui.NewSignal("")
	password := ui.NewSignal("")
	nickname := ui.NewSignal("")
	signupNote := ui.NewSignal("")
	resetCode := ui.NewSignal("")
	newPassword := ui.NewSignal("")
	busy := ui.NewSignal(false)

	ui.Watch(modeIdx.Get, func(_, _ int) {
		sh.App.AuthError.Set("")
	})

	submitLogin := func() {
		if busy.Peek() {
			return
		}
		_ = sh.App.UpdatePrefs(strings.TrimSpace(serverURL.Peek()), sh.App.GlobalShortcut.Peek(), sh.App.AutoUpdate.Peek())
		busy.Set(true)
		go func() {
			defer sh.App.RunOnUI(func() { busy.Set(false) })
			_ = sh.App.Login(context.Background(), strings.TrimSpace(email.Peek()), password.Peek())
		}()
	}

	submitRegister := func() {
		if busy.Peek() {
			return
		}
		_ = sh.App.UpdatePrefs(strings.TrimSpace(serverURL.Peek()), sh.App.GlobalShortcut.Peek(), sh.App.AutoUpdate.Peek())
		busy.Set(true)
		req := protocol.RegisterRequest{
			Email:      strings.TrimSpace(email.Peek()),
			Password:   password.Peek(),
			Nickname:   strings.TrimSpace(nickname.Peek()),
			SignupNote: strings.TrimSpace(signupNote.Peek()),
		}
		go func() {
			defer sh.App.RunOnUI(func() { busy.Set(false) })
			_, _ = sh.App.Register(context.Background(), req)
		}()
	}

	submitReset := func() {
		if busy.Peek() {
			return
		}
		_ = sh.App.UpdatePrefs(strings.TrimSpace(serverURL.Peek()), sh.App.GlobalShortcut.Peek(), sh.App.AutoUpdate.Peek())
		busy.Set(true)
		req := protocol.ResetPasswordRequest{
			Email:       strings.TrimSpace(email.Peek()),
			Code:        strings.TrimSpace(resetCode.Peek()),
			NewPassword: newPassword.Peek(),
		}
		go func() {
			defer sh.App.RunOnUI(func() { busy.Set(false) })
			if err := sh.App.ResetPassword(context.Background(), req); err == nil {
				sh.App.RunOnUI(func() {
					resetCode.Set("")
					newPassword.Set("")
					modeIdx.Set(0)
				})
			}
		}()
	}

	renderAuthBackdropPanel(sh, func() {
		// Centered Brand Logo + Title (no subtitle noise!)
		ui.Column().Style(s.Width(s.Fill), s.Align(s.Center), s.Gap(8)).Children(func() {
			renderBrandBadge(sh, 40)
			ui.Text("Fairy").Style(s.FontSize(17), s.FontWeight(s.Semibold), s.TextColor(s.Palette.Text))
		})

		// Mode Segmented Control: 登录 / 注册 / 重置
		ui.Segmented(modeIdx, "登录", "注册", "重置").
			FillEqually().
			Label("登录方式").
			Style(s.Width(s.Fill))

		// Error / Info notices (exception only)
		ui.Show(func() bool { return sh.App.AuthError.Get() != "" }, func() {
			flatInlineNoticeSig(s.Palette.Danger, dangerSoftColor(), sh.App.AuthError)
		})
		ui.Show(func() bool { return sh.App.AuthInfo.Get() != "" }, func() {
			flatInlineNoticeSig(s.Palette.Success, subtleFillColor(), sh.App.AuthInfo)
		})

		// Mode forms using visible ui.Field labels (zero email verification code UI!)
		ui.Dynamic(func() {
			switch modeIdx.Get() {
			case 1:
				ui.Column().Style(s.Width(s.Fill), s.Gap(10)).Children(func() {
					ui.Field("邮箱", func() {
						ui.TextInput(email).Placeholder("you@example.com").Style(s.Width(s.Fill))
					})
					ui.Field("昵称", func() {
						ui.TextInput(nickname).Placeholder("你的昵称").Style(s.Width(s.Fill))
					})
					ui.Field("密码", func() {
						ui.TextInput(password).Password(true).Placeholder("至少 8 位").Style(s.Width(s.Fill))
					})
					ui.Field("申请说明（选填）", func() {
						ui.TextInput(signupNote).Placeholder("便于管理员审核").OnSubmit(submitRegister).Style(s.Width(s.Fill))
					})
					primaryActionBtn(sh, "提交申请", busy, submitRegister).Style(s.Width(s.Fill), s.Padding(8, 12))
				})
			case 2:
				ui.Column().Style(s.Width(s.Fill), s.Gap(10)).Children(func() {
					ui.Field("邮箱", func() {
						ui.TextInput(email).Placeholder("you@example.com").Style(s.Width(s.Fill))
					})
					ui.Field("重置码", func() {
						ui.TextInput(resetCode).Placeholder("管理员签发的一次性重置码").Style(s.Width(s.Fill))
					})
					ui.Field("新密码", func() {
						ui.TextInput(newPassword).Password(true).Placeholder("至少 8 位").OnSubmit(submitReset).Style(s.Width(s.Fill))
					})
					primaryActionBtn(sh, "重置密码", busy, submitReset).Style(s.Width(s.Fill), s.Padding(8, 12))
				})
			default:
				ui.Column().Style(s.Width(s.Fill), s.Gap(10)).Children(func() {
					ui.Field("邮箱", func() {
						ui.TextInput(email).Placeholder("you@example.com").Style(s.Width(s.Fill))
					})
					ui.Field("密码", func() {
						ui.TextInput(password).Password(true).Placeholder("登录密码").OnSubmit(submitLogin).Style(s.Width(s.Fill))
					})
					primaryActionBtn(sh, "登录", busy, submitLogin).Style(s.Width(s.Fill), s.Padding(8, 12))
				})
			}
		})

		// Collapsed Server URL strip at bottom with "更改" toggle
		ui.Column().Style(s.Width(s.Fill), s.Gap(8), s.PaddingTop(4)).Children(func() {
			ui.Row().Style(s.Width(s.Fill), s.Align(s.Center), s.Justify(s.SpaceBetween)).Children(func() {
				ui.Text(func() string { return shortServerHost(serverURL.Get()) }).Style(
					s.FontSize(11.5), s.TextColor(textTertiaryColor()),
				)
				textLinkBtn("更改", s.Palette.Accent, func() {
					serverExpanded.Set(!serverExpanded.Peek())
				})
			})
			ui.Show(serverExpanded, func() {
				ui.Field("服务器地址", func() {
					ui.TextInput(serverURL).Placeholder("https://fairy.example.com").Style(s.Width(s.Fill))
				})
			})
		})
	})
}

func renderPendingGateView(sh *ShellUI) {
	refreshing := ui.NewSignal(false)
	user := sh.App.CurrentUser.Get()
	accountLine := ""
	if user != nil {
		accountLine = user.Nickname
		if user.Email != "" {
			accountLine += " · " + user.Email
		}
	}

	renderAuthBackdropPanel(sh, func() {
		ui.Column().Style(s.Width(s.Fill), s.Align(s.Center), s.Gap(10), s.Padding(6, 0)).Children(func() {
			renderBrandBadge(sh, 38)
			ui.Row().Style(s.Align(s.Center), s.Gap(7)).Children(func() {
				statusDot(s.Palette.Warning)
				ui.Text("等待管理员审核").Style(s.FontSize(15), s.FontWeight(s.Semibold), s.TextColor(s.Palette.Text))
			})
			if accountLine != "" {
				ui.Text(accountLine).Style(s.FontSize(12), s.TextColor(textTertiaryColor()))
			}
			ui.Text("审核通过后即可直接开始对话。").Style(
				s.FontSize(12.5),
				s.TextColor(s.Palette.TextMuted),
				s.TextAlign(s.Center),
			)

			ui.Show(func() bool { return sh.App.AuthError.Get() != "" }, func() {
				flatInlineNoticeSig(s.Palette.Danger, dangerSoftColor(), sh.App.AuthError)
			})

			ui.Row().Style(s.Align(s.Center), s.Justify(s.Center), s.Gap(8), s.MarginTop(6)).Children(func() {
				primaryActionBtn(sh, "刷新状态", refreshing, func() {
					refreshing.Set(true)
					go func() {
						defer sh.App.RunOnUI(func() { refreshing.Set(false) })
						_ = sh.App.RefreshAccountStatus(context.Background())
					}()
				})
				ghostActionBtn(sh, "退出", func() {
					go sh.App.Logout(context.Background(), false)
				})
			})
		})
	})
}

func renderBlockedGateView(sh *ShellUI, gate model.AuthGate) {
	title := "账号已被停用"
	desc := "您的账号已被管理员停用，本地缓存已清除。如有疑问请联系管理员恢复。"
	if gate == model.GateRejected {
		title = "注册申请未通过"
		desc = "您的注册申请未通过审核，如需开通请联系管理员处理，或更换其他账号重新登录。"
	}

	renderAuthBackdropPanel(sh, func() {
		ui.Column().Style(s.Width(s.Fill), s.Align(s.Center), s.Gap(10), s.Padding(6, 0)).Children(func() {
			renderBrandBadge(sh, 38)
			ui.Row().Style(s.Align(s.Center), s.Gap(7)).Children(func() {
				statusDot(s.Palette.Danger)
				ui.Text(title).Style(s.FontSize(15), s.FontWeight(s.Semibold), s.TextColor(s.Palette.Text))
			})
			ui.Text(desc).Style(
				s.FontSize(12.5),
				s.TextColor(s.Palette.TextMuted),
				s.TextAlign(s.Center),
				s.LineHeight(1.5),
			)
			ui.Show(func() bool { return sh.App.AuthError.Get() != "" }, func() {
				flatInlineNoticeSig(s.Palette.Danger, dangerSoftColor(), sh.App.AuthError)
			})
			primaryActionBtn(sh, "返回登录", nil, func() {
				sh.App.AuthError.Set("")
				sh.App.Gate.Set(model.GateLogin)
			}).Style(s.MarginTop(6), s.Padding(7, 20))
		})
	})
}
