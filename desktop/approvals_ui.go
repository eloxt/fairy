package main

import (
	"context"
	"fmt"
	"strings"
	"unicode/utf8"

	s "github.com/egoist/mygo/style"
	"github.com/egoist/mygo/ui"

	"github.com/eloxt/fairy/shared/protocol"
)

// renderWriteToolReceiptsList renders compact single-line collapsible receipts strictly for
// write/edit/exec tool traces with capsule_mode == "receipt". Read-only / hidden traces are never rendered.
func renderWriteToolReceiptsList(sh *ShellUI, tracesMemo *ui.Memo[[]protocol.ToolTraceDTO]) {
	ui.Dynamic(func() {
		items := tracesMemo.Get()
		if len(items) == 0 {
			return
		}
		ui.Column().Style(s.Width(s.Fill), s.MaxWidth(520), s.Gap(6)).Children(func() {
			for _, tr := range items {
				if !strings.EqualFold(strings.TrimSpace(tr.CapsuleMode), "receipt") {
					continue
				}
				renderWriteToolReceiptRow(sh, tr)
			}
		})
	})
}

func renderWriteToolReceiptRow(_ *ShellUI, tr protocol.ToolTraceDTO) {
	hasDetails := strings.TrimSpace(tr.DiffPreview) != "" || strings.TrimSpace(tr.OutputPreview) != ""
	expanded := ui.NewSignal(false)

	labelText := strings.TrimSpace(tr.Summary)
	if labelText == "" {
		labelText = strings.TrimSpace(tr.ActionLabel)
	}
	if labelText == "" {
		labelText = "已完成操作"
	}
	statsText := ""
	if tr.LinesAdded > 0 || tr.LinesRemoved > 0 {
		statsText = fmt.Sprintf("（+%d / -%d 行）", tr.LinesAdded, tr.LinesRemoved)
	}

	ui.Column().
		Label("写操作透明回执").
		Style(
			s.Width(s.Fill),
			s.MaxWidth(520),
			s.Radius(10),
			s.Background(insetGroupBgColor()),
			s.BorderWidth(1),
			s.BorderColor(insetGroupBorderColor()),
			s.Overflow(s.Clip),
		).
		Children(func() {
			ui.Row().Style(
				s.Width(s.Fill),
				s.MinHeight(30),
				s.Padding(5, 11),
				s.Align(s.Center),
				s.Justify(s.SpaceBetween),
				s.Gap(8),
			).Children(func() {
				ui.Row().Style(s.Grow(1), s.MinWidth(0), s.Align(s.Center), s.Gap(6)).Children(func() {
					ui.Icon(svgCheck).Style(
						s.Size(13),
						s.TextColor(emeraldBadgeTextColor()),
						s.NoShrink(true),
					)
					ui.Text(labelText + statsText).Style(
						s.Grow(1),
						s.MinWidth(0),
						s.FontSize(12.5),
						s.TextColor(s.Palette.Text),
						s.SingleLine(true),
						tnumAttr(),
					)
				})

				if hasDetails {
					toggleName := "查看详情"
					if strings.TrimSpace(tr.DiffPreview) == "" && strings.TrimSpace(tr.OutputPreview) != "" {
						toggleName = "查看输出"
					}
					ui.ButtonBase().
						Label(toggleName).
						Style(
							s.Padding(2, 6),
							s.Radius(6),
							s.Hover(s.Background(insetRowHoverColor())),
							s.NoShrink(true),
						).
						OnClick(func() {
							expanded.Set(!expanded.Peek())
						}).
						Children(func() {
							ui.Text(func() string {
								if expanded.Get() {
									return "收起 ⌃"
								}
								return toggleName + " ⌄"
							}).Style(
								s.FontSize(11.5),
								s.FontWeight(s.Medium),
								s.TextColor(s.Palette.TextMuted),
							)
						})
				}
			})

			if hasDetails {
				ui.Show(expanded, func() {
					ui.Column().Style(
						s.Width(s.Fill),
						s.Padding(8, 11, 10, 11),
						s.Gap(6),
						s.BorderWidth(1, 0, 0, 0),
						s.BorderColor(insetDividerColor()),
					).Children(func() {
						if diff := strings.TrimSpace(tr.DiffPreview); diff != "" {
							ui.Column().Style(
								s.Width(s.Fill),
								s.Radius(8),
								s.Background(canvasSurfaceColor()),
								s.BorderWidth(1),
								s.BorderColor(insetGroupBorderColor()),
								s.Padding(8, 10),
								s.Gap(2),
							).Children(func() {
								for _, line := range strings.Split(diff, "\n") {
									lineCol := s.Palette.Text
									lineBg := s.Transparent
									if strings.HasPrefix(line, "+") && !strings.HasPrefix(line, "+++") {
										lineCol = s.LightDark(s.Hex("#15803D"), s.Hex("#6EE7B7"))
										lineBg = s.LightDark(s.RGBA(22, 154, 86, 0.10), s.RGBA(52, 211, 153, 0.14))
									} else if strings.HasPrefix(line, "-") && !strings.HasPrefix(line, "---") {
										lineCol = s.LightDark(s.Hex("#B91C1C"), s.Hex("#FCA5A5"))
										lineBg = s.LightDark(s.RGBA(220, 38, 38, 0.09), s.RGBA(248, 113, 113, 0.14))
									}
									ui.Box().Style(s.Width(s.Fill), s.Background(lineBg), s.Padding(1, 4), s.Radius(3)).Children(func() {
										ui.Text(line).Style(
											s.FontSize(11.5),
											s.TextColor(lineCol),
											s.LineHeight(1.45),
										)
									})
								}
							})
						}
						if out := strings.TrimSpace(tr.OutputPreview); out != "" {
							ui.Column().Style(
								s.Width(s.Fill),
								s.Radius(8),
								s.Background(canvasSurfaceColor()),
								s.BorderWidth(1),
								s.BorderColor(insetGroupBorderColor()),
								s.Padding(8, 10),
								s.Gap(4),
							).Children(func() {
								ui.Text(out).Selectable().Style(
									s.FontSize(11.5),
									s.TextColor(s.Palette.Text),
									s.LineHeight(1.45),
								)
								if tr.OutputTruncated {
									ui.Text("输出较长，已保留首尾关键内容").Style(
										s.FontSize(11),
										s.TextColor(textTertiaryColor()),
									)
								}
							})
						}
					})
				})
			}
		})
}

func destructiveActionVerb(title string) string {
	t := strings.TrimSpace(title)
	switch {
	case strings.Contains(t, "删除"), strings.Contains(t, "移除"), strings.Contains(t, "清空"):
		return "确认删除"
	case strings.Contains(t, "发送"):
		return "确认发送"
	default:
		return "确认执行"
	}
}

func shouldCollapseApprovalField(f protocol.ToolApprovalFieldDTO) bool {
	if f.Expandable {
		return true
	}
	if strings.Count(f.Value, "\n") >= 3 {
		return true
	}
	return utf8.RuneCountInString(f.Value) > 120
}

func collapsedApprovalFieldPreview(val string) string {
	lines := strings.Split(strings.TrimSpace(val), "\n")
	if len(lines) > 3 {
		return strings.Join(lines[:3], "\n") + "…"
	}
	r := []rune(strings.TrimSpace(val))
	if len(r) > 120 {
		return string(r[:120]) + "…"
	}
	return val
}

// renderToolApprovalsList renders all inline write-operation confirmation cards attached to an
// assistant message (shared between Main Window and Standalone Single-Bot Window).
func renderToolApprovalsList(sh *ShellUI, approvalsMemo *ui.Memo[[]protocol.ToolApprovalDTO], highlightedApprovalID *ui.Signal[string]) {
	ui.Dynamic(func() {
		items := approvalsMemo.Get()
		if len(items) == 0 {
			return
		}
		ui.Column().Style(s.Width(s.Fill), s.MaxWidth(440), s.Gap(8)).Children(func() {
			for _, item := range items {
				renderToolApprovalCard(sh, item, highlightedApprovalID)
			}
		})
	})
}

func renderToolApprovalCard(sh *ShellUI, ap protocol.ToolApprovalDTO, highlightedApprovalID *ui.Signal[string]) {
	desaturated := ap.Status == protocol.ToolApprovalCanceled || ap.Status == protocol.ToolApprovalExpired || ap.Status == protocol.ToolApprovalStopped
	isDestructive := ap.RiskLevel == protocol.ToolApprovalRiskDestructive

	borderCol := s.LightDark(s.RGBA(0, 0, 0, 0.075), s.RGBA(255, 255, 255, 0.095))
	if ap.Status == protocol.ToolApprovalPending && isDestructive {
		borderCol = s.LightDark(s.RGBA(229, 57, 69, 0.28), s.RGBA(248, 113, 113, 0.30))
	}

	card := ui.Column().Label("写操作确认卡片").Style(
		s.Width(s.Fill),
		s.MaxWidth(440),
		s.Radius(14),
		s.Background(insetGroupBgColor()),
		s.Dynamic(func() s.Attr {
			if highlightedApprovalID != nil && highlightedApprovalID.Get() == ap.ID {
				return s.Of(s.BorderWidth(2), s.BorderColor(s.Palette.Accent))
			}
			return s.Of(s.BorderWidth(1), s.BorderColor(borderCol))
		}),
		s.Padding(14, 16),
		s.Gap(10),
		ui.Animate(&ui.Transition{Opacity: true, Colors: true, Animation: animHover150}),
	)
	if desaturated {
		card.Style(s.Opacity(0.76))
	}

	card.Children(func() {
		// 1. Header: 18px service icon + natural title + status/risk pill
		ui.Row().Style(
			s.Width(s.Fill),
			s.Align(s.Center),
			s.Justify(s.SpaceBetween),
			s.Gap(8),
		).Children(func() {
			ui.Row().Style(s.Grow(1), s.MinWidth(0), s.Align(s.Center), s.Gap(8)).Children(func() {
				renderConnectorServiceIcon(ap.SourceKey, 20)
				title := strings.TrimSpace(ap.HumanTitle)
				if title == "" {
					title = "确认外部写操作"
				}
				titleCol := s.Palette.Text
				if desaturated {
					titleCol = s.Palette.TextMuted
				}
				ui.Text(title).Style(
					s.Grow(1),
					s.MinWidth(0),
					s.FontSize(13.5),
					s.FontWeight(s.Semibold),
					s.TextColor(titleCol),
				)
			})

			switch ap.Status {
			case protocol.ToolApprovalPending:
				if isDestructive {
					statusPill("请仔细确认", s.Palette.Danger, dangerSoftColor())
				}
			case protocol.ToolApprovalExecuting:
				statusPill("执行中", mutedBadgeTextColor(), mutedBadgeBgColor())
			case protocol.ToolApprovalSucceeded:
				statusPill("已完成", emeraldBadgeTextColor(), emeraldBadgeBgColor())
			case protocol.ToolApprovalFailed:
				statusPill("执行失败", s.Palette.Danger, dangerSoftColor())
			case protocol.ToolApprovalCanceled:
				statusPill("已取消", mutedBadgeTextColor(), mutedBadgeBgColor())
			case protocol.ToolApprovalStopped:
				statusPill("已停止", mutedBadgeTextColor(), mutedBadgeBgColor())
			case protocol.ToolApprovalExpired:
				statusPill("已过期未执行", reauthBadgeTextColor(), reauthBadgeBgColor())
			}
		})

		// 2. Body: 2-column human-readable key-value summary fields (ZERO raw JSON / Schema)
		if len(ap.HumanFields) > 0 {
			ui.Column().Style(s.Width(s.Fill), s.Gap(6)).Children(func() {
				valCol := s.Palette.Text
				if desaturated {
					valCol = s.Palette.TextMuted
				}
				for _, field := range ap.HumanFields {
					f := field
					collapsible := shouldCollapseApprovalField(f)
					expanded := ui.NewSignal(false)
					ui.Row().Style(s.Width(s.Fill), s.Align(s.Start), s.Gap(10)).Children(func() {
						ui.Text(f.Label).Style(
							s.Width(68),
							s.NoShrink(true),
							s.FontSize(12),
							s.TextColor(s.Palette.TextMuted),
							s.LineHeight(1.45),
						)
						ui.Column().Style(s.Grow(1), s.MinWidth(0), s.Gap(3)).Children(func() {
							if !collapsible {
								ui.Text(f.Value).Style(
									s.FontSize(12.5),
									s.TextColor(valCol),
									s.LineHeight(1.45),
								)
								return
							}
							ui.Text(func() string {
								if expanded.Get() {
									return f.Value
								}
								return collapsedApprovalFieldPreview(f.Value)
							}).Style(
								s.FontSize(12.5),
								s.TextColor(valCol),
								s.LineHeight(1.45),
							)
							ui.Dynamic(func() {
								lbl := "展开全文"
								if expanded.Get() {
									lbl = "收起"
								}
								textLinkBtn(lbl, s.Palette.Accent, func() {
									expanded.Set(!expanded.Peek())
								})
							})
						})
					})
				}
			})
		}

		// 3. Footer: 6-state interactive / result area
		switch ap.Status {
		case protocol.ToolApprovalPending:
			rememberForTurn := ui.NewSignal(false)
			canRemember := ap.AllowRememberForTurn && !isDestructive && ap.Source != protocol.ToolApprovalSourceScheduled && ap.ToolName != "shell_exec"
			actionDisabled := func() bool {
				return sh.App.OfflineMode.Get() || sh.App.ApprovalBusyIDs.Get()[ap.ID]
			}
			onApprove := func() {
				if sh != nil && sh.App != nil {
					sh.App.ClearHighlightedApproval()
				}
				snap := ap
				wantRemember := canRemember && rememberForTurn.Peek()
				startUID := ""
				if u := sh.App.CurrentUser.Peek(); u != nil {
					startUID = u.ID
				}
				go func() {
					_, err := sh.App.ApproveToolApprovalWithRemember(context.Background(), snap, wantRemember)
					if err != nil && sh.App.OnToast != nil {
						sh.App.RunOnUI(func() {
							curUID := ""
							if u := sh.App.CurrentUser.Peek(); u != nil {
								curUID = u.ID
							}
							if curUID != startUID {
								return
							}
							sh.App.OnToast("操作未能执行", formatAdminAPIError(err), "warning")
						})
					}
				}()
			}
			onCancel := func() {
				if sh != nil && sh.App != nil {
					sh.App.ClearHighlightedApproval()
				}
				snap := ap
				startUID := ""
				if u := sh.App.CurrentUser.Peek(); u != nil {
					startUID = u.ID
				}
				go func() {
					_, err := sh.App.CancelToolApproval(context.Background(), snap)
					if err != nil && sh.App.OnToast != nil {
						sh.App.RunOnUI(func() {
							curUID := ""
							if u := sh.App.CurrentUser.Peek(); u != nil {
								curUID = u.ID
							}
							if curUID != startUID {
								return
							}
							sh.App.OnToast("取消操作提示", formatAdminAPIError(err), "warning")
						})
					}
				}()
			}

			ui.Row().Style(
				s.Width(s.Fill),
				s.PaddingTop(4),
				s.Align(s.Center),
				s.Justify(s.SpaceBetween),
				s.Gap(8),
			).Children(func() {
				if canRemember {
					ui.Checkbox(rememberForTurn, "本轮同类不再询问").
						Disabled(actionDisabled)
				} else {
					hint := "等待确认"
					if ap.Source == protocol.ToolApprovalSourceScheduled {
						hint = "来自定时提醒 · 2 小时内有效"
					}
					ui.Text(hint).Style(s.FontSize(11.5), s.TextColor(textTertiaryColor()))
				}

				ui.Row().Style(s.Align(s.Center), s.Gap(8), s.NoShrink(true)).Children(func() {
					renderApprove := func() {
						if isDestructive {
							dangerSolidBtn(sh, destructiveActionVerb(ap.HumanTitle), actionDisabled, onApprove)
							return
						}
						primaryActionBtn(sh, "允许", actionDisabled, onApprove)
					}
					renderCancel := func() {
						btn := ghostActionBtn(sh, "取消", onCancel)
						btn.Disabled(actionDisabled)
					}
					if sh != nil && !sh.IsMacOS() {
						renderApprove()
						renderCancel()
					} else {
						renderCancel()
						renderApprove()
					}
				})
			})

		case protocol.ToolApprovalExecuting:
			ui.Dynamic(func() {
				var prog protocol.ApprovalProgressEventData
				if sh != nil && sh.App != nil && sh.App.ApprovalProgress != nil {
					prog = sh.App.ApprovalProgress.Get()[ap.ID]
				}
				statusText := strings.TrimSpace(prog.Message)
				if statusText == "" {
					statusText = "正在执行…"
				}
				outputTail := strings.TrimSpace(prog.OutputTail)
				ui.Column().Style(s.Width(s.Fill), s.PaddingTop(2), s.Gap(6)).Children(func() {
					ui.Row().Style(
						s.Width(s.Fill),
						s.Align(s.Center),
						s.Gap(7),
					).Children(func() {
						statusDot(s.Palette.Accent)
						ui.Text(statusText).Style(s.FontSize(12.5), s.TextColor(s.Palette.TextMuted))
					})
					if outputTail != "" {
						ui.Box().Style(
							s.Width(s.Fill),
							s.Radius(8),
							s.Background(canvasSurfaceColor()),
							s.BorderWidth(1),
							s.BorderColor(insetGroupBorderColor()),
							s.Padding(6, 9),
						).Children(func() {
							ui.Text(outputTail).Style(
								s.FontSize(11.5),
								s.TextColor(s.Palette.TextMuted),
								s.LineHeight(1.4),
							)
						})
					}
				})
			})

		case protocol.ToolApprovalSucceeded:
			summary := strings.TrimSpace(ap.ResultSummary)
			if summary == "" {
				summary = "操作已完成"
			}
			ui.Row().Style(s.Width(s.Fill), s.PaddingTop(2), s.Align(s.Center), s.Gap(6)).Children(func() {
				ui.Text(summary).Style(s.FontSize(12.5), s.TextColor(emeraldBadgeTextColor()), s.LineHeight(1.45))
			})

		case protocol.ToolApprovalFailed:
			errText := strings.TrimSpace(ap.ErrorMessage)
			if errText == "" {
				errText = "外部服务执行失败，请稍后重试或检查连接状态"
			}
			ui.Row().Style(s.Width(s.Fill), s.PaddingTop(2), s.Align(s.Center), s.Gap(6)).Children(func() {
				ui.Text(errText).Style(s.FontSize(12.5), s.TextColor(s.Palette.Danger), s.LineHeight(1.45))
			})

		case protocol.ToolApprovalCanceled:
			if strings.EqualFold(strings.TrimSpace(ap.CancelReason), "superseded_by_verbal_edit") {
				ui.Row().Style(s.Width(s.Fill), s.PaddingTop(2), s.Align(s.Center), s.Gap(6)).Children(func() {
					ui.Text("已取消 · 已按新要求重新发起").Style(s.FontSize(12), s.TextColor(s.Palette.TextMuted), s.LineHeight(1.45))
				})
			}
		}
	})
}
