package main

import (
	"context"
	"reflect"
	"slices"
	"strings"
	"sync/atomic"
	"time"

	"github.com/egoist/mygo"
	"github.com/egoist/mygo/plugins/glass"
	s "github.com/egoist/mygo/style"
	"github.com/egoist/mygo/ui"
	"github.com/egoist/mygo/ui/markdown"
	"github.com/egoist/mygo/ui/markdown/parser"

	"github.com/eloxt/fairy/desktop/model"
	"github.com/eloxt/fairy/shared/protocol"
)

// Test hooks (nil in production) for deterministic regression testing of P0-1 and P1-4.
var (
	renderMessageRowPanicHook       func(msgID string)
	onNonInlinedUIBlocksRebuildHook func(msgID string)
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
		Link:                s.LightDark(s.Hex("#171717"), s.Hex("#F2F2F2")),
		LinkUnderline:       true,
		Checkbox:            s.LightDark(s.Hex("#171717"), s.Hex("#525252")),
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
	Key           string
	MsgID         string
	Role          protocol.MessageRole
	IsDate        bool
	DateTimeUnix  int64
	AfterDate     bool
	IsRunShimmer  bool
	RunID         string
	IsTurnError   bool
	TurnUserMsgID string
	TopGap        float32
	PrevSameSide  bool
	NextSameSide  bool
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
						ui.Text(trFn(sh, "chat.bot_unavailable")).Style(
							s.FontSize(14),
							s.TextColor(s.Palette.TextMuted),
						)
						return
					}
					ui.Text(trFn(sh, "chat.empty_pick_bot")).Style(
						s.FontSize(14),
						s.TextColor(s.Palette.TextMuted),
					)
					primaryActionBtn(sh, trFn(sh, "sidebar.new_bot"), nil, func() {
						sh.NewBotDialogOpen.Set(true)
					})
				})
				return
			}

			b := *bot
			fileDragOver := ui.NewSignal(false)

			ui.Box().
				Label(trFn(sh, "chat.canvas_a11y")).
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

					// Top soft optical scroll-edge fade beneath floating Bot capsule (V6.0 ScrollEdge)
					ui.Box().Style(
						s.Position(s.Absolute),
						s.Top(0), s.Left(0), s.Right(0),
						s.Height(64),
						s.ZIndex(10),
					).Material(glass.ScrollEdge{Background: canvasSurfaceColor()}).PassThrough(true)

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
	searchDoneQuery := ui.NewSignal("")
	var searchGen atomic.Int64
	var chatSearchInputEl ui.Element

	resetSearchState := func() {
		searchGen.Add(1)
		searchHits.Set(nil)
		searchDoneQuery.Set("")
	}

	chatSearchInit := false
	ui.Watch(bindings.ChatSearchOpen.Get, func(open, _ bool) {
		if !chatSearchInit {
			chatSearchInit = true
			return
		}
		if !open {
			resetSearchState()
			return
		}
		if ctx != nil {
			ctx.Post(func() {
				if chatSearchInputEl.Valid() {
					chatSearchInputEl.Focus()
				}
			})
		}
	})

	searchQueryInit := false
	ui.Watch(searchQuery.Get, func(q, _ string) {
		if !searchQueryInit {
			searchQueryInit = true
			return
		}
		if strings.TrimSpace(q) == "" {
			resetSearchState()
		}
	})

	runLocalSearch := func() {
		q := strings.TrimSpace(searchQuery.Peek())
		if q == "" {
			resetSearchState()
			return
		}
		gen := searchGen.Add(1)
		searchDoneQuery.Set("")
		targetBotID := botID
		go func(query string, reqGen int64) {
			resp, err := sh.App.Client.SearchMessages(context.Background(), query, &targetBotID, 15)
			if err != nil {
				return
			}
			sh.App.RunOnUI(func() {
				if searchGen.Load() != reqGen || !bindings.ChatSearchOpen.Peek() || strings.TrimSpace(searchQuery.Peek()) != query {
					return
				}
				searchHits.Set(resp.Hits)
				searchDoneQuery.Set(query)
			})
		}(q, gen)
	}

	// V6.0 Optical Floating Bot Capsule Header (34px r999, 0.5dip hairline, Elevation 2, subtle backdrop blur):
	// Shows ONLY 20px static 3D Bot avatar + Bot name (+ optional streaming dot); click toggles Inspector.
	// Standalone window respects macOS 76px traffic-light safe area (52px bar) and Win11 138px right caption safe area (44px bar, left-aligned when < 520px).
	capsuleHeight := float32(34)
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
				return s.Of(s.Top(9), s.Justify(s.Center), s.Padding(0, pad, 0, pad))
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
			Label(trFn(sh, "chat.toggle_inspector_a11y")).
			Tooltip(trFn(sh, "chat.toggle_inspector_tip")).
			Style(
				s.Position(s.Relative),
				s.Height(capsuleHeight),
				s.MaxWidth(s.Fill),
				s.MinWidth(0),
				s.Overflow(s.Clip),
				s.Radius(999),
				s.BorderWidth(0.5),
				s.BorderColor(hairlineDefaultColor()),
				elevation2Shadow(),
				pressScaleAttr(),
				ui.Animate(&ui.Transition{Opacity: true, Pose: true, Colors: true, Animation: animBotSwitch180}),
				s.Enter(s.Opacity(0.45), s.Scale(0.95)),
			).
			OnClick(func() {
				bindings.InspectorOpen.Set(!bindings.InspectorOpen.Peek())
			}).
			Children(func() {
				// Optical backdrop blur layer (disabled automatically under ReduceTransparency)
				ui.Show(func() bool {
					return ctx == nil || !ctx.Preferences().ReduceTransparency
				}, func() {
					ui.Box().Style(
						s.Position(s.Absolute),
						s.Top(0), s.Left(0), s.Right(0), s.Bottom(0),
						s.Radius(999),
					).Material(glass.Blur{Radius: 12}).PassThrough(true)
				})
				ui.Row().Style(
					s.Height(s.Fill),
					s.MaxWidth(s.Fill),
					s.MinWidth(0),
					s.Padding(0, 12, 0, 8),
					s.Radius(999),
					s.Align(s.Center),
					s.Gap(7),
					s.Background(func() s.Color {
						if ctx != nil && ctx.Preferences().ReduceTransparency {
							return elevatedSurfaceColor()
						}
						return s.LightDark(s.RGBA(255, 255, 255, 0.92), s.RGBA(32, 32, 35, 0.90))
					}),
					s.Hover(s.Background(s.LightDark(s.RGBA(246, 246, 248, 0.96), s.RGBA(42, 42, 46, 0.94)))),
					ui.Animate(&ui.Transition{Colors: true, Animation: animHover140}),
				).Children(func() {
					renderBotAvatarView(BotAvatarProps{
						BotID:         botID,
						Scene:         AvatarSceneChatHeader,
						ReactiveIcon:  func() string { return headerMeta.Get().AvatarIcon },
						ReactiveColor: func() string { return headerMeta.Get().AvatarColor },
						IsWorking:     func() bool { return sh.App.StreamingBotIDs.Get()[botID] },
						BoxSize:       20,
						IconSize:      20,
					})
					ui.Text(func() string {
						return headerMeta.Get().Name
					}).Style(
						s.FontSize(13.5),
						s.FontWeight(s.Semibold),
						s.LetterSpacing(-0.12),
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
							s.Background(s.Palette.Accent),
						).Tooltip(trFn(sh, "chat.generating_tip"))
					})
				})
			})
	})

	// Floating Single-Layer Optical In-Chat Search Capsule (V6.0 AC-04: zero double border / zero duplicate magnifier)
	ui.Show(bindings.ChatSearchOpen, func() {
		ui.Row().PassThrough(true).Style(
			s.Position(s.Absolute),
			s.Top(52), s.Left(20), s.Right(20),
			s.Justify(s.Center),
			s.ZIndex(17),
			ui.Animate(&ui.Transition{Opacity: true, Pose: true, Animation: animSearch200}),
			s.Enter(s.Opacity(0), s.Y(-6)),
			s.Exit(s.Opacity(0), s.Y(-6)),
		).Children(func() {
			ui.Column().Style(
				s.Width(s.Fill),
				s.MaxWidth(540),
				s.Gap(6),
			).Children(func() {
				ui.Row().Label(trFn(sh, "chat.search_pill_a11y")).Style(
					s.Width(s.Fill),
					s.Height(34),
					s.Padding(0, 8, 0, 12),
					s.Radius(999),
					s.Background(elevatedSurfaceColor()),
					s.BorderWidth(0.5),
					s.BorderColor(hairlineDefaultColor()),
					elevation2Shadow(),
					fairyFloatingCapsuleFocusAttr(),
					s.Align(s.Center),
					s.Gap(6),
				).Children(func() {
					// Single leading 1.6-stroke magnifying glass + borderless ui.TextInput + conditional 20x20 clear button
					// inside the single 34px optical capsule — zero double border, zero duplicate magnifier.
					ui.Box().Label(trFn(sh, "chat.search_icon_a11y")).Style(
						s.Size(16),
						s.Align(s.Center),
						s.Justify(s.Center),
						s.NoShrink(true),
					).Children(func() {
						renderIcon(sh, "magnifyingglass", svgSearch, 13.5, textTertiaryColor())
					})
					ti := ui.TextInput(searchQuery).Placeholder(trFn(sh, "chat.find_placeholder")).OnSubmit(runLocalSearch).OnTextKey(func(ev ui.TextKey) bool {
						if ev.Key == ui.KeyEscape {
							if searchQuery.Peek() != "" {
								searchQuery.Set("")
								resetSearchState()
							} else {
								bindings.ChatSearchOpen.Set(false)
								resetSearchState()
							}
							return true
						}
						return false
					})
					ti.FocusRing(false)
					ti.Label(trFn(sh, "chat.find_input_a11y")).Style(
						s.Grow(1),
						s.MinWidth(0),
						s.Height(s.Fill),
						s.Background(s.Transparent),
						s.BorderWidth(0),
						s.Radius(0),
						s.Padding(0, 4),
						s.FontSize(12.5),
						s.SingleLine(true),
						s.Hover(s.Background(s.Transparent)),
						s.Focused(s.BorderWidth(0), s.Background(s.Transparent), s.Shadow(s.BoxShadow{})),
					)
					chatSearchInputEl = ti.Element
					ui.Show(func() bool { return searchQuery.Get() != "" }, func() {
						ui.ButtonBase().
							Label(trFn(sh, "chat.clear_search")).
							Tooltip(trFn(sh, "chat.clear_search")).
							Style(
								s.Size(20),
								s.Radius(999),
								s.Align(s.Center),
								s.Justify(s.Center),
								s.NoShrink(true),
								s.Background(subtleFillColor()),
								s.Hover(s.Background(hoverSurfaceColor())),
								pressScaleAttr(),
								ui.Animate(&ui.Transition{Colors: true, Pose: true, Animation: animPress120}),
							).
							OnClick(func() {
								searchQuery.Set("")
								resetSearchState()
								if chatSearchInputEl.Valid() {
									chatSearchInputEl.Focus()
								}
							}).
							Children(func() {
								renderIcon(sh, "xmark", svgClose, 10, textTertiaryColor())
							})
					})
					ui.Dynamic(func() {
						_ = activeUILang(sh)
						hits := searchHits.Get()
						if n := len(hits); n > 0 {
							ui.Text(trf(sh, "chat.match_count", n)).Style(typoMicro(), s.TextColor(textTertiaryColor()), s.NoShrink(true))
							return
						}
						q := strings.TrimSpace(searchQuery.Get())
						if q != "" && searchDoneQuery.Get() == q {
							ui.Text(tr(sh, "chat.no_matches")).Style(typoMicro(), s.TextColor(textTertiaryColor()), s.NoShrink(true))
						}
					})
					textLinkBtn(trFn(sh, "chat.find_btn"), s.Palette.Accent, runLocalSearch)
					renderBorderlessIconBtn(sh, trFn(sh, "chat.close_find"), trFn(sh, "common.close"), "xmark", svgClose, 24, 6, 12, false, func() {
						bindings.ChatSearchOpen.Set(false)
						resetSearchState()
					})
				})
				renderSearchHitsOverlay(sh, searchHits, searchQuery, searchDoneQuery, bindings)
			})
		})
	})
}

func renderSearchHitsOverlay(
	sh *ShellUI,
	searchHits *ui.Signal[[]protocol.SearchMessageHitDTO],
	searchQuery *ui.Signal[string],
	searchDoneQuery *ui.Signal[string],
	bindings chatViewBindings,
) {
	ui.Dynamic(func() {
		_ = activeUILang(sh)
		hits := searchHits.Get()
		if len(hits) == 0 {
			q := strings.TrimSpace(searchQuery.Get())
			if q != "" && searchDoneQuery.Get() == q {
				ui.Box().Label(tr(sh, "chat.no_match_notice_a11y")).Style(
					s.Width(s.Fill),
					s.Radius(12),
					s.Padding(12, 14),
					s.Background(elevatedSurfaceColor()),
					s.BorderWidth(0.5),
					s.BorderColor(hairlineDefaultColor()),
					elevation2Shadow(),
					s.Align(s.Center),
					s.Justify(s.Center),
				).Children(func() {
					ui.Text(trf(sh, "chat.no_match_for", truncateText(q, 32))).Style(
						s.FontSize(12),
						s.TextColor(s.Palette.TextMuted),
					)
				})
			}
			return
		}
		ui.ScrollView().Style(
			s.MaxHeight(160),
			s.Width(s.Fill),
			s.Radius(12),
			s.Padding(6),
			s.Background(elevatedSurfaceColor()),
			s.BorderWidth(0.5),
			s.BorderColor(hairlineDefaultColor()),
			elevation2Shadow(),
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

func messageHasAttachedTrailingBlocks(m protocol.MessageDTO) bool {
	if len(m.Approvals) > 0 || len(m.Questions) > 0 || len(m.UIBlocks) > 0 {
		return true
	}
	for _, tr := range m.ToolTraces {
		if isVisibleWriteReceiptTrace(tr) {
			return true
		}
	}
	return false
}

func renderChatTimeline(sh *ShellUI, bot protocol.BotDTO, bindings chatViewBindings) {
	// Immutable row identity list: streaming completion or content updates keep existing rows identical
	// so ui.List never remakes them or replays Enter animations (V4.1-P1-1 / V2.11).
	// V2.4.1 / V2.11:
	// - Insert centered natural Chinese timestamp before the first message, whenever >= 5 minutes
	//   elapsed since the preceding message, or on cross-day transitions, EXCEPT between consecutive
	//   assistant bubbles belonging to the same user turn (same non-empty ParentUserMessageID).
	// - Spacing: 6px between consecutive same-turn assistant bubbles (no intervening cards),
	//   8px before attached blocks / trailing Run-level Shimmer / group error bar, 14px across turns.
	// - Run-level trailing Shimmer row ("run-wait:<runID>") and single group-level error/retry bar
	//   ("turn-err:<userMsgID>") render independently of message rows.
	rowsMemo := ui.NewMemoFunc(func() []timelineRow {
		msgs := bindings.Messages.Get()
		var turnFailures map[string]model.TurnFailureInfo
		if sh.App != nil && sh.App.TurnFailures != nil {
			turnFailures = sh.App.TurnFailures.Get()
		}
		var liveRun *model.ActiveRunStream
		if sh.App != nil {
			_ = sh.App.ActiveRunVersion.Get()
			liveRun = sh.App.ActiveRunForBot(bot.ID)
		}

		var liveAsstID string
		if liveRun != nil {
			_, liveAsstID = liveRun.GetMessageIDs()
		}
		visionOK := true
		if sh != nil && sh.App != nil && sh.App.ActiveModelSupportsVision != nil {
			visionOK = sh.App.ActiveModelSupportsVision.Get()
		}
		msgByID := make(map[string]protocol.MessageDTO, len(msgs))
		for _, m := range msgs {
			msgByID[m.ID] = m
		}

		lastAsstIdxByParent := make(map[string]int)
		for i, m := range msgs {
			if m.Status == protocol.MessageStatusSuperseded || shouldSkipEmptyAssistantTimelineRow(m, liveAsstID, msgByID, visionOK) {
				continue
			}
			if m.Role == protocol.MessageRoleAssistant && m.ParentUserMessageID != nil && *m.ParentUserMessageID != "" {
				lastAsstIdxByParent[*m.ParentUserMessageID] = i
			}
		}

		var rows []timelineRow
		var prevTime *time.Time
		var prevMsg *protocol.MessageDTO
		for i, m := range msgs {
			if m.Status == protocol.MessageStatusSuperseded || shouldSkipEmptyAssistantTimelineRow(m, liveAsstID, msgByID, visionOK) {
				continue
			}
			sameTurnAsPrevAsst := prevMsg != nil &&
				m.Role == protocol.MessageRoleAssistant &&
				prevMsg.Role == protocol.MessageRoleAssistant &&
				m.ParentUserMessageID != nil && *m.ParentUserMessageID != "" &&
				prevMsg.ParentUserMessageID != nil && *prevMsg.ParentUserMessageID == *m.ParentUserMessageID
			belongsToPrevUser := prevMsg != nil &&
				m.Role == protocol.MessageRoleAssistant &&
				prevMsg.Role == protocol.MessageRoleUser &&
				m.ParentUserMessageID != nil && *m.ParentUserMessageID == prevMsg.ID

			insertedDate := false
			if !m.CreatedAt.IsZero() {
				if !sameTurnAsPrevAsst && !belongsToPrevUser {
					needDivider := prevTime == nil ||
						!sameLocalDate(*prevTime, m.CreatedAt) ||
						m.CreatedAt.Sub(*prevTime) >= 5*time.Minute
					if needDivider {
						rows = append(rows, timelineRow{
							Key:          "time:" + m.ID,
							IsDate:       true,
							DateTimeUnix: m.CreatedAt.UnixNano(),
						})
						insertedDate = true
					}
				}
				tCopy := m.CreatedAt
				prevTime = &tCopy
			}

			var topGap float32 = 14
			switch {
			case m.Role == protocol.MessageRoleSystemEvent:
				topGap = 0
			case !insertedDate && prevMsg != nil && prevMsg.Role == protocol.MessageRoleSystemEvent:
				// V5.9 §3.2: system_event row already carries 10px bottom padding; set TopGap=0 for symmetric 10px rhythm
				// only when no time/date separator sits between the system_event and this message.
				topGap = 0
			case insertedDate || prevMsg == nil:
				topGap = 6
			case sameTurnAsPrevAsst && !messageHasAttachedTrailingBlocks(*prevMsg):
				topGap = 6
			case sameTurnAsPrevAsst:
				topGap = 8
			default:
				topGap = 14
			}

			prevSameSide := false
			if !insertedDate && prevMsg != nil && prevMsg.Role == m.Role &&
				(m.Role == protocol.MessageRoleUser || m.Role == protocol.MessageRoleAssistant) &&
				!messageHasAttachedTrailingBlocks(*prevMsg) && len(rows) > 0 && !rows[len(rows)-1].IsDate && !rows[len(rows)-1].IsTurnError {
				prevSameSide = true
				rows[len(rows)-1].NextSameSide = true
			}

			rows = append(rows, timelineRow{
				Key:          "msg:" + m.ID,
				MsgID:        m.ID,
				Role:         m.Role,
				AfterDate:    insertedDate,
				TopGap:       topGap,
				PrevSameSide: prevSameSide,
			})

			if m.Role == protocol.MessageRoleAssistant && m.ParentUserMessageID != nil && *m.ParentUserMessageID != "" {
				pid := *m.ParentUserMessageID
				if lastAsstIdxByParent[pid] == i {
					if _, hasErr := turnFailures[pid]; hasErr {
						rows = append(rows, timelineRow{
							Key:           "turn-err:" + pid,
							IsTurnError:   true,
							TurnUserMsgID: pid,
							TopGap:        8,
						})
					}
				}
			}
			mCopy := m
			prevMsg = &mCopy
		}

		if liveRun != nil && liveRun.RunID != "" {
			shimmerTopGap := float32(8)
			if prevMsg != nil && prevMsg.Role == protocol.MessageRoleUser {
				shimmerTopGap = 14
			}
			rows = append(rows, timelineRow{
				Key:          "run-wait:" + liveRun.RunID,
				IsRunShimmer: true,
				RunID:        liveRun.RunID,
				TopGap:       shimmerTopGap,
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
			emptyGaze := newBotAvatarGazeHandle(100)
			emptyCol := ui.Column().Style(
				s.Width(s.Fill),
				s.Height(s.Fill),
				s.Align(s.Center),
				s.Justify(s.Center),
				s.Gap(10),
				s.Padding(topPad, 24, botPad, 24),
			)
			emptyGaze.AttachHotzone(emptyCol)
			emptyCol.Children(func() {
				ui.Box().Style(
					s.Size(64),
					s.Align(s.Center),
					s.Justify(s.Center),
					s.Overflow(s.Visible),
				).Children(func() {
					renderBotAvatarView(BotAvatarProps{
						BotID:         bot.ID,
						Scene:         AvatarSceneChatEmpty,
						ReactiveIcon:  func() string { return emptyMeta.Get().AvatarIcon },
						ReactiveColor: func() string { return emptyMeta.Get().AvatarColor },
						BoxSize:       64,
						IconSize:      64,
						Shell:         sh,
						Gaze:          emptyGaze,
						MaxFPS:        60,
						WindowFocused: bindings.WindowFocused,
					})
				})
				ui.Text(func() string {
					return emptyMeta.Get().Name
				}).Style(typoTitle(), s.TextColor(s.Palette.Text))
			})
		}, func() {
			var listRef *ui.ListElement[timelineRow, string]

			ui.Column().Style(s.Width(s.Fill), s.Height(s.Fill), s.MinHeight(0)).Children(func() {
				ui.Show(bindings.HasMoreBefore, func() {
					ui.Row().Style(
						s.Width(s.Fill),
						s.Justify(s.Center),
						s.Dynamic(func() s.Attr {
							pad := topPad
							if bindings.ChatSearchOpen.Get() {
								pad += 36
							}
							return s.Padding(pad, 0, 4, 0)
						}),
					).Children(func() {
						textLinkBtn(trFn(sh, "chat.load_older"), s.Palette.TextMuted, func() {
							go func() { _ = sh.App.LoadOlderMessages(context.Background(), bot.ID) }()
						})
					})
				})

				listRef = ui.List(rowsMemo, func(r timelineRow) string { return r.Key }, func(r timelineRow, _ ui.ListRow) {
					renderSafeTimelineRow(sh, r, msgMapMemo, func() {
						if r.IsDate {
							ts := time.Unix(0, r.DateTimeUnix)
							ui.Row().Label(trFn(sh, "chat.date_sep_a11y")).Style(s.Width(s.Fill), s.Justify(s.Center), s.Padding(10, 0, 4, 0)).Children(func() {
								ui.Text(func() string {
									_ = activeUILang(sh)
									return formatTimeSeparator(ts)
								}).Style(
									s.FontSize(11.5),
									s.TextColor(s.Palette.TextMuted),
									tnumAttr(),
								)
							})
							return
						}
						if r.IsRunShimmer {
							renderRunShimmerTimelineRow(sh, bot, r.RunID, r.TopGap, bindings)
							return
						}
						if r.IsTurnError {
							renderTurnFailureBar(sh, bot, r.TurnUserMsgID, r.TopGap, msgMapMemo)
							return
						}
						if r.Role == protocol.MessageRoleSystemEvent {
							renderSystemEventTimelineRow(sh, r.MsgID, r.AfterDate, msgMapMemo)
							return
						}
						renderMessageRow(sh, bot, r.MsgID, r.Role, r.TopGap, r.PrevSameSide, r.NextSameSide, msgMapMemo, bindings)
					})
				})
				// New message row gentle upward entrance (#6); superseded rows fade out over 120ms (V5.6).
				listRef.EstimatedRowHeight(200).FollowEnd().RowStyle(s.Of(
					ui.Animate(&ui.Transition{
						Opacity:      true,
						Pose:         true,
						Animation:    animMessageIn200,
						ExitDuration: 120 * time.Millisecond,
					}),
					s.Enter(s.Opacity(0), s.Y(10), s.Scale(0.985)),
					s.Exit(s.Opacity(0)),
				)).Style(
					s.Grow(1),
					s.Width(s.Fill),
					s.Dynamic(func() s.Attr {
						padT := topPad
						if bindings.HasMoreBefore.Get() {
							padT = 8
						} else if bindings.ChatSearchOpen.Get() {
							padT = topPad + 36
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
					renderCircleIconBtn(sh, trFn(sh, "chat.scroll_to_bottom"), trFn(sh, "chat.scroll_to_bottom"), "arrow.down", svgArrowDown, 14.5, false, true, func() {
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

func formatSystemEventActionLabel(action protocol.ScheduleEventAction) string {
	switch action {
	case protocol.ScheduleEventCreated:
		return tUI("chat.sys_reminder_created")
	case protocol.ScheduleEventDeleted:
		return tUI("chat.sys_reminder_deleted")
	case protocol.ScheduleEventUpdated:
		return tUI("chat.sys_reminder_updated")
	default:
		return tUI("chat.sys_reminder_updated")
	}
}

// renderSystemEventTimelineRow renders V5.9 §3 centered borderless timeline event cues
// (e.g. "已创建提醒  🕒 提醒标题") at top-level ui.List hierarchy with zero card chrome.
func renderSystemEventTimelineRow(sh *ShellUI, msgID string, afterDate bool, msgMapMemo *ui.Memo[map[string]protocol.MessageDTO]) {
	evMemo := ui.NewMemo(func() struct {
		Action string
		Title  string
	} {
		_ = activeUILang(sh)
		m, ok := msgMapMemo.Get()[msgID]
		if !ok {
			return struct {
				Action string
				Title  string
			}{}
		}
		if m.SystemEvent != nil {
			title := strings.TrimSpace(m.SystemEvent.Title)
			if title == "" {
				title = strings.TrimSpace(m.Content)
			}
			return struct {
				Action string
				Title  string
			}{
				Action: formatSystemEventActionLabel(m.SystemEvent.Action),
				Title:  title,
			}
		}
		return struct {
			Action string
			Title  string
		}{
			Action: tUI("chat.sys_reminder_updated"),
			Title:  strings.TrimSpace(m.Content),
		}
	})

	padTop := float32(10)
	if afterDate {
		padTop = 4
	}

	ui.Row().
		Label(trFn(sh, "chat.sys_event_a11y")).
		Style(
			s.Width(s.Fill),
			s.MaxWidth(680),
			s.AlignSelf(s.Center),
			s.Justify(s.Center),
			s.Align(s.Center),
			s.Padding(padTop, 16, 10, 16),
		).
		Children(func() {
			ui.Row().
				Style(
					s.Align(s.Center),
					s.Justify(s.Center),
					s.MaxWidth(520),
				).
				Children(func() {
					ui.Text(func() string {
						return evMemo.Get().Action
					}).Style(
						s.FontSize(11.5),
						s.FontWeight(s.Regular),
						s.TextColor(s.Palette.TextMuted),
						s.NoShrink(true),
					)
					ui.Box().Style(s.Width(6), s.NoShrink(true))
					ui.Icon(svgClock).Style(
						s.Size(12),
						s.TextColor(s.Palette.TextMuted),
						s.NoShrink(true),
					)
					ui.Box().Style(s.Width(4), s.NoShrink(true))
					ui.Text(func() string {
						return evMemo.Get().Title
					}).Tooltip(func() string {
						return evMemo.Get().Title
					}).Style(
						s.FontSize(11.5),
						s.FontWeight(s.Regular),
						s.TextColor(s.Palette.TextMuted),
						s.SingleLine(true),
						s.Shrink(1),
						s.MinWidth(0),
					)
				})
		})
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
			Label(trFn(sh, "chat.render_guard_a11y")).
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
					ui.Text(trFn(sh, "chat.render_guard_msg")).Style(
						s.Grow(1),
						s.MinWidth(0),
						s.FontSize(12.5),
						s.TextColor(s.Palette.TextMuted),
					)
				})
				if rawContent != "" {
					ghostActionBtn(sh, trFn(sh, "chat.copy_raw"), func() {
						if sh != nil && sh.WriteClipboard != nil {
							sh.WriteClipboard(rawContent)
						} else if ctx := ui.Current(); ctx != nil {
							ctx.Clipboard().SetText(rawContent)
						} else {
							mygo.Clipboard.WriteText(rawContent)
						}
						if sh != nil && sh.App != nil && sh.App.OnToast != nil {
							sh.App.OnToast(trPeek(sh, "common.copied"), trPeek(sh, "chat.copy_raw_desc"), "info")
						}
					})
				}
			})
	})
}

// renderRunShimmerTimelineRow renders the V2.11 independent Run-level trailing Shimmer row
// ("run-wait:<runID>"), driven strictly by liveRun.StatusText ("思考中…" or <fairy_status>)
// with ZERO fallback to liveRun.ToolStatus (AC #13).
func renderRunShimmerTimelineRow(sh *ShellUI, bot protocol.BotDTO, runID string, topGap float32, bindings chatViewBindings) {
	statusMemo := ui.NewMemo(func() string {
		if sh == nil || sh.App == nil {
			return ""
		}
		_ = sh.App.ActiveRunVersion.Get()
		run := sh.App.ActiveRunForBot(bot.ID)
		if run == nil || (runID != "" && run.RunID != runID) {
			return ""
		}
		if run.StatusText != nil {
			raw := strings.TrimSpace(run.StatusText.Get())
			if raw == "" {
				return ""
			}
			return localizeThinkingStatus(sh, raw)
		}
		return ""
	})

	ui.Show(func() bool { return statusMemo.Get() != "" }, func() {
		ui.Column().Style(
			s.Width(s.Fill),
			s.MaxWidth(680),
			s.AlignSelf(s.Center),
			s.Align(s.Start),
			s.Padding(topGap, 0, 0, 0),
		).Children(func() {
			renderBotShimmerStatusRowDynamic(sh, bot, statusMemo.Get, bindings.WindowFocused)
		})
	})
}

// renderTurnFailureBar renders the V2.11 single group-level error/stopped retry bar
// 8px below the last delivered assistant bubble of a failed or stopped multi-bubble turn.
func renderTurnFailureBar(
	sh *ShellUI,
	bot protocol.BotDTO,
	userMsgID string,
	topGap float32,
	msgMapMemo *ui.Memo[map[string]protocol.MessageDTO],
) {
	ui.Dynamic(func() {
		_ = activeUILang(sh)
		if sh == nil || sh.App == nil || sh.App.TurnFailures == nil {
			return
		}
		info, ok := sh.App.TurnFailures.Get()[userMsgID]
		if !ok {
			return
		}
		isStopped := info.Kind == model.TurnFailureStopped
		msgText := strings.TrimSpace(info.Message)
		if msgText == "" {
			if isStopped {
				msgText = tr(sh, "chat.turn_stopped")
			} else {
				msgText = tr(sh, "chat.turn_interrupted")
			}
		}

		barStyle := s.Of(
			s.Width(s.Fill),
			s.MaxWidth(560),
			s.Radius(10),
			s.Padding(9, 12),
			s.Align(s.Center),
			s.Justify(s.SpaceBetween),
			s.Gap(10),
		)
		textCol := s.Palette.Danger
		if isStopped {
			barStyle = s.Of(
				barStyle,
				s.Background(insetGroupBgColor()),
				s.BorderWidth(1),
				s.BorderColor(insetGroupBorderColor()),
			)
			textCol = s.Palette.TextMuted
		} else {
			barStyle = s.Of(barStyle, s.Background(dangerSoftColor()))
		}

		ui.Column().Style(
			s.Width(s.Fill),
			s.MaxWidth(680),
			s.AlignSelf(s.Center),
			s.Align(s.Start),
			s.Padding(topGap, 0, 0, 0),
		).Children(func() {
			ui.Row().
				Label(tr(sh, "chat.turn_failed_bar_a11y")).
				Style(barStyle).
				Children(func() {
					ui.Row().Style(s.Grow(1), s.MinWidth(0), s.Align(s.Center), s.Gap(7)).Children(func() {
						if !isStopped {
							ui.Icon(svgAlert).Style(s.Size(14), s.TextColor(s.Palette.Danger), s.NoShrink(true))
						}
						ui.Text(msgText).Style(
							s.Grow(1),
							s.MinWidth(0),
							s.FontSize(12.5),
							s.TextColor(textCol),
							s.LineHeight(1.4),
						)
					})
					ui.Row().Style(s.Align(s.Center), s.Gap(6), s.NoShrink(true)).Children(func() {
						ui.Dynamic(func() {
							_ = activeUILang(sh)
							rlInfo, hasRL := sh.App.RateLimitFailures.Get()[userMsgID]
							if !hasRL {
								return
							}
							offline := sh.App.OfflineMode.Get()
							busy := sh.App.ScheduledSendBusyIDs.Get()[bot.ID]
							loc := model.LoadLocationOrLocal(sh.App.LocalTimezone())
							btnLabel, _ := model.FormatRateLimitResumeButtonLabel(rlInfo, loc, time.Now())
							ui.ButtonBase().
								Label(btnLabel).
								Disabled(offline || busy).
								Style(
									s.Height(26),
									s.Padding(0, 10),
									s.Radius(999),
									s.Background(mutedBadgeBgColor()),
									s.Align(s.Center),
									s.Justify(s.Center),
									s.Pressed(s.Scale(0.95)),
									s.Disabled(s.Opacity(0.45)),
								).
								OnClick(func() {
									if sh.App.OfflineMode.Peek() || sh.App.ScheduledSendBusyIDs.Peek()[bot.ID] {
										return
									}
									curInfo, exists := sh.App.RateLimitFailureFor(userMsgID)
									if !exists {
										curInfo = rlInfo
									}
									clickLoc := model.LoadLocationOrLocal(sh.App.LocalTimezone())
									_, sendAt := model.FormatRateLimitResumeButtonLabel(curInfo, clickLoc, time.Now())
									go func(bID string, target time.Time) {
										_, _ = sh.App.UpsertScheduledSend(sh.App.SessionContext(), bID, model.UpsertScheduledSendRequest{
											Content: model.T("sched.autosend_default_msg"),
											SendAt:  target,
											Source:  "rate_limit_resume",
										})
									}(bot.ID, sendAt)
								}).
								Children(func() {
									ui.Text(btnLabel).Style(
										s.FontSize(11.5),
										s.FontWeight(s.Medium),
										s.TextColor(mutedBadgeTextColor()),
										s.SingleLine(true),
										tnumAttr(),
									)
								})
						})

						if info.Retryable {
							ui.ButtonBase().
								Label(tr(sh, "common.retry")).
								Tooltip(tr(sh, "chat.regenerate_tip")).
								Style(
									s.Height(26),
									s.Padding(0, 10),
									s.Radius(7),
									s.Background(elevatedSurfaceColor()),
									s.BorderWidth(1),
									s.BorderColor(btnBorderColor()),
									s.Align(s.Center),
									s.Justify(s.Center),
									s.Hover(s.Background(hoverSurfaceColor())),
									s.Pressed(s.Scale(0.95)),
									ui.Animate(&ui.Transition{Colors: true, Pose: true, Animation: animPress120}),
								).
								OnClick(func() {
									userMsg, exists := msgMapMemo.Peek()[userMsgID]
									if !exists {
										userMsg = protocol.MessageDTO{ID: userMsgID, BotID: bot.ID, Role: protocol.MessageRoleUser}
									}
									go func() { _, _ = sh.App.RetryUserMessage(sh.App.SessionContext(), bot.ID, userMsg) }()
								}).
								Children(func() {
									ui.Text(tr(sh, "common.retry")).Style(
										s.FontSize(11.5),
										s.FontWeight(s.Medium),
										s.TextColor(s.Palette.Text),
									)
								})
						}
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
	topGap float32,
	prevSameSide bool,
	nextSameSide bool,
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
			if isVisibleWriteReceiptTrace(tr) {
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
		// V2.11: deduplicate parent attachment warning/truncation notice strictly to BubbleIndex == 0
		// and never render on empty lazy carrier rows.
		if m.BubbleIndex != 0 || m.IsCarrier {
			return ""
		}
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
			return localizeAttachmentWarning(sh, warnMsg)
		}
		if hasTruncated {
			return trLive(sh, "att.doc_truncated")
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

	if isUser {
		// Centered 680px reading column matching V4.1 / V5.6 prototype
		ui.Column().Style(
			s.Width(s.Fill),
			s.MaxWidth(680),
			s.AlignSelf(s.Center),
			s.Align(align),
			s.Padding(topGap, 0, 0, 0),
		).Children(func() {
			ui.Column().Group().Style(
				s.Width(s.Fill),
				s.Align(align),
				s.Gap(4),
			).ContextMenu(func(menu *ui.Menu) {
				snap := msgMemo.Peek()
				menu.Item(trPeek(sh, "chat.quote")).OnClick(func() {
					cp := snap
					bindings.QuoteTarget.Set(&cp)
				})
				menu.Item(trPeek(sh, "common.copy")).OnClick(func() {
					copyMessageToClipboard(sh, snap, peekLiveRun())
				})
			}).Children(func() {
				// User message row: outer left-bottom side actions + Bot-colored WCAG AA user bubble
				ui.Row().Style(
					s.Width(s.Fill),
					s.Align(s.End),
					s.Justify(s.End),
					s.Gap(8),
				).Children(func() {
					renderSideMessageActions(sh, bot, msgID, msgMemo, peekLiveRun, true, bindings)

					// V5.5 Bot-Colored User Bubble + V6.0 grouped corner rhythm (r16 outer, r6 consecutive inner corners)
					// Reserves 76px side safety zone via Shrink(1)+MinWidth(0) alongside NoShrink side actions.
					userTR := float32(16)
					if prevSameSide {
						userTR = 6
					}
					userBR := float32(16)
					if nextSameSide {
						userBR = 6
					}
					ui.Column().
						Style(
							s.MaxWidth(480),
							s.Shrink(1),
							s.MinWidth(0),
							s.Radius(16, userTR, userBR, 16),
							s.Padding(10, 16),
							s.Gap(6),
							s.Dynamic(func() s.Attr {
								bubbleBg := botBubbleColor(sh, bot.ID)
								seq := seqMemo.Get()
								if bindings.HighlightedSeq.Get() == seq && seq > 0 {
									hlBorder, hlHalo := botUserBubbleSearchHighlight(sh, bot.ID)
									return s.Of(
										s.Background(bubbleBg),
										s.BorderWidth(2),
										s.BorderColor(hlBorder),
										s.Shadow(s.BoxShadow{
											Blur:   6,
											Spread: 1,
											Color:  hlHalo,
										}),
									)
								}
								return s.Of(s.Background(bubbleBg), s.BorderWidth(0), s.Shadow(s.BoxShadow{}))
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
									renderHugeMessageTruncatedBarWithModal(sh, bindings.HugeMsgModal, rawText, omitted, true)
								}
							})
						})
						ui.Show(func() bool { return statusMemo.Get() == protocol.MessageStatusFailed }, func() {
							ui.Text(trFn(sh, "chat.send_failed")).Style(s.FontSize(11), s.TextColor(s.RGBA(255, 255, 255, 0.90)))
						})
						ui.Show(func() bool { return statusMemo.Get() == protocol.MessageStatusStopped }, func() {
							ui.Text(trFn(sh, "chat.stopped")).Style(s.FontSize(11), s.TextColor(s.RGBA(255, 255, 255, 0.80)))
						})
					})
				})
			})
		})
		return
	}

	// V2.11 Assistant Message / Multi-Bubble / Lazy Carrier:
	// - Lazy carriers (IsCarrier && empty visible content) render ZERO empty bubble shell; only attached cards/blocks.
	// - Run-level Shimmer lives on its own trailing timeline row ("run-wait:<runID>") with ZERO ToolStatus fallback.
	// - Outer right-bottom hover Quote + Copy icons; zero hover timestamp or tooltip.
	showTextBubble := ui.NewMemo(func() bool {
		m := msgMemo.Get()
		if m.IsCarrier && !model.HasVisibleBodyText(m.Content) {
			return false
		}
		if liveRun := liveRunForMsg(); liveRun != nil {
			if liveRun.HasVisibleText != nil && liveRun.HasVisibleText.Get() {
				return true
			}
			if liveRun.Text != nil && model.HasVisibleBodyText(liveRun.Text.Get()) {
				return true
			}
		}
		if model.HasVisibleBodyText(m.Content) {
			return true
		}
		if replyPreviewMemo.Get() != nil || parentAttachmentNoticeMemo.Get() != "" {
			return true
		}
		return false
	})

	hasAnyAssistantVisual := ui.NewMemo(func() bool {
		if showTextBubble.Get() {
			return true
		}
		return len(todoItemsMemo.Get()) > 0 ||
			len(uiBlocksMemo.Get()) > 0 ||
			len(receiptTracesMemo.Get()) > 0 ||
			len(questionsMemo.Get()) > 0 ||
			len(approvalsMemo.Get()) > 0
	})

	// P0-1: Memoize non-inlined UIBlocks with custom equality so text updates
	// trigger 0 rebuilds of the bottom ui_chart / ui_widget container when blocks are unchanged.
	nonInlinedBlocksMemo := ui.NewMemoFunc(func() []protocol.UIBlockDTO {
		blocks := uiBlocksMemo.Get()
		if len(blocks) == 0 {
			return nil
		}
		bodyForInline := contentMemo.Get()
		if liveRun := liveRunForMsg(); liveRun != nil && liveRun.Text != nil && liveRun.Text.Get() != "" {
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

	ui.Show(hasAnyAssistantVisual, func() {
		ui.Column().Style(
			s.Width(s.Fill),
			s.MaxWidth(680),
			s.AlignSelf(s.Center),
			s.Align(align),
			s.Padding(topGap, 0, 0, 0),
		).Children(func() {
			ui.Column().Group().Style(
				s.Width(s.Fill),
				s.Align(align),
				s.Gap(8),
			).ContextMenu(func(menu *ui.Menu) {
				snap := msgMemo.Peek()
				menu.Item(trPeek(sh, "chat.quote")).OnClick(func() {
					cp := snap
					bindings.QuoteTarget.Set(&cp)
				})
				menu.Item(trPeek(sh, "common.copy")).OnClick(func() {
					copyMessageToClipboard(sh, snap, peekLiveRun())
				})
			}).Children(func() {
				// V2.4-B / P2-3 Anchored top todo_write progress strip (persistent collapse state + scroll)
				renderTodoProgressCard(sh, msgID, todoItemsMemo)

				// Visible assistant bubble + outer right-bottom side actions
				ui.Show(showTextBubble, func() {
					// P2-2: Live Height Floor prevents downward layout jitter while streaming legacy markdown blocks.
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
						asstTL := float32(16)
						if prevSameSide {
							asstTL = 6
						}
						asstBL := float32(16)
						if nextSameSide {
							asstBL = 6
						}
						bubbleEl := ui.Column().
							Label(trFn(sh, "chat.asst_bubble_a11y")).
							Style(
								s.MaxWidth(560),
								s.Shrink(1),
								s.MinWidth(0),
								s.Background(assistantBubbleColor()),
								s.Radius(asstTL, 16, 16, asstBL),
								s.Padding(12, 16),
								s.Gap(6),
								s.Dynamic(func() s.Attr {
									seq := seqMemo.Get()
									borderAttr := s.Of(
										s.BorderWidth(0.5),
										s.BorderColor(hairlineSubtleColor()),
										assistantBubbleTopHighlightShadow(),
									)
									if bindings.HighlightedSeq.Get() == seq && seq > 0 {
										borderAttr = s.Of(s.BorderWidth(2), s.BorderColor(s.Palette.Accent))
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

							// Markdown body (V2.11 complete bubbles render via markdown.View; legacy delta streaming uses markdown.Stream)
							var mdOpts *markdown.Options
							mdOpts = &markdown.Options{
								Theme:              assistantMarkdownTheme,
								PreserveLineBreaks: true,
								Block: func(d *parser.Document, i int) bool {
									return renderMarkdownTableOverlayBlock(sh, d, i, mdOpts)
								},
								OnLink: func(dest string) bool {
									openExternalMarkdownLink(sh, dest)
									return true
								},
								Menu: func(menu *ui.Menu, _ string) {
									menu.Item(trPeek(sh, "chat.quote")).OnClick(func() {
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
								if liveRun := liveRunForMsg(); liveRun != nil && statusMemo.Get() == protocol.MessageStatusStreaming {
									markdown.Stream(liveRun.Text, liveRun.Done, mdOpts)
								} else {
									rawBody := contentMemo.Get()
									displayBody, isHuge, omitted := truncateHugeMessageForTimeline(rawBody, hugeMessageByteThreshold)
									markdown.View(displayBody, mdOpts)
									if isHuge {
										renderHugeMessageTruncatedBarWithModal(sh, bindings.HugeMsgModal, rawBody, omitted, false)
									}
								}
							})

							ui.Show(func() bool { return statusMemo.Get() == protocol.MessageStatusStopped }, func() {
								ui.Text(trFn(sh, "chat.stopped")).Style(s.FontSize(11), s.TextColor(textTertiaryColor()))
							})
							ui.Show(func() bool { return statusMemo.Get() == protocol.MessageStatusFailed }, func() {
								ui.Text(trFn(sh, "chat.gen_failed")).Style(s.FontSize(11), s.TextColor(s.Palette.Danger))
							})
						})

						renderSideMessageActions(sh, bot, msgID, msgMemo, peekLiveRun, false, bindings)
					})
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

func renderQuotePreviewInline(sh *ShellUI, bot protocol.BotDTO, qp protocol.QuoteReplyPreviewDTO, onDarkAccent bool, bindings chatViewBindings) {
	textCol := s.Palette.TextMuted
	hoverBg := hoverSurfaceColor()
	if onDarkAccent {
		textCol = s.RGBA(255, 255, 255, 0.90)
		hoverBg = s.RGBA(255, 255, 255, 0.14)
	}
	row := ui.Row().Style(
		s.BorderWidth(0, 0, 0, 2),
		s.Padding(2, 6, 2, 8),
		s.Hover(s.Background(hoverBg)),
		s.Radius(4),
	)
	if onDarkAccent {
		row.Style(s.BorderColor(s.RGBA(255, 255, 255, 0.75)))
	} else {
		row.Style(s.BorderColor(s.LightDark(s.Hex("#737373"), s.Hex("#8E8E8E"))))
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
			qRole := trLive(sh, "composer.me")
			if qp.Role != protocol.MessageRoleUser {
				qRole = botSyncedName(sh, bot.ID, bot.Name)
			}
			return trfLive(sh, "chat.quote_preview", qRole, qp.Seq, snippet)
		}).Style(
			s.FontSize(11.5),
			s.TextColor(textCol),
			tnumAttr(),
		)
	})
}

// renderSideMessageActions renders the outer bottom-edge lightweight action icons
// (Quote + Copy, 15x15px icons inside 26x26px radius-7 hit areas, 4px gap, 4px bottom inset)
// and keeps Retry always visible on failed / 0-char canceled user messages.
// Hover timestamps and exact-time tooltips are intentionally omitted (V5.5 Item 129);
// only centered timeline dividers (>=5m / cross-day) display timestamps.
func renderSideMessageActions(
	sh *ShellUI,
	bot protocol.BotDTO,
	msgID string,
	msgMemo *ui.Memo[protocol.MessageDTO],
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
	iconDefaultCol := messageSideIconColor()

	ui.Column().Style(
		s.NoShrink(true),
		s.PaddingBottom(4),
		s.Align(sideAlign),
	).Children(func() {
		// Bottom-edge side actions row
		ui.Row().Style(
			s.Align(s.Center),
			s.Gap(4),
		).Children(func() {
			// Always-visible Retry button + V2.5-A Rate-Limit Auto-Resume pill for 0-bubble failed user messages
			// (hidden when V2.11 group-level TurnFailure bar is already shown below preserved bubbles).
			if isUser {
				ui.Show(func() bool {
					if sh.App.TurnFailures != nil {
						if _, hasGroupErr := sh.App.TurnFailures.Get()[msgID]; hasGroupErr {
							return false
						}
					}
					return sh.App.RetryableMsgIDs.Get()[msgID]
				}, func() {
					ui.Row().Style(s.Align(s.Center), s.Gap(4)).Children(func() {
						ui.ButtonBase().
							Label(trFn(sh, "common.retry")).
							Tooltip(trFn(sh, "chat.resend_tip")).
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
								ui.Text(trFn(sh, "common.retry")).Style(
									s.FontSize(11.5),
									s.FontWeight(s.Medium),
									s.TextColor(s.Palette.Accent),
								)
							})

						ui.Dynamic(func() {
							_ = activeUILang(sh)
							rlInfo, ok := sh.App.RateLimitFailures.Get()[msgID]
							if !ok {
								return
							}
							offline := sh.App.OfflineMode.Get()
							busy := sh.App.ScheduledSendBusyIDs.Get()[bot.ID]
							loc := model.LoadLocationOrLocal(sh.App.LocalTimezone())
							btnLabel, _ := model.FormatRateLimitResumeButtonLabel(rlInfo, loc, time.Now())
							tip := tr(sh, "chat.autosend_continue_tip")
							if offline {
								tip = tr(sh, "chat.autosend_offline_tip")
							} else if busy {
								tip = tr(sh, "chat.autosend_setting_tip")
							}
							ui.ButtonBase().
								Label(btnLabel).
								Tooltip(tip).
								Disabled(offline || busy).
								Style(
									s.Height(26),
									s.Padding(0, 10),
									s.Radius(999),
									s.Background(mutedBadgeBgColor()),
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
											Content: model.T("sched.autosend_default_msg"),
											SendAt:  target,
											Source:  "rate_limit_resume",
										})
									}(bot.ID, sendAt)
								}).
								Children(func() {
									ui.Text(btnLabel).Style(
										s.FontSize(11.5),
										s.FontWeight(s.Medium),
										s.TextColor(mutedBadgeTextColor()),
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
					Label(trFn(sh, "chat.quote")).
					Tooltip(trFn(sh, "chat.quote")).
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

				// Copy icon button (switches to semantic green checkmark for 1.2s on click)
				ui.ButtonBase().
					Label(trFn(sh, "common.copy")).
					Tooltip(trFn(sh, "common.copy")).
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
								ui.Icon(svgCheck).Style(s.Size(15), s.TextColor(s.Palette.Success))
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
				Title:       trPeek(sh, "common.copied"),
				Description: trPeek(sh, "chat.copied_msg_desc"),
				Type:        "info",
				Timeout:     3 * time.Second,
			})
		}
	}
	if sh.App.OnToast != nil {
		sh.App.OnToast(trPeek(sh, "common.copied"), trPeek(sh, "chat.copied_msg_desc"), "info")
	}
}

func openExternalMarkdownLink(sh *ShellUI, rawURL string) {
	if err := model.ValidateExternalCitationURL(rawURL); err != nil {
		if sh != nil && sh.App != nil && sh.App.OnToast != nil {
			sh.App.OnToast(trPeek(sh, "chat.cannot_open_link"), err.Error(), "warning")
		}
		return
	}
	opener := defaultOpenExternalURL
	if sh != nil && sh.OpenExternalURL != nil {
		opener = sh.OpenExternalURL
	}
	if err := opener(rawURL); err != nil && sh != nil && sh.App != nil && sh.App.OnToast != nil {
		sh.App.OnToast(trPeek(sh, "widget.open_link_failed"), err.Error(), "warning")
	}
}

func shouldSkipEmptyAssistantTimelineRow(
	m protocol.MessageDTO,
	liveAsstID string,
	msgByID map[string]protocol.MessageDTO,
	visionOK bool,
) bool {
	if m.Role != protocol.MessageRoleAssistant {
		return false
	}
	if m.Status == protocol.MessageStatusStreaming || (liveAsstID != "" && m.ID == liveAsstID) {
		return false
	}
	if model.HasVisibleBodyText(m.Content) ||
		m.ReplyToPreview != nil ||
		len(m.Attachments) > 0 ||
		len(m.UIBlocks) > 0 ||
		len(m.TodoItems) > 0 ||
		len(m.Approvals) > 0 ||
		len(m.Questions) > 0 {
		return false
	}
	for _, tr := range m.ToolTraces {
		if isVisibleWriteReceiptTrace(tr) {
			return false
		}
	}
	if m.BubbleIndex == 0 && !m.IsCarrier && m.ParentUserMessageID != nil && *m.ParentUserMessageID != "" {
		if parent, ok := msgByID[*m.ParentUserMessageID]; ok {
			for _, a := range parent.Attachments {
				if strings.TrimSpace(a.ParseWarning) != "" || (!visionOK && a.IsScannedPDF) || a.ExtractedTruncated {
					return false
				}
			}
		}
	}
	return true
}
