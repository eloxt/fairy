package main

import (
	"context"
	"strings"
	"unicode/utf8"

	s "github.com/egoist/mygo/style"
	"github.com/egoist/mygo/ui"

	"github.com/eloxt/fairy/shared/protocol"
)

// renderReadOnlyToolStatusRow displays the subtle single-line live status when an external
// read-only tool is running (e.g. "正在查看 Google 日历…") and smoothly collapses when done.
func renderReadOnlyToolStatusRow(_ *ShellUI, statusSig *ui.Signal[string]) {
	ui.Row().Label("外部工具只读状态").Style(
		s.Align(s.Center),
		s.Gap(7),
		s.Padding(2, 0, 4, 0),
		ui.Animate(&ui.Transition{Opacity: true, Height: true, Animation: animHover150}),
		s.Enter(s.Opacity(0)),
		s.Exit(s.Collapse(true), s.Opacity(0)),
	).Children(func() {
		statusDot(s.Palette.Accent)
		ui.Text(statusSig).Style(
			s.FontSize(12.5),
			s.TextColor(s.Palette.TextMuted),
			s.LineHeight(1.4),
		)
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
	desaturated := ap.Status == protocol.ToolApprovalCanceled || ap.Status == protocol.ToolApprovalExpired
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
			actionDisabled := func() bool {
				return sh.App.OfflineMode.Get() || sh.App.ApprovalBusyIDs.Get()[ap.ID]
			}
			onApprove := func() {
				if sh != nil && sh.App != nil {
					sh.App.ClearHighlightedApproval()
				}
				snap := ap
				startUID := ""
				if u := sh.App.CurrentUser.Peek(); u != nil {
					startUID = u.ID
				}
				go func() {
					_, err := sh.App.ApproveToolApproval(context.Background(), snap)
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
				hint := "等待确认"
				if ap.Source == protocol.ToolApprovalSourceScheduled {
					hint = "来自定时提醒 · 2 小时内有效"
				}
				ui.Text(hint).Style(s.FontSize(11.5), s.TextColor(textTertiaryColor()))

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
			ui.Row().Style(
				s.Width(s.Fill),
				s.PaddingTop(2),
				s.Align(s.Center),
				s.Gap(7),
			).Children(func() {
				statusDot(s.Palette.Accent)
				ui.Text("正在执行…").Style(s.FontSize(12.5), s.TextColor(s.Palette.TextMuted))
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
		}
	})
}
