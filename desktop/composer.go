package main

import (
	"context"
	"strings"
	"time"

	s "github.com/egoist/mygo/style"
	"github.com/egoist/mygo/ui"

	"github.com/eloxt/fairy/desktop/model"
	"github.com/eloxt/fairy/shared/protocol"
)

func renderComposer(sh *ShellUI, bot protocol.BotDTO) {
	sendErr := ui.NewSignal("")

	doSend := func() {
		if sh.App.OfflineMode.Peek() {
			sendErr.Set("当前处于离线只读模式，恢复网络后可发送消息")
			return
		}
		if sh.App.StreamingBotIDs.Peek()[bot.ID] {
			return
		}
		text := strings.TrimSpace(sh.App.ComposerText.Peek())
		if text == "" {
			return
		}
		var replyToID *string
		if qt := sh.App.QuoteTarget.Peek(); qt != nil {
			id := qt.ID
			replyToID = &id
		}
		sendErr.Set("")
		go func() {
			if _, err := sh.App.SendMessage(context.Background(), bot.ID, text, replyToID); err != nil {
				sh.App.RunOnUI(func() { sendErr.Set(err.Error()) })
			}
		}()
	}

	doStop := func() {
		go func() {
			_, _ = sh.App.StopRun(context.Background(), bot.ID)
		}()
	}

	ui.Column().Style(
		s.Width(s.Fill),
		s.Background(s.Palette.Surface),
		s.Padding(12, 16),
		s.Gap(8),
	).Children(func() {
		// Quote preview strip (single quoted message only)
		ui.Show(func() bool { return sh.App.QuoteTarget.Get() != nil }, func() {
			ui.Dynamic(func() {
				qt := sh.App.QuoteTarget.Get()
				if qt == nil {
					return
				}
				who := bot.Name
				if qt.Role == protocol.MessageRoleUser {
					who = "我"
				}
				ui.Row().Style(
					s.Width(s.Fill),
					s.Background(s.Palette.Background),
					s.BorderWidth(0, 0, 0, 3),
					s.BorderColor(s.Palette.Accent),
					s.Radius(6),
					s.Padding(6, 10),
					s.Align(s.Center),
					s.Justify(s.SpaceBetween),
					s.Gap(8),
				).Children(func() {
					ui.Textf("正在引用 %s (#%d)：%s", who, qt.Seq, truncateText(qt.Content, 80)).Style(
						s.FontSize(12),
						s.TextColor(s.Palette.TextMuted),
						s.Grow(1),
					)
					ui.Button("取消引用").OnClick(func() {
						sh.App.QuoteTarget.Set(nil)
					})
				})
			})
		})

		ui.Show(func() bool { return sendErr.Get() != "" }, func() {
			ui.Text(sendErr).Style(s.FontSize(12), s.TextColor(s.Palette.Danger))
		})

		// TextArea + Send / Stop button
		ui.Row().Style(s.Width(s.Fill), s.Align(s.End), s.Gap(10)).Children(func() {
			ta := ui.TextArea(sh.App.ComposerText).
				Lines(2, 6).
				Placeholder("给 " + bot.Name + " 发送消息… (Enter 发送，Shift+Enter 换行)").
				OnTextKey(func(k ui.TextKey) bool {
					if k.Key == ui.KeyEnter && (k.Mods&ui.Shift) == 0 {
						doSend()
						return true
					}
					return false
				}).
				OnChange(func() {
					if u := sh.App.CurrentUser.Peek(); u != nil && sh.App.Store != nil {
						var qID string
						if qt := sh.App.QuoteTarget.Peek(); qt != nil {
							qID = qt.ID
						}
						_ = sh.App.Store.SaveDraft(u.ID, bot.ID, model.LocalDraft{
							Content:          sh.App.ComposerText.Peek(),
							ReplyToMessageID: qID,
							UpdatedAt:        time.Now().UTC(),
						})
					}
				})
			ta.Style(s.Grow(1))

			ui.Show(func() bool { return sh.App.StreamingBotIDs.Get()[bot.ID] }, func() {
				ui.Button("停止生成").Style(
					s.Background(s.Palette.Danger),
					s.TextColor(s.Palette.AccentText),
				).OnClick(doStop)
			}, func() {
				ui.PrimaryButton("发送").Disabled(sh.App.OfflineMode).OnClick(doSend)
			})
		})
	})
}
