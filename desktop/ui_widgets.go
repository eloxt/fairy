package main

import (
	"context"
	"fmt"
	"strings"
	"sync/atomic"
	"time"

	"github.com/egoist/mygo"
	s "github.com/egoist/mygo/style"
	"github.com/egoist/mygo/ui"

	"github.com/eloxt/fairy/desktop/model"
	"github.com/eloxt/fairy/shared/protocol"
)

// summaryCopyResetDelay controls how long summary_card copy buttons show "已复制" (P2-1).
var summaryCopyResetDelay = 1200 * time.Millisecond

func renderUIWidgetBlock(sh *ShellUI, bot protocol.BotDTO, msgID string, block protocol.UIBlockDTO, _ chatViewBindings) {
	spec := block.Widget
	if spec == nil {
		return
	}

	ui.Column().
		Label(trFn(sh, "widget.rich_card_a11y")).
		Style(
			s.Width(s.Fill),
			s.MaxWidth(560),
			s.Radius(12),
			s.Background(insetGroupBgColor()),
			s.BorderWidth(0.5),
			s.BorderColor(hairlineDefaultColor()),
			elevation1Shadow(),
			s.Padding(14, 16),
			s.Gap(10),
		).
		Children(func() {
			switch spec.WidgetType {
			case protocol.UIWidgetMetrics:
				renderMetricsWidget(sh, spec, block.Title)
			case protocol.UIWidgetComparison:
				renderComparisonWidget(sh, spec, block.Title)
			case protocol.UIWidgetSummaryCard:
				renderSummaryCardWidget(sh, spec, block.Title)
			case protocol.UIWidgetChecklist:
				renderChecklistWidget(sh, bot, msgID, block.BlockID, spec, block.Title)
			}
		})
}

func renderMetricsWidget(sh *ShellUI, spec *protocol.UIWidgetSpec, fallbackTitle string) {
	if len(spec.Metrics) == 0 {
		return
	}
	title := strings.TrimSpace(spec.Title)
	if title == "" {
		title = strings.TrimSpace(fallbackTitle)
	}
	if title != "" {
		ui.Text(title).Style(
			s.FontSize(13.5),
			s.FontWeight(s.Semibold),
			s.TextColor(s.Palette.Text),
		)
	}

	ui.Row().
		Label(trFn(sh, "widget.metric_card_a11y")).
		Style(
			s.Width(s.Fill),
			s.Wrap(true),
			s.Gap(10),
		).
		Children(func() {
			for _, item := range spec.Metrics {
				m := item
				ui.Column().Style(
					s.Grow(1),
					s.MinWidth(116),
					s.Radius(10),
					s.Background(canvasSurfaceColor()),
					s.Padding(10, 12),
					s.Gap(4),
				).Children(func() {
					ui.Text(m.Label).Style(
						s.FontSize(11.5),
						s.TextColor(s.Palette.TextMuted),
						s.SingleLine(true),
					)
					ui.Row().Style(s.Align(s.Center), s.Wrap(true), s.Gap(6)).Children(func() {
						ui.Text(m.Value).Style(
							s.FontSize(20),
							s.FontWeight(s.Semibold),
							s.TextColor(s.Palette.Text),
							tnumAttr(),
						)
						if delta := strings.TrimSpace(m.Delta); delta != "" {
							renderMetricTrendPill(delta, m.Trend)
						}
					})
					if hint := strings.TrimSpace(m.Hint); hint != "" {
						ui.Text(hint).Style(
							s.FontSize(11),
							s.TextColor(textTertiaryColor()),
							s.LineHeight(1.35),
						)
					}
				})
			}
		})
}

func renderMetricTrendPill(delta, trend string) {
	fg := mutedBadgeTextColor()
	bg := mutedBadgeBgColor()
	prefix := ""
	switch strings.ToLower(strings.TrimSpace(trend)) {
	case "up":
		fg = emeraldBadgeTextColor()
		bg = emeraldBadgeBgColor()
		if !strings.HasPrefix(delta, "↑") {
			prefix = "↑ "
		}
	case "down":
		fg = s.Palette.Danger
		bg = dangerSoftColor()
		if !strings.HasPrefix(delta, "↓") {
			prefix = "↓ "
		}
	}
	statusPill(prefix+delta, fg, bg)
}

func renderComparisonWidget(sh *ShellUI, spec *protocol.UIWidgetSpec, fallbackTitle string) {
	comp := spec.Comparison
	if comp == nil || len(comp.Options) == 0 {
		return
	}
	title := strings.TrimSpace(spec.Title)
	if title == "" {
		title = strings.TrimSpace(fallbackTitle)
	}
	if title != "" {
		ui.Text(title).Style(
			s.FontSize(13.5),
			s.FontWeight(s.Semibold),
			s.TextColor(s.Palette.Text),
		)
	}

	opts := comp.Options
	if len(opts) > 4 {
		opts = opts[:4]
	}

	ui.Column().Label(trFn(sh, "widget.compare_card_a11y")).Style(s.Width(s.Fill), s.Gap(0)).Children(func() {
		// Header row (no vertical gridlines)
		ui.Row().Style(
			s.Width(s.Fill),
			s.Align(s.Center),
			s.Padding(6, 0, 8, 0),
			s.Gap(10),
		).Children(func() {
			ui.Text(trFn(sh, "widget.compare_dimension")).Style(
				s.Width(84),
				s.NoShrink(true),
				s.FontSize(11.5),
				s.FontWeight(s.Medium),
				s.TextColor(s.Palette.TextMuted),
			)
			for _, opt := range opts {
				o := opt
				ui.Row().Style(s.Grow(1), s.MinWidth(0), s.Align(s.Center), s.Wrap(true), s.Gap(5)).Children(func() {
					ui.Text(o.Name).Style(
						s.FontSize(12.5),
						s.FontWeight(s.Semibold),
						s.TextColor(s.Palette.Text),
					)
					badge := strings.TrimSpace(o.Badge)
					if badge != "" {
						statusPill(badge, activeNeutralBadgeTextColor(), activeNeutralBadgeBgColor())
					} else if o.Recommended {
						statusPill(trFn(sh, "common.recommended"), activeNeutralBadgeTextColor(), activeNeutralBadgeBgColor())
					}
				})
			}
		})

		// Dimension rows with subtle inset horizontal hairlines
		for di, dim := range comp.Dimensions {
			ui.Box().Style(
				s.Width(s.Fill),
				s.Padding(0, 12),
			).Children(func() {
				ui.Box().Style(s.Width(s.Fill), s.Height(0), s.BorderWidth(0.5, 0, 0, 0), s.BorderColor(insetDividerColor()))
			})
			ui.Row().Style(
				s.Width(s.Fill),
				s.Align(s.Start),
				s.Padding(8, 0),
				s.Gap(10),
			).Children(func() {
				ui.Text(dim).Style(
					s.Width(84),
					s.NoShrink(true),
					s.FontSize(12),
					s.TextColor(s.Palette.TextMuted),
					s.LineHeight(1.45),
				)
				for _, opt := range opts {
					val := "—"
					if di < len(opt.Values) && strings.TrimSpace(opt.Values[di]) != "" {
						val = opt.Values[di]
					}
					ui.Text(val).Style(
						s.Grow(1),
						s.MinWidth(0),
						s.FontSize(12.5),
						s.TextColor(s.Palette.Text),
						s.LineHeight(1.45),
						tnumAttr(),
					)
				}
			})
		}
	})
}

func renderSummaryCardWidget(sh *ShellUI, spec *protocol.UIWidgetSpec, fallbackTitle string) {
	sc := spec.SummaryCard
	if sc == nil {
		return
	}
	title := strings.TrimSpace(sc.Title)
	if title == "" {
		title = strings.TrimSpace(spec.Title)
	}
	if title == "" {
		title = strings.TrimSpace(fallbackTitle)
	}
	ctx := ui.Current()
	copiedIdx := ui.NewSignal(-1)
	var alive atomic.Bool
	alive.Store(true)
	var resetTimer *time.Timer
	ui.OnCleanup(func() {
		alive.Store(false)
		if resetTimer != nil {
			resetTimer.Stop()
		}
	})

	ui.Column().Label(trFn(sh, "widget.summary_card_a11y")).Style(s.Width(s.Fill), s.Gap(10)).Children(func() {
		// Header: 32x32 softly tinted preset icon + title + tags
		ui.Row().Style(s.Width(s.Fill), s.Align(s.Start), s.Gap(10)).Children(func() {
			ui.Box().Style(
				s.Size(32),
				s.Radius(9),
				s.Background(activeNeutralBadgeBgColor()),
				s.Align(s.Center),
				s.Justify(s.Center),
				s.NoShrink(true),
			).Children(func() {
				ui.Icon(sceneSymbolSVG(sc.IconID)).Style(
					s.Size(18),
					s.TextColor(activeNeutralBadgeTextColor()),
				)
			})
			ui.Column().Style(s.Grow(1), s.MinWidth(0), s.Gap(4)).Children(func() {
				ui.Text(title).Style(
					s.FontSize(14),
					s.FontWeight(s.Semibold),
					s.TextColor(s.Palette.Text),
				)
				if sub := strings.TrimSpace(sc.Subtitle); sub != "" {
					ui.Text(sub).Style(
						s.FontSize(12),
						s.TextColor(s.Palette.TextMuted),
						s.LineHeight(1.4),
					)
				}
				if len(sc.Tags) > 0 {
					ui.Row().Style(s.Wrap(true), s.Gap(5)).Children(func() {
						limit := len(sc.Tags)
						if limit > 3 {
							limit = 3
						}
						for _, tg := range sc.Tags[:limit] {
							if strings.TrimSpace(tg) == "" {
								continue
							}
							statusPill(tg, mutedBadgeTextColor(), mutedBadgeBgColor())
						}
					})
				}
			})
		})

		// Structured bullets
		if len(sc.Bullets) > 0 {
			ui.Column().Style(s.Width(s.Fill), s.Gap(5), s.PaddingLeft(2)).Children(func() {
				for _, bullet := range sc.Bullets {
					if strings.TrimSpace(bullet) == "" {
						continue
					}
					ui.Row().Style(s.Width(s.Fill), s.Align(s.Start), s.Gap(8)).Children(func() {
						ui.Box().Style(
							s.Size(5),
							s.Radius(999),
							s.Background(s.Palette.Accent),
							s.MarginTop(6.5),
							s.NoShrink(true),
						)
						ui.Text(bullet).Style(
							s.Grow(1),
							s.MinWidth(0),
							s.FontSize(13),
							s.TextColor(s.Palette.Text),
							s.LineHeight(1.5),
						)
					})
				}
			})
		}

		// Optional 0-2 safe light actions (copy / open_url only)
		if len(sc.Actions) > 0 {
			ui.Row().Style(s.Width(s.Fill), s.Wrap(true), s.Gap(8), s.PaddingTop(2)).Children(func() {
				limit := len(sc.Actions)
				if limit > 2 {
					limit = 2
				}
				for idx, act := range sc.Actions[:limit] {
					a := act
					actionIdx := idx
					switch strings.ToLower(strings.TrimSpace(a.Type)) {
					case "copy":
						ui.ButtonBase().
							Label(a.Label).
							Style(
								s.MinHeight(28),
								s.Padding(5, 11),
								s.Radius(7),
								s.Align(s.Center),
								s.Justify(s.Center),
								s.Background(elevatedSurfaceColor()),
								s.BorderWidth(0.5),
								s.BorderColor(btnBorderColor()),
								elevation1Shadow(),
								s.Hover(s.Background(hoverSurfaceColor())),
								pressScaleAttr(),
								ui.Animate(&ui.Transition{Colors: true, Pose: true, Animation: animPress120}),
							).
							OnClick(func() {
								payload := a.Payload
								if strings.TrimSpace(payload) == "" {
									payload = strings.Join(sc.Bullets, "\n")
								}
								if sh != nil && sh.WriteClipboard != nil {
									sh.WriteClipboard(payload)
								} else {
									mygo.Clipboard.WriteText(payload)
								}
								copiedIdx.Set(actionIdx)
								if resetTimer != nil {
									resetTimer.Stop()
								}
								delay := summaryCopyResetDelay
								if delay <= 0 {
									delay = 1200 * time.Millisecond
								}
								resetTimer = time.AfterFunc(delay, func() {
									if !alive.Load() {
										return
									}
									if ctx != nil {
										ctx.Post(func() {
											if alive.Load() && copiedIdx.Peek() == actionIdx {
												copiedIdx.Set(-1)
											}
										})
									}
								})
							}).
							Children(func() {
								ui.Text(func() string {
									if copiedIdx.Get() == actionIdx {
										return trLive(sh, "common.copied")
									}
									return a.Label
								}).Style(s.FontSize(12), s.FontWeight(s.Medium), s.TextColor(s.Palette.Text))
							})
					case "open_url":
						if model.ValidateExternalCitationURL(a.Payload) != nil {
							continue
						}
						ghostActionBtn(sh, a.Label, func() {
							opener := defaultOpenExternalURL
							if sh != nil && sh.OpenExternalURL != nil {
								opener = sh.OpenExternalURL
							}
							if err := opener(a.Payload); err != nil && sh != nil && sh.App != nil && sh.App.OnToast != nil {
								sh.App.OnToast(trPeek(sh, "widget.open_link_failed"), err.Error(), "warning")
							}
						})
					}
				}
			})
		}
	})
}

func renderChecklistWidget(sh *ShellUI, bot protocol.BotDTO, msgID, blockID string, spec *protocol.UIWidgetSpec, fallbackTitle string) {
	ck := spec.Checklist
	if ck == nil || len(ck.Items) == 0 {
		return
	}
	rawTitle := strings.TrimSpace(ck.Title)
	if rawTitle == "" {
		rawTitle = strings.TrimSpace(spec.Title)
	}
	if rawTitle == "" {
		rawTitle = strings.TrimSpace(fallbackTitle)
	}

	persisted := sh.App.GetChecklistStates(msgID, blockID)
	initial := make(map[string]bool, len(ck.Items))
	for _, it := range ck.Items {
		checked := it.Checked
		if p, ok := persisted[it.ID]; ok {
			checked = p
		}
		initial[it.ID] = checked
	}
	checkedMap := ui.NewSignalFunc(initial, nil)
	syncing := ui.NewSignal(false)

	doneCountMemo := ui.NewMemo(func() int {
		cur := checkedMap.Get()
		done := 0
		for _, it := range ck.Items {
			if cur[it.ID] {
				done++
			}
		}
		return done
	})

	ui.Column().Label(trFn(sh, "widget.checklist_a11y")).Style(s.Width(s.Fill), s.Gap(8)).Children(func() {
		// Header: title + progress fraction (tnum)
		ui.Row().Style(s.Width(s.Fill), s.Align(s.Center), s.Justify(s.SpaceBetween), s.Gap(8)).Children(func() {
			ui.Text(func() string {
				if rawTitle != "" {
					return rawTitle
				}
				return trLive(sh, "widget.checklist_title")
			}).Style(
				s.FontSize(13.5),
				s.FontWeight(s.Semibold),
				s.TextColor(s.Palette.Text),
				s.Grow(1),
				s.MinWidth(0),
			)
			ui.Text(func() string {
				return fmt.Sprintf("%d / %d", doneCountMemo.Get(), len(ck.Items))
			}).Style(
				s.FontSize(12),
				s.FontWeight(s.Medium),
				s.TextColor(s.Palette.TextMuted),
				tnumAttr(),
				s.NoShrink(true),
			)
		})

		// Interactive checkbox rows
		ui.Column().Style(s.Width(s.Fill), s.Gap(4)).Children(func() {
			for _, item := range ck.Items {
				it := item
				ui.ButtonBase().
					Label(trfFn(sh, "widget.checklist_item_a11y", it.Text)).
					Style(
						s.Width(s.Fill),
						s.Padding(6, 8),
						s.Radius(8),
						s.Background(canvasSurfaceColor()),
						s.Hover(s.Background(hoverSurfaceColor())),
						s.Align(s.Start),
						s.Gap(9),
					).
					OnClick(func() {
						cur := checkedMap.Peek()
						next := make(map[string]bool, len(cur)+1)
						for k, v := range cur {
							next[k] = v
						}
						nextVal := !next[it.ID]
						next[it.ID] = nextVal
						checkedMap.Set(next)
						_ = sh.App.SetChecklistItemState(msgID, blockID, it.ID, nextVal)
					}).
					Children(func() {
						ui.Box().Style(
							s.Size(16),
							s.Radius(4),
							s.MarginTop(1.5),
							s.Align(s.Center),
							s.Justify(s.Center),
							s.NoShrink(true),
							s.Dynamic(func() s.Attr {
								if checkedMap.Get()[it.ID] {
									return s.Of(s.Background(s.Palette.Accent), s.BorderWidth(0))
								}
								return s.Of(s.Background(s.Transparent), s.BorderWidth(1.5), s.BorderColor(s.Palette.BorderStrong))
							}),
						).Children(func() {
							ui.Show(func() bool { return checkedMap.Get()[it.ID] }, func() {
								ui.Icon(svgCheck).Style(s.Size(10.5), s.TextColor(s.Palette.AccentText))
							})
						})

						ui.Column().Style(s.Grow(1), s.MinWidth(0), s.Gap(2)).Children(func() {
							ui.Text(it.Text).Style(
								s.FontSize(13),
								s.LineHeight(1.45),
								s.Dynamic(func() s.Attr {
									if checkedMap.Get()[it.ID] {
										return s.Of(s.TextColor(s.Palette.TextMuted), s.Strikethrough(true))
									}
									return s.Of(s.TextColor(s.Palette.Text), s.Strikethrough(false))
								}),
							)
							if note := strings.TrimSpace(it.Note); note != "" {
								ui.Text(note).Style(
									s.FontSize(11.5),
									s.TextColor(textTertiaryColor()),
									s.LineHeight(1.35),
								)
							}
						})
					})
			}
		})

		// Optional sync-back button (shown ONLY when allow_sync_back == true)
		if ck.AllowSyncBack {
			disabled := func() bool {
				return syncing.Get() || sh.App.OfflineMode.Get() || sh.App.StreamingBotIDs.Get()[bot.ID]
			}
			ui.Row().Style(s.Width(s.Fill), s.Justify(s.End), s.PaddingTop(2)).Children(func() {
				btn := ghostActionBtn(sh, trFn(sh, "widget.sync_checklist_btn"), func() {
					if disabled() {
						return
					}
					cur := checkedMap.Peek()
					syncTitle := rawTitle
					if syncTitle == "" {
						syncTitle = trPeek(sh, "widget.checklist_title")
					}
					var lines []string
					lines = append(lines, trfPeek(sh, "widget.sync_checklist_msg", syncTitle))
					for _, it := range ck.Items {
						mark := "[ ]"
						if cur[it.ID] {
							mark = "[x]"
						}
						lines = append(lines, fmt.Sprintf("- %s %s", mark, it.Text))
					}
					syncing.Set(true)
					payload := strings.Join(lines, "\n")
					go func() {
						_, err := sh.App.SendMessage(context.Background(), bot.ID, payload, nil)
						sh.App.RunOnUI(func() {
							syncing.Set(false)
							if err != nil && sh.App.OnToast != nil {
								sh.App.OnToast(trPeek(sh, "widget.sync_failed"), err.Error(), "warning")
							}
						})
					}()
				})
				btn.Disabled(disabled)
			})
		}
	})
}
