package main

import (
	"context"
	"fmt"
	"strings"
	"unicode/utf8"

	s "github.com/egoist/mygo/style"
	"github.com/egoist/mygo/ui"

	"github.com/eloxt/fairy/desktop/clienttools"
	"github.com/eloxt/fairy/desktop/model"
	"github.com/eloxt/fairy/shared/protocol"
)

const maxCollapsedDiffLines = 8

// Test hook (nil in production) to observe per-card ApprovalProgress dynamic rebuilds (P1-9).
var onApprovalProgressDynamicRenderHook func(approvalID string)

// renderShellTerminalOutput strips ANSI/control sequences and renders stdout in primary text color
// while tinting lines prefixed with clienttools.ShellStderrLinePrefix ("[stderr] ") in soft red.
func renderShellTerminalOutput(raw string) {
	cleaned := clienttools.StripANSI(raw)
	lines := strings.Split(strings.ReplaceAll(cleaned, "\r\n", "\n"), "\n")
	ui.Column().Style(s.Width(s.Fill), s.Gap(1)).Children(func() {
		for _, line := range lines {
			isStderr := strings.HasPrefix(line, clienttools.ShellStderrLinePrefix)
			col := s.Palette.Text
			if isStderr {
				col = s.Palette.Danger
			}
			ui.Text(line).Selectable().Style(
				s.Font("monospace"),
				s.FontSize(11.5),
				s.LineHeight(1.45),
				s.TextColor(col),
				s.BreakAll(true),
			)
		}
	})
}

func highRiskShellBorderColor() s.Color {
	return s.LightDark(s.RGBA(220, 38, 38, 0.32), s.RGBA(255, 105, 97, 0.36))
}

func revealActionLabel(sh *ShellUI) string {
	if sh != nil && sh.IsMacOS() {
		return "在访达中查看"
	}
	return "在文件夹中查看"
}

func triggerRevealAuthorizedFile(sh *ShellUI, rawPath string) {
	if sh == nil || strings.TrimSpace(rawPath) == "" {
		return
	}
	go func() {
		err := sh.RevealAuthorizedFile(rawPath)
		if err != nil && sh.App != nil && sh.App.OnToast != nil {
			sh.App.RunOnUI(func() {
				sh.App.OnToast("无法定位文件", err.Error(), "warning")
			})
		}
	}()
}

func approvalMetaString(m map[string]any, key string) string {
	if m == nil {
		return ""
	}
	if v, ok := m[key].(string); ok {
		return strings.TrimSpace(v)
	}
	return ""
}

func approvalMetaInt(m map[string]any, key string) int {
	if m == nil {
		return 0
	}
	switch v := m[key].(type) {
	case int:
		return v
	case int64:
		return int(v)
	case float64:
		return int(v)
	}
	return 0
}

func approvalMetaIntPtr(m map[string]any, key string) (*int, bool) {
	if m == nil {
		return nil, false
	}
	switch v := m[key].(type) {
	case int:
		cp := v
		return &cp, true
	case int64:
		cp := int(v)
		return &cp, true
	case float64:
		cp := int(v)
		return &cp, true
	}
	return nil, false
}

func approvalMetaBool(m map[string]any, key string) bool {
	if m == nil {
		return false
	}
	v, _ := m[key].(bool)
	return v
}

func findApprovalFieldValue(fields []protocol.ToolApprovalFieldDTO, labels ...string) string {
	for _, f := range fields {
		for _, want := range labels {
			if strings.TrimSpace(f.Label) == want {
				return strings.TrimSpace(f.Value)
			}
		}
	}
	return ""
}

// renderDiffLines renders syntax-tinted monospace diff lines (green + / red - / neutral @@).
func renderDiffLines(lines []string, desaturated bool) {
	for _, line := range lines {
		lineCol := s.Palette.Text
		if desaturated {
			lineCol = s.Palette.TextMuted
		}
		lineBg := s.Transparent
		switch {
		case strings.HasPrefix(line, "+") && !strings.HasPrefix(line, "+++"):
			lineCol = s.LightDark(s.Hex("#15803D"), s.Hex("#6EE7B7"))
			lineBg = s.LightDark(s.RGBA(22, 154, 86, 0.10), s.RGBA(52, 211, 153, 0.14))
		case strings.HasPrefix(line, "-") && !strings.HasPrefix(line, "---"):
			lineCol = s.LightDark(s.Hex("#B91C1C"), s.Hex("#FCA5A5"))
			lineBg = s.LightDark(s.RGBA(220, 38, 38, 0.09), s.RGBA(248, 113, 113, 0.14))
		case strings.HasPrefix(line, "@@"):
			lineCol = s.Palette.TextMuted
			lineBg = subtleFillColor()
		case strings.HasPrefix(line, "--- ") || strings.HasPrefix(line, "+++ "):
			lineCol = s.Palette.TextMuted
		}
		ui.Box().Style(s.Width(s.Fill), s.Background(lineBg), s.Padding(1, 4), s.Radius(3)).Children(func() {
			ui.Text(line).Style(
				s.Font("monospace"),
				s.FontSize(12),
				s.TextColor(lineCol),
				s.LineHeight(1.55),
				s.BreakAll(true),
			)
		})
	}
}

// isVisibleWriteReceiptTrace reports whether a ToolTraceDTO should render as a compact
// write-tool receipt card in the chat timeline.
// V2.16: Schedule mutation tools (schedule_create/update/delete) are superseded by centered
// timeline system_event rows, so both new and historical schedule receipt traces are suppressed.
func isVisibleWriteReceiptTrace(tr protocol.ToolTraceDTO) bool {
	if model.IsScheduleMutationToolName(tr.ToolName) {
		return false
	}
	return strings.EqualFold(strings.TrimSpace(tr.CapsuleMode), "receipt")
}

// renderWriteToolReceiptsList renders compact single-line collapsible receipts strictly for
// write/edit/exec tool traces with capsule_mode == "receipt". Read-only / hidden / schedule traces are never rendered.
func renderWriteToolReceiptsList(sh *ShellUI, tracesMemo *ui.Memo[[]protocol.ToolTraceDTO]) {
	ui.Dynamic(func() {
		items := tracesMemo.Get()
		if len(items) == 0 {
			return
		}
		ui.Column().Style(s.Width(s.Fill), s.MaxWidth(520), s.Gap(6)).Children(func() {
			for _, tr := range items {
				if !isVisibleWriteReceiptTrace(tr) {
					continue
				}
				renderWriteToolReceiptRow(sh, tr)
			}
		})
	})
}

func renderWriteToolReceiptRow(sh *ShellUI, tr protocol.ToolTraceDTO) {
	hasDiff := strings.TrimSpace(tr.DiffPreview) != ""
	hasOutput := strings.TrimSpace(tr.OutputPreview) != ""
	hasDetails := hasDiff || hasOutput
	revealPath := strings.TrimSpace(tr.RevealPath)
	expanded := ui.NewSignal(false)

	labelText := strings.TrimSpace(tr.Summary)
	if labelText == "" {
		if tr.ToolName == "shell_exec" {
			labelText = "已执行本机命令"
		} else {
			labelText = strings.TrimSpace(tr.ActionLabel)
		}
	}
	if labelText == "" {
		labelText = "已完成操作"
	}
	statsText := ""
	if (tr.LinesAdded > 0 || tr.LinesRemoved > 0) && !strings.Contains(labelText, "+") {
		statsText = fmt.Sprintf("（+%d / -%d 行）", tr.LinesAdded, tr.LinesRemoved)
	}

	ui.Column().
		Label("写操作透明回执").
		Style(
			s.Width(s.Fill),
			s.MaxWidth(520),
			s.Radius(10),
			s.Background(insetGroupBgColor()),
			s.BorderWidth(0.5),
			s.BorderColor(hairlineDefaultColor()),
			elevation1Shadow(),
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
					if tr.Succeeded {
						ui.Icon(svgCheck).Style(
							s.Size(13),
							s.TextColor(emeraldBadgeTextColor()),
							s.NoShrink(true),
						)
					} else {
						ui.Icon(svgAlert).Style(
							s.Size(13),
							s.TextColor(s.Palette.Danger),
							s.NoShrink(true),
						)
					}
					ui.Text(labelText+statsText).Style(
						s.Grow(1),
						s.MinWidth(0),
						s.FontSize(12.5),
						s.TextColor(s.Palette.Text),
						s.SingleLine(true),
						tnumAttr(),
					)
				})

				ui.Row().Style(s.Align(s.Center), s.Gap(4), s.NoShrink(true)).Children(func() {
					if revealPath != "" {
						revealLbl := revealActionLabel(sh)
						ui.ButtonBase().
							Label(revealLbl).
							Style(
								s.Padding(2, 6),
								s.Radius(6),
								s.Hover(s.Background(insetRowHoverColor())),
								s.NoShrink(true),
							).
							OnClick(func() {
								triggerRevealAuthorizedFile(sh, revealPath)
							}).
							Children(func() {
								ui.Text(revealLbl).Style(
									s.FontSize(11.5),
									s.FontWeight(s.Medium),
									s.TextColor(s.Palette.Accent),
								)
							})
					}

					if hasDetails {
						toggleName := "查看详情"
						if !hasDiff && hasOutput {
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
							ui.ScrollView().Style(
								s.Width(s.Fill),
								s.MaxHeight(340),
								s.Radius(8),
								s.Background(canvasSurfaceColor()),
								s.BorderWidth(1),
								s.BorderColor(insetGroupBorderColor()),
								s.Padding(8, 10),
							).Children(func() {
								ui.Column().Style(s.Width(s.Fill), s.Gap(2)).Children(func() {
									renderHighlightedDiffLines(revealPath, strings.Split(diff, "\n"), false)
								})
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
								ui.ScrollView().Style(s.Width(s.Fill), s.MaxHeight(220)).Children(func() {
									renderShellTerminalOutput(out)
								})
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

func renderApprovalStatusPill(status protocol.ToolApprovalStatus, isDestructive bool) {
	switch status {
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
}

func makeApprovalHandlers(sh *ShellUI, ap protocol.ToolApprovalDTO, canRemember bool, rememberForTurn *ui.Signal[bool]) (onApprove func(), onCancel func()) {
	onApprove = func() {
		if sh != nil && sh.App != nil {
			sh.App.ClearHighlightedApproval()
		}
		snap := ap
		wantRemember := canRemember && rememberForTurn != nil && rememberForTurn.Peek()
		startUID := ""
		if sh != nil && sh.App != nil {
			if u := sh.App.CurrentUser.Peek(); u != nil {
				startUID = u.ID
			}
		}
		go func() {
			if sh == nil || sh.App == nil {
				return
			}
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

	onCancel = func() {
		if sh != nil && sh.App != nil {
			sh.App.ClearHighlightedApproval()
		}
		snap := ap
		startUID := ""
		if sh != nil && sh.App != nil {
			if u := sh.App.CurrentUser.Peek(); u != nil {
				startUID = u.ID
			}
		}
		go func() {
			if sh == nil || sh.App == nil {
				return
			}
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
	return onApprove, onCancel
}

// renderToolApprovalsList renders all inline write-operation confirmation cards attached to an
// assistant message (shared between Main Window and Standalone Single-Bot Window).
func renderToolApprovalsList(sh *ShellUI, approvalsMemo *ui.Memo[[]protocol.ToolApprovalDTO], highlightedApprovalID *ui.Signal[string]) {
	ui.Dynamic(func() {
		items := approvalsMemo.Get()
		if len(items) == 0 {
			return
		}
		ui.Column().Style(s.Width(s.Fill), s.MaxWidth(480), s.Gap(8)).Children(func() {
			for _, item := range items {
				renderToolApprovalCard(sh, item, highlightedApprovalID)
			}
		})
	})
}

func renderToolApprovalCard(sh *ShellUI, ap protocol.ToolApprovalDTO, highlightedApprovalID *ui.Signal[string]) {
	switch strings.TrimSpace(ap.ToolName) {
	case "file_write", "file_edit":
		renderFileDiffApprovalCard(sh, ap, highlightedApprovalID)
		return
	case "shell_exec":
		renderShellExecApprovalCard(sh, ap, highlightedApprovalID)
		return
	}
	renderGenericToolApprovalCard(sh, ap, highlightedApprovalID)
}

// renderFileDiffApprovalCard renders the V5.1 Phase 3 dedicated File Diff confirmation card
// (max-width: 480px, 10-line collapsed monospace Diff with expand/collapse, L2 remember-for-turn,
// and Finder/folder reveal after completion).
func renderFileDiffApprovalCard(sh *ShellUI, ap protocol.ToolApprovalDTO, highlightedApprovalID *ui.Signal[string]) {
	desaturated := ap.Status == protocol.ToolApprovalCanceled || ap.Status == protocol.ToolApprovalExpired || ap.Status == protocol.ToolApprovalStopped
	isDestructive := ap.RiskLevel == protocol.ToolApprovalRiskDestructive

	opKind := strings.ToLower(approvalMetaString(ap.UIMeta, "operation_kind"))
	if opKind == "" {
		if ap.ToolName == "file_edit" {
			opKind = "edit"
		} else {
			opKind = "overwrite"
		}
	}
	relPath := approvalMetaString(ap.UIMeta, "target_rel_path")
	if relPath == "" {
		relPath = findApprovalFieldValue(ap.HumanFields, "目标文件")
	}
	if relPath == "" {
		relPath = strings.TrimSpace(ap.RevealPath)
	}
	revealPath := strings.TrimSpace(ap.RevealPath)
	if revealPath == "" {
		revealPath = approvalMetaString(ap.UIMeta, "reveal_path")
	}
	if revealPath == "" {
		revealPath = relPath
	}

	linesAdded := approvalMetaInt(ap.UIMeta, "lines_added")
	linesRemoved := approvalMetaInt(ap.UIMeta, "lines_removed")
	diffText := strings.TrimRight(ap.DiffPreview, "\n")
	if strings.TrimSpace(diffText) == "" {
		diffText = strings.TrimRight(approvalMetaString(ap.UIMeta, "diff_preview"), "\n")
	}
	var diffLines []string
	if strings.TrimSpace(diffText) != "" {
		diffLines = strings.Split(diffText, "\n")
	}
	diffTotalLines := approvalMetaInt(ap.UIMeta, "diff_total_lines")
	if diffTotalLines < len(diffLines) {
		diffTotalLines = len(diffLines)
	}

	diffExpanded := ui.NewSignal(false)
	rememberForTurn := ui.NewSignal(false)

	borderCol := hairlineDefaultColor()
	card := ui.Column().Label("本地文件变更确认卡片").Style(
		s.Width(s.Fill),
		s.MaxWidth(480),
		s.Radius(12),
		s.Background(insetGroupBgColor()),
		elevation1Shadow(),
		s.Dynamic(func() s.Attr {
			if highlightedApprovalID != nil && highlightedApprovalID.Get() == ap.ID {
				return s.Of(s.BorderWidth(2), s.BorderColor(s.Palette.Accent))
			}
			return s.Of(s.BorderWidth(0.5), s.BorderColor(borderCol))
		}),
		s.Padding(14, 16),
		s.Gap(10),
		ui.Animate(&ui.Transition{Opacity: true, Colors: true, Animation: animHover150}),
	)
	if desaturated {
		card.Style(s.Opacity(0.76))
	}

	card.Children(func() {
		// 1. Header: File icon + title + operation badge + status pill
		ui.Row().Style(
			s.Width(s.Fill),
			s.Align(s.Center),
			s.Justify(s.SpaceBetween),
			s.Gap(8),
		).Children(func() {
			ui.Row().Style(s.Grow(1), s.MinWidth(0), s.Align(s.Center), s.Gap(8)).Children(func() {
				ui.Box().Style(
					s.Size(22),
					s.Radius(6),
					s.Background(mutedBadgeBgColor()),
					s.Align(s.Center),
					s.Justify(s.Center),
					s.NoShrink(true),
				).Children(func() {
					ui.Icon(svgFileDoc).Style(s.Size(13), s.TextColor(mutedBadgeTextColor()))
				})

				title := strings.TrimSpace(ap.HumanTitle)
				if title == "" {
					switch opKind {
					case "create":
						title = "新建本地文件"
					case "overwrite":
						title = "覆写本地文件"
					default:
						title = "修改本地文件"
					}
				}
				titleCol := s.Palette.Text
				if desaturated {
					titleCol = s.Palette.TextMuted
				}
				ui.Text(title).Style(
					s.FontSize(13.5),
					s.FontWeight(s.Semibold),
					s.TextColor(titleCol),
					s.NoShrink(true),
				)

				switch opKind {
				case "create":
					statusPill("新建", emeraldBadgeTextColor(), emeraldBadgeBgColor())
				case "overwrite":
					statusPill("将覆盖原文件", reauthBadgeTextColor(), reauthBadgeBgColor())
				default:
					statusPill("修改", mutedBadgeTextColor(), mutedBadgeBgColor())
				}
			})

			if ap.Status != protocol.ToolApprovalPending {
				renderApprovalStatusPill(ap.Status, false)
			}
		})

		// 2. Target path & +added/-removed line counters
		if relPath != "" || linesAdded > 0 || linesRemoved > 0 {
			ui.Row().Style(
				s.Width(s.Fill),
				s.Align(s.Center),
				s.Justify(s.SpaceBetween),
				s.Gap(10),
			).Children(func() {
				pathCol := s.Palette.Text
				if desaturated {
					pathCol = s.Palette.TextMuted
				}
				ui.Text(relPath).Style(
					s.Grow(1),
					s.MinWidth(0),
					s.Font("monospace"),
					s.FontSize(12),
					s.TextColor(pathCol),
					s.BreakAll(true),
				)
				ui.Row().Style(s.Align(s.Center), s.Gap(4), s.NoShrink(true)).Children(func() {
					ui.Textf("+%d", linesAdded).Style(
						s.FontSize(12),
						s.FontWeight(s.Medium),
						s.TextColor(emeraldBadgeTextColor()),
						tnumAttr(),
					)
					ui.Text("/").Style(s.FontSize(11.5), s.TextColor(textTertiaryColor()))
					ui.Textf("-%d 行", linesRemoved).Style(
						s.FontSize(12),
						s.FontWeight(s.Medium),
						s.TextColor(s.Palette.Danger),
						tnumAttr(),
					)
				})
			})
		}

		// 3. Syntax-highlighted monospace Diff preview box (8 lines collapsed by default + 340px scrollable expand)
		if len(diffLines) > 0 {
			canExpandDiff := len(diffLines) > maxCollapsedDiffLines || diffTotalLines > maxCollapsedDiffLines
			ui.Column().Style(
				s.Width(s.Fill),
				s.Radius(8),
				s.Background(subtleFillColor()),
				s.Padding(8, 10),
				s.Gap(2),
			).Children(func() {
				ui.Dynamic(func() {
					expanded := diffExpanded.Get()
					visible := diffLines
					if !expanded && len(visible) > maxCollapsedDiffLines {
						visible = visible[:maxCollapsedDiffLines]
					}
					if expanded {
						ui.ScrollView().Style(s.Width(s.Fill), s.MaxHeight(340)).Children(func() {
							ui.Column().Style(s.Width(s.Fill), s.Gap(2)).Children(func() {
								renderHighlightedDiffLines(relPath, visible, desaturated)
							})
						})
						return
					}
					renderHighlightedDiffLines(relPath, visible, desaturated)
				})

				if canExpandDiff {
					ui.Box().Style(s.PaddingTop(4)).Children(func() {
						ui.Dynamic(func() {
							lbl := fmt.Sprintf("展开完整变更（共 %d 行）", diffTotalLines)
							if diffExpanded.Get() {
								lbl = "收起"
							}
							textLinkBtn(lbl, s.Palette.Accent, func() {
								diffExpanded.Set(!diffExpanded.Peek())
							})
						})
					})
				}
			})
		}

		// 4. Footer: 7-state interactive / result area
		switch ap.Status {
		case protocol.ToolApprovalPending:
			canRemember := ap.AllowRememberForTurn && !isDestructive && ap.Source != protocol.ToolApprovalSourceScheduled && ap.ToolName != "shell_exec"
			actionDisabled := func() bool {
				return sh.App.OfflineMode.Get() || sh.App.ApprovalBusyIDs.Get()[ap.ID]
			}
			onApprove, onCancel := makeApprovalHandlers(sh, ap, canRemember, rememberForTurn)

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
					ui.Text("等待确认").Style(s.FontSize(11.5), s.TextColor(textTertiaryColor()))
				}

				ui.Row().Style(s.Align(s.Center), s.Gap(8), s.NoShrink(true)).Children(func() {
					renderApprove := func() {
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
			ui.Row().Style(s.Width(s.Fill), s.PaddingTop(2), s.Align(s.Center), s.Gap(7)).Children(func() {
				statusDot(s.Palette.Accent)
				ui.Text("正在写入文件…").Style(s.FontSize(12.5), s.TextColor(s.Palette.TextMuted))
			})

		case protocol.ToolApprovalSucceeded:
			summary := strings.TrimSpace(ap.ResultSummary)
			if summary == "" {
				summary = "文件已更新"
			}
			ui.Row().Style(
				s.Width(s.Fill),
				s.PaddingTop(2),
				s.Align(s.Center),
				s.Justify(s.SpaceBetween),
				s.Gap(8),
			).Children(func() {
				ui.Text(summary).Style(
					s.Grow(1),
					s.MinWidth(0),
					s.FontSize(12.5),
					s.TextColor(emeraldBadgeTextColor()),
					s.LineHeight(1.45),
				)
				if revealPath != "" {
					lbl := revealActionLabel(sh)
					textLinkBtn(lbl, s.Palette.Accent, func() {
						triggerRevealAuthorizedFile(sh, revealPath)
					})
				}
			})

		case protocol.ToolApprovalFailed:
			errText := strings.TrimSpace(ap.ErrorMessage)
			if errText == "" {
				errText = "本地文件写入失败，请检查授权目录与文件权限"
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

// renderShellExecApprovalCard renders the V5.1 Phase 3 dedicated Shell Execution confirmation card:
//   - max-width: 480px
//   - 3-tier risk pill (普通只读命令 / 写文件命令 / 高危命令), red border & warning banner for high_risk
//   - Full unwrapped monospace command with ZERO truncation
//   - NEVER shows "本轮同类不再询问" checkbox
//   - Running state: max-height 140px live streaming tail + prominent red "立即停止" button
//   - Completed/Stopped/Failed state: exit code/duration summary + collapsible "查看输出 ⌄"
func renderShellExecApprovalCard(sh *ShellUI, ap protocol.ToolApprovalDTO, highlightedApprovalID *ui.Signal[string]) {
	desaturated := ap.Status == protocol.ToolApprovalCanceled || ap.Status == protocol.ToolApprovalExpired
	riskTier := strings.ToLower(approvalMetaString(ap.UIMeta, "shell_risk_tier"))
	if riskTier == "" {
		riskTier = "high_risk"
	}
	isHighRisk := riskTier == "high_risk"

	command := approvalMetaString(ap.UIMeta, "command")
	if command == "" {
		command = findApprovalFieldValue(ap.HumanFields, "执行命令")
	}
	cwd := approvalMetaString(ap.UIMeta, "cwd")
	if cwd == "" {
		cwd = findApprovalFieldValue(ap.HumanFields, "工作目录")
	}
	if cwd == "" {
		cwd = "默认授权目录"
	}
	outputPreview := approvalMetaString(ap.UIMeta, "output_preview")
	outputTruncated := approvalMetaBool(ap.UIMeta, "output_truncated")
	exitCode, hasExitCode := approvalMetaIntPtr(ap.UIMeta, "exit_code")
	durationMs := approvalMetaInt(ap.UIMeta, "duration_ms")

	outputExpanded := ui.NewSignal(false)

	borderCol := s.LightDark(s.RGBA(0, 0, 0, 0.075), s.RGBA(255, 255, 255, 0.095))
	if isHighRisk && (ap.Status == protocol.ToolApprovalPending || ap.Status == protocol.ToolApprovalExecuting) {
		borderCol = highRiskShellBorderColor()
	}

	card := ui.Column().Label("本机命令执行确认卡片").Style(
		s.Width(s.Fill),
		s.MaxWidth(480),
		s.Radius(12),
		s.Background(insetGroupBgColor()),
		elevation1Shadow(),
		s.Dynamic(func() s.Attr {
			if highlightedApprovalID != nil && highlightedApprovalID.Get() == ap.ID {
				return s.Of(s.BorderWidth(2), s.BorderColor(s.Palette.Accent))
			}
			return s.Of(s.BorderWidth(0.5), s.BorderColor(borderCol))
		}),
		s.Padding(14, 16),
		s.Gap(10),
		ui.Animate(&ui.Transition{Opacity: true, Colors: true, Animation: animHover150}),
	)
	if desaturated {
		card.Style(s.Opacity(0.76))
	}

	card.Children(func() {
		// 1. Header: terminal icon + title + 3-tier risk badge + status pill
		ui.Row().Style(
			s.Width(s.Fill),
			s.Align(s.Center),
			s.Justify(s.SpaceBetween),
			s.Gap(8),
		).Children(func() {
			ui.Row().Style(s.Grow(1), s.MinWidth(0), s.Align(s.Center), s.Gap(8)).Children(func() {
				iconBg := mutedBadgeBgColor()
				iconFg := mutedBadgeTextColor()
				if isHighRisk {
					iconBg = dangerSoftColor()
					iconFg = s.Palette.Danger
				} else if riskTier == "write" {
					iconBg = reauthBadgeBgColor()
					iconFg = reauthBadgeTextColor()
				}
				ui.Box().Style(
					s.Size(22),
					s.Radius(6),
					s.Background(iconBg),
					s.Align(s.Center),
					s.Justify(s.Center),
					s.NoShrink(true),
				).Children(func() {
					ui.Icon(sceneSymbolSVG("terminal")).Style(s.Size(13), s.TextColor(iconFg))
				})

				titleCol := s.Palette.Text
				if desaturated {
					titleCol = s.Palette.TextMuted
				}
				ui.Text("执行本机命令").Style(
					s.FontSize(13.5),
					s.FontWeight(s.Semibold),
					s.TextColor(titleCol),
					s.NoShrink(true),
				)

				switch riskTier {
				case "read":
					statusPill("普通只读命令", mutedBadgeTextColor(), mutedBadgeBgColor())
				case "write":
					statusPill("写文件命令", reauthBadgeTextColor(), reauthBadgeBgColor())
				default:
					statusPill("高危命令", s.Palette.Danger, dangerSoftColor())
				}
			})

			if ap.Status != protocol.ToolApprovalPending {
				renderApprovalStatusPill(ap.Status, false)
			}
		})

		// 2. Working directory row
		ui.Row().Style(s.Width(s.Fill), s.Align(s.Center), s.Gap(8)).Children(func() {
			ui.Text("工作目录").Style(
				s.FontSize(12),
				s.TextColor(s.Palette.TextMuted),
				s.NoShrink(true),
			)
			ui.Text(cwd).Style(
				s.Grow(1),
				s.MinWidth(0),
				s.Font("monospace"),
				s.FontSize(12),
				s.TextColor(s.Palette.Text),
				s.BreakAll(true),
			)
		})

		// 3. Full command block (ZERO truncation, wrapped monospace)
		if command != "" {
			cmdBorder := s.Transparent
			var cmdBorderW float32
			if isHighRisk && ap.Status == protocol.ToolApprovalPending {
				cmdBorder = highRiskShellBorderColor()
				cmdBorderW = 0.5
			}
			cmdCol := s.Palette.Text
			if desaturated {
				cmdCol = s.Palette.TextMuted
			}
			ui.Box().
				Label("完整待执行命令").
				Style(
					s.Width(s.Fill),
					s.Radius(8),
					s.Background(subtleFillColor()),
					s.BorderWidth(cmdBorderW),
					s.BorderColor(cmdBorder),
					s.Padding(10, 12),
				).
				Children(func() {
					ui.Text(command).Selectable().Style(
						s.Font("monospace"),
						s.FontSize(12),
						s.LineHeight(1.55),
						s.TextColor(cmdCol),
						s.BreakAll(true),
					)
				})
		}

		// 4. High-risk warning banner
		if isHighRisk && (ap.Status == protocol.ToolApprovalPending || ap.Status == protocol.ToolApprovalExecuting) {
			ui.Row().Style(
				s.Width(s.Fill),
				s.Radius(8),
				s.Background(dangerSoftColor()),
				s.Padding(8, 10),
				s.Align(s.Center),
				s.Gap(6),
			).Children(func() {
				ui.Icon(svgAlert).Style(s.Size(14), s.TextColor(s.Palette.Danger), s.NoShrink(true))
				ui.Text("包含删除或系统级高危操作，执行后可能无法撤销，请仔细核对").Style(
					s.Grow(1),
					s.MinWidth(0),
					s.FontSize(12),
					s.TextColor(s.Palette.Danger),
					s.LineHeight(1.45),
				)
			})
		}

		// 5. State-specific interactive footer & live/final output view
		switch ap.Status {
		case protocol.ToolApprovalPending:
			// Hard Red Line #2: shell_exec NEVER renders "本轮同类不再询问".
			actionDisabled := func() bool {
				return sh.App.OfflineMode.Get() || sh.App.ApprovalBusyIDs.Get()[ap.ID]
			}
			onApprove, onCancel := makeApprovalHandlers(sh, ap, false, nil)

			ui.Row().Style(
				s.Width(s.Fill),
				s.PaddingTop(4),
				s.Align(s.Center),
				s.Justify(s.SpaceBetween),
				s.Gap(8),
			).Children(func() {
				if isHighRisk {
					ui.Text("高危命令请直接点击「确认执行」按钮").Style(
						s.Grow(1),
						s.MinWidth(0),
						s.FontSize(11.5),
						s.TextColor(s.Palette.Danger),
					)
				} else {
					ui.Text("等待确认").Style(s.FontSize(11.5), s.TextColor(textTertiaryColor()))
				}

				ui.Row().Style(s.Align(s.Center), s.Gap(8), s.NoShrink(true)).Children(func() {
					renderApprove := func() {
						if isHighRisk {
							dangerSolidBtn(sh, "确认执行", actionDisabled, onApprove)
							return
						}
						primaryActionBtn(sh, "允许执行", actionDisabled, onApprove)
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
			// P1-9: Slice ApprovalProgress strictly to this card's ID so sibling cards suffer 0 rebuilds.
			progressMemo := ui.NewMemo(func() protocol.ApprovalProgressEventData {
				if sh != nil && sh.App != nil && sh.App.ApprovalProgress != nil {
					return sh.App.ApprovalProgress.Get()[ap.ID]
				}
				return protocol.ApprovalProgressEventData{}
			})

			// P0-5: Live streaming tail ScrollView with FollowEnd() + ANSI strip + red stderr tint (max-height: 140px)
			ui.ScrollView().
				FollowEnd().
				Label("命令实时输出").
				Style(
					s.Width(s.Fill),
					s.MaxHeight(140),
					s.Radius(8),
					s.Background(subtleFillColor()),
					s.Padding(8, 10),
				).
				Children(func() {
					ui.Dynamic(func() {
						snap := progressMemo.Get()
						if onApprovalProgressDynamicRenderHook != nil {
							onApprovalProgressDynamicRenderHook(ap.ID)
						}
						tail := clienttools.StripANSI(snap.OutputTail)
						if strings.TrimSpace(tail) == "" {
							ui.Text("等待命令输出…").Style(
								s.Font("monospace"),
								s.FontSize(11.5),
								s.LineHeight(1.45),
								s.TextColor(s.Palette.TextMuted),
							)
							return
						}
						renderShellTerminalOutput(tail)
					})
				})

			stopDisabled := func() bool {
				return sh.App.OfflineMode.Get() || (sh.App.ApprovalStopBusyIDs != nil && sh.App.ApprovalStopBusyIDs.Get()[ap.ID])
			}
			onStop := func() {
				snap := ap
				startUID := ""
				if sh != nil && sh.App != nil {
					if u := sh.App.CurrentUser.Peek(); u != nil {
						startUID = u.ID
					}
				}
				go func() {
					if sh == nil || sh.App == nil {
						return
					}
					_, err := sh.App.StopToolApproval(context.Background(), snap)
					if err != nil && sh.App.OnToast != nil {
						sh.App.RunOnUI(func() {
							curUID := ""
							if u := sh.App.CurrentUser.Peek(); u != nil {
								curUID = u.ID
							}
							if curUID != startUID {
								return
							}
							sh.App.OnToast("停止命令提示", formatAdminAPIError(err), "warning")
						})
					}
				}()
			}

			ui.Row().Style(
				s.Width(s.Fill),
				s.PaddingTop(2),
				s.Align(s.Center),
				s.Justify(s.SpaceBetween),
				s.Gap(8),
			).Children(func() {
				ui.Row().Style(s.Align(s.Center), s.Gap(7)).Children(func() {
					statusDot(s.Palette.Accent)
					ui.Text(func() string {
						if snap := progressMemo.Get(); snap.ElapsedMs > 0 {
							return fmt.Sprintf("正在执行命令… %.1fs", float64(snap.ElapsedMs)/1000.0)
						}
						return "正在执行命令…"
					}).Style(s.FontSize(12.5), s.TextColor(s.Palette.TextMuted), tnumAttr())
				})

				dangerSolidBtn(sh, "立即停止", stopDisabled, onStop)
			})

		case protocol.ToolApprovalSucceeded, protocol.ToolApprovalStopped, protocol.ToolApprovalFailed:
			summaryText := strings.TrimSpace(ap.ResultSummary)
			summaryCol := emeraldBadgeTextColor()
			switch ap.Status {
			case protocol.ToolApprovalStopped:
				if summaryText == "" {
					summaryText = "已手动停止"
				}
				summaryCol = reauthBadgeTextColor()
			case protocol.ToolApprovalFailed:
				if strings.TrimSpace(ap.ErrorMessage) != "" {
					summaryText = strings.TrimSpace(ap.ErrorMessage)
				} else if summaryText == "" {
					summaryText = "本机命令执行失败"
				}
				summaryCol = s.Palette.Danger
			default:
				if summaryText == "" {
					if hasExitCode && durationMs > 0 {
						summaryText = fmt.Sprintf("命令执行成功（退出码 %d，耗时 %dms）", *exitCode, durationMs)
					} else if hasExitCode {
						summaryText = fmt.Sprintf("命令执行成功（退出码 %d）", *exitCode)
					} else {
						summaryText = "命令执行完成"
					}
				}
			}

			ui.Row().Style(
				s.Width(s.Fill),
				s.PaddingTop(2),
				s.Align(s.Center),
				s.Justify(s.SpaceBetween),
				s.Gap(8),
			).Children(func() {
				ui.Text(summaryText).Style(
					s.Grow(1),
					s.MinWidth(0),
					s.FontSize(12.5),
					s.TextColor(summaryCol),
					s.LineHeight(1.45),
					tnumAttr(),
				)

				if strings.TrimSpace(outputPreview) != "" {
					ui.ButtonBase().
						Label("查看输出").
						Style(
							s.Padding(2, 6),
							s.Radius(6),
							s.Hover(s.Background(insetRowHoverColor())),
							s.NoShrink(true),
						).
						OnClick(func() {
							outputExpanded.Set(!outputExpanded.Peek())
						}).
						Children(func() {
							ui.Text(func() string {
								if outputExpanded.Get() {
									return "收起输出 ⌃"
								}
								return "查看输出 ⌄"
							}).Style(
								s.FontSize(11.5),
								s.FontWeight(s.Medium),
								s.TextColor(s.Palette.TextMuted),
							)
						})
				}
			})

			if strings.TrimSpace(outputPreview) != "" {
				ui.Show(outputExpanded, func() {
					ui.Column().Style(
						s.Width(s.Fill),
						s.Radius(8),
						s.Background(subtleFillColor()),
						s.Padding(8, 10),
						s.Gap(4),
					).Children(func() {
						ui.ScrollView().Style(s.Width(s.Fill), s.MaxHeight(220)).Children(func() {
							renderShellTerminalOutput(outputPreview)
						})
						if outputTruncated {
							ui.Text("输出较长，已保留首尾关键内容").Style(
								s.FontSize(11),
								s.TextColor(textTertiaryColor()),
							)
						}
					})
				})
			}

		case protocol.ToolApprovalCanceled:
			if strings.EqualFold(strings.TrimSpace(ap.CancelReason), "superseded_by_verbal_edit") {
				ui.Row().Style(s.Width(s.Fill), s.PaddingTop(2), s.Align(s.Center), s.Gap(6)).Children(func() {
					ui.Text("已取消 · 已按新要求重新发起").Style(s.FontSize(12), s.TextColor(s.Palette.TextMuted), s.LineHeight(1.45))
				})
			}
		}
	})
}

func resolveApprovalOAuthIconInfo(sh *ShellUI, ap protocol.ToolApprovalDTO) (isOAuth bool, appID, appName, iconURL string) {
	src := strings.TrimSpace(ap.SourceKey)
	appID = approvalMetaString(ap.UIMeta, "connector_app_id")
	if appID == "" && strings.HasPrefix(src, "oauth:") {
		appID = strings.TrimSpace(strings.TrimPrefix(src, "oauth:"))
	}
	iconURL = strings.TrimSpace(ap.ConnectorIconURL)
	if iconURL == "" {
		iconURL = approvalMetaString(ap.UIMeta, "connector_icon_url")
	}
	appName = approvalMetaString(ap.UIMeta, "connector_name")
	if appName == "" {
		appName = strings.TrimSpace(ap.ServiceLabel)
	}
	if strings.HasPrefix(src, "oauth:") || appID != "" || iconURL != "" {
		isOAuth = true
	}
	if !isOAuth || sh == nil || sh.App == nil {
		return isOAuth, appID, appName, iconURL
	}
	if iconURL == "" || appName == "" || appID == "" {
		ov := sh.App.ConnectionsOverview.Peek()
		if ov == nil {
			ov = sh.App.CachedConnectionsOverview()
		}
		if ov != nil {
			for _, item := range ov.OAuthConnectors {
				if (appID != "" && item.AppID == appID) || (src != "" && (item.SourceKey == src || protocol.OAuthAppSourceKey(item.AppID) == src)) {
					if appID == "" {
						appID = item.AppID
					}
					if appName == "" {
						appName = item.Name
					}
					if iconURL == "" {
						iconURL = strings.TrimSpace(item.IconURL)
					}
					break
				}
			}
		}
	}
	if (iconURL == "" || appName == "") && ap.BotID != "" {
		botConns := sh.App.BotState(ap.BotID).Connectors.Peek()
		if len(botConns) == 0 {
			botConns = sh.App.CachedBotConnectors(ap.BotID)
		}
		for _, item := range botConns {
			itemAppID := strings.TrimPrefix(strings.TrimSpace(item.SourceKey), "oauth:")
			if (appID != "" && itemAppID == appID && strings.HasPrefix(item.SourceKey, "oauth:")) || (src != "" && item.SourceKey == src) {
				if appID == "" && strings.HasPrefix(item.SourceKey, "oauth:") {
					appID = itemAppID
				}
				if appName == "" {
					appName = item.DisplayName
				}
				if iconURL == "" {
					iconURL = strings.TrimSpace(item.IconURL)
				}
				break
			}
		}
	}
	return isOAuth, appID, appName, iconURL
}

func resolveApprovalConnectorIconColor(sh *ShellUI, ap protocol.ToolApprovalDTO) (string, string) {
	icon := strings.TrimSpace(ap.Icon)
	color := strings.TrimSpace(ap.Color)
	if icon == "" {
		icon = approvalMetaString(ap.UIMeta, "connector_icon")
	}
	if icon == "" {
		icon = approvalMetaString(ap.UIMeta, "icon")
	}
	if color == "" {
		color = approvalMetaString(ap.UIMeta, "connector_color")
	}
	if color == "" {
		color = approvalMetaString(ap.UIMeta, "color")
	}
	if icon != "" {
		return icon, color
	}
	src := strings.TrimSpace(ap.SourceKey)
	if !strings.HasPrefix(src, "oauth:") || sh == nil || sh.App == nil {
		return "", ""
	}
	ov := sh.App.ConnectionsOverview.Peek()
	if ov == nil {
		ov = sh.App.CachedConnectionsOverview()
	}
	if ov != nil {
		for _, item := range ov.OAuthConnectors {
			if item.SourceKey == src || protocol.OAuthAppSourceKey(item.AppID) == src {
				return item.Icon, item.Color
			}
		}
	}
	if ap.BotID != "" {
		botConns := sh.App.BotState(ap.BotID).Connectors.Peek()
		if len(botConns) == 0 {
			botConns = sh.App.CachedBotConnectors(ap.BotID)
		}
		for _, item := range botConns {
			if item.SourceKey == src {
				return item.Icon, item.Color
			}
		}
	}
	return "", ""
}

func renderGenericToolApprovalCard(sh *ShellUI, ap protocol.ToolApprovalDTO, highlightedApprovalID *ui.Signal[string]) {
	desaturated := ap.Status == protocol.ToolApprovalCanceled || ap.Status == protocol.ToolApprovalExpired || ap.Status == protocol.ToolApprovalStopped
	isDestructive := ap.RiskLevel == protocol.ToolApprovalRiskDestructive

	borderCol := hairlineDefaultColor()
	if ap.Status == protocol.ToolApprovalPending && isDestructive {
		borderCol = s.LightDark(s.RGBA(229, 57, 69, 0.28), s.RGBA(248, 113, 113, 0.30))
	}

	rememberForTurn := ui.NewSignal(false)

	card := ui.Column().Label("写操作确认卡片").Style(
		s.Width(s.Fill),
		s.MaxWidth(440),
		s.Radius(12),
		s.Background(insetGroupBgColor()),
		elevation1Shadow(),
		s.Dynamic(func() s.Attr {
			if highlightedApprovalID != nil && highlightedApprovalID.Get() == ap.ID {
				return s.Of(s.BorderWidth(2), s.BorderColor(s.Palette.Accent))
			}
			return s.Of(s.BorderWidth(0.5), s.BorderColor(borderCol))
		}),
		s.Padding(14, 16),
		s.Gap(10),
		ui.Animate(&ui.Transition{Opacity: true, Colors: true, Animation: animHover150}),
	)
	if desaturated {
		card.Style(s.Opacity(0.76))
	}

	card.Children(func() {
		// 1. Header: 18px dynamic service icon + natural title + status/risk pill
		ui.Row().Style(
			s.Width(s.Fill),
			s.Align(s.Center),
			s.Justify(s.SpaceBetween),
			s.Gap(8),
		).Children(func() {
			ui.Row().Style(s.Grow(1), s.MinWidth(0), s.Align(s.Center), s.Gap(8)).Children(func() {
				if isOAuth, appID, appName, iconURL := resolveApprovalOAuthIconInfo(sh, ap); isOAuth {
					renderConnectorAppIcon(sh, appID, appName, iconURL, 18, 5)
				} else {
					connIcon, connColor := resolveApprovalConnectorIconColor(sh, ap)
					renderConnectorServiceIcon(connIcon, connColor, 18)
				}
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

			renderApprovalStatusPill(ap.Status, isDestructive)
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
							s.MinWidth(68),
							s.MaxWidth(96),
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

		// 3. Footer: 7-state interactive / result area
		switch ap.Status {
		case protocol.ToolApprovalPending:
			canRemember := ap.AllowRememberForTurn && !isDestructive && ap.Source != protocol.ToolApprovalSourceScheduled && ap.ToolName != "shell_exec"
			actionDisabled := func() bool {
				return sh.App.OfflineMode.Get() || sh.App.ApprovalBusyIDs.Get()[ap.ID]
			}
			onApprove, onCancel := makeApprovalHandlers(sh, ap, canRemember, rememberForTurn)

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
			// P1-9: Slice ApprovalProgress strictly to this card's ID so sibling cards suffer 0 rebuilds.
			progressMemo := ui.NewMemo(func() protocol.ApprovalProgressEventData {
				if sh != nil && sh.App != nil && sh.App.ApprovalProgress != nil {
					return sh.App.ApprovalProgress.Get()[ap.ID]
				}
				return protocol.ApprovalProgressEventData{}
			})
			ui.Dynamic(func() {
				prog := progressMemo.Get()
				if onApprovalProgressDynamicRenderHook != nil {
					onApprovalProgressDynamicRenderHook(ap.ID)
				}
				statusText := strings.TrimSpace(prog.Message)
				if statusText == "" {
					statusText = "正在执行…"
				}
				outputTail := strings.TrimSpace(clienttools.StripANSI(prog.OutputTail))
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
							s.Background(subtleFillColor()),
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
