package main

import (
	"context"
	"strings"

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

func renderLoginRegisterView(sh *ShellUI) {
	mode := ui.NewSignal("login") // "login" | "register" | "reset"
	serverURL := ui.NewSignal(sh.App.ServerURL.Peek())
	email := ui.NewSignal("")
	password := ui.NewSignal("")
	nickname := ui.NewSignal("")
	signupNote := ui.NewSignal("")
	resetCode := ui.NewSignal("")
	newPassword := ui.NewSignal("")
	busy := ui.NewSignal(false)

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
			if _, err := sh.App.Register(context.Background(), req); err == nil {
				sh.App.RunOnUI(func() { mode.Set("login") })
			}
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
					mode.Set("login")
				})
			}
		}()
	}

	ui.Column().Style(
		s.Width(s.Fill),
		s.Height(s.Fill),
		s.Background(s.Palette.Background),
		s.Align(s.Center),
		s.Justify(s.Center),
		s.Padding(24),
	).Children(func() {
		ui.Column().Style(
			cardStyle(),
			s.Width(420),
			s.MaxWidth(s.Fill),
			s.Gap(14),
			s.Padding(24),
		).Children(func() {
			ui.Column().Style(s.Gap(4)).Children(func() {
				ui.Text("Fairy").Style(s.FontSize(26), s.FontWeight(s.Bold), s.TextColor(s.Palette.Text))
				ui.Text("云端多 Bot 个人 AI 助手").Style(s.FontSize(13), s.TextColor(s.Palette.TextMuted))
			})

			// Mode switcher: Login / Open Registration / Admin Reset-Code
			ui.Row().Style(s.Gap(8)).Children(func() {
				tabBtn := func(id, label string) {
					ui.Button(label).Style(
						s.Grow(1),
						s.When(func() bool { return mode.Get() == id },
							s.Background(s.Palette.Accent),
							s.TextColor(s.Palette.AccentText),
						),
					).OnClick(func() {
						sh.App.AuthError.Set("")
						mode.Set(id)
					})
				}
				tabBtn("login", "登录")
				tabBtn("register", "开放注册")
				tabBtn("reset", "重置密码")
			})

			// Server URL
			ui.Column().Style(s.Gap(4)).Children(func() {
				ui.Text("服务器地址").Style(s.FontSize(12), s.TextColor(s.Palette.TextMuted))
				ui.TextInput(serverURL).Placeholder("https://fairy.example.com").Label("服务器地址")
			})

			// Error / Info notices
			ui.Show(func() bool { return sh.App.AuthError.Get() != "" }, func() {
				ui.Box().Style(subtleBannerStyle(s.Palette.Danger)).Children(func() {
					ui.Text(sh.App.AuthError).Style(s.FontSize(12), s.TextColor(s.Palette.Danger))
				})
			})
			ui.Show(func() bool { return sh.App.AuthInfo.Get() != "" }, func() {
				ui.Box().Style(subtleBannerStyle(s.Palette.Success)).Children(func() {
					ui.Text(sh.App.AuthInfo).Style(s.FontSize(12), s.TextColor(s.Palette.Success))
				})
			})

			// Dynamic form body per mode (zero email verification code UI!)
			ui.Dynamic(func() {
				switch mode.Get() {
				case "register":
					ui.Column().Style(s.Gap(10)).Children(func() {
						ui.TextInput(email).Placeholder("you@example.com").Label("邮箱")
						ui.TextInput(nickname).Placeholder("你的昵称").Label("昵称")
						ui.TextInput(password).Password(true).Placeholder("设置登录密码（至少 8 位）").Label("密码")
						ui.TextInput(signupNote).Placeholder("申请说明（选填，便于管理员快速通过审核）").Label("申请说明")
						ui.Text("无需邮箱验证码；提交后将由管理员人工审核开通。").Style(s.FontSize(12), s.TextColor(s.Palette.TextMuted))
						ui.PrimaryButton("提交注册申请").Style(s.Width(s.Fill)).Disabled(busy).OnClick(submitRegister)
					})
				case "reset":
					ui.Column().Style(s.Gap(10)).Children(func() {
						ui.TextInput(email).Placeholder("you@example.com").Label("邮箱")
						ui.TextInput(resetCode).Placeholder("管理员签发的一次性重置码").Label("重置码")
						ui.TextInput(newPassword).Password(true).Placeholder("新密码（至少 8 位）").OnSubmit(submitReset).Label("新密码")
						ui.PrimaryButton("确认重置密码").Style(s.Width(s.Fill)).Disabled(busy).OnClick(submitReset)
					})
				default:
					ui.Column().Style(s.Gap(10)).Children(func() {
						ui.TextInput(email).Placeholder("you@example.com").Label("邮箱")
						ui.TextInput(password).Password(true).Placeholder("登录密码").OnSubmit(submitLogin).Label("密码")
						ui.PrimaryButton("登录 Fairy").Style(s.Width(s.Fill)).Disabled(busy).OnClick(submitLogin)
					})
				}
			})
		})
	})
}

func renderPendingGateView(sh *ShellUI) {
	refreshing := ui.NewSignal(false)
	user := sh.App.CurrentUser.Get()
	emailStr := ""
	nickStr := ""
	if user != nil {
		emailStr = user.Email
		nickStr = user.Nickname
	}

	ui.Column().Style(
		s.Width(s.Fill),
		s.Height(s.Fill),
		s.Background(s.Palette.Background),
		s.Align(s.Center),
		s.Justify(s.Center),
		s.Padding(24),
	).Children(func() {
		ui.Column().Style(cardStyle(), s.Width(440), s.Gap(14), s.Padding(28)).Children(func() {
			ui.Row().Style(s.Align(s.Center), s.Gap(10)).Children(func() {
				ui.Badge("待管理员审核").Style(s.Background(s.Palette.Warning), s.TextColor(s.Palette.InverseText))
				ui.Text("账号审核中").Style(s.FontSize(20), s.FontWeight(s.Bold))
			})
			ui.Textf("当前账号：%s (%s)", nickStr, emailStr).Style(s.FontSize(13), s.TextColor(s.Palette.TextMuted))
			ui.Text("您的账号正在等待管理员审核。审核通过后，系统将自动为您创建默认助手 Fairy，并开放所有对话与记忆功能。").Style(s.FontSize(13), s.LineHeight(1.5))

			ui.Show(func() bool { return sh.App.AuthError.Get() != "" }, func() {
				ui.Text(sh.App.AuthError).Style(s.FontSize(12), s.TextColor(s.Palette.Danger))
			})

			ui.Row().Style(s.Gap(10), s.MarginTop(6)).Children(func() {
				ui.PrimaryButton("刷新审核状态").Style(s.Grow(1)).Disabled(refreshing).OnClick(func() {
					refreshing.Set(true)
					go func() {
						defer sh.App.RunOnUI(func() { refreshing.Set(false) })
						_ = sh.App.RefreshAccountStatus(context.Background())
					}()
				})
				ui.Button("退出登录").OnClick(func() {
					go sh.App.Logout(context.Background(), false)
				})
			})
		})
	})
}

func renderBlockedGateView(sh *ShellUI, gate model.AuthGate) {
	title := "账号已被停用"
	badge := "已停用"
	desc := "您的账号已被管理员停用，本地令牌与缓存已自动清除。如有疑问请联系管理员恢复。"
	if gate == model.GateRejected {
		title = "注册申请未通过"
		badge = "已拒绝"
		desc = "您的注册申请已被管理员拒绝。请联系管理员或更换账号重新登录。"
	}

	ui.Column().Style(
		s.Width(s.Fill),
		s.Height(s.Fill),
		s.Background(s.Palette.Background),
		s.Align(s.Center),
		s.Justify(s.Center),
		s.Padding(24),
	).Children(func() {
		ui.Column().Style(cardStyle(), s.Width(440), s.Gap(14), s.Padding(28)).Children(func() {
			ui.Row().Style(s.Align(s.Center), s.Gap(10)).Children(func() {
				ui.Badge(badge).Style(s.Background(s.Palette.Danger), s.TextColor(s.Palette.AccentText))
				ui.Text(title).Style(s.FontSize(20), s.FontWeight(s.Bold))
			})
			ui.Text(desc).Style(s.FontSize(13), s.LineHeight(1.5))
			ui.Show(func() bool { return sh.App.AuthError.Get() != "" }, func() {
				ui.Text(sh.App.AuthError).Style(s.FontSize(12), s.TextColor(s.Palette.TextMuted))
			})
			ui.PrimaryButton("返回登录").Style(s.Width(s.Fill)).OnClick(func() {
				sh.App.AuthError.Set("")
				sh.App.Gate.Set(model.GateLogin)
			})
		})
	})
}
