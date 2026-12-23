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

func renderComposer(sh *ShellUI, bot protocol.BotDTO, floatingGlass bool) {
	sendErr := ui.NewSignal("")

	doSend := func() {
		if sh.App.OfflineMode.Peek() {
			sendErr.Set("当前处于离线只读模式")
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

	boxRadius := float32(8)
	sendRadius := float32(6)
	if floatingGlass {
		boxRadius = 22
		sendRadius = 999
	}

	ui.Column().Style(s.Width(s.Fill), s.Gap(6)).Children(func() {
		ui.Show(func() bool { return sendErr.Get() != "" }, func() {
			flatInlineNoticeSig(s.Palette.Danger, dangerSoftColor(), sendErr)
		})

		box := ui.Column().Style(
			s.Width(s.Fill),
			s.Radius(boxRadius),
			s.Overflow(s.Clip),
		)
		if floatingGlass {
			applyLiquidGlass(box, false)
		} else {
			box.Style(
				s.Background(s.Palette.Background),
				s.BorderWidth(1),
				s.BorderColor(s.Palette.BorderStrong),
			)
		}

		box.Children(func() {
			// Single-item Quote Preview Strip (slides in at top inside composer box)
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
						s.Padding(8, 12, 6, 14),
						s.BorderWidth(0, 0, 1, 0),
						s.BorderColor(s.Palette.Border),
						s.Align(s.Center),
						s.Justify(s.SpaceBetween),
						s.Gap(8),
					).Children(func() {
						ui.Row().Style(
							s.Grow(1),
							s.MinWidth(0),
							s.BorderWidth(0, 0, 0, 2),
							s.BorderColor(s.Palette.Accent),
							s.PaddingLeft(8),
						).Children(func() {
							ui.Textf("正在引用 %s (#%d)：%s", who, qt.Seq, truncateText(qt.Content, 72)).Style(
								s.FontSize(11.5),
								s.TextColor(s.Palette.TextMuted),
								s.SingleLine(true),
								s.Grow(1),
							)
						})
						renderIconButton(sh, "取消引用", "取消引用", "xmark", svgClose, 12, false, func() {
							sh.App.QuoteTarget.Set(nil)
						})
					})
				})
			})

			// Input row: Clean TextArea + Send / Stop button (NO gray hint footer!)
			ui.Row().Style(
				s.Width(s.Fill),
				s.Align(s.End),
				s.Gap(8),
				s.Padding(7, 8, 7, 14),
			).Children(func() {
				ta := ui.TextArea(sh.App.ComposerText).
					Lines(1, 5).
					Placeholder("给 " + bot.Name + " 发消息…").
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
				ta.Style(
					s.Grow(1),
					s.MinHeight(30),
					s.Padding(5, 2),
					s.Background(s.Transparent),
					s.BorderWidth(0),
				)

				ui.Show(func() bool { return sh.App.StreamingBotIDs.Get()[bot.ID] }, func() {
					ui.ButtonBase().
						Label("停止生成").
						Tooltip("停止生成").
						Style(
							s.Size(30),
							s.Radius(sendRadius),
							s.Background(s.Palette.Danger),
							s.Align(s.Center),
							s.Justify(s.Center),
							s.NoShrink(true),
						).
						OnClick(doStop).
						Children(func() {
							renderIcon(sh, "stop.fill", svgStopSquare, 12, s.Palette.AccentText)
						})
				}, func() {
					ui.ButtonBase().
						Label("发送").
						Tooltip("发送").
						Disabled(sh.App.OfflineMode).
						Style(
							s.Size(30),
							s.Radius(sendRadius),
							s.Background(s.Palette.Accent),
							s.Hover(s.Background(s.Palette.AccentHover)),
							s.Align(s.Center),
							s.Justify(s.Center),
							s.NoShrink(true),
						).
						OnClick(doSend).
						Children(func() {
							renderIcon(sh, "arrow.up", svgArrowUp, 14, s.Palette.AccentText)
						})
				})
			})
		})
	})
}
