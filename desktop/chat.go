package main

import (
	"context"
	"fmt"
	"reflect"
	"slices"
	"strconv"
	"strings"
	"time"

	"github.com/egoist/mygo"
	s "github.com/egoist/mygo/style"
	"github.com/egoist/mygo/ui"
	"github.com/egoist/mygo/ui/markdown"
	"github.com/egoist/mygo/ui/markdown/parser"

	"github.com/eloxt/fairy/desktop/model"
	"github.com/eloxt/fairy/shared/protocol"
)

// Test hooks (nil in production) for deterministic regression testing of P0-1 and P1-4.
var (
	renderMessageRowPanicHook        func(msgID string)
	onNonInlinedUIBlocksRebuildHook  func(msgID string)
)

// Package-level vertical fade gradients for floating top Bot pill & bottom Composer capsule.
var (
	chatTopFadeGradient = ui.LinearGradient{
		From:  s.LightDark(s.RGBA(255, 255, 255, 0.96), s.RGBA(20, 20, 20, 0.96)),
		To:    s.LightDark(s.RGBA(255, 255, 255, 0), s.RGBA(20, 20, 20, 0)),
		Angle: 180,
		Start: 0.44,
		End:   1.0,
	}
	chatBottomFadeGradient = ui.LinearGradient{
		From:  s.LightDark(s.RGBA(255, 255, 255, 0.98), s.RGBA(20, 20, 20, 0.98)),
		To:    s.LightDark(s.RGBA(255, 255, 255, 0), s.RGBA(20, 20, 20, 0)),
		Angle: 0,
		Start: 0.56,
		End:   1.0,
	}
	assistantMarkdownTheme = &markdown.Theme{
		FontSize:            13.5,
		LineHeight:          1.60,
		CodeBackground:      inlineCodeBgColor(),
		InlineCodePadding:   0.25,
		CodeBlockBackground: codeBlockBgColor(),
		CodeBlockBorder:     codeBlockBorderColor(),
		QuoteBar:            quoteBarColor(),
		TableBorder:         tableBorderColor(),
		TableHeader:         tableHeaderBgColor(),
		Rule:                markdownRuleColor(),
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
	WindowFocused         *ui.Signal[bool]
	Lightbox              *lightboxState
	HugeMsgModal          *hugeMessageModalState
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
		WindowFocused:         sh.WindowFocused,
		Lightbox:              sh.MainLightbox,
		HugeMsgModal:          sh.HugeMsgModal,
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
	// V2.4.1: insert centered natural Chinese timestamp before the first message, whenever >= 5 minutes
	// elapsed since the preceding message, or on cross-day transitions.
	rowsMemo := ui.NewMemoFunc(func() []timelineRow {
		msgs := bindings.Messages.Get()
		var rows []timelineRow
		var prevTime *time.Time
		for _, m := range msgs {
			if m.Status == protocol.MessageStatusSuperseded {
				continue
			}
			if !m.CreatedAt.IsZero() {
				needDivider := prevTime == nil ||
					!sameLocalDate(*prevTime, m.CreatedAt) ||
					m.CreatedAt.Sub(*prevTime) >= 5*time.Minute
				if needDivider {
					rows = append(rows, timelineRow{
						Key:       "time:" + m.ID,
						IsDate:    true,
						DateLabel: formatTimeSeparator(m.CreatedAt),
					})
				}
				tCopy := m.CreatedAt
				prevTime = &tCopy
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
					renderSafeTimelineRow(sh, r, msgMapMemo, func() {
						if r.IsDate {
							ui.Row().Style(s.Width(s.Fill), s.Justify(s.Center), s.Padding(10, 0, 4, 0)).Children(func() {
								ui.Text(r.DateLabel).Style(
									s.FontSize(11.5),
									s.TextColor(s.Palette.TextMuted),
									tnumAttr(),
								)
							})
							return
						}
						renderMessageRow(sh, bot, r.MsgID, r.Role, msgMapMemo, bindings)
					})
				})
				// New message row gentle upward entrance (#6); existing rows stay rock-solid while streaming or appending!
				listRef.EstimatedRowHeight(200).FollowEnd().RowStyle(s.Of(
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

func equalUIBlockSlices(a, b []protocol.UIBlockDTO) bool {
	if len(a) != len(b) {
		return false
	}
	for i := range a {
		if a[i].BlockID != b[i].BlockID || a[i].Type != b[i].Type || a[i].Title != b[i].Title {
			return false
		}
		if !reflect.DeepEqual(a[i].Chart, b[i].Chart) || !reflect.DeepEqual(a[i].Widget, b[i].Widget) {
			return false
		}
	}
	return true
}

// renderSafeTimelineRow wraps each ui.List row builder with a panic recovery boundary (P1-4)
// so a malformed message never crashes the timeline, rendering a fallback card with copy-raw action.
func renderSafeTimelineRow(sh *ShellUI, r timelineRow, msgMapMemo *ui.Memo[map[string]protocol.MessageDTO], renderFn func()) {
	panicked := false
	func() {
		defer func() {
			if rec := recover(); rec != nil {
				panicked = true
			}
		}()
		renderFn()
	}()
	if !panicked {
		return
	}
	rawContent := ""
	if msgMapMemo != nil && r.MsgID != "" {
		if m, ok := msgMapMemo.Peek()[r.MsgID]; ok {
			rawContent = m.Content
		}
	}
	ui.Column().Style(
		s.Width(s.Fill),
		s.MaxWidth(680),
		s.AlignSelf(s.Center),
		s.Padding(6, 0),
	).Children(func() {
		ui.Row().
			Label("消息渲染异常保护卡片").
			Style(
				s.Width(s.Fill),
				s.MaxWidth(520),
				s.Radius(12),
				s.Background(insetGroupBgColor()),
				s.BorderWidth(1),
				s.BorderColor(insetGroupBorderColor()),
				s.Padding(10, 14),
				s.Align(s.Center),
				s.Justify(s.SpaceBetween),
				s.Gap(10),
			).
			Children(func() {
				ui.Row().Style(s.Grow(1), s.MinWidth(0), s.Align(s.Center), s.Gap(7)).Children(func() {
					ui.Icon(svgAlert).Style(s.Size(14), s.TextColor(reauthBadgeTextColor()), s.NoShrink(true))
					ui.Text("该消息渲染异常，已自动保护界面").Style(
						s.Grow(1),
						s.MinWidth(0),
						s.FontSize(12.5),
						s.TextColor(s.Palette.TextMuted),
					)
				})
				if rawContent != "" {
					ghostActionBtn(sh, "复制原始内容", func() {
						if sh != nil && sh.WriteClipboard != nil {
							sh.WriteClipboard(rawContent)
						} else if ctx := ui.Current(); ctx != nil {
							ctx.Clipboard().SetText(rawContent)
						} else {
							mygo.Clipboard.WriteText(rawContent)
						}
						if sh != nil && sh.App != nil && sh.App.OnToast != nil {
							sh.App.OnToast("已复制", "已复制消息原始内容", "info")
						}
					})
				}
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
	if renderMessageRowPanicHook != nil {
		renderMessageRowPanicHook(msgID)
	}
	isUser := role == protocol.MessageRoleUser

	msgMemo := ui.NewMemoFunc(func() protocol.MessageDTO {
		return msgMapMemo.Get()[msgID]
	}, func(a, b protocol.MessageDTO) bool {
		return reflect.DeepEqual(a, b)
	})
	contentMemo := ui.NewMemo(func() string { return msgMemo.Get().Content })
	statusMemo := ui.NewMemo(func() protocol.MessageStatus { return msgMemo.Get().Status })
	seqMemo := ui.NewMemo(func() int64 { return msgMemo.Get().Seq })
	createdAtMemo := ui.NewMemo(func() time.Time { return msgMemo.Get().CreatedAt })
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
	citationsMemo := ui.NewMemoFunc(func() []protocol.CitationDTO {
		return msgMemo.Get().Citations
	}, func(a, b []protocol.CitationDTO) bool {
		return reflect.DeepEqual(a, b)
	})
	uiBlocksMemo := ui.NewMemoFunc(func() []protocol.UIBlockDTO {
		return msgMemo.Get().UIBlocks
	}, func(a, b []protocol.UIBlockDTO) bool {
		return reflect.DeepEqual(a, b)
	})
	todoItemsMemo := ui.NewMemoFunc(func() []protocol.TodoItemDTO {
		return msgMemo.Get().TodoItems
	}, func(a, b []protocol.TodoItemDTO) bool {
		return reflect.DeepEqual(a, b)
	})
	questionsMemo := ui.NewMemoFunc(func() []protocol.ToolQuestionDTO {
		return msgMemo.Get().Questions
	}, func(a, b []protocol.ToolQuestionDTO) bool {
		return reflect.DeepEqual(a, b)
	})
	receiptTracesMemo := ui.NewMemoFunc(func() []protocol.ToolTraceDTO {
		raw := msgMemo.Get().ToolTraces
		var out []protocol.ToolTraceDTO
		for _, tr := range raw {
			if strings.EqualFold(strings.TrimSpace(tr.CapsuleMode), "receipt") {
				out = append(out, tr)
			}
		}
		return out
	}, func(a, b []protocol.ToolTraceDTO) bool {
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
				// V2.4.1 User message row: outer left-bottom side actions + hover minute timestamp + user bubble
				ui.Row().Style(
					s.Width(s.Fill),
					s.Align(s.End),
					s.Justify(s.End),
					s.Gap(8),
				).Children(func() {
					renderSideMessageActions(sh, bot, msgID, msgMemo, createdAtMemo, peekLiveRun, true, bindings)

					// V4.4 User Bubble: Follows BotDTO.AvatarColor dual-mode bubble palette, 18px radius (#3 color transition)
					// Reserves 76px side safety zone via Shrink(1)+MinWidth(0) alongside NoShrink side actions.
					ui.Column().
						Tooltip(formatFullMinuteTooltip(msgMemo.Peek().CreatedAt)).
						Style(
							s.MaxWidth(480),
							s.Shrink(1),
							s.MinWidth(0),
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
							ui.Dynamic(func() {
								rawText := contentMemo.Get()
								displayText, isHuge, omitted := truncateHugeMessageForTimeline(rawText, hugeMessageByteThreshold)
								ui.Text(displayText).Selectable().Style(
									s.FontSize(13.5),
									s.LineHeight(1.55),
									s.Dynamic(func() s.Attr {
										return s.TextColor(botBubbleTextColor(sh, bot.ID))
									}),
								)
								if isHuge {
									renderHugeMessageTruncatedBarWithModal(sh, bindings.HugeMsgModal, rawText, omitted)
								}
							})
						})
						ui.Show(func() bool { return statusMemo.Get() == protocol.MessageStatusFailed }, func() {
							ui.Text("发送失败").Style(s.FontSize(11), s.TextColor(s.RGBA(255, 255, 255, 0.88)))
						})
						ui.Show(func() bool { return statusMemo.Get() == protocol.MessageStatusStopped }, func() {
							ui.Text("已停止").Style(s.FontSize(11), s.TextColor(s.RGBA(255, 255, 255, 0.78)))
						})
					})
				})
				return
			}

			// V2.4-A / V2.4.1 Assistant Message:
			// - Zero empty bubbles before first visible character (native Kage Bot-avatar Shimmer instead)
			// - Outer right-bottom side actions (Quote + Copy icons) + hover minute timestamp
			// - Bottom horizontal web_search citation pills + write-only collapsible receipts + 6-state approval cards
			shimmerStatusMemo := ui.NewMemo(func() string {
				liveRun := liveRunForMsg()
				if liveRun == nil {
					return ""
				}
				if liveRun.StatusText != nil {
					if st := strings.TrimSpace(liveRun.StatusText.Get()); st != "" {
						return st
					}
				}
				if liveRun.ToolStatus != nil {
					if ts := strings.TrimSpace(liveRun.ToolStatus.Get()); ts != "" {
						return ts
					}
				}
				return ""
			})

			showTextBubble := ui.NewMemo(func() bool {
				if liveRun := liveRunForMsg(); liveRun != nil {
					if liveRun.HasVisibleText != nil && liveRun.HasVisibleText.Get() {
						return true
					}
					if liveRun.Text != nil && model.HasVisibleBodyText(liveRun.Text.Get()) {
						return true
					}
				}
				if model.HasVisibleBodyText(contentMemo.Get()) {
					return true
				}
				if replyPreviewMemo.Get() != nil || parentAttachmentNoticeMemo.Get() != "" {
					return true
				}
				if len(citationsMemo.Get()) > 0 {
					return true
				}
				return false
			})

			// P0-1: Memoize non-inlined UIBlocks with custom equality so 100-token text streaming
			// triggers 0 rebuilds of the bottom ui_chart / ui_widget container when blocks are unchanged.
			nonInlinedBlocksMemo := ui.NewMemoFunc(func() []protocol.UIBlockDTO {
				blocks := uiBlocksMemo.Get()
				if len(blocks) == 0 {
					return nil
				}
				bodyForInline := contentMemo.Get()
				if liveRun := liveRunForMsg(); liveRun != nil && liveRun.Text != nil {
					bodyForInline = liveRun.Text.Get()
				}
				inlined := extractReferencedFairyBlockIDs(bodyForInline)
				var remaining []protocol.UIBlockDTO
				for _, blk := range blocks {
					if blk.BlockID != "" && inlined[blk.BlockID] {
						continue
					}
					remaining = append(remaining, blk)
				}
				return remaining
			}, equalUIBlockSlices)

			ui.Column().Style(s.Width(s.Fill), s.Gap(8)).Children(func() {
				// V2.4-B / P2-3 Anchored top todo_write progress strip (persistent collapse state + scroll)
				renderTodoProgressCard(sh, msgID, todoItemsMemo)

				// Pre-body native Kage Shimmer row in assistant left slot (zero bubble container)
				ui.Dynamic(func() {
					if showTextBubble.Get() {
						return
					}
					if txt := shimmerStatusMemo.Get(); txt != "" {
						renderBotShimmerStatusRow(sh, bot, txt, bindings.WindowFocused)
					}
				})

				// Visible assistant bubble + outer right-bottom side actions
				ui.Show(showTextBubble, func() {
					// P2-2: Live Height Floor prevents downward layout jitter while streaming markdown blocks.
					liveFloorHeight := ui.NewSignal(float32(0))
					ui.Watch(func() bool { return liveRunForMsg() != nil }, func(streaming, prev bool) {
						if !streaming && prev && liveFloorHeight.Peek() > 0 {
							liveFloorHeight.Set(0)
						}
					})

					ui.Row().Style(
						s.Width(s.Fill),
						s.Align(s.End),
						s.Justify(s.Start),
						s.Gap(8),
					).Children(func() {
						bubbleEl := ui.Column().
							Label("助手消息气泡").
							Tooltip(formatFullMinuteTooltip(msgMemo.Peek().CreatedAt)).
							Style(
								s.MaxWidth(560),
								s.Shrink(1),
								s.MinWidth(0),
								s.Background(assistantBubbleColor()),
								s.Radius(18),
								s.Padding(13, 16),
								s.Gap(6),
								s.Dynamic(func() s.Attr {
									seq := seqMemo.Get()
									borderAttr := s.BorderWidth(0)
									if bindings.HighlightedSeq.Get() == seq && seq > 0 {
										borderAttr = s.Of(s.BorderWidth(1.5), s.BorderColor(botAccentColor(sh, bot.ID)))
									}
									if fh := liveFloorHeight.Get(); fh > 0 {
										return s.Of(borderAttr, s.MinHeight(fh))
									}
									return borderAttr
								}),
								ui.Animate(&ui.Transition{Opacity: true, Animation: animHover140}),
								s.Enter(s.Opacity(0)),
							)
						ui.Watch(func() float32 { return bubbleEl.Size().Get().Height }, func(h, _ float32) {
							if peekLiveRun() != nil && h > liveFloorHeight.Peek() {
								liveFloorHeight.Set(h)
							}
						})
						bubbleEl.Children(func() {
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

							// Markdown body (reactively switches between markdown.Stream and markdown.View on ActiveRunVersion)
							openExternal := func(rawURL string) {
								if err := model.ValidateExternalCitationURL(rawURL); err != nil {
									if sh != nil && sh.App != nil && sh.App.OnToast != nil {
										sh.App.OnToast("无法打开链接", err.Error(), "warning")
									}
									return
								}
								opener := defaultOpenExternalURL
								if sh != nil && sh.OpenExternalURL != nil {
									opener = sh.OpenExternalURL
								}
								if err := opener(rawURL); err != nil && sh != nil && sh.App != nil && sh.App.OnToast != nil {
									sh.App.OnToast("打开链接失败", err.Error(), "warning")
								}
							}
							var mdOpts *markdown.Options
							mdOpts = &markdown.Options{
								Theme:              assistantMarkdownTheme,
								PreserveLineBreaks: true,
								Block: func(d *parser.Document, i int) bool {
									return renderMarkdownTableOverlayBlock(sh, d, i, mdOpts)
								},
								OnLink: func(dest string) bool {
									if strings.HasPrefix(dest, "citation:") {
										idxStr := strings.TrimPrefix(dest, "citation:")
										idx, err := strconv.Atoi(idxStr)
										if err == nil && idx > 0 {
											for i, c := range citationsMemo.Peek() {
												ci := c.Index
												if ci <= 0 {
													ci = i + 1
												}
												if ci == idx {
													openExternal(c.URL)
													return true
												}
											}
										}
										return true
									}
									openExternal(dest)
									return true
								},
								LinkColor: func(dest string) (s.Color, bool) {
									if strings.HasPrefix(dest, "citation:") {
										return botAccentColor(sh, bot.ID), true
									}
									return s.Color{}, false
								},
								Menu: func(menu *ui.Menu, _ string) {
									menu.Item("引用").OnClick(func() {
										cp := msgMemo.Peek()
										bindings.QuoteTarget.Set(&cp)
									})
								},
								Code: map[string]func(b *markdown.CodeBlockView){
									"fairy-block": func(b *markdown.CodeBlockView) {
										// Prompt Injection defense: ONLY look up validated block_id in messages.ui_blocks;
										// NEVER parse raw JSON from markdown body text.
										ui.Dynamic(func() {
											blockID := extractFairyBlockID(b.Info, b.Code())
											if blockID == "" {
												return
											}
											for _, blk := range uiBlocksMemo.Get() {
												if blk.BlockID == blockID {
													renderUIBlockCard(sh, bot, msgID, blk, bindings)
													return
												}
											}
										})
									},
								},
							}
							ui.Dynamic(func() {
								if liveRun := liveRunForMsg(); liveRun != nil {
									markdown.Stream(liveRun.Text, liveRun.Done, mdOpts)
								} else {
									rawBody := contentMemo.Get()
									displayBody, isHuge, omitted := truncateHugeMessageForTimeline(rawBody, hugeMessageByteThreshold)
									if cits := citationsMemo.Get(); len(cits) > 0 {
										displayBody = linkifyInlineCitations(displayBody, cits)
									}
									markdown.View(displayBody, mdOpts)
									if isHuge {
										renderHugeMessageTruncatedBarWithModal(sh, bindings.HugeMsgModal, rawBody, omitted)
									}
								}
							})

							// V2.4-A web_search bottom horizontal citation pills
							renderMessageCitationsBar(sh, citationsMemo)

							ui.Show(func() bool { return statusMemo.Get() == protocol.MessageStatusStopped }, func() {
								ui.Text("已停止").Style(s.FontSize(11), s.TextColor(textTertiaryColor()))
							})
							ui.Show(func() bool { return statusMemo.Get() == protocol.MessageStatusFailed }, func() {
								ui.Text("生成失败").Style(s.FontSize(11), s.TextColor(s.Palette.Danger))
							})
						})

						renderSideMessageActions(sh, bot, msgID, msgMemo, createdAtMemo, peekLiveRun, false, bindings)
					})
				})

				// Post-body Shimmer row (8px below existing assistant bubble when model invokes further tools)
				ui.Dynamic(func() {
					if !showTextBubble.Get() {
						return
					}
					if txt := shimmerStatusMemo.Get(); txt != "" {
						renderBotShimmerStatusRow(sh, bot, txt, bindings.WindowFocused)
					}
				})

				// V2.4-B / P0-1 Server-validated native UI blocks (ui_chart / ui_widget) not already mounted inline via fairy-block.
				// Subscribes ONLY to nonInlinedBlocksMemo so streaming text tokens never rebuild mounted charts/widgets.
				ui.Dynamic(func() {
					remaining := nonInlinedBlocksMemo.Get()
					if onNonInlinedUIBlocksRebuildHook != nil {
						onNonInlinedUIBlocksRebuildHook(msgID)
					}
					if len(remaining) == 0 {
						return
					}
					ui.Column().Style(s.Width(s.Fill), s.MaxWidth(560), s.Gap(8)).Children(func() {
						for _, blk := range remaining {
							renderUIBlockCard(sh, bot, msgID, blk, bindings)
						}
					})
				})

				// V2.4-A Write-only compact transparent receipt bars (strictly capsule_mode == "receipt")
				renderWriteToolReceiptsList(sh, receiptTracesMemo)

				// V2.4-B Structured clarification cards (ask_user_question, shared by Main & Standalone windows)
				renderToolQuestionsList(sh, bot, questionsMemo)

				// V2.2 / V2.4-A Inline Write-Operation Confirmation Cards (6 states, shared by Main & Standalone windows)
				renderToolApprovalsList(sh, approvalsMemo, bindings.HighlightedApprovalID)
			})
		})
	})
}

func isSafeFairyBlockID(s string) bool {
	if s == "" || len(s) > 128 {
		return false
	}
	for _, r := range s {
		if (r >= 'a' && r <= 'z') || (r >= 'A' && r <= 'Z') || (r >= '0' && r <= '9') || r == '_' || r == '-' {
			continue
		}
		return false
	}
	return true
}

// extractFairyBlockID extracts a validated block_id reference from a fairy-block fence info or body.
// It strictly rejects raw JSON payloads to prevent prompt-injection card forgery.
func extractFairyBlockID(info, code string) string {
	// 1. Check info string after "fairy-block" (e.g. "fairy-block blk_123" or "fairy-block id=blk_123")
	fields := strings.Fields(strings.TrimSpace(info))
	for i := 1; i < len(fields); i++ {
		tok := strings.TrimSpace(fields[i])
		tok = strings.TrimPrefix(tok, "block_id=")
		tok = strings.TrimPrefix(tok, "id=")
		if isSafeFairyBlockID(tok) {
			return tok
		}
	}
	// 2. Check single-line body ("blk_123" or "block_id: blk_123")
	trimmed := strings.TrimSpace(code)
	if trimmed == "" || strings.ContainsAny(trimmed, "{}\"\n\r") {
		return ""
	}
	if strings.HasPrefix(trimmed, "block_id:") {
		trimmed = strings.TrimSpace(strings.TrimPrefix(trimmed, "block_id:"))
	} else if strings.HasPrefix(trimmed, "id:") {
		trimmed = strings.TrimSpace(strings.TrimPrefix(trimmed, "id:"))
	}
	if isSafeFairyBlockID(trimmed) {
		return trimmed
	}
	return ""
}

func extractReferencedFairyBlockIDs(content string) map[string]bool {
	if !strings.Contains(content, "fairy-block") {
		return nil
	}
	res := make(map[string]bool)
	lines := strings.Split(content, "\n")
	for i := 0; i < len(lines); i++ {
		trimmed := strings.TrimSpace(lines[i])
		var fenceChar string
		var info string
		switch {
		case strings.HasPrefix(trimmed, "```"):
			fenceChar = "```"
			info = strings.TrimSpace(strings.TrimPrefix(trimmed, "```"))
		case strings.HasPrefix(trimmed, "~~~"):
			fenceChar = "~~~"
			info = strings.TrimSpace(strings.TrimPrefix(trimmed, "~~~"))
		default:
			continue
		}
		fields := strings.Fields(info)
		if len(fields) == 0 || fields[0] != "fairy-block" {
			continue
		}
		var bodyLines []string
		for j := i + 1; j < len(lines); j++ {
			if strings.HasPrefix(strings.TrimSpace(lines[j]), fenceChar) {
				i = j
				break
			}
			bodyLines = append(bodyLines, lines[j])
		}
		if id := extractFairyBlockID(info, strings.Join(bodyLines, "\n")); id != "" {
			res[id] = true
		}
	}
	return res
}

// linkifyInlineCitations turns standalone inline [N] references matching cits into clickable
// markdown links ([\[N\]](citation:N)) while skipping fenced code blocks, inline code spans,
// and existing markdown links.
func linkifyInlineCitations(content string, cits []protocol.CitationDTO) string {
	if content == "" || len(cits) == 0 || !strings.Contains(content, "[") {
		return content
	}
	validIdx := make(map[int]bool, len(cits))
	for i, c := range cits {
		idx := c.Index
		if idx <= 0 {
			idx = i + 1
		}
		validIdx[idx] = true
	}

	var b strings.Builder
	b.Grow(len(content) + len(cits)*16)
	lines := strings.Split(content, "\n")
	inFence := false
	for li, line := range lines {
		if li > 0 {
			b.WriteByte('\n')
		}
		trimmed := strings.TrimSpace(line)
		if strings.HasPrefix(trimmed, "```") || strings.HasPrefix(trimmed, "~~~") {
			inFence = !inFence
			b.WriteString(line)
			continue
		}
		if inFence || !strings.Contains(line, "[") {
			b.WriteString(line)
			continue
		}
		inCode := false
		for i := 0; i < len(line); {
			ch := line[i]
			if ch == '`' {
				inCode = !inCode
				b.WriteByte(ch)
				i++
				continue
			}
			if !inCode && ch == '[' {
				// Avoid rewriting already-escaped \[ or nested link text after !
				if i > 0 && (line[i-1] == '\\' || line[i-1] == '!') {
					b.WriteByte(ch)
					i++
					continue
				}
				j := i + 1
				for j < len(line) && line[j] >= '0' && line[j] <= '9' {
					j++
				}
				if j > i+1 && j < len(line) && line[j] == ']' {
					// Skip if already followed by '(' or '[' (existing markdown link/reference)
					nextCh := byte(0)
					if j+1 < len(line) {
						nextCh = line[j+1]
					}
					if nextCh != '(' && nextCh != '[' {
						num, err := strconv.Atoi(line[i+1 : j])
						if err == nil && validIdx[num] {
							fmt.Fprintf(&b, `[\[`+"%d"+`\]](citation:%d)`, num, num)
							i = j + 1
							continue
						}
					}
				}
			}
			b.WriteByte(ch)
			i++
		}
	}
	return b.String()
}

func renderMessageCitationsBar(sh *ShellUI, citationsMemo *ui.Memo[[]protocol.CitationDTO]) {
	ui.Dynamic(func() {
		cits := citationsMemo.Get()
		if len(cits) == 0 {
			return
		}
		ui.Row().
			Label("来源引用列表").
			Style(
				s.Width(s.Fill),
				s.Wrap(true),
				s.Align(s.Center),
				s.Gap(6),
				s.PaddingTop(6),
				s.BorderWidth(1, 0, 0, 0),
				s.BorderColor(insetDividerColor()),
			).
			Children(func() {
				for i, item := range cits {
					c := item
					idx := c.Index
					if idx <= 0 {
						idx = i + 1
					}
					shortLabel := strings.TrimSpace(c.Domain)
					if shortLabel == "" {
						shortLabel = truncateText(c.Title, 18)
					}
					if shortLabel == "" {
						shortLabel = "网页来源"
					}
					pillText := fmt.Sprintf("[%d] %s", idx, shortLabel)

					tipParts := make([]string, 0, 3)
					if t := strings.TrimSpace(c.Title); t != "" {
						tipParts = append(tipParts, t)
					}
					if pub := strings.TrimSpace(c.PublishedAt); pub != "" {
						tipParts = append(tipParts, pub)
					}
					if dom := strings.TrimSpace(c.Domain); dom != "" && len(tipParts) == 0 {
						tipParts = append(tipParts, dom)
					}
					tip := strings.Join(tipParts, " · ")

					ui.ButtonBase().
						Label(pillText).
						Tooltip(tip).
						Style(
							s.Padding(3, 9),
							s.Radius(999),
							s.Background(elevatedSurfaceColor()),
							s.BorderWidth(1),
							s.BorderColor(insetGroupBorderColor()),
							s.Hover(s.Background(hoverSurfaceColor())),
							s.Pressed(s.Scale(0.96)),
							ui.Animate(&ui.Transition{Colors: true, Pose: true, Animation: animPress120}),
						).
						OnClick(func() {
							if err := model.ValidateExternalCitationURL(c.URL); err != nil {
								if sh != nil && sh.App != nil && sh.App.OnToast != nil {
									sh.App.OnToast("无法打开链接", err.Error(), "warning")
								}
								return
							}
							opener := defaultOpenExternalURL
							if sh != nil && sh.OpenExternalURL != nil {
								opener = sh.OpenExternalURL
							}
							if err := opener(c.URL); err != nil && sh != nil && sh.App != nil && sh.App.OnToast != nil {
								sh.App.OnToast("打开链接失败", err.Error(), "warning")
							}
						}).
						Children(func() {
							ui.Text(pillText).Style(
								s.FontSize(11.5),
								s.TextColor(s.Palette.TextMuted),
								s.SingleLine(true),
								tnumAttr(),
							)
						})
				}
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

// renderSideMessageActions renders the V2.4.1 outer bottom-edge lightweight action icons
// (Quote + Copy, 15x15px icons inside 26x26px radius-7 hit areas, 4px gap, 4px bottom inset)
// plus the fixed-height hover minute timestamp directly above them, and keeps Retry always visible
// on failed / 0-char canceled user messages.
func renderSideMessageActions(
	sh *ShellUI,
	bot protocol.BotDTO,
	msgID string,
	msgMemo *ui.Memo[protocol.MessageDTO],
	createdAtMemo *ui.Memo[time.Time],
	peekLiveRun func() *model.ActiveRunStream,
	isUser bool,
	bindings chatViewBindings,
) {
	copied := ui.NewSignal(false)
	var cancelCopyTimer func()
	var copyGen uint64
	alive := true
	uiCtx := ui.Current()
	ui.OnCleanup(func() {
		alive = false
		copyGen++
		if cancelCopyTimer != nil {
			cancelCopyTimer()
			cancelCopyTimer = nil
		}
	})

	sideAlign := s.Start
	if isUser {
		sideAlign = s.End
	}
	iconDefaultCol := s.LightDark(s.Hex("#8C8C8C"), s.Hex("#7A7A7A"))

	ui.Column().Style(
		s.NoShrink(true),
		s.PaddingBottom(4),
		s.Gap(2),
		s.Align(sideAlign),
	).Children(func() {
		// Hover-only minute-accurate timestamp directly above side actions (fixed height -> zero jitter)
		ui.Box().Style(
			s.Height(15),
			s.Align(s.Center),
			s.Opacity(0),
			s.GroupHover(s.Opacity(1)),
			ui.Animate(&ui.Transition{Opacity: true, Animation: animHover140}),
		).Children(func() {
			ui.Text(func() string {
				return formatHoverMinuteTime(createdAtMemo.Get())
			}).Style(
				s.FontSize(11),
				s.TextColor(s.Palette.TextMuted),
				s.SingleLine(true),
				tnumAttr(),
			)
		})

		// Bottom-edge side actions row
		ui.Row().Style(
			s.Align(s.Center),
			s.Gap(4),
		).Children(func() {
			// Always-visible Retry button + V2.5-A Rate-Limit Auto-Resume pill for failed user messages
			if isUser {
				ui.Show(func() bool { return sh.App.RetryableMsgIDs.Get()[msgID] }, func() {
					ui.Row().Style(s.Align(s.Center), s.Gap(4)).Children(func() {
						ui.ButtonBase().
							Label("重试").
							Tooltip("重新发送").
							Style(
								s.Height(26),
								s.Padding(0, 7),
								s.Radius(7),
								s.Align(s.Center),
								s.Justify(s.Center),
								s.Hover(s.Background(hoverSurfaceColor())),
								s.Pressed(s.Scale(0.93)),
								ui.Animate(&ui.Transition{Colors: true, Pose: true, Animation: animPress120}),
							).
							OnClick(func() {
								snap := msgMemo.Peek()
								go func() { _, _ = sh.App.RetryUserMessage(sh.App.SessionContext(), bot.ID, snap) }()
							}).
							Children(func() {
								ui.Text("重试").Style(
									s.FontSize(11.5),
									s.FontWeight(s.Medium),
									s.Dynamic(func() s.Attr {
										return s.TextColor(botAccentColor(sh, bot.ID))
									}),
								)
							})

						ui.Dynamic(func() {
							rlInfo, ok := sh.App.RateLimitFailures.Get()[msgID]
							if !ok {
								return
							}
							offline := sh.App.OfflineMode.Get()
							busy := sh.App.ScheduledSendBusyIDs.Get()[bot.ID]
							loc := model.LoadLocationOrLocal(sh.App.LocalTimezone())
							btnLabel, _ := model.FormatRateLimitResumeButtonLabel(rlInfo, loc, time.Now())
							tip := "到点自动向当前助手发送「继续」"
							if offline {
								tip = "离线状态下暂无法设置自动发送计划"
							} else if busy {
								tip = "正在设置自动发送计划…"
							}
							ui.ButtonBase().
								Label(btnLabel).
								Tooltip(tip).
								Disabled(offline || busy).
								Style(
									s.Height(26),
									s.Padding(0, 10),
									s.Radius(999),
									s.Background(emeraldBadgeBgColor()),
									s.Align(s.Center),
									s.Justify(s.Center),
									s.Pressed(s.Scale(0.95)),
									s.Disabled(s.Opacity(0.45)),
									ui.Animate(&ui.Transition{Colors: true, Pose: true, Animation: animPress120}),
								).
								OnClick(func() {
									if sh.App.OfflineMode.Peek() || sh.App.ScheduledSendBusyIDs.Peek()[bot.ID] {
										return
									}
									curInfo, exists := sh.App.RateLimitFailureFor(msgID)
									if !exists {
										curInfo = rlInfo
									}
									clickLoc := model.LoadLocationOrLocal(sh.App.LocalTimezone())
									_, sendAt := model.FormatRateLimitResumeButtonLabel(curInfo, clickLoc, time.Now())
									go func(bID string, target time.Time) {
										_, _ = sh.App.UpsertScheduledSend(sh.App.SessionContext(), bID, model.UpsertScheduledSendRequest{
											Content: "继续",
											SendAt:  target,
											Source:  "rate_limit_resume",
										})
									}(bot.ID, sendAt)
								}).
								Children(func() {
									ui.Text(btnLabel).Style(
										s.FontSize(11.5),
										s.FontWeight(s.Medium),
										s.TextColor(emeraldBadgeTextColor()),
										s.SingleLine(true),
										tnumAttr(),
									)
								})
						})
					})
				})
			}

			// Hover-fading borderless Quote + Copy icon pair (26x26 hit area, 15x15 icons, 4px gap)
			ui.Row().Style(
				s.Align(s.Center),
				s.Gap(4),
				s.Opacity(0),
				s.GroupHover(s.Opacity(1)),
				ui.Animate(&ui.Transition{Opacity: true, Animation: animHover140}),
			).Children(func() {
				// Quote icon button
				ui.ButtonBase().
					Label("引用").
					Tooltip("引用").
					Style(
						s.Size(26),
						s.Radius(7),
						s.Background(s.Transparent),
						s.BorderWidth(0),
						s.Align(s.Center),
						s.Justify(s.Center),
						s.Hover(s.Background(hoverSurfaceColor())),
						s.Pressed(s.Scale(0.92)),
						ui.Animate(&ui.Transition{Colors: true, Pose: true, Animation: animPress120}),
					).
					OnClick(func() {
						cp := msgMemo.Peek()
						bindings.QuoteTarget.Set(&cp)
					}).
					Children(func() {
						ui.Icon(svgReply).Style(s.Size(15), s.TextColor(iconDefaultCol))
					})

				// Copy icon button (switches to brand-green checkmark for 1.2s on click)
				ui.ButtonBase().
					Label("复制").
					Tooltip("复制").
					Style(
						s.Size(26),
						s.Radius(7),
						s.Background(s.Transparent),
						s.BorderWidth(0),
						s.Align(s.Center),
						s.Justify(s.Center),
						s.Hover(s.Background(hoverSurfaceColor())),
						s.Pressed(s.Scale(0.92)),
						ui.Animate(&ui.Transition{Colors: true, Pose: true, Animation: animPress120}),
					).
					OnClick(func() {
						copyMessageToClipboard(sh, msgMemo.Peek(), peekLiveRun())
						copied.Set(true)
						copyGen++
						gen := copyGen
						if cancelCopyTimer != nil {
							cancelCopyTimer()
							cancelCopyTimer = nil
						}
						if uiCtx != nil {
							cancelCopyTimer = uiCtx.After(1200*time.Millisecond, func() {
								if !alive || copyGen != gen {
									return
								}
								copied.Set(false)
							})
						}
					}).
					Children(func() {
						ui.Dynamic(func() {
							if copied.Get() {
								ui.Icon(svgCheck).Style(s.Size(15), s.TextColor(s.Palette.Accent))
								return
							}
							ui.Icon(svgCopy).Style(s.Size(15), s.TextColor(iconDefaultCol))
						})
					})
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
