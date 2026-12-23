package main

import (
	"context"
	"fmt"
	"strings"
	"time"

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
	ID                string
	Name              string
	Avatar            string
	Bio               string
	ModelID           string
	AutoMemoryEnabled bool
}

func renderChatArea(sh *ShellUI) {
	// Memoize only the active bot ID presence so background unread updates on Bots
	// do not tear down the chat header, search strip, timeline, or composer.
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

	ui.Column().Style(
		s.Width(s.Fill),
		s.Height(s.Fill),
		s.Background(s.Palette.Background),
	).Children(func() {
		ui.Dynamic(func() {
			botID := activeBotID.Get()
			bot := sh.App.BotByID(botID)
			if bot == nil {
				ui.Column().Style(
					s.Width(s.Fill),
					s.Height(s.Fill),
					s.Align(s.Center),
					s.Justify(s.Center),
					s.Gap(10),
				).Children(func() {
					ui.Text("选择或新建一个 Bot 开始对话").Style(s.FontSize(16), s.FontWeight(s.Medium), s.TextColor(s.Palette.TextMuted))
					ui.PrimaryButton("+ 新建 Bot").OnClick(func() { sh.NewBotDialogOpen.Set(true) })
				})
				return
			}

			renderChatHeader(sh, *bot)
			ui.Divider()
			renderChatTimeline(sh, *bot)
			ui.Divider()
			renderComposer(sh, *bot)
		})
	})
}

func renderChatHeader(sh *ShellUI, initialBot protocol.BotDTO) {
	botID := initialBot.ID
	headerMeta := ui.NewMemo(func() chatHeaderMeta {
		for _, b := range sh.App.Bots.Get() {
			if b.ID == botID {
				mid := ""
				if b.ModelID != nil {
					mid = *b.ModelID
				}
				return chatHeaderMeta{
					ID:                b.ID,
					Name:              b.Name,
					Avatar:            b.Avatar,
					Bio:               b.Bio,
					ModelID:           mid,
					AutoMemoryEnabled: b.AutoMemoryEnabled,
				}
			}
		}
		mid := ""
		if initialBot.ModelID != nil {
			mid = *initialBot.ModelID
		}
		return chatHeaderMeta{
			ID:                initialBot.ID,
			Name:              initialBot.Name,
			Avatar:            initialBot.Avatar,
			Bio:               initialBot.Bio,
			ModelID:           mid,
			AutoMemoryEnabled: initialBot.AutoMemoryEnabled,
		}
	})

	searchOpen := ui.NewSignal(false)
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

	ui.Column().Style(s.Width(s.Fill), s.Background(s.Palette.Surface)).Children(func() {
		ui.Row().Style(
			s.Width(s.Fill),
			s.Padding(10, 16),
			s.Align(s.Center),
			s.Justify(s.SpaceBetween),
			s.Gap(12),
		).Children(func() {
			// Left: Bot identity & model (NO session switcher / NO "New Session"!)
			ui.Dynamic(func() {
				meta := headerMeta.Get()
				models := sh.App.Models.Get()
				botSnap := protocol.BotDTO{ID: meta.ID, Name: meta.Name, AutoMemoryEnabled: meta.AutoMemoryEnabled}
				if meta.ModelID != "" {
					mid := meta.ModelID
					botSnap.ModelID = &mid
				}
				modelLabel := botDisplayModelName(botSnap, models)
				streaming := sh.App.StreamingBotIDs.Get()[botID]

				ui.Row().Style(s.Align(s.Center), s.Gap(10)).Children(func() {
					avatarText := meta.Avatar
					if strings.TrimSpace(avatarText) == "" {
						avatarText = meta.Name
					}
					ui.Avatar(avatarText, nil).Style(s.Size(34))
					ui.Column().Style(s.Gap(2)).Children(func() {
						ui.Row().Style(s.Align(s.Center), s.Gap(6)).Children(func() {
							ui.Text(meta.Name).Style(s.FontSize(15), s.FontWeight(s.Bold))
							ui.Badge(modelLabel)
							if meta.AutoMemoryEnabled {
								ui.Badge("自动记忆").Style(s.Background(s.Palette.Selection))
							}
							if streaming {
								ui.Spinner().Style(s.Size(13))
								ui.Text("思考中…").Style(s.FontSize(11), s.TextColor(s.Palette.Accent))
							}
						})
						if meta.Bio != "" {
							ui.Text(truncateText(meta.Bio, 72)).Style(s.FontSize(12), s.TextColor(s.Palette.TextMuted), s.SingleLine(true))
						}
					})
				})
			})

			// Right: In-chat search + Inspector toggle
			ui.Row().Style(s.Align(s.Center), s.Gap(8)).Children(func() {
				ui.Button("搜索对话").OnClick(func() {
					searchOpen.Set(!searchOpen.Peek())
				})
				ui.Button(func() string {
					if sh.InspectorOpen.Get() {
						return "收起面板"
					}
					return "Bot 信息与记忆"
				}).OnClick(func() {
					sh.InspectorOpen.Set(!sh.InspectorOpen.Peek())
				})
			})
		})

		// Expandable in-bot message search strip
		ui.Show(searchOpen, func() {
			ui.Column().Style(s.Padding(0, 16, 10, 16), s.Gap(6)).Children(func() {
				ui.Row().Style(s.Gap(8)).Children(func() {
					ui.SearchField(searchQuery).Placeholder("搜索该 Bot 的全部连续对话记录…").OnSubmit(runLocalSearch).Style(s.Grow(1))
					ui.Button("查找").OnClick(runLocalSearch)
					ui.Button("关闭").OnClick(func() {
						searchOpen.Set(false)
						searchHits.Set(nil)
					})
				})
				ui.Dynamic(func() {
					hits := searchHits.Get()
					if len(hits) == 0 {
						return
					}
					ui.ScrollView().Style(s.MaxHeight(160), s.Width(s.Fill)).Children(func() {
						ui.Column().Style(s.Gap(4), s.Width(s.Fill)).Children(func() {
							for _, h := range hits {
								hit := h
								ui.Row().Style(
									s.Padding(6, 10),
									s.Radius(6),
									s.Background(s.Palette.Background),
									s.Hover(s.Background(s.Palette.SurfaceHover)),
									s.Justify(s.SpaceBetween),
								).OnClick(func() {
									go func() {
										_ = sh.App.JumpToMessage(context.Background(), hit.Message.BotID, hit.Message.Seq)
									}()
								}).Children(func() {
									ui.Textf("#%d · %s", hit.Message.Seq, truncateText(hit.Snippet, 64)).Style(s.FontSize(12))
									ui.Text(formatShortTime(hit.Message.CreatedAt)).Style(s.FontSize(11), s.TextColor(s.Palette.TextMuted))
								})
							}
						})
					})
				})
			})
		})
	})
}

func renderChatTimeline(sh *ShellUI, bot protocol.BotDTO) {
	rowsMemo := ui.NewMemoFunc(func() []timelineRow {
		msgs := sh.App.Messages.Get()
		// Find latest non-superseded assistant message ID so ONLY it shows "重新生成"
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

	ui.Column().Style(s.Grow(1), s.Width(s.Fill)).Children(func() {
		// Load older messages trigger at top of continuous timeline
		ui.Show(sh.App.HasMoreBefore, func() {
			ui.Row().Style(s.Width(s.Fill), s.Justify(s.Center), s.Padding(8)).Children(func() {
				ui.Button("加载更早消息").OnClick(func() {
					go func() { _ = sh.App.LoadOlderMessages(context.Background(), bot.ID) }()
				})
			})
		})

		// Empty timeline state
		ui.Show(func() bool { return len(rowsMemo.Get()) == 0 }, func() {
			ui.Column().Style(
				s.Grow(1),
				s.Width(s.Fill),
				s.Align(s.Center),
				s.Justify(s.Center),
				s.Gap(8),
				s.Padding(24),
			).Children(func() {
				ui.Textf("与 %s 的连续对话", bot.Name).Style(s.FontSize(16), s.FontWeight(s.Bold))
				ui.Text("所有消息将在单一时间流中长期沉淀；系统会自动按需召回相关记忆与历史话题。").Style(s.FontSize(13), s.TextColor(s.Palette.TextMuted))
			})
		}, func() {
			list := ui.List(rowsMemo, func(r timelineRow) string { return r.Key }, func(r timelineRow, _ ui.ListRow) {
				if r.IsDate {
					ui.Row().Style(s.Width(s.Fill), s.Justify(s.Center), s.Padding(10, 0)).Children(func() {
						ui.Badge(r.DateLabel).Style(s.Background(s.Palette.Surface), s.TextColor(s.Palette.TextMuted))
					})
					return
				}
				renderMessageRow(sh, bot, r.Message, r.IsLatestA)
			})
			list.EstimatedRowHeight(96).FollowEnd().Style(s.Grow(1), s.Width(s.Fill), s.Padding(12, 18))
		})
	})
}

func renderMessageRow(sh *ShellUI, bot protocol.BotDTO, msg protocol.MessageDTO, isLatestAssistant bool) {
	m := msg
	isUser := m.Role == protocol.MessageRoleUser
	highlighted := sh.App.HighlightedSeq.Get() == m.Seq && m.Seq > 0

	// Check if this message is backed by a live streaming run
	_ = sh.App.ActiveRunVersion.Get()
	var liveRun *model.ActiveRunStream
	if run := sh.App.ActiveRunForBot(bot.ID); run != nil {
		if _, asstID := run.GetMessageIDs(); asstID == m.ID {
			liveRun = run
		}
	}

	alignRow := s.Start
	if isUser {
		alignRow = s.End
	}

	ui.Row().Style(
		s.Width(s.Fill),
		s.Justify(alignRow),
		s.Padding(6, 0),
	).Children(func() {
		bubbleBg := s.Palette.Surface
		borderColor := s.Palette.Border
		if isUser {
			bubbleBg = s.Palette.Selection
		}
		if highlighted {
			borderColor = s.Palette.Accent
		}

		ui.Column().Style(
			s.MaxWidth(720),
			s.MinWidth(140),
			s.Background(bubbleBg),
			s.BorderWidth(1),
			s.BorderColor(borderColor),
			s.Radius(12),
			s.Padding(12, 14),
			s.Gap(8),
		).ContextMenu(func(menu *ui.Menu) {
			menu.Item("复制").OnClick(func() {
				copyMessageToClipboard(sh, m, liveRun)
			})
			menu.Item("引用回复").OnClick(func() {
				cp := m
				sh.App.QuoteTarget.Set(&cp)
			})
			if isLatestAssistant && !sh.App.StreamingBotIDs.Peek()[bot.ID] {
				menu.Item("重新生成").OnClick(func() {
					go func() { _, _ = sh.App.RegenerateLatest(context.Background(), bot.ID, m.ID) }()
				})
			}
		}).Children(func() {
			// Header: role + timestamp + status badge
			ui.Row().Style(s.Align(s.Center), s.Justify(s.SpaceBetween), s.Gap(10)).Children(func() {
				sender := bot.Name
				if isUser {
					sender = "我"
				}
				ui.Text(sender).Style(s.FontSize(11), s.FontWeight(s.Bold), s.TextColor(s.Palette.TextMuted))
				ui.Row().Style(s.Align(s.Center), s.Gap(6)).Children(func() {
					if m.Status == protocol.MessageStatusStopped {
						ui.Badge("已停止")
					} else if m.Status == protocol.MessageStatusFailed {
						ui.Badge("发送失败").Style(s.Background(s.Palette.Danger), s.TextColor(s.Palette.AccentText))
					}
					if !m.CreatedAt.IsZero() {
						ui.Text(formatShortTime(m.CreatedAt)).Style(s.FontSize(10), s.TextColor(s.Palette.TextMuted))
					}
				})
			})

			// Quote Reply Preview (clickable to jump to around_seq)
			if m.ReplyToPreview != nil {
				qp := *m.ReplyToPreview
				qRole := bot.Name
				if qp.Role == protocol.MessageRoleUser {
					qRole = "我"
				}
				ui.Row().Style(
					s.Background(s.Palette.Background),
					s.BorderWidth(0, 0, 0, 3),
					s.BorderColor(s.Palette.Accent),
					s.Radius(6),
					s.Padding(6, 10),
					s.Gap(6),
					s.Hover(s.Background(s.Palette.SurfaceHover)),
				).OnClick(func() {
					go func() { _ = sh.App.JumpToMessage(context.Background(), bot.ID, qp.Seq) }()
				}).Children(func() {
					ui.Textf("引用 %s (#%d): %s", qRole, qp.Seq, truncateText(qp.Snippet, 68)).Style(
						s.FontSize(11),
						s.TextColor(s.Palette.TextMuted),
					)
				})
			}

			// Collapsible Recall Indicator (assistant only)
			if !isUser {
				ui.Dynamic(func() {
					meta := m.RecallMeta
					if liveRun != nil {
						if lm := liveRun.RecallMeta.Get(); lm != nil {
							meta = lm
						}
					}
					if meta == nil {
						return
					}
					open := ui.NewSignal(false)
					label := meta.Summary
					if label == "" {
						label = fmt.Sprintf("已召回 %d 条冷记忆 · %d 段历史对话", meta.ColdMemoryCount, meta.HistorySegmentCount)
					}
					ui.Collapsible("🔍 "+label, open, func() {
						ui.Column().Style(s.Gap(4), s.Padding(6, 8), s.Background(s.Palette.Background), s.Radius(6)).Children(func() {
							for _, item := range meta.Items {
								ui.Textf("[%s] %s", item.SourceType, truncateText(item.Snippet, 100)).Style(
									s.FontSize(11),
									s.TextColor(s.Palette.TextMuted),
								)
							}
							if len(meta.Items) == 0 {
								ui.Textf("冷记忆：%d 条 · 历史片段：%d 段", meta.ColdMemoryCount, meta.HistorySegmentCount).Style(
									s.FontSize(11),
									s.TextColor(s.Palette.TextMuted),
								)
							}
						})
					})
				})
			}

			// Message Content (streaming or completed Markdown)
			mdOpts := &markdown.Options{
				PreserveLineBreaks: true,
				Menu: func(menu *ui.Menu, _ string) {
					menu.Item("引用回复").OnClick(func() {
						cp := m
						sh.App.QuoteTarget.Set(&cp)
					})
				},
			}
			if liveRun != nil {
				markdown.Stream(liveRun.Text, liveRun.Done, mdOpts)
			} else if isUser {
				ui.Text(m.Content).Selectable().Style(s.FontSize(14), s.LineHeight(1.5))
			} else {
				markdown.View(m.Content, mdOpts)
			}

			// Memory Event Light Banners (assistant only: view + one-click revert)
			if !isUser {
				ui.Dynamic(func() {
					events := m.MemoryEvents
					if liveRun != nil {
						if le := liveRun.MemoryEvents.Get(); len(le) > 0 {
							events = le
						}
					}
					if len(events) == 0 {
						return
					}
					ui.Column().Style(s.Gap(6)).Children(func() {
						for _, ev := range events {
							e := ev
							prefix := "✨ 记忆已更新"
							if e.Action == protocol.MemoryActionForget || e.Action == protocol.MemoryActionDelete {
								prefix = "🧹 已遗忘记忆"
							}
							ui.Row().Style(
								subtleBannerStyle(s.Palette.Border),
								s.Align(s.Center),
								s.Justify(s.SpaceBetween),
								s.Gap(8),
							).Children(func() {
								ui.Textf("%s (%s): %s", prefix, e.Scope, e.Summary).Style(s.FontSize(12), s.Grow(1))
								ui.Row().Style(s.Gap(6)).Children(func() {
									ui.Button("查看").OnClick(func() {
										if e.Scope == protocol.MemoryScopeGlobal {
											sh.SettingsTab.Set(1)
											sh.ActiveRoute.Set(RouteSettings)
											go func() { _ = sh.App.LoadMemoryScope(context.Background(), protocol.MemoryScopeGlobal, nil) }()
										} else {
											sh.InspectorOpen.Set(true)
											bID := bot.ID
											go func() { _ = sh.App.LoadMemoryScope(context.Background(), protocol.MemoryScopeBot, &bID) }()
										}
									})
									if e.CanRevert && e.RevisionID != "" {
										ui.Button("一键撤销").OnClick(func() {
											var bID *string
											if e.Scope == protocol.MemoryScopeBot {
												id := bot.ID
												bID = &id
											}
											go func() { _ = sh.App.RevertRevision(context.Background(), e.RevisionID, e.Scope, bID) }()
										})
									}
								})
							})
						}
					})
				})
			}

			// Footer actions: Copy (all), Quote (all), Retry (retryable user msg), Regenerate (strictly latest assistant only)
			ui.Row().Style(s.Align(s.Center), s.Gap(8)).Children(func() {
				ui.Button("复制").Style(s.FontSize(11)).OnClick(func() {
					copyMessageToClipboard(sh, m, liveRun)
				})

				ui.Button("引用回复").Style(s.FontSize(11)).OnClick(func() {
					cp := m
					sh.App.QuoteTarget.Set(&cp)
				})

				if isUser {
					ui.Show(func() bool { return sh.App.RetryableMsgIDs.Get()[m.ID] }, func() {
						ui.PrimaryButton("重试").Style(s.FontSize(11)).OnClick(func() {
							go func() { _, _ = sh.App.RetryUserMessage(context.Background(), bot.ID, m) }()
						})
					})
				}

				if isLatestAssistant && liveRun == nil {
					ui.Show(func() bool { return !sh.App.StreamingBotIDs.Get()[bot.ID] }, func() {
						ui.Button("重新生成").Style(s.FontSize(11)).OnClick(func() {
							go func() { _, _ = sh.App.RegenerateLatest(context.Background(), bot.ID, m.ID) }()
						})
					})
				}
			})
		})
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
