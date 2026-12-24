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
	ID          string
	Name        string
	AvatarIcon  string
	AvatarColor string
	IsDefault   bool
}

// chatViewBindings decouples chat/composer/inspector rendering from whether it is hosted
// in the main 3-column window (bound to SelectedBotID top-level signals) or a V4.5 focused
// standalone single-bot window (bound to per-botID AppState.BotState(botID) signals).
type chatViewBindings struct {
	Messages              *ui.Signal[[]protocol.MessageDTO]
	HasMoreBefore         *ui.Signal[bool]
	HasMoreAfter          *ui.Signal[bool]
	HighlightedSeq        *ui.Signal[int64]
	HighlightedApprovalID *ui.Signal[string]
	QuoteTarget           *ui.Signal[*protocol.MessageDTO]
	ComposerText          *ui.Signal[string]
	Memory                *model.MemoryPanelState
	InspectorOpen         *ui.Signal[bool]
	InspectorTab          *ui.Signal[int]
	ChatSearchOpen        *ui.Signal[bool]
	IsStandalone          bool
	SourceWindowID        string // "" for main window, "standalone:<botID>" for standalone single-bot window
	WindowWidth           *ui.Memo[float32]
	Lightbox              *lightboxState
}

func mainWindowChatBindings(sh *ShellUI) chatViewBindings {
	return chatViewBindings{
		Messages:              sh.App.Messages,
		HasMoreBefore:         sh.App.HasMoreBefore,
		HasMoreAfter:          sh.App.HasMoreAfter,
		HighlightedSeq:        sh.App.HighlightedSeq,
		HighlightedApprovalID: sh.App.HighlightedApprovalID,
		QuoteTarget:           sh.App.QuoteTarget,
		ComposerText:          sh.App.ComposerText,
		Memory:                sh.App.BotMemory,
		InspectorOpen:         sh.InspectorOpen,
		InspectorTab:          sh.InspectorTab,
		ChatSearchOpen:        sh.ChatSearchOpen,
		IsStandalone:          false,
		Lightbox:              sh.MainLightbox,
	}
}

func standaloneChatBindings(
	sh *ShellUI,
	botID string,
	inspectorOpen *ui.Signal[bool],
	inspectorTab *ui.Signal[int],
	chatSearchOpen *ui.Signal[bool],
	winWidth *ui.Memo[float32],
	lightbox *lightboxState,
) chatViewBindings {
	bs := sh.App.BotState(botID)
	return chatViewBindings{
		Messages:              bs.Messages,
		HasMoreBefore:         bs.HasMoreBefore,
		HasMoreAfter:          bs.HasMoreAfter,
		HighlightedSeq:        bs.HighlightedSeq,
		HighlightedApprovalID: bs.HighlightedApprovalID,
		QuoteTarget:           bs.QuoteTarget,
		ComposerText:          bs.ComposerText,
		Memory:                bs.Memory,
		InspectorOpen:         inspectorOpen,
		InspectorTab:          inspectorTab,
		ChatSearchOpen:        chatSearchOpen,
		IsStandalone:          true,
		SourceWindowID:        "standalone:" + botID,
		WindowWidth:           winWidth,
		Lightbox:              lightbox,
	}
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
	renderChatCanvas(sh, activeBotID, mainWindowChatBindings(sh))
}

func renderChatCanvas(sh *ShellUI, activeBotID *ui.Memo[string], bindings chatViewBindings) {
	isMac := sh.IsMacOS()

	ui.Box().Style(
		s.Grow(1),
		s.MinWidth(280),
		s.Height(s.Fill),
		s.Background(canvasSurfaceColor()),
		s.Overflow(s.Clip),
	).Children(func() {
		ui.Dynamic(func() {
			botID := activeBotID.Get()
			bot := sh.App.BotByID(botID)
			if bot == nil {
				if isMac || bindings.IsStandalone {
					dragH := float32(52)
					if !isMac {
						dragH = 44
					}
					ui.Box().Style(
						s.Position(s.Absolute),
						s.Top(0), s.Left(0), s.Right(0),
						s.Height(dragH),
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
					if bindings.IsStandalone {
						ui.Text("该助手已不可用").Style(
							s.FontSize(14),
							s.TextColor(s.Palette.TextMuted),
						)
						return
					}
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
			fileDragOver := ui.NewSignal(false)

			ui.Box().
				Style(s.Width(s.Fill), s.Height(s.Fill)).
				OnFileDragOver(func(over bool) {
					fileDragOver.Set(over)
				}).
				OnFileDrop(func(files []string) {
					fileDragOver.Set(false)
					if len(files) == 0 {
						return
					}
					paths := append([]string(nil), files...)
					go func(botID string, ps []string) {
						_, _ = sh.App.EnqueueDraftAttachmentPaths(context.Background(), botID, ps)
					}(b.ID, paths)
				}).
				Children(func() {
					// Full-height timeline with bot-switch upward fade entrance (#3) + floating scroll-to-bottom button (#7)
					renderChatTimeline(sh, b, bindings)

					// Top soft vertical fade mask (pure flat linear gradient, ZERO blur/glass)
					ui.Box().Style(
						s.Position(s.Absolute),
						s.Top(0), s.Left(0), s.Right(0),
						s.Height(68),
						s.ZIndex(10),
						ui.GradientFill(chatTopFadeGradient),
					).PassThrough(true)

					// Top draggable window strip:
					// - macOS: 52px hiddenInset title strip (main & standalone)
					// - Windows standalone: 44px draggable title strip (leaves right 138px caption controls clear)
					if isMac {
						ui.Box().Style(
							s.Position(s.Absolute),
							s.Top(0), s.Left(0), s.Right(0),
							s.Height(52),
							s.ZIndex(11),
						).DragWindow()
					} else if bindings.IsStandalone {
						ui.Box().Style(
							s.Position(s.Absolute),
							s.Top(0), s.Left(0), s.Right(0),
							s.Height(44),
							s.ZIndex(11),
						).DragWindow()
					}

					// Centered (or Win11 narrow left-aligned) Floating Bot Capsule Header + In-Chat Search Capsule
					renderFloatingChatHeader(sh, b, bindings)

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
						renderComposerForBot(sh, b, bindings)
					})

					// V2.1 File Drag-and-Drop Overlay
					renderFileDropzoneOverlay(sh, fileDragOver)
				})
		})
	})
}

func newChatHeaderMetaMemo(sh *ShellUI, initialBot protocol.BotDTO) *ui.Memo[chatHeaderMeta] {
	botID := initialBot.ID
	return ui.NewMemo(func() chatHeaderMeta {
		for _, b := range sh.App.Bots.Get() {
			if b.ID == botID {
				return chatHeaderMeta{
					ID:          b.ID,
					Name:        b.Name,
					AvatarIcon:  protocol.NormalizeBotAvatarIcon(b.AvatarIcon),
					AvatarColor: protocol.NormalizeBotAvatarColor(b.AvatarColor),
					IsDefault:   b.IsDefault,
				}
			}
		}
		return chatHeaderMeta{
			ID:          initialBot.ID,
			Name:        initialBot.Name,
			AvatarIcon:  protocol.NormalizeBotAvatarIcon(initialBot.AvatarIcon),
			AvatarColor: protocol.NormalizeBotAvatarColor(initialBot.AvatarColor),
			IsDefault:   initialBot.IsDefault,
		}
	})
}

func renderFloatingChatHeader(sh *ShellUI, initialBot protocol.BotDTO, bindings chatViewBindings) {
	ctx := ui.Current()
	isMac := sh.IsMacOS()
	botID := initialBot.ID
	headerMeta := newChatHeaderMetaMemo(sh, initialBot)
	searchQuery := ui.NewSignal("")
	searchHits := ui.NewSignalFunc([]protocol.SearchMessageHitDTO(nil), nil)
	var chatSearchInputEl ui.Element

	chatSearchInit := false
	ui.Watch(bindings.ChatSearchOpen.Get, func(open, _ bool) {
		if !chatSearchInit {
			chatSearchInit = true
			return
		}
		if open && ctx != nil {
			ctx.Post(func() {
				if chatSearchInputEl.Valid() {
					chatSearchInputEl.Focus()
				}
			})
		}
	})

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

	// V4.2 / V4.5 Floating Pure-White Bot Capsule Header:
	// Shows ONLY 20px geometric Bot avatar + Bot name (+ optional streaming dot); click toggles Inspector.
	// Standalone window respects macOS 76px traffic-light safe area (52px bar) and Win11 138px right caption safe area (44px bar, left-aligned when < 520px).
	capsuleHeight := float32(36)
	if bindings.IsStandalone && !isMac {
		capsuleHeight = 34
	}
	ui.Row().Style(
		s.Position(s.Absolute),
		s.Left(0), s.Right(0),
		s.ZIndex(15),
		s.Align(s.Center),
		s.Dynamic(func() s.Attr {
			if !bindings.IsStandalone {
				return s.Of(s.Top(10), s.Justify(s.Center), s.Padding(0, 16, 0, 16))
			}
			if isMac {
				leftSafe := float32(76)
				if ctx != nil {
					if tb := ctx.TitleBar().Get(); tb.Left > leftSafe {
						leftSafe = tb.Left
					}
				}
				pad := leftSafe + 16
				return s.Of(s.Top(8), s.Justify(s.Center), s.Padding(0, pad, 0, pad))
			}
			// Windows 11 standalone: 44px bar, 138px right caption safe area + 16px margin.
			rightSafe := float32(138)
			if ctx != nil {
				if tb := ctx.TitleBar().Get(); tb.Right > rightSafe {
					rightSafe = tb.Right
				}
			}
			winW := float32(760)
			if bindings.WindowWidth != nil {
				if w := bindings.WindowWidth.Get(); w > 0 {
					winW = w
				}
			}
			if winW < 520 {
				return s.Of(s.Top(5), s.Justify(s.Start), s.Padding(0, rightSafe+16, 0, 16))
			}
			pad := rightSafe + 16
			return s.Of(s.Top(5), s.Justify(s.Center), s.Padding(0, pad, 0, pad))
		}),
	).PassThrough(true).Children(func() {
		ui.ButtonBase().
			Label("切换右侧详情").
			Tooltip("点击切换右侧详情栏").
			Style(
				s.Height(capsuleHeight),
				s.MaxWidth(s.Fill),
				s.MinWidth(0),
				s.Overflow(s.Clip),
				s.Padding(0, 14, 0, 10),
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
				bindings.InspectorOpen.Set(!bindings.InspectorOpen.Peek())
			}).
			Children(func() {
				renderBotAvatarDynamic(
					func() string { return headerMeta.Get().AvatarIcon },
					func() string { return headerMeta.Get().AvatarColor },
					20,
					20,
				)
				ui.Text(func() string {
					return headerMeta.Get().Name
				}).Style(
					s.FontSize(13.5),
					s.FontWeight(s.Semibold),
					s.TextColor(s.Palette.Text),
					s.SingleLine(true),
					s.Shrink(1),
					s.MinWidth(0),
					s.MaxWidth(220),
				)
				ui.Show(func() bool { return sh.App.StreamingBotIDs.Get()[botID] }, func() {
					ui.Box().Style(
						s.Size(6.5),
						s.Radius(999),
						s.NoShrink(true),
						s.Dynamic(func() s.Attr {
							return s.Background(botIconColorForID(headerMeta.Get().AvatarColor))
						}),
					).Tooltip("生成中")
				})
			})
	})

	// Floating Pure-White In-Chat Search Capsule (triggered by ⌘F / Ctrl+F / Menu / Command Palette)
	ui.Show(bindings.ChatSearchOpen, func() {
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
				sf := ui.SearchField(searchQuery).Placeholder("查找消息…").OnSubmit(runLocalSearch)
				sf.Style(s.Grow(1))
				chatSearchInputEl = sf.Element
				ui.Dynamic(func() {
					if n := len(searchHits.Get()); n > 0 {
						ui.Textf("%d 条", n).Style(s.FontSize(11), s.TextColor(textTertiaryColor()), tnumAttr())
					}
				})
				textLinkBtn("查找", s.Palette.Accent, runLocalSearch)
				renderIconButton(sh, "关闭查找", "关闭", "xmark", svgClose, 12, false, func() {
					bindings.ChatSearchOpen.Set(false)
					searchHits.Set(nil)
				})
			})
			renderSearchHitsOverlay(sh, searchHits, bindings)
		})
	})
}

func renderSearchHitsOverlay(sh *ShellUI, searchHits *ui.Signal[[]protocol.SearchMessageHitDTO], bindings chatViewBindings) {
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
							if bindings.IsStandalone {
								_ = sh.App.JumpToMessageForBot(context.Background(), hit.Message.BotID, hit.Message.Seq)
							} else {
								_ = sh.App.JumpToMessage(context.Background(), hit.Message.BotID, hit.Message.Seq)
							}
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

func renderChatTimeline(sh *ShellUI, bot protocol.BotDTO, bindings chatViewBindings) {
	// Immutable row identity list: streaming completion or content updates keep existing rows identical
	// so ui.List never remakes them or replays Enter animations (V4.1-P1-1).
	rowsMemo := ui.NewMemoFunc(func() []timelineRow {
		msgs := bindings.Messages.Get()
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
		msgs := bindings.Messages.Get()
		m := make(map[string]protocol.MessageDTO, len(msgs))
		for _, item := range msgs {
			m[item.ID] = item
		}
		return m
	}, nil)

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
			emptyMeta := newChatHeaderMetaMemo(sh, bot)
			ui.Column().Style(
				s.Width(s.Fill),
				s.Height(s.Fill),
				s.Align(s.Center),
				s.Justify(s.Center),
				s.Gap(10),
				s.Padding(topPad, 24, botPad, 24),
			).Children(func() {
				renderBotAvatarDynamic(
					func() string { return emptyMeta.Get().AvatarIcon },
					func() string { return emptyMeta.Get().AvatarColor },
					56,
					52,
				)
				ui.Text(func() string {
					return emptyMeta.Get().Name
				}).Style(s.FontSize(17), s.FontWeight(s.Semibold), s.TextColor(s.Palette.Text))
			})
		}, func() {
			var listRef *ui.ListElement[timelineRow, string]

			ui.Column().Style(s.Width(s.Fill), s.Height(s.Fill), s.MinHeight(0)).Children(func() {
				ui.Show(bindings.HasMoreBefore, func() {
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
					renderMessageRow(sh, bot, r.MsgID, r.Role, msgMapMemo, bindings)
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
						if bindings.HasMoreBefore.Get() {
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
	bindings chatViewBindings,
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
	attachmentsMemo := ui.NewMemoFunc(func() []protocol.AttachmentDTO {
		return msgMemo.Get().Attachments
	}, func(a, b []protocol.AttachmentDTO) bool {
		return reflect.DeepEqual(a, b)
	})
	approvalsMemo := ui.NewMemoFunc(func() []protocol.ToolApprovalDTO {
		return msgMemo.Get().Approvals
	}, func(a, b []protocol.ToolApprovalDTO) bool {
		return reflect.DeepEqual(a, b)
	})
	parentAttachmentNoticeMemo := ui.NewMemo(func() string {
		if isUser {
			return ""
		}
		m := msgMemo.Get()
		if m.ParentUserMessageID == nil || *m.ParentUserMessageID == "" {
			return ""
		}
		parent, ok := msgMapMemo.Get()[*m.ParentUserMessageID]
		if !ok || len(parent.Attachments) == 0 {
			return ""
		}
		visionOK := sh.App.ActiveModelSupportsVision.Get()
		var warnMsg string
		var hasTruncated bool
		for _, a := range parent.Attachments {
			if w := strings.TrimSpace(a.ParseWarning); w != "" && warnMsg == "" {
				warnMsg = w
			} else if !visionOK && a.IsScannedPDF && warnMsg == "" {
				warnMsg = protocol.ScannedPDFUnreadableWarning
			}
			if a.ExtractedTruncated {
				hasTruncated = true
			}
		}
		if warnMsg != "" {
			return warnMsg
		}
		if hasTruncated {
			return protocol.DocumentTruncatedNotice
		}
		return ""
	})
	replyPreviewMemo := ui.NewMemoFunc(func() *protocol.QuoteReplyPreviewDTO {
		return msgMemo.Get().ReplyToPreview
	}, func(a, b *protocol.QuoteReplyPreviewDTO) bool {
		return reflect.DeepEqual(a, b)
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
				bindings.QuoteTarget.Set(&cp)
			})
			menu.Item("复制").OnClick(func() {
				copyMessageToClipboard(sh, snap, peekLiveRun())
			})
		}).Children(func() {
			if isUser {
				// V4.4 User Bubble: Follows BotDTO.AvatarColor dual-mode bubble palette, 18px radius (#3 color transition)
				ui.Column().Style(
					s.MaxWidth(500),
					s.Radius(18),
					s.Padding(10, 16),
					s.Gap(6),
					s.Dynamic(func() s.Attr {
						bubbleBg := botBubbleColor(sh, bot.ID)
						seq := seqMemo.Get()
						if bindings.HighlightedSeq.Get() == seq && seq > 0 {
							return s.Of(
								s.Background(bubbleBg),
								s.BorderWidth(2),
								s.BorderColor(s.LightDark(s.Hex("#171717"), s.Hex("#FFFFFF"))),
							)
						}
						return s.Of(s.Background(bubbleBg), s.BorderWidth(0))
					}),
					ui.Animate(&ui.Transition{Colors: true, Animation: animBotSwitch180}),
				).Children(func() {
					ui.Dynamic(func() {
						if rp := replyPreviewMemo.Get(); rp != nil {
							renderQuotePreviewInline(sh, bot, *rp, true, bindings)
						}
					})
					ui.Dynamic(func() {
						if atts := attachmentsMemo.Get(); len(atts) > 0 {
							renderMessageAttachments(sh, bot, atts, true, bindings)
						}
					})
					ui.Show(func() bool { return strings.TrimSpace(contentMemo.Get()) != "" }, func() {
						ui.Text(contentMemo).Selectable().Style(
							s.FontSize(13.5),
							s.LineHeight(1.55),
							s.Dynamic(func() s.Attr {
								return s.TextColor(botBubbleTextColor(sh, bot.ID))
							}),
						)
					})
					ui.Show(func() bool { return statusMemo.Get() == protocol.MessageStatusFailed }, func() {
						ui.Text("发送失败").Style(s.FontSize(11), s.TextColor(s.RGBA(255, 255, 255, 0.88)))
					})
					ui.Show(func() bool { return statusMemo.Get() == protocol.MessageStatusStopped }, func() {
						ui.Text("已停止").Style(s.FontSize(11), s.TextColor(s.RGBA(255, 255, 255, 0.78)))
					})
				})

				renderMessageHoverBar(sh, bot, msgID, msgMemo, peekLiveRun, isUser, bindings)
				return
			}

			// V4.3 Silent Assistant Bubble + V2.2 Read-Only Tool Status & 6-State Write Confirmation Cards
			ui.Column().Style(s.MaxWidth(560), s.Gap(6)).Children(func() {
				showTextBubble := ui.NewMemo(func() bool {
					if liveRunForMsg() != nil {
						return true
					}
					if strings.TrimSpace(contentMemo.Get()) != "" {
						return true
					}
					if replyPreviewMemo.Get() != nil || parentAttachmentNoticeMemo.Get() != "" {
						return true
					}
					st := statusMemo.Get()
					if st == protocol.MessageStatusStopped || st == protocol.MessageStatusFailed {
						return true
					}
					return len(approvalsMemo.Get()) == 0
				})

				ui.Show(showTextBubble, func() {
					ui.Column().Style(
						s.Background(assistantBubbleColor()),
						s.Radius(18),
						s.Padding(13, 16),
						s.Gap(6),
						s.Dynamic(func() s.Attr {
							seq := seqMemo.Get()
							if bindings.HighlightedSeq.Get() == seq && seq > 0 {
								return s.Of(s.BorderWidth(1.5), s.BorderColor(botAccentColor(sh, bot.ID)))
							}
							return s.BorderWidth(0)
						}),
					).Children(func() {
						ui.Dynamic(func() {
							if rp := replyPreviewMemo.Get(); rp != nil {
								renderQuotePreviewInline(sh, bot, *rp, false, bindings)
							}
						})
						ui.Show(func() bool { return parentAttachmentNoticeMemo.Get() != "" }, func() {
							ui.Text(parentAttachmentNoticeMemo).Style(
								s.FontSize(11.5),
								s.TextColor(s.Palette.TextMuted),
								s.LineHeight(1.4),
							)
						})

						// V2.2 Read-Only Tool Light Live Status (collapses smoothly on completion with 0 JSON logs)
						ui.Dynamic(func() {
							liveRun := liveRunForMsg()
							if liveRun == nil || liveRun.ToolStatus == nil {
								return
							}
							ui.Show(func() bool { return strings.TrimSpace(liveRun.ToolStatus.Get()) != "" }, func() {
								renderReadOnlyToolStatusRow(sh, liveRun.ToolStatus)
							})
						})

						// Markdown body (reactively switches between markdown.Stream and markdown.View on ActiveRunVersion)
						mdOpts := &markdown.Options{
							Theme:              assistantMarkdownTheme,
							PreserveLineBreaks: true,
							Menu: func(menu *ui.Menu, _ string) {
								menu.Item("引用").OnClick(func() {
									cp := msgMemo.Peek()
									bindings.QuoteTarget.Set(&cp)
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
				})

				// V2.2 Inline Write-Operation Confirmation Cards (6 states, shared by Main & Standalone windows)
				renderToolApprovalsList(sh, approvalsMemo, bindings.HighlightedApprovalID)

				renderMessageHoverBar(sh, bot, msgID, msgMemo, peekLiveRun, isUser, bindings)
			})
		})
	})
}

func renderQuotePreviewInline(sh *ShellUI, bot protocol.BotDTO, qp protocol.QuoteReplyPreviewDTO, onDarkAccent bool, bindings chatViewBindings) {
	textCol := s.Palette.TextMuted
	hoverBg := hoverSurfaceColor()
	if onDarkAccent {
		textCol = s.RGBA(255, 255, 255, 0.88)
		hoverBg = s.RGBA(255, 255, 255, 0.12)
	}
	row := ui.Row().Style(
		s.BorderWidth(0, 0, 0, 2),
		s.Padding(2, 6, 2, 8),
		s.Hover(s.Background(hoverBg)),
		s.Radius(4),
	)
	if onDarkAccent {
		row.Style(s.BorderColor(s.RGBA(255, 255, 255, 0.72)))
	} else {
		row.Style(s.Dynamic(func() s.Attr {
			return s.BorderColor(botAccentColor(sh, bot.ID))
		}))
	}
	snippet := truncateText(qp.Snippet, 64)
	row.OnClick(func() {
		go func() {
			if bindings.IsStandalone {
				_ = sh.App.JumpToMessageForBot(context.Background(), bot.ID, qp.Seq)
			} else {
				_ = sh.App.JumpToMessage(context.Background(), bot.ID, qp.Seq)
			}
		}()
	}).Children(func() {
		ui.Text(func() string {
			qRole := "我"
			if qp.Role != protocol.MessageRoleUser {
				qRole = botSyncedName(sh, bot.ID, bot.Name)
			}
			return fmt.Sprintf("引用 %s (#%d)：%s", qRole, qp.Seq, snippet)
		}).Style(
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
	peekLiveRun func() *model.ActiveRunStream,
	isUser bool,
	bindings chatViewBindings,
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
		if !isUser {
			miniAct("复制", textTertiaryColor(), func() {
				copyMessageToClipboard(sh, msgMemo.Peek(), peekLiveRun())
			})
		}
		miniAct("引用", textTertiaryColor(), func() {
			cp := msgMemo.Peek()
			bindings.QuoteTarget.Set(&cp)
		})
		if isUser {
			ui.Show(func() bool { return sh.App.RetryableMsgIDs.Get()[msgID] }, func() {
				ui.ButtonBase().
					Label("重试").
					Style(
						s.Padding(3, 7),
						s.Radius(6),
						s.Hover(s.Background(hoverSurfaceColor())),
						s.Pressed(s.Scale(0.93)),
						ui.Animate(&ui.Transition{Colors: true, Pose: true, Animation: animPress120}),
					).
					OnClick(func() {
						snap := msgMemo.Peek()
						go func() { _, _ = sh.App.RetryUserMessage(context.Background(), bot.ID, snap) }()
					}).
					Children(func() {
						ui.Text("重试").Style(
							s.FontSize(11),
							s.FontWeight(s.Medium),
							s.Dynamic(func() s.Attr {
								return s.TextColor(botAccentColor(sh, bot.ID))
							}),
						)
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
