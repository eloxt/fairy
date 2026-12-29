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
	ctx := ui.Current()
	sendErr := ui.NewSignal("")
	botState := sh.App.BotState(bot.ID)

	visionBlocked := func(reactive bool) bool {
		if botState == nil {
			return false
		}
		var drafts []model.DraftAttachment
		var supportsVision bool
		if reactive {
			drafts = botState.DraftAttachments.Get()
			supportsVision = sh.App.ActiveModelSupportsVision.Get()
		} else {
			drafts = botState.DraftAttachments.Peek()
			supportsVision = sh.App.ActiveModelSupportsVision.Peek()
		}
		return !supportsVision && model.DraftNeedsVision(drafts)
	}

	canSend := func(reactive bool) bool {
		var offline, streaming bool
		var text string
		var drafts []model.DraftAttachment
		if reactive {
			offline = sh.App.OfflineMode.Get()
			streaming = sh.App.StreamingBotIDs.Get()[bot.ID]
			text = strings.TrimSpace(bindings.ComposerText.Get())
			if botState != nil {
				drafts = botState.DraftAttachments.Get()
			}
		} else {
			offline = sh.App.OfflineMode.Peek()
			streaming = sh.App.StreamingBotIDs.Peek()[bot.ID]
			text = strings.TrimSpace(bindings.ComposerText.Peek())
			if botState != nil {
				drafts = botState.DraftAttachments.Peek()
			}
		}
		if offline || streaming {
			return false
		}
		if model.DraftHasUploading(drafts) || model.DraftHasFailed(drafts) {
			return false
		}
		if visionBlocked(reactive) {
			return false
		}
		return text != "" || len(drafts) > 0
	}

	doPickAttachments := func() {
		if sh.App.OfflineMode.Peek() {
			sendErr.Set("当前处于离线只读模式")
			return
		}
		if botState != nil && len(botState.DraftAttachments.Peek()) >= protocol.MaxAttachmentsPerMessage {
			botState.AttachmentNotice.Set(model.MaxAttachmentsExceededMessage)
			return
		}
		picker := sh.PickAttachmentFiles
		if picker == nil {
			picker = defaultPickAttachmentFiles
		}
		sendErr.Set("")
		go func(bID string) {
			paths, err := picker()
			if err != nil || len(paths) == 0 {
				return
			}
			_, _ = sh.App.EnqueueDraftAttachmentPaths(context.Background(), bID, paths)
		}(bot.ID)
	}

	doSend := func() {
		if sh.App.OfflineMode.Peek() {
			sendErr.Set("当前处于离线只读模式")
			return
		}
		if sh.App.StreamingBotIDs.Peek()[bot.ID] {
			return
		}
		if botState != nil {
			drafts := botState.DraftAttachments.Peek()
			if model.DraftHasUploading(drafts) {
				sendErr.Set("附件正在上传中，请稍候")
				return
			}
			if model.DraftHasFailed(drafts) {
				sendErr.Set("存在上传失败的附件，请先重试或移除")
				return
			}
		}
		if visionBlocked(false) {
			sendErr.Set(protocol.VisionUnsupportedMessage)
			return
		}
		text := strings.TrimSpace(bindings.ComposerText.Peek())
		hasDrafts := botState != nil && len(botState.DraftAttachments.Peek()) > 0
		if text == "" && !hasDrafts {
			return
		}
		var replyToID *string
		if qt := bindings.QuoteTarget.Peek(); qt != nil {
			id := qt.ID
			replyToID = &id
		}
		sendErr.Set("")
		if botState != nil {
			botState.AttachmentNotice.Set("")
		}
		go func() {
			if _, err := sh.App.SendComposerMessage(context.Background(), bot.ID, text, replyToID); err != nil {
				sh.App.RunOnUI(func() { sendErr.Set(err.Error()) })
				return
			}
			sh.clearDraftBitmapsForBot(bot.ID)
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
		// V2.1 Pre-send Vision Unsupported Warning Banner (never silently drops images)
		ui.Show(func() bool { return visionBlocked(true) }, func() {
			flatInlineNotice(memoryWarnColor(), warnSoftColor(), protocol.VisionUnsupportedMessage)
		})

		// V2.1 Attachment validation / folder-drop / limit notice
		if botState != nil {
			ui.Show(func() bool {
				msg := botState.AttachmentNotice.Get()
				return msg != "" && msg != protocol.VisionUnsupportedMessage
			}, func() {
				ui.Row().Style(
					s.Width(s.Fill),
					s.Background(warnSoftColor()),
					s.Radius(10),
					s.Padding(7, 10, 7, 12),
					s.Align(s.Center),
					s.Justify(s.SpaceBetween),
					s.Gap(8),
				).Children(func() {
					ui.Text(botState.AttachmentNotice).Style(
						s.FontSize(12),
						s.TextColor(memoryWarnColor()),
						s.Grow(1),
						s.LineHeight(1.4),
					)
					renderIconButton(sh, "关闭附件提示", "关闭", "xmark", svgClose, 11, false, func() {
						botState.AttachmentNotice.Set("")
					})
				})
			})
		}

		ui.Show(func() bool {
			msg := sendErr.Get()
			return msg != "" && !(msg == protocol.VisionUnsupportedMessage && visionBlocked(true))
		}, func() {
			flatInlineNoticeSig(s.Palette.Danger, dangerSoftColor(), sendErr)
		})

		// V2.5-A Pending Scheduled Send Strip (32px height, 10px radius, 6px gap above composer)
		ui.Dynamic(func() {
			ss, ok := sh.App.BotScheduledSends.Get()[bot.ID]
			if !ok || !ss.IsActive() {
				return
			}
			offline := sh.App.OfflineMode.Get()
			busy := sh.App.ScheduledSendBusyIDs.Get()[bot.ID]
			loc := model.LoadLocationOrLocal(sh.App.LocalTimezone())
			stripText := model.FormatScheduledSendStripText(ss, loc, time.Now())
			cancelTip := "取消自动发送"
			if offline {
				cancelTip = "离线状态下暂无法修改待发送计划"
			} else if busy {
				cancelTip = "正在处理自动发送计划…"
			}
			ui.Row().
				Label("待发送计划条").
				Style(
					s.Width(s.Fill),
					s.Height(32),
					s.Radius(9),
					s.Background(insetGroupBgColor()),
					s.BorderWidth(0.5),
					s.BorderColor(hairlineDefaultColor()),
					elevation1Shadow(),
					s.Padding(0, 12),
					s.Align(s.Center),
					s.Justify(s.SpaceBetween),
					s.Gap(8),
				).
				Children(func() {
					ui.Row().
						Tooltip(ss.Content).
						Style(s.Align(s.Center), s.Gap(7), s.Grow(1), s.MinWidth(0)).
						Children(func() {
							renderIcon(sh, "clock", svgClock, 14, s.Palette.TextMuted)
							ui.Text(stripText).Style(
								s.FontSize(12.5),
								s.TextColor(s.Palette.TextMuted),
								s.SingleLine(true),
								tnumAttr(),
							)
						})

					ui.ButtonBase().
						Label("取消自动发送").
						Tooltip(cancelTip).
						Disabled(offline || busy).
						Style(
							s.Padding(3, 6),
							s.Radius(6),
							s.Background(s.Transparent),
							s.Hover(s.Background(hoverSurfaceColor())),
							s.Pressed(s.Scale(0.95)),
							s.Disabled(s.Opacity(0.42)),
							s.NoShrink(true),
							ui.Animate(&ui.Transition{Colors: true, Pose: true, Animation: animPress120}),
						).
						OnClick(func() {
							if sh.App.OfflineMode.Peek() || sh.App.ScheduledSendBusyIDs.Peek()[bot.ID] {
								return
							}
							go func(bID string) {
								_ = sh.App.CancelScheduledSend(sh.App.SessionContext(), bID)
							}(bot.ID)
						}).
						Children(func() {
							ui.Text("取消").Style(
								s.FontSize(12),
								s.FontWeight(s.Medium),
								s.TextColor(s.Palette.TextMuted),
							)
						})
				})
		})

		// V6.0 Optical Floating Composer Dock (r16, 0.5dip hairline, Elevation 2 + restrained FocusWithin neutral halo)
		ui.Column().Label("消息输入框容器").Style(
			s.Width(s.Fill),
			s.Radius(16),
			s.Background(elevatedSurfaceColor()),
			s.BorderWidth(0.5),
			s.BorderColor(hairlineDefaultColor()),
			elevation2Shadow(),
			s.FocusWithin(
				s.BorderColor(hairlineStrongColor()),
				s.Shadow(
					s.BoxShadow{
						Spread: 3,
						Color:  s.LightDark(s.RGBA(0, 0, 0, 0.045), s.RGBA(255, 255, 255, 0.05)),
					},
					s.BoxShadow{
						Y:     10,
						Blur:  24,
						Color: s.LightDark(s.RGBA(0, 0, 0, 0.10), s.RGBA(0, 0, 0, 0.46)),
					},
					s.BoxShadow{
						Y:     2,
						Blur:  6,
						Color: s.LightDark(s.RGBA(0, 0, 0, 0.05), s.RGBA(0, 0, 0, 0.28)),
					},
					s.BoxShadow{
						Y:     0.5,
						Blur:  0,
						Color: s.LightDark(s.RGBA(255, 255, 255, 0.85), s.RGBA(255, 255, 255, 0.07)),
						Inset: true,
					},
				),
			),
			s.Overflow(s.Clip),
			ui.Animate(&ui.Transition{Colors: true, Shadow: true, Animation: animHover150}),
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
						previewText := model.BuildAttachmentPreview(qt.Content, qt.Attachments)
						ui.Row().Style(
							s.Width(s.Fill),
							s.Padding(5, 8, 5, 10),
							s.Radius(0, 8, 8, 0),
							s.Background(hoverSurfaceColor()),
							s.BorderWidth(0, 0, 0, 2.5),
							s.BorderColor(s.LightDark(s.Hex("#737373"), s.Hex("#8E8E8E"))),
							s.Align(s.Center),
							s.Justify(s.SpaceBetween),
							s.Gap(8),
						).Children(func() {
							ui.Textf("正在引用 %s (#%d)：%s", who, qt.Seq, truncateText(previewText, 72)).Style(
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

			// V2.1 Pending Attachment Queue (horizontal, up to 5 items above input)
			renderComposerAttachmentQueue(sh, bot.ID, botState)

			// Input row: Left compact '+' borderless button (28x28 r7) + TextAreaBase + Right circular Send/Stop button (28x28)
			ui.Row().Style(
				s.Width(s.Fill),
				s.Align(s.End),
				s.Gap(8),
				s.Padding(6, 7, 6, 8),
			).Children(func() {
				// V6.0 Left compact '+' Add Attachment button (28x28 r7 borderless)
				ui.ButtonBase().
					Label("添加附件").
					Tooltip("添加图片或文档").
					Disabled(func() bool {
						if sh.App.OfflineMode.Get() || sh.App.StreamingBotIDs.Get()[bot.ID] {
							return true
						}
						return botState != nil && len(botState.DraftAttachments.Get()) >= protocol.MaxAttachmentsPerMessage
					}).
					Style(
						s.Size(28),
						s.Radius(7),
						s.Background(s.Transparent),
						s.Hover(s.Background(hoverSurfaceColor())),
						pressScaleAttr(ctx),
						s.Disabled(s.Opacity(0.4)),
						s.Align(s.Center),
						s.Justify(s.Center),
						s.NoShrink(true),
						s.HitSlop(3),
						ui.Animate(&ui.Transition{Colors: true, Pose: true, Animation: animPress120}),
					).
					OnClick(doPickAttachments).
					Children(func() {
						renderIcon(sh, "plus", svgPlus, 15, s.Palette.TextMuted)
					})

				ta := ui.TextAreaBase(bindings.ComposerText).
					Lines(1, 5).
					Placeholder("给 " + bot.Name + " 发消息").
					OnPaste(func(text string) bool {
						if sh.App.OfflineMode.Peek() {
							return false
						}
						// 1. Prioritize clipboard file paths (Finder / Explorer copy of images or docs)
						readFiles := sh.ReadClipboardFiles
						if readFiles == nil {
							readFiles = defaultReadClipboardFiles
						}
						if files, err := readFiles(); err == nil && len(files) > 0 {
							paths := append([]string(nil), files...)
							go func(bID string, ps []string) {
								_, _ = sh.App.EnqueueDraftAttachmentPaths(context.Background(), bID, ps)
							}(bot.ID, paths)
							return true
						}
						// 2. When clipboard has no plain text, check clipboard image (screenshots)
						if text == "" {
							readImg := sh.ReadClipboardImage
							if readImg == nil {
								readImg = defaultReadClipboardImage
							}
							if imgBytes := readImg(); len(imgBytes) > 0 {
								raw := append([]byte(nil), imgBytes...)
								name := formatScreenshotFilename(time.Now())
								go func(bID, fn string, b []byte) {
									_, _ = sh.App.EnqueueDraftAttachmentBytes(context.Background(), bID, fn, b)
								}(bot.ID, name, raw)
								return true
							}
						}
						// 3. Normal text paste
						return false
					}).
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
							var readyAtts []protocol.AttachmentDTO
							for _, d := range sh.App.DraftAttachmentsForBot(bot.ID) {
								if d.Status == model.DraftAttachmentReady && d.DTO != nil && d.DTO.ID != "" {
									readyAtts = append(readyAtts, *d.DTO)
								}
							}
							_ = sh.App.Store.SaveDraft(u.ID, bot.ID, model.LocalDraft{
								Content:            bindings.ComposerText.Peek(),
								ReplyToMessageID:   qID,
								PendingAttachments: readyAtts,
								UpdatedAt:          time.Now().UTC(),
							})
						}
					})
				hasPendingApproval := ui.NewMemo(func() bool {
					for _, m := range bindings.Messages.Get() {
						for _, ap := range m.Approvals {
							if ap.Status == protocol.ToolApprovalPending {
								return true
							}
						}
					}
					return false
				})
				hasPendingQuestion := ui.NewMemo(func() bool {
					for _, m := range bindings.Messages.Get() {
						for _, q := range m.Questions {
							if q.Status == protocol.ToolQuestionPending {
								return true
							}
						}
					}
					return false
				})
				ui.Effect(func() {
					if hasPendingQuestion.Get() {
						ta.Placeholder("可直接回复提问内容…")
						return
					}
					if hasPendingApproval.Get() {
						ta.Placeholder("可直接回复确认、取消或修改要求…")
						return
					}
					ta.Placeholder("给 " + botSyncedName(sh, bot.ID, bot.Name) + " 发消息")
				})
				ta.FocusRing(false)
				ta.Style(
					s.Grow(1),
					s.MinHeight(0),
					s.Padding(4, 2, 4, 2),
					s.FontSize(13.5),
					s.LineHeight(20.0/13.5),
					s.TextColor(s.Palette.Text),
					s.Background(s.Transparent),
					s.BorderWidth(0),
				)

				// Send / Stop circular button (28x28): V5.5 unified pure monochrome across all bots
				ui.Show(func() bool { return sh.App.StreamingBotIDs.Get()[bot.ID] }, func() {
					ui.ButtonBase().
						Label("停止生成").
						Tooltip("停止生成").
						Style(
							s.Size(28),
							s.Radius(999),
							s.Background(s.Palette.Accent),
							s.Hover(s.Background(s.Palette.AccentHover)),
							s.Pressed(s.Background(s.Palette.AccentPressed)),
							pressScaleAttr(ctx),
							s.Align(s.Center),
							s.Justify(s.Center),
							s.NoShrink(true),
							s.HitSlop(3),
							ui.Animate(&ui.Transition{Colors: true, Opacity: true, Pose: true, Animation: animPop200}),
							s.Enter(s.Opacity(0.5), s.Scale(0.85)),
						).
						OnClick(doStop).
						Children(func() {
							renderIcon(sh, "stop.fill", svgStopSquare, 11, s.Palette.AccentText)
						})
				}, func() {
					ui.ButtonBase().
						Label("发送").
						Tooltip("发送").
						Disabled(func() bool { return !canSend(true) }).
						Style(
							s.Size(28),
							s.Radius(999),
							s.Dynamic(func() s.Attr {
								if canSend(true) {
									return s.Of(
										s.Background(s.Palette.Accent),
										s.Hover(s.Background(s.Palette.AccentHover)),
										s.Pressed(s.Background(s.Palette.AccentPressed)),
									)
								}
								return s.Background(idleSendBgColor())
							}),
							pressScaleAttr(ctx),
							s.Align(s.Center),
							s.Justify(s.Center),
							s.NoShrink(true),
							s.HitSlop(3),
							ui.Animate(&ui.Transition{Colors: true, Opacity: true, Pose: true, Animation: animPop200}),
							s.Enter(s.Opacity(0.5), s.Scale(0.85)),
						).
						OnClick(doSend).
						Children(func() {
							ui.Dynamic(func() {
								col := idleSendIconColor()
								if canSend(true) {
									col = s.Palette.AccentText
								}
								renderIcon(sh, "arrow.up", svgArrowUp, 14, col)
							})
						})
				})
			})
		})
	})
}
