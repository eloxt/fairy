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
	renderComposerForBot(sh, bot, mainWindowChatBindings(sh))
}

func renderComposerForBot(sh *ShellUI, bot protocol.BotDTO, bindings chatViewBindings) {
	sendErr := ui.NewSignal("")

	doSend := func() {
		if sh.App.OfflineMode.Peek() {
			sendErr.Set("当前处于离线只读模式")
			return
		}
		if sh.App.StreamingBotIDs.Peek()[bot.ID] {
			return
		}
		text := strings.TrimSpace(bindings.ComposerText.Peek())
		if text == "" {
			return
		}
		var replyToID *string
		if qt := bindings.QuoteTarget.Peek(); qt != nil {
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
		s.MaxWidth(680),
		s.AlignSelf(s.Center),
		s.Gap(6),
	).Children(func() {
		ui.Show(func() bool { return sendErr.Get() != "" }, func() {
			flatInlineNoticeSig(s.Palette.Danger, dangerSoftColor(), sendErr)
		})

		// V4.2 Pure-White Floating Capsule Composer: static neutral 1px border in all focus states (no focus highlight ring)
		ui.Column().Label("消息输入框容器").Style(
			s.Width(s.Fill),
			s.Radius(24),
			s.Background(elevatedSurfaceColor()),
			s.BorderWidth(1),
			s.BorderColor(btnBorderColor()),
			composerPillShadow(),
			s.Overflow(s.Clip),
		).Children(func() {
			// Single-item Quote Preview Strip (#8: smooth 180ms vertical collapse/expand)
			ui.Show(func() bool { return bindings.QuoteTarget.Get() != nil }, func() {
				ui.Box().Style(
					s.Width(s.Fill),
					s.Padding(8, 10, 2, 12),
					ui.Animate(&ui.Transition{Opacity: true, Animation: animQuote180}),
					s.Enter(s.Collapse(true), s.Opacity(0)),
					s.Exit(s.Collapse(true), s.Opacity(0)),
				).Children(func() {
					ui.Dynamic(func() {
						qt := bindings.QuoteTarget.Get()
						if qt == nil {
							return
						}
						who := botSyncedName(sh, bot.ID, bot.Name)
						if qt.Role == protocol.MessageRoleUser {
							who = "我"
						}
						ui.Row().Style(
							s.Width(s.Fill),
							s.Padding(5, 8, 5, 10),
							s.Radius(0, 8, 8, 0),
							s.Background(hoverSurfaceColor()),
							s.BorderWidth(0, 0, 0, 2.5),
							s.Dynamic(func() s.Attr {
								return s.BorderColor(botAccentColor(sh, bot.ID))
							}),
							s.Align(s.Center),
							s.Justify(s.SpaceBetween),
							s.Gap(8),
						).Children(func() {
							ui.Textf("正在引用 %s (#%d)：%s", who, qt.Seq, truncateText(qt.Content, 72)).Style(
								s.FontSize(12),
								s.TextColor(s.Palette.TextMuted),
								s.SingleLine(true),
								s.Grow(1),
							)
							renderIconButton(sh, "取消引用", "取消引用", "xmark", svgClose, 12, false, func() {
								bindings.QuoteTarget.Set(nil)
							})
						})
					})
				})
			})

			// Input row: Compact TextAreaBase (no default focus border/ring, exact 20px line height + 6px vertical padding = 32px matching Send button)
			ui.Row().Style(
				s.Width(s.Fill),
				s.Align(s.End),
				s.Gap(8),
				s.Padding(6, 7, 6, 15),
			).Children(func() {
				ta := ui.TextAreaBase(bindings.ComposerText).
					Lines(1, 5).
					Placeholder("给 " + bot.Name + " 发消息").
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
							if qt := bindings.QuoteTarget.Peek(); qt != nil {
								qID = qt.ID
							}
							_ = sh.App.Store.SaveDraft(u.ID, bot.ID, model.LocalDraft{
								Content:          bindings.ComposerText.Peek(),
								ReplyToMessageID: qID,
								UpdatedAt:        time.Now().UTC(),
							})
						}
					})
				ui.Effect(func() {
					ta.Placeholder("给 " + botSyncedName(sh, bot.ID, bot.Name) + " 发消息")
				})
				ta.FocusRing(false)
				ta.Style(
					s.Grow(1),
					s.MinHeight(0),
					s.Padding(5, 2, 7, 2),
					s.FontSize(13.5),
					s.LineHeight(20.0/13.5),
					s.TextColor(s.Palette.Text),
					s.Background(s.Transparent),
					s.BorderWidth(0),
				)

				// Send / Stop circular button following BotDTO.AvatarColor dual-mode bubble palette with smooth icon transition (#6)
				ui.Show(func() bool { return sh.App.StreamingBotIDs.Get()[bot.ID] }, func() {
					ui.ButtonBase().
						Label("停止生成").
						Tooltip("停止生成").
						Style(
							s.Size(32),
							s.Radius(999),
							s.Dynamic(func() s.Attr {
								return s.Background(botBubbleColor(sh, bot.ID))
							}),
							s.Hover(s.Opacity(0.9)),
							s.Pressed(s.Scale(0.92)),
							s.Align(s.Center),
							s.Justify(s.Center),
							s.NoShrink(true),
							ui.Animate(&ui.Transition{Colors: true, Opacity: true, Pose: true, Animation: animPop200}),
							s.Enter(s.Opacity(0.5), s.Scale(0.85)),
						).
						OnClick(doStop).
						Children(func() {
							ui.Dynamic(func() {
								renderIcon(sh, "stop.fill", svgStopSquare, 11.5, botBubbleTextColor(sh, bot.ID))
							})
						})
				}, func() {
					ui.ButtonBase().
						Label("发送").
						Tooltip("发送").
						Disabled(sh.App.OfflineMode).
						Style(
							s.Size(32),
							s.Radius(999),
							s.Dynamic(func() s.Attr {
								hasText := strings.TrimSpace(bindings.ComposerText.Get()) != ""
								if hasText && !sh.App.OfflineMode.Get() {
									return s.Background(botBubbleColor(sh, bot.ID))
								}
								return s.Background(idleSendBgColor())
							}),
							s.Hover(s.Opacity(0.92)),
							s.Pressed(s.Scale(0.92)),
							s.Align(s.Center),
							s.Justify(s.Center),
							s.NoShrink(true),
							ui.Animate(&ui.Transition{Colors: true, Opacity: true, Pose: true, Animation: animPop200}),
							s.Enter(s.Opacity(0.5), s.Scale(0.85)),
						).
						OnClick(doSend).
						Children(func() {
							ui.Dynamic(func() {
								hasText := strings.TrimSpace(bindings.ComposerText.Get()) != ""
								col := textTertiaryColor()
								if hasText && !sh.App.OfflineMode.Get() {
									col = botBubbleTextColor(sh, bot.ID)
								}
								renderIcon(sh, "arrow.up", svgArrowUp, 14.5, col)
							})
						})
				})
			})
		})
	})
}
