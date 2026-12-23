package main

import (
	"context"
	"fmt"
	"reflect"
	"slices"
	"strings"
	"time"

	s "github.com/egoist/mygo/style"
	"github.com/egoist/mygo/ui"
	"github.com/egoist/mygo/ui/markdown"

	"github.com/eloxt/fairy/desktop/model"
	"github.com/eloxt/fairy/shared/protocol"
)

// Package-level vertical fade gradients for floating top Bot pill & bottom Composer capsule.
var (
	chatTopFadeGradient = ui.LinearGradient{
		From:  s.LightDark(s.RGBA(255, 255, 255, 0.96), s.RGBA(19, 19, 22, 0.96)),
		To:    s.LightDark(s.RGBA(255, 255, 255, 0), s.RGBA(19, 19, 22, 0)),
		Angle: 180,
		Start: 0.44,
		End:   1.0,
	}
	chatBottomFadeGradient = ui.LinearGradient{
		From:  s.LightDark(s.RGBA(255, 255, 255, 0.98), s.RGBA(19, 19, 22, 0.98)),
		To:    s.LightDark(s.RGBA(255, 255, 255, 0), s.RGBA(19, 19, 22, 0)),
		Angle: 0,
		Start: 0.56,
		End:   1.0,
	}
	assistantMarkdownTheme = &markdown.Theme{
		FontSize:          13.5,
		LineHeight:        1.60,
		CodeBackground:    inlineCodeBgColor(),
		InlineCodePadding: 0.25,
	}
)

// timelineRow holds strictly immutable row identity so ui.List never rebuilds
// existing message rows (or replays Enter animations) when content finishes streaming or new messages append.
type timelineRow struct {
	Key       string
	MsgID     string
	Role      protocol.MessageRole
	IsDate    bool
	DateLabel string
}

type chatHeaderMeta struct {
	ID        string
	Name      string
	Avatar    string
	ModelID   string
	IsDefault bool
}

func renderChatArea(sh *ShellUI) {
	ctx := ui.Current()
	isMac := sh.IsMacOS()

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

	ui.Box().Style(
		s.Grow(1),
		s.MinWidth(280),
		s.Height(s.Fill),
		s.Background(canvasSurfaceColor()),
		s.Overflow(s.Clip),
	).Children(func() {
		// Floating Expand-Left-Sidebar circular button anchored next to macOS traffic lights (#1)
		ui.Show(sh.App.SidebarCollapsed, func() {
			ui.Box().Style(
				s.Position(s.Absolute),
				s.Top(10),
				s.ZIndex(18),
				s.Dynamic(func() s.Attr {
					left := float32(14)
					if isMac {
						left = 78
						if ctx != nil {
							if tb := ctx.TitleBar().Get(); tb.Left > 0 {
								left = tb.Left + 8
							}
						}
					}
					return s.Left(left)
				}),
				ui.Animate(&ui.Transition{Opacity: true, Pose: true, Animation: animPop200}),
				s.Enter(s.Opacity(0), s.X(-6), s.Scale(0.88)),
				s.Exit(s.Opacity(0), s.X(-6), s.Scale(0.88)),
			).Children(func() {
				renderCircleIconBtn(
					sh,
					"展开左侧栏",
					"展开左侧栏 ("+sh.ShortcutLabel("⌘\\", "Ctrl+\\")+")",
					"sidebar.leading",
					svgPanelLeft,
					14,
					false,
					true,
					func() { sh.ToggleSidebar() },
				)
			})
		})

		ui.Dynamic(func() {
			botID := activeBotID.Get()
			bot := sh.App.BotByID(botID)
			if bot == nil {
				if isMac {
					ui.Box().Style(
						s.Position(s.Absolute),
						s.Top(0), s.Left(0), s.Right(0),
						s.Height(52),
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

			// Full-height timeline with bot-switch upward fade entrance (#3) + floating scroll-to-bottom button (#7)
			renderChatTimeline(sh, b)

			// Top soft vertical fade mask (pure flat linear gradient, ZERO blur/glass)
			ui.Box().Style(
				s.Position(s.Absolute),
				s.Top(0), s.Left(0), s.Right(0),
				s.Height(68),
				s.ZIndex(10),
				ui.GradientFill(chatTopFadeGradient),
			).PassThrough(true)

			// Top 52px draggable window strip on macOS
			if isMac {
				ui.Box().Style(
					s.Position(s.Absolute),
					s.Top(0), s.Left(0), s.Right(0),
					s.Height(52),
					s.ZIndex(11),
				).DragWindow()
			}

			// Centered Floating Bot Capsule Header + Right Floating Search / Reopen Inspector Circle Buttons
			renderFloatingChatHeader(sh, b)

			// Bottom soft vertical fade mask (pure flat linear gradient, ZERO blur/glass)
			ui.Box().Style(
				s.Position(s.Absolute),
				s.Bottom(0), s.Left(0), s.Right(0),
				s.Height(86),
				s.ZIndex(11),
				ui.GradientFill(chatBottomFadeGradient),
			).PassThrough(true)

			// Floating Pure-White Capsule Composer
			ui.Box().Style(
				s.Position(s.Absolute),
				s.Bottom(0), s.Left(0), s.Right(0),
				s.ZIndex(12),
				s.Padding(12, 20, 14, 20),
			).PassThrough(true).Children(func() {
				renderComposer(sh, b)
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
				return chatHeaderMeta{ID: b.ID, Name: b.Name, Avatar: b.Avatar, ModelID: mid, IsDefault: b.IsDefault}
			}
		}
		mid := ""
		if initialBot.ModelID != nil {
			mid = *initialBot.ModelID
		}
		return chatHeaderMeta{ID: initialBot.ID, Name: initialBot.Name, Avatar: initialBot.Avatar, ModelID: mid, IsDefault: initialBot.IsDefault}
	})
}

func renderFloatingChatHeader(sh *ShellUI, initialBot protocol.BotDTO) {
	ctx := ui.Current()
	isMac := sh.IsMacOS()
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

	// Centered Floating Pure-White Bot Capsule Header (#3 micro-pop on bot switch, click toggles Inspector).
	// P2-2: Dynamic horizontal avoidance padding ensures zero overlap with left expand button or right tool buttons
	// even on narrow windows (e.g. 920px with 340px sidebar + 272px Inspector).
	ui.Row().Style(
		s.Position(s.Absolute),
		s.Top(10), s.Left(0), s.Right(0),
		s.ZIndex(15),
		s.Justify(s.Center),
		s.Align(s.Center),
		s.Dynamic(func() s.Attr {
			padLeft := float32(14)
			if sh.App.SidebarCollapsed.Get() {
				left := float32(14)
				if isMac {
					left = 78
					if ctx != nil {
						if tb := ctx.TitleBar().Get(); tb.Left > 0 {
							left = tb.Left + 8
						}
					}
				}
				padLeft = left + 40
			}
			padRight := float32(56)
			if !sh.InspectorOpen.Get() {
				padRight = 94
			}
			return s.Padding(0, padRight, 0, padLeft)
		}),
	).PassThrough(true).Children(func() {
		ui.ButtonBase().
			Label("切换右侧详情").
			Tooltip("点击切换右侧详情栏").
			Style(
				s.Height(36),
				s.MaxWidth(s.Fill),
				s.MinWidth(0),
				s.Overflow(s.Clip),
				s.Padding(0, 14, 0, 9),
				s.Radius(999),
				s.Background(elevatedSurfaceColor()),
				s.BorderWidth(1),
				s.BorderColor(elevatedBorderColor()),
				floatingPillShadow(),
				s.Align(s.Center),
				s.Gap(8),
				s.Hover(s.Y(-0.5)),
				s.Pressed(s.Scale(0.97)),
				ui.Animate(&ui.Transition{Opacity: true, Pose: true, Colors: true, Animation: animBotSwitch180}),
				s.Enter(s.Opacity(0.45), s.Scale(0.95)),
			).
			OnClick(func() {
				sh.InspectorOpen.Set(!sh.InspectorOpen.Peek())
			}).
			Children(func() {
				ui.Dynamic(func() {
					meta := headerMeta.Get()
					renderBotAvatar(sh, meta.ID, meta.Avatar, meta.Name, meta.IsDefault, 22)
				})
				ui.Text(func() string {
					return headerMeta.Get().Name
				}).Style(
					s.FontSize(13.5),
					s.FontWeight(s.Semibold),
					s.TextColor(s.Palette.Text),
					s.SingleLine(true),
					s.Shrink(1),
					s.MinWidth(0),
					s.MaxWidth(180),
				)
				ui.Text(func() string {
					meta := headerMeta.Get()
					models := sh.App.Models.Get()
					snap := protocol.BotDTO{ID: meta.ID, Name: meta.Name}
					if meta.ModelID != "" {
						mid := meta.ModelID
						snap.ModelID = &mid
					}
					return botDisplayModelName(snap, models)
				}).Style(
					s.FontSize(11.5),
					s.TextColor(textTertiaryColor()),
					s.SingleLine(true),
					s.Shrink(2),
					s.MinWidth(0),
					s.MaxWidth(130),
				)
				ui.Show(func() bool { return sh.App.StreamingBotIDs.Get()[botID] }, func() {
					ui.Box().Style(
						s.Size(6.5),
						s.Radius(999),
						s.NoShrink(true),
						s.Dynamic(func() s.Attr {
							meta := headerMeta.Get()
							return s.Background(botAccentColor(sh, meta.ID, meta.IsDefault))
						}),
					).Tooltip("生成中")
				})
			})
	})

	// Top-Right Floating Tools: In-Chat Search + Symmetric Reopen Inspector Circle Button (#2)
	ui.Row().Style(
		s.Position(s.Absolute),
		s.Top(10), s.Right(16),
		s.ZIndex(16),
		s.Align(s.Center),
		s.Gap(6),
	).PassThrough(true).Children(func() {
		ui.Dynamic(func() {
			sOpen := sh.ChatSearchOpen.Get()
			renderCircleIconBtn(sh, "查找", "在当前对话中查找 ("+sh.ShortcutLabel("⌘F", "Ctrl+F")+")", "magnifyingglass", svgSearch, 14, sOpen, true, func() {
				sh.ChatSearchOpen.Set(!sh.ChatSearchOpen.Peek())
			})
		})
		ui.Show(func() bool { return !sh.InspectorOpen.Get() }, func() {
			ui.Box().Style(
				ui.Animate(&ui.Transition{Opacity: true, Pose: true, Animation: animPop200}),
				s.Enter(s.Opacity(0), s.X(6), s.Scale(0.88)),
				s.Exit(s.Opacity(0), s.X(6), s.Scale(0.88)),
			).Children(func() {
				renderCircleIconBtn(sh, "展开右侧栏", "展开右侧栏 ("+sh.ShortcutLabel("⌘⇧\\", "Ctrl+Shift+\\")+")", "sidebar.trailing", svgPanelRight, 14, false, true, func() {
					sh.InspectorOpen.Set(true)
				})
			})
		})
	})

	// Floating Pure-White In-Chat Search Capsule
	ui.Show(sh.ChatSearchOpen, func() {
		ui.Column().Style(
			s.Position(s.Absolute),
			s.Top(56), s.Left(20), s.Right(20),
			s.MaxWidth(580),
			s.AlignSelf(s.Center),
			s.ZIndex(17),
			s.Gap(6),
			ui.Animate(&ui.Transition{Opacity: true, Pose: true, Animation: animSearch200}),
			s.Enter(s.Opacity(0), s.Y(-6)),
			s.Exit(s.Opacity(0), s.Y(-6)),
		).Children(func() {
			ui.Row().Style(
				s.Width(s.Fill),
				s.Padding(6, 12),
				s.Radius(999),
				s.Background(elevatedSurfaceColor()),
				s.BorderWidth(1),
				s.BorderColor(elevatedBorderColor()),
				floatingPillShadow(),
				s.Align(s.Center),
				s.Gap(8),
			).Children(func() {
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
			renderSearchHitsOverlay(sh, searchHits)
		})
	})
}

func renderSearchHitsOverlay(sh *ShellUI, searchHits *ui.Signal[[]protocol.SearchMessageHitDTO]) {
	ui.Dynamic(func() {
		hits := searchHits.Get()
		if len(hits) == 0 {
			return
		}
		ui.ScrollView().Style(
			s.MaxHeight(160),
			s.Width(s.Fill),
			s.Radius(14),
			s.Padding(6),
			s.Background(elevatedSurfaceColor()),
			s.BorderWidth(1),
			s.BorderColor(elevatedBorderColor()),
			floatingPillShadow(),
		).Children(func() {
			ui.Column().Style(s.Gap(2), s.Width(s.Fill)).Children(func() {
				for _, h := range hits {
					hit := h
					ui.Row().Style(
						s.Width(s.Fill),
						s.Padding(6, 10),
						s.Radius(8),
						s.Align(s.Center),
						s.Justify(s.SpaceBetween),
						s.Gap(8),
						s.Hover(s.Background(hoverSurfaceColor())),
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

func renderChatTimeline(sh *ShellUI, bot protocol.BotDTO) {
	// Immutable row identity list: streaming completion or content updates keep existing rows identical
	// so ui.List never remakes them or replays Enter animations (V4.1-P1-1).
	rowsMemo := ui.NewMemoFunc(func() []timelineRow {
		msgs := sh.App.Messages.Get()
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
					Key:       "date:" + m.CreatedAt.Local().Format("2006-01-02"),
					IsDate:    true,
					DateLabel: formatDateSeparator(m.CreatedAt),
				})
			}
			rows = append(rows, timelineRow{
				Key:   "msg:" + m.ID,
				MsgID: m.ID,
				Role:  m.Role,
			})
		}
		return rows
	}, slices.Equal)

	msgMapMemo := ui.NewMemoFunc(func() map[string]protocol.MessageDTO {
		msgs := sh.App.Messages.Get()
		m := make(map[string]protocol.MessageDTO, len(msgs))
		for _, item := range msgs {
			m[item.ID] = item
		}
		return m
	}, nil)

	latestAssistantIDMemo := ui.NewMemo(func() string {
		msgs := sh.App.Messages.Get()
		for i := len(msgs) - 1; i >= 0; i-- {
			if msgs[i].Role == protocol.MessageRoleAssistant && msgs[i].Status != protocol.MessageStatusSuperseded {
				return msgs[i].ID
			}
		}
		return ""
	})

	const (
		topPad float32 = 66
		botPad float32 = 96
	)

	// Bot switch subtle upward fade-in (#3)
	ui.Box().Style(
		s.Width(s.Fill),
		s.Height(s.Fill),
		ui.Animate(&ui.Transition{Opacity: true, Pose: true, Animation: animBotSwitch180}),
		s.Enter(s.Opacity(0), s.Y(7)),
	).Children(func() {
		ui.Show(func() bool { return len(rowsMemo.Get()) == 0 }, func() {
			ui.Column().Style(
				s.Width(s.Fill),
				s.Height(s.Fill),
				s.Align(s.Center),
				s.Justify(s.Center),
				s.Gap(10),
				s.Padding(topPad, 24, botPad, 24),
			).Children(func() {
				renderBotAvatar(sh, bot.ID, bot.Avatar, bot.Name, bot.IsDefault, 52)
				ui.Text(bot.Name).Style(s.FontSize(17), s.FontWeight(s.Semibold), s.TextColor(s.Palette.Text))
				if strings.TrimSpace(bot.Bio) != "" {
					ui.Text(bot.Bio).Style(s.FontSize(12.5), s.TextColor(s.Palette.TextMuted))
				}
			})
		}, func() {
			var listRef *ui.ListElement[timelineRow, string]

			ui.Column().Style(s.Width(s.Fill), s.Height(s.Fill), s.MinHeight(0)).Children(func() {
				ui.Show(sh.App.HasMoreBefore, func() {
					ui.Row().Style(s.Width(s.Fill), s.Justify(s.Center), s.Padding(topPad, 0, 4, 0)).Children(func() {
						textLinkBtn("加载更早消息", s.Palette.TextMuted, func() {
							go func() { _ = sh.App.LoadOlderMessages(context.Background(), bot.ID) }()
						})
					})
				})

				listRef = ui.List(rowsMemo, func(r timelineRow) string { return r.Key }, func(r timelineRow, _ ui.ListRow) {
					if r.IsDate {
						ui.Row().Style(s.Width(s.Fill), s.Justify(s.Center), s.Padding(10, 0, 4, 0)).Children(func() {
							ui.Text(r.DateLabel).Style(
								s.FontSize(11),
								s.TextColor(textTertiaryColor()),
								tnumAttr(),
							)
						})
						return
					}
					renderMessageRow(sh, bot, r.MsgID, r.Role, msgMapMemo, latestAssistantIDMemo)
				})
				// New message row gentle upward entrance (#6); existing rows stay rock-solid while streaming or appending!
				listRef.EstimatedRowHeight(90).FollowEnd().RowStyle(s.Of(
					ui.Animate(&ui.Transition{Opacity: true, Pose: true, Animation: animMessageIn200}),
					s.Enter(s.Opacity(0), s.Y(10), s.Scale(0.985)),
				)).Style(
					s.Grow(1),
					s.Width(s.Fill),
					s.Dynamic(func() s.Attr {
						padT := topPad
						if sh.App.HasMoreBefore.Get() {
							padT = 8
						}
						return s.Padding(padT, 24, botPad, 24)
					}),
				)
			})

			// Floating Scroll-to-Bottom circular button (#7: 180ms pop in/out when scrolled up)
			ui.Show(func() bool { return listRef != nil && !listRef.AtEnd() }, func() {
				ui.Row().Style(
					s.Position(s.Absolute),
					s.Left(0),
					s.Right(0),
					s.Bottom(78),
					s.ZIndex(14),
					s.Justify(s.Center),
					ui.Animate(&ui.Transition{Opacity: true, Pose: true, Animation: animScrollBtn180}),
					s.Enter(s.Opacity(0), s.Scale(0.84)),
					s.Exit(s.Opacity(0), s.Scale(0.84)),
				).PassThrough(true).Children(func() {
					renderCircleIconBtn(sh, "回到底部", "回到底部", "arrow.down", svgArrowDown, 14.5, false, true, func() {
						if listRef != nil {
							listRef.ScrollToEnd()
						}
					})
				})
			})
		})
	})
}

func renderMessageRow(
	sh *ShellUI,
	bot protocol.BotDTO,
	msgID string,
	role protocol.MessageRole,
	msgMapMemo *ui.Memo[map[string]protocol.MessageDTO],
	latestAssistantIDMemo *ui.Memo[string],
) {
	isUser := role == protocol.MessageRoleUser

	msgMemo := ui.NewMemoFunc(func() protocol.MessageDTO {
		return msgMapMemo.Get()[msgID]
	}, func(a, b protocol.MessageDTO) bool {
		return reflect.DeepEqual(a, b)
	})
	contentMemo := ui.NewMemo(func() string { return msgMemo.Get().Content })
	statusMemo := ui.NewMemo(func() protocol.MessageStatus { return msgMemo.Get().Status })
	seqMemo := ui.NewMemo(func() int64 { return msgMemo.Get().Seq })
	replyPreviewMemo := ui.NewMemoFunc(func() *protocol.QuoteReplyPreviewDTO {
		return msgMemo.Get().ReplyToPreview
	}, func(a, b *protocol.QuoteReplyPreviewDTO) bool {
		return reflect.DeepEqual(a, b)
	})
	recallMetaMemo := ui.NewMemoFunc(func() *protocol.RecallMetaDTO {
		return msgMemo.Get().RecallMeta
	}, func(a, b *protocol.RecallMetaDTO) bool {
		return reflect.DeepEqual(a, b)
	})
	memEventsMemo := ui.NewMemoFunc(func() []protocol.MemoryEventDTO {
		return msgMemo.Get().MemoryEvents
	}, func(a, b []protocol.MemoryEventDTO) bool {
		return reflect.DeepEqual(a, b)
	})
	isLatestMemo := ui.NewMemo(func() bool {
		return latestAssistantIDMemo.Get() == msgID
	})

	peekLiveRun := func() *model.ActiveRunStream {
		if run := sh.App.ActiveRunForBot(bot.ID); run != nil {
			if _, asstID := run.GetMessageIDs(); asstID == msgID {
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

	// Centered 680px reading column matching V4.1 prototype
	ui.Column().Style(
		s.Width(s.Fill),
		s.MaxWidth(680),
		s.AlignSelf(s.Center),
		s.Align(align),
		s.Padding(7, 0),
	).Children(func() {
		ui.Column().Group().Style(
			s.Width(s.Fill),
			s.Align(align),
			s.Gap(4),
		).ContextMenu(func(menu *ui.Menu) {
			snap := msgMemo.Peek()
			menu.Item("引用").OnClick(func() {
				cp := snap
				sh.App.QuoteTarget.Set(&cp)
			})
			menu.Item("复制").OnClick(func() {
				copyMessageToClipboard(sh, snap, peekLiveRun())
			})
			if isLatestMemo.Peek() && peekLiveRun() == nil && !sh.App.StreamingBotIDs.Peek()[bot.ID] {
				menu.Item("重新生成").OnClick(func() {
					go func() { _, _ = sh.App.RegenerateLatest(context.Background(), bot.ID, msgID) }()
				})
			}
		}).Children(func() {
			if isUser {
				// V4.1 User Bubble: Follows current Bot Accent Color (white text), 18px radius (#3 color transition)
				ui.Column().Style(
					s.MaxWidth(500),
					s.Radius(18),
					s.Padding(10, 16),
					s.Gap(6),
					s.Dynamic(func() s.Attr {
						accent := botAccentColor(sh, bot.ID, bot.IsDefault)
						seq := seqMemo.Get()
						if sh.App.HighlightedSeq.Get() == seq && seq > 0 {
							return s.Of(
								s.Background(accent),
								s.BorderWidth(2),
								s.BorderColor(s.LightDark(s.Hex("#171717"), s.Hex("#FFFFFF"))),
							)
						}
						return s.Of(s.Background(accent), s.BorderWidth(0))
					}),
					ui.Animate(&ui.Transition{Colors: true, Animation: animBotSwitch180}),
				).Children(func() {
					ui.Dynamic(func() {
						if rp := replyPreviewMemo.Get(); rp != nil {
							renderQuotePreviewInline(sh, bot, *rp, true)
						}
					})
					ui.Text(contentMemo).Selectable().Style(
						s.FontSize(13.5),
						s.LineHeight(1.55),
						s.TextColor(s.Hex("#FFFFFF")),
					)
					ui.Show(func() bool { return statusMemo.Get() == protocol.MessageStatusFailed }, func() {
						ui.Text("发送失败").Style(s.FontSize(11), s.TextColor(s.RGBA(255, 255, 255, 0.88)))
					})
					ui.Show(func() bool { return statusMemo.Get() == protocol.MessageStatusStopped }, func() {
						ui.Text("已停止").Style(s.FontSize(11), s.TextColor(s.RGBA(255, 255, 255, 0.78)))
					})
				})

				renderMessageHoverBar(sh, bot, msgID, msgMemo, isLatestMemo, liveRunForMsg, peekLiveRun, isUser)
				return
			}

			// V4.1 Assistant Bubble: Left-aligned neutral gray (#F3F4F6 / #222227), 18px radius, NO border, NO shadow
			ui.Column().Style(s.MaxWidth(560), s.Gap(5)).Children(func() {
				// Quiet recall indicator above bubble (reactively tracks liveRun and finalized RecallMeta)
				ui.Dynamic(func() {
					meta := recallMetaMemo.Get()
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
					ui.Column().Style(s.Gap(4), s.Padding(0, 4)).Children(func() {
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

				ui.Column().Style(
					s.Background(assistantBubbleColor()),
					s.Radius(18),
					s.Padding(13, 16),
					s.Gap(6),
					s.Dynamic(func() s.Attr {
						seq := seqMemo.Get()
						if sh.App.HighlightedSeq.Get() == seq && seq > 0 {
							return s.Of(s.BorderWidth(1.5), s.BorderColor(botAccentColor(sh, bot.ID, bot.IsDefault)))
						}
						return s.BorderWidth(0)
					}),
				).Children(func() {
					ui.Dynamic(func() {
						if rp := replyPreviewMemo.Get(); rp != nil {
							renderQuotePreviewInline(sh, bot, *rp, false)
						}
					})

					// Markdown body (reactively switches between markdown.Stream and markdown.View on ActiveRunVersion)
					mdOpts := &markdown.Options{
						Theme:              assistantMarkdownTheme,
						PreserveLineBreaks: true,
						Menu: func(menu *ui.Menu, _ string) {
							menu.Item("引用").OnClick(func() {
								cp := msgMemo.Peek()
								sh.App.QuoteTarget.Set(&cp)
							})
						},
					}
					ui.Dynamic(func() {
						if liveRun := liveRunForMsg(); liveRun != nil {
							markdown.Stream(liveRun.Text, liveRun.Done, mdOpts)
						} else {
							markdown.View(contentMemo.Get(), mdOpts)
						}
					})

					ui.Show(func() bool { return statusMemo.Get() == protocol.MessageStatusStopped }, func() {
						ui.Text("已停止").Style(s.FontSize(11), s.TextColor(textTertiaryColor()))
					})
					ui.Show(func() bool { return statusMemo.Get() == protocol.MessageStatusFailed }, func() {
						ui.Text("生成失败").Style(s.FontSize(11), s.TextColor(s.Palette.Danger))
					})
				})

				// Single-line quiet memory whisper (NO box/banner, reactively tracks liveRun and finalized MemoryEvents)
				ui.Dynamic(func() {
					events := memEventsMemo.Get()
					if liveRun := liveRunForMsg(); liveRun != nil {
						if le := liveRun.MemoryEvents.Get(); len(le) > 0 {
							events = le
						}
					}
					if len(events) == 0 {
						return
					}
					ui.Column().Style(s.Gap(4), s.Padding(2, 4, 0, 4)).Children(func() {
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
								textLinkBtn("查看", botAccentColor(sh, bot.ID, bot.IsDefault), func() {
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
									textLinkBtn("撤销", botAccentColor(sh, bot.ID, bot.IsDefault), func() {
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

				renderMessageHoverBar(sh, bot, msgID, msgMemo, isLatestMemo, liveRunForMsg, peekLiveRun, isUser)
			})
		})
	})
}

func renderQuotePreviewInline(sh *ShellUI, bot protocol.BotDTO, qp protocol.QuoteReplyPreviewDTO, onDarkAccent bool) {
	qRole := bot.Name
	if qp.Role == protocol.MessageRoleUser {
		qRole = "我"
	}
	borderCol := botAccentColor(sh, bot.ID, bot.IsDefault)
	textCol := s.Palette.TextMuted
	hoverBg := hoverSurfaceColor()
	if onDarkAccent {
		borderCol = s.RGBA(255, 255, 255, 0.72)
		textCol = s.RGBA(255, 255, 255, 0.88)
		hoverBg = s.RGBA(255, 255, 255, 0.12)
	}
	ui.Row().Style(
		s.BorderWidth(0, 0, 0, 2),
		s.BorderColor(borderCol),
		s.Padding(2, 6, 2, 8),
		s.Hover(s.Background(hoverBg)),
		s.Radius(4),
	).OnClick(func() {
		go func() { _ = sh.App.JumpToMessage(context.Background(), bot.ID, qp.Seq) }()
	}).Children(func() {
		ui.Textf("引用 %s (#%d)：%s", qRole, qp.Seq, truncateText(qp.Snippet, 64)).Style(
			s.FontSize(11.5),
			s.TextColor(textCol),
			tnumAttr(),
		)
	})
}

func renderMessageHoverBar(
	sh *ShellUI,
	bot protocol.BotDTO,
	msgID string,
	msgMemo *ui.Memo[protocol.MessageDTO],
	isLatestMemo *ui.Memo[bool],
	liveRunForMsg func() *model.ActiveRunStream,
	peekLiveRun func() *model.ActiveRunStream,
	isUser bool,
) {
	// Hover action bar (#8: smooth 150ms fade + subtle 2px slide-up on row hover; retryable stays visible)
	bar := ui.Row().Style(
		s.Align(s.Center),
		s.Gap(2),
		s.Padding(1, 2),
		s.Dynamic(func() s.Attr {
			if isUser && sh.App.RetryableMsgIDs.Get()[msgID] {
				return s.Of(s.Opacity(1), s.Y(0))
			}
			return s.Of(s.Opacity(0), s.Y(2), s.GroupHover(s.Opacity(1), s.Y(0)))
		}),
		ui.Animate(&ui.Transition{Opacity: true, Pose: true, Animation: animHover150}),
	)

	miniAct := func(label string, col s.Color, onClick func()) {
		ui.ButtonBase().
			Label(label).
			Style(
				s.Padding(3, 7),
				s.Radius(6),
				s.Hover(s.Background(hoverSurfaceColor())),
				s.Pressed(s.Scale(0.93)),
				ui.Animate(&ui.Transition{Colors: true, Pose: true, Animation: animPress120}),
			).
			OnClick(onClick).
			Children(func() {
				ui.Text(label).Style(s.FontSize(11), s.FontWeight(s.Medium), s.TextColor(col))
			})
	}

	bar.Children(func() {
		miniAct("引用", textTertiaryColor(), func() {
			cp := msgMemo.Peek()
			sh.App.QuoteTarget.Set(&cp)
		})
		miniAct("复制", textTertiaryColor(), func() {
			copyMessageToClipboard(sh, msgMemo.Peek(), peekLiveRun())
		})
		if isUser {
			ui.Show(func() bool { return sh.App.RetryableMsgIDs.Get()[msgID] }, func() {
				miniAct("重试", botAccentColor(sh, bot.ID, bot.IsDefault), func() {
					snap := msgMemo.Peek()
					go func() { _, _ = sh.App.RetryUserMessage(context.Background(), bot.ID, snap) }()
				})
			})
		} else {
			ui.Show(func() bool {
				return isLatestMemo.Get() && liveRunForMsg() == nil && !sh.App.StreamingBotIDs.Get()[bot.ID]
			}, func() {
				miniAct("重新生成", textTertiaryColor(), func() {
					go func() { _, _ = sh.App.RegenerateLatest(context.Background(), bot.ID, msgID) }()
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
