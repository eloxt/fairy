package main

import (
	"context"
	"fmt"
	"strings"
	"time"

	"github.com/egoist/mygo/plugins/glass"
	s "github.com/egoist/mygo/style"
	"github.com/egoist/mygo/ui"
	"github.com/egoist/mygo/ui/markdown"

	"github.com/eloxt/fairy/desktop/model"
	"github.com/eloxt/fairy/shared/protocol"
)

type timelineRow struct {
	Key       string
	IsDate    bool
	DateLabel string
	Message   protocol.MessageDTO
	IsLatestA bool
}

type chatHeaderMeta struct {
	ID      string
	Name    string
	Avatar  string
	ModelID string
}

func renderChatArea(sh *ShellUI) {
	// Subscribe only to active bot ID presence so background unread updates on Bots
	// never tear down the chat header, search bar, timeline, or composer.
	activeBotID := ui.NewMemo(func() string {
		id := sh.App.SelectedBotID.Get()
		if id == "" {
			return ""
		}
		for _, b := range sh.App.Bots.Get() {
			if b.ID == id {
				return b.ID
			}
		}
		return ""
	})

	isMac := sh.IsMacOS()

	ui.Box().Style(
		s.Grow(1),
		s.MinWidth(0),
		s.Height(s.Fill),
		s.Background(s.Palette.Background),
		s.Overflow(s.Clip),
	).Children(func() {
		ui.Dynamic(func() {
			botID := activeBotID.Get()
			bot := sh.App.BotByID(botID)
			if bot == nil {
				if isMac {
					ui.Box().Style(
						s.Position(s.Absolute),
						s.Top(0), s.Left(0), s.Right(0),
						s.Height(48),
						s.ZIndex(5),
					).DragWindow()
				}
				ui.Column().Style(
					s.Width(s.Fill),
					s.Height(s.Fill),
					s.Align(s.Center),
					s.Justify(s.Center),
					s.Gap(12),
				).Children(func() {
					ui.Text("选择或新建一个助手开始对话").Style(
						s.FontSize(14),
						s.TextColor(s.Palette.TextMuted),
					)
					primaryActionBtn(sh, "新建助手", nil, func() {
						sh.NewBotDialogOpen.Set(true)
					})
				})
				return
			}

			b := *bot
			if isMac {
				// macOS V3: Full-height timeline with Liquid Glass floating top/bottom capsules + progressive blur & ScrollEdge
				renderChatTimeline(sh, b, true)

				// Top progressive backdrop blur + soft scroll edge behind floating pills
				ui.Box().Style(
					s.Position(s.Absolute),
					s.Top(0), s.Left(0), s.Right(0),
					s.Height(72),
					s.ZIndex(3),
				).PassThrough(true).Material(glass.Blur{
					Radius: 6,
					Mask:   &ui.LinearGradient{From: s.RGB(0, 0, 0), To: s.Transparent, Angle: 180, Start: 0.25, End: 1},
				})
				ui.Box().Style(
					s.Position(s.Absolute),
					s.Top(0), s.Left(0), s.Right(0),
					s.Height(64),
					s.ZIndex(4),
				).PassThrough(true).Material(glass.ScrollEdge{})

				// Top 48px draggable window strip behind floating header capsules
				ui.Box().Style(
					s.Position(s.Absolute),
					s.Top(0), s.Left(0), s.Right(0),
					s.Height(48),
					s.ZIndex(5),
				).DragWindow()

				// Floating Liquid Glass Header Capsules
				renderMacFloatingChatHeader(sh, b)

				// Bottom progressive backdrop blur + soft scroll edge behind floating glass composer
				ui.Box().Style(
					s.Position(s.Absolute),
					s.Bottom(0), s.Left(0), s.Right(0),
					s.Height(86),
					s.ZIndex(3),
				).PassThrough(true).Material(glass.Blur{
					Radius: 6,
					Mask:   &ui.LinearGradient{From: s.RGB(0, 0, 0), To: s.Transparent, Angle: 0, Start: 0.25, End: 1},
				})
				ui.Box().Style(
					s.Position(s.Absolute),
					s.Bottom(0), s.Left(0), s.Right(0),
					s.Height(76),
					s.ZIndex(4),
				).PassThrough(true).Material(glass.ScrollEdge{Bottom: true})

				// Floating Liquid Glass Composer (top padding preserves full top shadow & 360-degree glass rim)
				ui.Box().Style(
					s.Position(s.Absolute),
					s.Bottom(0), s.Left(0), s.Right(0),
					s.ZIndex(6),
					s.Padding(8, 20, 14, 20),
				).PassThrough(true).Children(func() {
					renderComposer(sh, b, true)
				})
				return
			}

			// Windows 11 V3: Flush 48px docked toolbar + timeline + clean docked composer
			ui.Column().Style(s.Width(s.Fill), s.Height(s.Fill)).Children(func() {
				renderWindowsChatHeader(sh, b)
				renderChatTimeline(sh, b, false)
				ui.Box().Style(s.Width(s.Fill), s.Padding(8, 18, 14, 18), s.NoShrink(true)).Children(func() {
					renderComposer(sh, b, false)
				})
			})
		})
	})
}

func newChatHeaderMetaMemo(sh *ShellUI, initialBot protocol.BotDTO) *ui.Memo[chatHeaderMeta] {
	botID := initialBot.ID
	return ui.NewMemo(func() chatHeaderMeta {
		for _, b := range sh.App.Bots.Get() {
			if b.ID == botID {
				mid := ""
				if b.ModelID != nil {
					mid = *b.ModelID
				}
				return chatHeaderMeta{ID: b.ID, Name: b.Name, Avatar: b.Avatar, ModelID: mid}
			}
		}
		mid := ""
		if initialBot.ModelID != nil {
			mid = *initialBot.ModelID
		}
		return chatHeaderMeta{ID: initialBot.ID, Name: initialBot.Name, Avatar: initialBot.Avatar, ModelID: mid}
	})
}

func renderMacFloatingChatHeader(sh *ShellUI, initialBot protocol.BotDTO) {
	botID := initialBot.ID
	headerMeta := newChatHeaderMetaMemo(sh, initialBot)
	searchQuery := ui.NewSignal("")
	searchHits := ui.NewSignalFunc([]protocol.SearchMessageHitDTO(nil), nil)

	runLocalSearch := func() {
		q := strings.TrimSpace(searchQuery.Peek())
		if q == "" {
			searchHits.Set(nil)
			return
		}
		targetBotID := botID
		go func() {
			resp, err := sh.App.Client.SearchMessages(context.Background(), q, &targetBotID, 15)
			if err != nil {
				return
			}
			sh.App.RunOnUI(func() { searchHits.Set(resp.Hits) })
		}()
	}

	// Floating top bar row (pass-through between left & right pills)
	ui.Row().Style(
		s.Position(s.Absolute),
		s.Top(0), s.Left(0), s.Right(0),
		s.Height(60),
		s.ZIndex(6),
		s.Padding(10, 16, 4, 20),
		s.Align(s.Center),
		s.Justify(s.SpaceBetween),
	).PassThrough(true).Children(func() {
		// Left Floating Glass Title Capsule: Avatar + Bot Name + Quiet Model Name (zero badges, zero bio subtitle)
		applyLiquidGlass(ui.Row().Style(
			s.Padding(5, 13, 5, 6),
			s.Radius(999),
			s.Align(s.Center),
			s.Gap(8),
		), false).Children(func() {
			ui.Dynamic(func() {
				meta := headerMeta.Get()
				models := sh.App.Models.Get()
				snap := protocol.BotDTO{ID: meta.ID, Name: meta.Name}
				if meta.ModelID != "" {
					mid := meta.ModelID
					snap.ModelID = &mid
				}
				modelLabel := botDisplayModelName(snap, models)
				streaming := sh.App.StreamingBotIDs.Get()[botID]

				renderBotAvatar(sh, meta.ID, meta.Avatar, meta.Name, 24, true)
				ui.Text(meta.Name).Style(s.FontSize(13), s.FontWeight(s.Semibold), s.TextColor(s.Palette.Text), s.SingleLine(true), s.MaxWidth(220))
				ui.Text(modelLabel).Style(s.FontSize(11.5), s.TextColor(textTertiaryColor()), s.SingleLine(true), s.MaxWidth(160))
				if streaming {
					statusDot(s.Palette.Accent).Tooltip("生成中")
				}
			})
		})

		// Right Floating Glass Tools Capsule: Search + Inspector Toggle
		applyLiquidGlass(ui.Row().Style(
			s.Padding(3),
			s.Radius(999),
			s.Align(s.Center),
			s.Gap(2),
		), false).Children(func() {
			ui.Dynamic(func() {
				sOpen := sh.ChatSearchOpen.Get()
				iOpen := sh.InspectorOpen.Get()
				renderIconButton(sh, "查找", "在当前对话中查找 (⌘F)", "magnifyingglass", svgSearch, 14.5, sOpen, func() {
					sh.ChatSearchOpen.Set(!sh.ChatSearchOpen.Peek())
				})
				renderIconButton(sh, "记忆与设置", "切换右侧栏 (⌘\\)", "sidebar.trailing", svgPanelRight, 14.5, iOpen, func() {
					sh.InspectorOpen.Set(!sh.InspectorOpen.Peek())
				})
			})
		})
	})

	// Floating Liquid Glass In-Chat Search Capsule
	ui.Show(sh.ChatSearchOpen, func() {
		ui.Column().Style(
			s.Position(s.Absolute),
			s.Top(58), s.Left(20), s.Right(20),
			s.ZIndex(7),
			s.Gap(6),
		).Children(func() {
			applyLiquidGlass(ui.Row().Style(
				s.Width(s.Fill),
				s.Padding(6, 12),
				s.Radius(999),
				s.Align(s.Center),
				s.Gap(8),
			), false).Children(func() {
				renderIcon(sh, "magnifyingglass", svgSearch, 13.5, textTertiaryColor())
				ui.SearchField(searchQuery).Placeholder("查找消息…").OnSubmit(runLocalSearch).Style(s.Grow(1))
				ui.Dynamic(func() {
					if n := len(searchHits.Get()); n > 0 {
						ui.Textf("%d 条", n).Style(s.FontSize(11), s.TextColor(textTertiaryColor()), tnumAttr())
					}
				})
				textLinkBtn("查找", s.Palette.Accent, runLocalSearch)
				renderIconButton(sh, "关闭查找", "关闭", "xmark", svgClose, 12, false, func() {
					sh.ChatSearchOpen.Set(false)
					searchHits.Set(nil)
				})
			})
			renderSearchHitsOverlay(sh, searchHits, true)
		})
	})
}

func renderWindowsChatHeader(sh *ShellUI, initialBot protocol.BotDTO) {
	botID := initialBot.ID
	headerMeta := newChatHeaderMetaMemo(sh, initialBot)
	searchQuery := ui.NewSignal("")
	searchHits := ui.NewSignalFunc([]protocol.SearchMessageHitDTO(nil), nil)

	runLocalSearch := func() {
		q := strings.TrimSpace(searchQuery.Peek())
		if q == "" {
			searchHits.Set(nil)
			return
		}
		targetBotID := botID
		go func() {
			resp, err := sh.App.Client.SearchMessages(context.Background(), q, &targetBotID, 15)
			if err != nil {
				return
			}
			sh.App.RunOnUI(func() { searchHits.Set(resp.Hits) })
		}()
	}

	ui.Column().Style(s.Width(s.Fill), s.NoShrink(true)).Children(func() {
		ui.Row().Style(
			s.Width(s.Fill),
			s.Height(48),
			s.Padding(0, 14, 0, 20),
			s.Align(s.Center),
			s.Justify(s.SpaceBetween),
			s.BorderWidth(0, 0, 1, 0),
			s.BorderColor(s.Palette.Border),
		).Children(func() {
			ui.Dynamic(func() {
				meta := headerMeta.Get()
				models := sh.App.Models.Get()
				snap := protocol.BotDTO{ID: meta.ID, Name: meta.Name}
				if meta.ModelID != "" {
					mid := meta.ModelID
					snap.ModelID = &mid
				}
				modelLabel := botDisplayModelName(snap, models)
				streaming := sh.App.StreamingBotIDs.Get()[botID]

				ui.Row().Style(s.Align(s.Center), s.Gap(8), s.MinWidth(0), s.Grow(1)).Children(func() {
					renderBotAvatar(sh, meta.ID, meta.Avatar, meta.Name, 24, true)
					ui.Text(meta.Name).Style(s.FontSize(13.5), s.FontWeight(s.Semibold), s.TextColor(s.Palette.Text), s.SingleLine(true))
					ui.Text(modelLabel).Style(s.FontSize(12), s.TextColor(textTertiaryColor()), s.SingleLine(true))
					if streaming {
						statusDot(s.Palette.Accent).Tooltip("生成中")
					}
				})
			})

			ui.Row().Style(s.Align(s.Center), s.Gap(4)).Children(func() {
				ui.Dynamic(func() {
					sOpen := sh.ChatSearchOpen.Get()
					iOpen := sh.InspectorOpen.Get()
					renderIconButton(sh, "查找", "查找 (Ctrl+F)", "magnifyingglass", svgSearch, 14.5, sOpen, func() {
						sh.ChatSearchOpen.Set(!sh.ChatSearchOpen.Peek())
					})
					renderIconButton(sh, "记忆与设置", "切换右侧栏 (Ctrl+\\)", "sidebar.trailing", svgPanelRight, 14.5, iOpen, func() {
						sh.InspectorOpen.Set(!sh.InspectorOpen.Peek())
					})
				})
			})
		})

		// Docked Windows 11 In-Chat Search Strip
		ui.Show(sh.ChatSearchOpen, func() {
			ui.Column().Style(
				s.Width(s.Fill),
				s.Background(subtleFillColor()),
				s.BorderWidth(0, 0, 1, 0),
				s.BorderColor(s.Palette.Border),
				s.Padding(7, 16),
				s.Gap(6),
			).Children(func() {
				ui.Row().Style(s.Width(s.Fill), s.Align(s.Center), s.Gap(8)).Children(func() {
					renderIcon(sh, "magnifyingglass", svgSearch, 13.5, textTertiaryColor())
					ui.SearchField(searchQuery).Placeholder("查找消息…").OnSubmit(runLocalSearch).Style(s.Grow(1))
					textLinkBtn("查找", s.Palette.Accent, runLocalSearch)
					renderIconButton(sh, "关闭查找", "关闭", "xmark", svgClose, 12, false, func() {
						sh.ChatSearchOpen.Set(false)
						searchHits.Set(nil)
					})
				})
				renderSearchHitsOverlay(sh, searchHits, false)
			})
		})
	})
}

func renderSearchHitsOverlay(sh *ShellUI, searchHits *ui.Signal[[]protocol.SearchMessageHitDTO], floatingGlass bool) {
	ui.Dynamic(func() {
		hits := searchHits.Get()
		if len(hits) == 0 {
			return
		}
		box := ui.ScrollView().Style(
			s.MaxHeight(160),
			s.Width(s.Fill),
			s.Radius(10),
			s.Padding(4),
		)
		if floatingGlass {
			applyLiquidGlass(box, false)
		} else {
			box.Style(s.Background(s.Palette.Background), s.BorderWidth(1), s.BorderColor(s.Palette.Border))
		}
		box.Children(func() {
			ui.Column().Style(s.Gap(2), s.Width(s.Fill)).Children(func() {
				for _, h := range hits {
					hit := h
					ui.Row().Style(
						s.Width(s.Fill),
						s.Padding(6, 10),
						s.Radius(6),
						s.Align(s.Center),
						s.Justify(s.SpaceBetween),
						s.Gap(8),
						s.Hover(s.Background(s.Palette.SurfaceHover)),
					).OnClick(func() {
						go func() {
							_ = sh.App.JumpToMessage(context.Background(), hit.Message.BotID, hit.Message.Seq)
						}()
					}).Children(func() {
						ui.Textf("#%d · %s", hit.Message.Seq, truncateText(hit.Snippet, 64)).Style(
							s.FontSize(12), s.TextColor(s.Palette.Text), s.Grow(1), s.SingleLine(true),
						)
						ui.Text(formatShortTime(hit.Message.CreatedAt)).Style(
							s.FontSize(11), s.TextColor(textTertiaryColor()), tnumAttr(),
						)
					})
				}
			})
		})
	})
}

func renderChatTimeline(sh *ShellUI, bot protocol.BotDTO, floatingChrome bool) {
	rowsMemo := ui.NewMemoFunc(func() []timelineRow {
		msgs := sh.App.Messages.Get()
		var latestAssistantID string
		for i := len(msgs) - 1; i >= 0; i-- {
			if msgs[i].Role == protocol.MessageRoleAssistant && msgs[i].Status != protocol.MessageStatusSuperseded {
				latestAssistantID = msgs[i].ID
				break
			}
		}

		var rows []timelineRow
		var prevTime *time.Time
		for _, m := range msgs {
			if m.Status == protocol.MessageStatusSuperseded {
				continue
			}
			if !m.CreatedAt.IsZero() && (prevTime == nil || !sameLocalDate(*prevTime, m.CreatedAt)) {
				tCopy := m.CreatedAt
				prevTime = &tCopy
				rows = append(rows, timelineRow{
					Key:       "date:" + formatDateSeparator(m.CreatedAt) + ":" + fmt.Sprintf("%d", m.Seq),
					IsDate:    true,
					DateLabel: formatDateSeparator(m.CreatedAt),
				})
			}
			rows = append(rows, timelineRow{
				Key:       "msg:" + m.ID,
				Message:   m,
				IsLatestA: m.ID == latestAssistantID,
			})
		}
		return rows
	}, nil)

	topPad := float32(16)
	botPad := float32(16)
	if floatingChrome {
		topPad = 68
		botPad = 98
	}

	ui.Column().Style(s.Grow(1), s.Width(s.Fill), s.Height(s.Fill), s.MinHeight(0)).Children(func() {
		ui.Show(func() bool { return len(rowsMemo.Get()) == 0 }, func() {
			ui.Column().Style(
				s.Grow(1),
				s.Width(s.Fill),
				s.Align(s.Center),
				s.Justify(s.Center),
				s.Gap(8),
				s.Padding(topPad, 24, botPad, 24),
			).Children(func() {
				renderBotAvatar(sh, bot.ID, bot.Avatar, bot.Name, 40, true)
				ui.Text(bot.Name).Style(s.FontSize(16), s.FontWeight(s.Semibold), s.TextColor(s.Palette.Text))
				if strings.TrimSpace(bot.Bio) != "" {
					ui.Text(bot.Bio).Style(s.FontSize(12.5), s.TextColor(s.Palette.TextMuted))
				}
			})
		}, func() {
			ui.Show(sh.App.HasMoreBefore, func() {
				ui.Row().Style(s.Width(s.Fill), s.Justify(s.Center), s.Padding(topPad, 0, 4, 0)).Children(func() {
					textLinkBtn("加载更早消息", s.Palette.TextMuted, func() {
						go func() { _ = sh.App.LoadOlderMessages(context.Background(), bot.ID) }()
					})
				})
			})

			list := ui.List(rowsMemo, func(r timelineRow) string { return r.Key }, func(r timelineRow, _ ui.ListRow) {
				if r.IsDate {
					ui.Row().Style(s.Width(s.Fill), s.Justify(s.Center), s.Padding(12, 0, 6, 0)).Children(func() {
						ui.Text(r.DateLabel).Style(
							s.FontSize(11),
							s.TextColor(textTertiaryColor()),
							tnumAttr(),
						)
					})
					return
				}
				renderMessageRow(sh, bot, r.Message, r.IsLatestA)
			})
			list.EstimatedRowHeight(88).FollowEnd().Style(
				s.Grow(1),
				s.Width(s.Fill),
				s.Dynamic(func() s.Attr {
					padT := topPad
					if sh.App.HasMoreBefore.Get() {
						padT = 8
					}
					return s.Padding(padT, 26, botPad, 26)
				}),
			)
		})
	})
}

func renderMessageRow(sh *ShellUI, bot protocol.BotDTO, msg protocol.MessageDTO, isLatestAssistant bool) {
	m := msg
	isUser := m.Role == protocol.MessageRoleUser
	isMac := sh.IsMacOS()

	peekLiveRun := func() *model.ActiveRunStream {
		if run := sh.App.ActiveRunForBot(bot.ID); run != nil {
			if _, asstID := run.GetMessageIDs(); asstID == m.ID {
				return run
			}
		}
		return nil
	}
	liveRunForMsg := func() *model.ActiveRunStream {
		_ = sh.App.ActiveRunVersion.Get()
		return peekLiveRun()
	}

	align := s.Start
	if isUser {
		align = s.End
	}

	ui.Column().Group().Style(
		s.Width(s.Fill),
		s.Align(align),
		s.Padding(8, 0),
		s.Gap(5),
	).ContextMenu(func(menu *ui.Menu) {
		menu.Item("引用").OnClick(func() {
			cp := m
			sh.App.QuoteTarget.Set(&cp)
		})
		menu.Item("复制").OnClick(func() {
			copyMessageToClipboard(sh, m, peekLiveRun())
		})
		if isLatestAssistant && peekLiveRun() == nil && !sh.App.StreamingBotIDs.Peek()[bot.ID] {
			menu.Item("重新生成").OnClick(func() {
				go func() { _, _ = sh.App.RegenerateLatest(context.Background(), bot.ID, m.ID) }()
			})
		}
	}).Children(func() {
		if isUser {
			// User message: soft accent-tinted bubble, NO border unless highlighted reactively
			rad := s.Radius(8, 8, 2, 8)
			if isMac {
				rad = s.Radius(16, 16, 5, 16)
			}
			ui.Column().Style(
				s.MaxWidth(560),
				s.Background(userBubbleColor(isMac)),
				rad,
				s.Padding(9, 14),
				s.Gap(6),
				s.Dynamic(func() s.Attr {
					if sh.App.HighlightedSeq.Get() == m.Seq && m.Seq > 0 {
						return s.Of(s.BorderWidth(1.5), s.BorderColor(s.Palette.Accent))
					}
					return s.BorderWidth(0)
				}),
			).Children(func() {
				if m.ReplyToPreview != nil {
					renderQuotePreviewInline(sh, bot, *m.ReplyToPreview)
				}
				ui.Text(m.Content).Selectable().Style(
					s.FontSize(13),
					s.LineHeight(1.56),
					s.TextColor(s.Palette.Text),
				)
				if m.Status == protocol.MessageStatusFailed {
					ui.Text("发送失败").Style(s.FontSize(11), s.TextColor(s.Palette.Danger))
				} else if m.Status == protocol.MessageStatusStopped {
					ui.Text("已停止").Style(s.FontSize(11), s.TextColor(textTertiaryColor()))
				}
			})

			renderMessageHoverBar(sh, bot, m, liveRunForMsg, peekLiveRun, isUser, isLatestAssistant)
			return
		}

		// Assistant message: Borderless open document layout (reactive highlight via HighlightedSeq)
		ui.Row().Style(
			s.MaxWidth(740),
			s.Align(s.Start),
			s.Gap(11),
			s.Dynamic(func() s.Attr {
				if sh.App.HighlightedSeq.Get() == m.Seq && m.Seq > 0 {
					return s.Of(s.BorderWidth(0, 0, 0, 2), s.BorderColor(s.Palette.Accent), s.PaddingLeft(10))
				}
				return s.Of(s.BorderWidth(0), s.PaddingLeft(0))
			}),
		).Children(func() {
			ui.Box().Style(s.MarginTop(2), s.NoShrink(true)).Children(func() {
				renderBotAvatar(sh, bot.ID, bot.Avatar, bot.Name, 24, true)
			})
			ui.Column().Style(s.Grow(1), s.MinWidth(0), s.Gap(6)).Children(func() {
				if m.ReplyToPreview != nil {
					renderQuotePreviewInline(sh, bot, *m.ReplyToPreview)
				}

				// Minimal collapsible recall indicator (borderless quiet text, reactively tracks liveRun)
				ui.Dynamic(func() {
					meta := m.RecallMeta
					if liveRun := liveRunForMsg(); liveRun != nil {
						if lm := liveRun.RecallMeta.Get(); lm != nil {
							meta = lm
						}
					}
					if meta == nil {
						return
					}
					open := ui.NewSignal(false)
					count := meta.ColdMemoryCount + meta.HistorySegmentCount
					if count == 0 {
						count = len(meta.Items)
					}
					label := meta.Summary
					if label == "" {
						label = fmt.Sprintf("%d 条上下文", count)
					}
					ui.Column().Style(s.Gap(4)).Children(func() {
						ui.ButtonBase().
							Label(label).
							Style(s.Align(s.Center), s.Gap(4), s.Padding(1, 0)).
							OnClick(func() { open.Set(!open.Peek()) }).
							Children(func() {
								ui.Text(label).Style(s.FontSize(11.5), s.TextColor(textTertiaryColor()), tnumAttr())
								ui.Text(func() string {
									if open.Get() {
										return "▴"
									}
									return "▾"
								}).Style(s.FontSize(11), s.TextColor(textTertiaryColor()))
							})
						ui.Show(open, func() {
							ui.Column().Style(
								s.BorderWidth(0, 0, 0, 2),
								s.BorderColor(s.Palette.BorderStrong),
								s.Padding(2, 0, 2, 10),
								s.Gap(3),
							).Children(func() {
								for _, item := range meta.Items {
									ui.Textf("%s：%s", item.SourceType, truncateText(item.Snippet, 100)).Style(
										s.FontSize(11.5),
										s.TextColor(s.Palette.TextMuted),
									)
								}
								if len(meta.Items) == 0 {
									ui.Textf("冷记忆 %d 条 · 历史对话 %d 段", meta.ColdMemoryCount, meta.HistorySegmentCount).Style(
										s.FontSize(11.5),
										s.TextColor(s.Palette.TextMuted),
										tnumAttr(),
									)
								}
							})
						})
					})
				})

				// Markdown body (reactively switches between markdown.Stream and markdown.View on ActiveRunVersion)
				mdOpts := &markdown.Options{
					PreserveLineBreaks: true,
					Menu: func(menu *ui.Menu, _ string) {
						menu.Item("引用").OnClick(func() {
							cp := m
							sh.App.QuoteTarget.Set(&cp)
						})
					},
				}
				ui.Dynamic(func() {
					if liveRun := liveRunForMsg(); liveRun != nil {
						markdown.Stream(liveRun.Text, liveRun.Done, mdOpts)
					} else {
						markdown.View(m.Content, mdOpts)
					}
				})

				// Exception status only when Stopped or Failed
				if m.Status == protocol.MessageStatusStopped {
					ui.Text("已停止").Style(s.FontSize(11), s.TextColor(textTertiaryColor()))
				} else if m.Status == protocol.MessageStatusFailed {
					ui.Text("生成失败").Style(s.FontSize(11), s.TextColor(s.Palette.Danger))
				}

				// Single-line quiet memory whisper (NO box/banner, reactively tracks liveRun)
				ui.Dynamic(func() {
					events := m.MemoryEvents
					if liveRun := liveRunForMsg(); liveRun != nil {
						if le := liveRun.MemoryEvents.Get(); len(le) > 0 {
							events = le
						}
					}
					if len(events) == 0 {
						return
					}
					ui.Column().Style(s.Gap(4), s.MarginTop(2)).Children(func() {
						for _, ev := range events {
							e := ev
							verb := "已记住"
							if e.Action == protocol.MemoryActionForget || e.Action == protocol.MemoryActionDelete {
								verb = "已遗忘"
							}
							ui.Row().Style(s.Align(s.Center), s.Wrap(true), s.Gap(8)).Children(func() {
								ui.Textf("%s「%s」", verb, truncateText(e.Summary, 48)).Style(
									s.FontSize(11.5),
									s.TextColor(textTertiaryColor()),
								)
								textLinkBtn("查看", s.Palette.Accent, func() {
									if e.Scope == protocol.MemoryScopeGlobal {
										sh.SettingsTab.Set(SettingsTabProfile)
										sh.ActiveRoute.Set(RouteSettings)
										go func() { _ = sh.App.LoadMemoryScope(context.Background(), protocol.MemoryScopeGlobal, nil) }()
									} else {
										sh.InspectorTab.Set(InspectorTabMemory)
										sh.InspectorOpen.Set(true)
										bID := bot.ID
										go func() { _ = sh.App.LoadMemoryScope(context.Background(), protocol.MemoryScopeBot, &bID) }()
									}
								})
								if e.CanRevert && e.RevisionID != "" {
									textLinkBtn("撤销", s.Palette.Accent, func() {
										var bID *string
										if e.Scope == protocol.MemoryScopeBot {
											id := bot.ID
											bID = &id
										}
										go func() { _ = sh.App.RevertRevision(context.Background(), e.RevisionID, e.Scope, bID) }()
									})
								}
							})
						}
					})
				})

				renderMessageHoverBar(sh, bot, m, liveRunForMsg, peekLiveRun, isUser, isLatestAssistant)
			})
		})
	})
}

func renderQuotePreviewInline(sh *ShellUI, bot protocol.BotDTO, qp protocol.QuoteReplyPreviewDTO) {
	qRole := bot.Name
	if qp.Role == protocol.MessageRoleUser {
		qRole = "我"
	}
	ui.Row().Style(
		s.BorderWidth(0, 0, 0, 2),
		s.BorderColor(s.Palette.Accent),
		s.Padding(2, 0, 2, 8),
		s.Hover(s.Background(s.Palette.SurfaceHover)),
		s.Radius(3),
	).OnClick(func() {
		go func() { _ = sh.App.JumpToMessage(context.Background(), bot.ID, qp.Seq) }()
	}).Children(func() {
		ui.Textf("引用 %s (#%d)：%s", qRole, qp.Seq, truncateText(qp.Snippet, 64)).Style(
			s.FontSize(11.5),
			s.TextColor(s.Palette.TextMuted),
			tnumAttr(),
		)
	})
}

func renderMessageHoverBar(
	sh *ShellUI,
	bot protocol.BotDTO,
	m protocol.MessageDTO,
	liveRunForMsg func() *model.ActiveRunStream,
	peekLiveRun func() *model.ActiveRunStream,
	isUser, isLatestAssistant bool,
) {
	isMac := sh.IsMacOS()

	bar := ui.Row().Style(
		s.Align(s.Center),
		s.Gap(2),
		s.Padding(2, 4),
		s.Radius(sh.PillRadius()),
		s.Dynamic(func() s.Attr {
			if isUser && sh.App.RetryableMsgIDs.Get()[m.ID] {
				// Retryable failed / 0-char stopped user message stays immediately visible
				return s.Opacity(1)
			}
			return s.Of(s.Opacity(0), s.GroupHover(s.Opacity(1)))
		}),
	)
	if isMac {
		applyLiquidGlass(bar, false)
	} else {
		bar.Style(
			s.Background(s.Palette.Background),
			s.BorderWidth(1),
			s.BorderColor(s.Palette.Border),
		)
	}

	miniAct := func(label string, col s.Color, onClick func()) {
		ui.ButtonBase().
			Label(label).
			Style(
				s.Padding(3, 8),
				s.Radius(sh.PillRadius()),
				s.Hover(s.Background(s.Palette.SurfaceHover)),
			).
			OnClick(onClick).
			Children(func() {
				ui.Text(label).Style(s.FontSize(11), s.TextColor(col))
			})
	}

	bar.Children(func() {
		miniAct("引用", s.Palette.TextMuted, func() {
			cp := m
			sh.App.QuoteTarget.Set(&cp)
		})
		miniAct("复制", s.Palette.TextMuted, func() {
			copyMessageToClipboard(sh, m, peekLiveRun())
		})
		if isUser {
			ui.Show(func() bool { return sh.App.RetryableMsgIDs.Get()[m.ID] }, func() {
				miniAct("重试", s.Palette.Accent, func() {
					go func() { _, _ = sh.App.RetryUserMessage(context.Background(), bot.ID, m) }()
				})
			})
		}
		if isLatestAssistant {
			ui.Show(func() bool {
				return liveRunForMsg() == nil && !sh.App.StreamingBotIDs.Get()[bot.ID]
			}, func() {
				miniAct("重新生成", s.Palette.TextMuted, func() {
					go func() { _, _ = sh.App.RegenerateLatest(context.Background(), bot.ID, m.ID) }()
				})
			})
		}
	})
}

func copyMessageToClipboard(sh *ShellUI, m protocol.MessageDTO, liveRun *model.ActiveRunStream) {
	content := m.Content
	if liveRun != nil {
		if txt := liveRun.Text.Peek(); txt != "" {
			content = txt
		}
	}
	if ctx := ui.Current(); ctx != nil {
		ctx.Clipboard().SetText(content)
		if sh.App.OnToast == nil {
			ctx.AddToast(ui.Toast{
				Title:       "已复制",
				Description: "消息内容已复制到剪贴板",
				Type:        "info",
				Timeout:     3 * time.Second,
			})
		}
	}
	if sh.App.OnToast != nil {
		sh.App.OnToast("已复制", "消息内容已复制到剪贴板", "info")
	}
}
