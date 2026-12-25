package main

import (
	"fmt"
	"strings"

	s "github.com/egoist/mygo/style"
	"github.com/egoist/mygo/ui"

	"github.com/eloxt/fairy/shared/protocol"
)

// renderTodoProgressCard renders the todo_write progress strip anchored at the top of an assistant turn.
// While incomplete, it shows live step progress and a 3px emerald bar; once all steps are completed,
// it auto-collapses into a compact clickable pill ("已完成全部 N 个步骤 ⌄") that expands for review.
func renderTodoProgressCard(_ *ShellUI, todoItemsMemo *ui.Memo[[]protocol.TodoItemDTO]) {
	expandedWhenDone := ui.NewSignal(false)

	ui.Dynamic(func() {
		items := todoItemsMemo.Get()
		if len(items) == 0 {
			return
		}
		doneCount := 0
		for _, it := range items {
			if it.Status == protocol.TodoStatusCompleted {
				doneCount++
			}
		}
		allDone := doneCount == len(items)

		// Auto-collapsed compact summary pill once all steps complete
		if allDone && !expandedWhenDone.Get() {
			ui.ButtonBase().
				Label("展开已完成任务步骤").
				Style(
					s.Width(s.Fill),
					s.MaxWidth(520),
					s.Radius(12),
					s.Background(insetGroupBgColor()),
					s.BorderWidth(1),
					s.BorderColor(insetGroupBorderColor()),
					s.Hover(s.Background(insetRowHoverColor())),
					s.Padding(8, 12),
					s.Align(s.Center),
					s.Justify(s.SpaceBetween),
					s.Gap(8),
					ui.Animate(&ui.Transition{Opacity: true, Colors: true, Animation: animHover150}),
				).
				OnClick(func() {
					expandedWhenDone.Set(true)
				}).
				Children(func() {
					ui.Row().Style(s.Align(s.Center), s.Gap(7)).Children(func() {
						ui.Icon(svgCheck).Style(
							s.Size(13),
							s.TextColor(emeraldBadgeTextColor()),
							s.NoShrink(true),
						)
						ui.Text(fmt.Sprintf("已完成全部 %d 个步骤 ⌄", len(items))).Style(
							s.FontSize(12.5),
							s.FontWeight(s.Medium),
							s.TextColor(s.Palette.TextMuted),
							tnumAttr(),
						)
					})
				})
			return
		}

		// Expanded / Active progress card
		pct := float32(doneCount) / float32(len(items)) * 100
		ui.Column().
			Label("任务进度清单").
			Style(
				s.Width(s.Fill),
				s.MaxWidth(520),
				s.Radius(12),
				s.Background(insetGroupBgColor()),
				s.BorderWidth(1),
				s.BorderColor(insetGroupBorderColor()),
				s.Padding(11, 14),
				s.Gap(8),
				ui.Animate(&ui.Transition{Opacity: true, Animation: animHover150}),
			).
			Children(func() {
				// Top header: title + fraction (+ collapse link when completed)
				ui.Row().Style(s.Width(s.Fill), s.Align(s.Center), s.Justify(s.SpaceBetween), s.Gap(8)).Children(func() {
					ui.Text("任务进度").Style(
						s.FontSize(12.5),
						s.FontWeight(s.Semibold),
						s.TextColor(s.Palette.Text),
					)
					ui.Row().Style(s.Align(s.Center), s.Gap(8)).Children(func() {
						ui.Text(fmt.Sprintf("%d / %d", doneCount, len(items))).Style(
							s.FontSize(12),
							s.FontWeight(s.Medium),
							s.TextColor(s.Palette.TextMuted),
							tnumAttr(),
						)
						if allDone {
							textLinkBtn("收起 ⌃", s.Palette.TextMuted, func() {
								expandedWhenDone.Set(false)
							})
						}
					})
				})

				// 3px rounded emerald progress bar
				ui.Box().Style(
					s.Width(s.Fill),
					s.Height(3),
					s.Radius(999),
					s.Background(insetDividerColor()),
					s.Overflow(s.Clip),
				).Children(func() {
					ui.Box().Style(
						s.Width(s.Percent(pct)),
						s.Height(s.Fill),
						s.Radius(999),
						s.Background(s.Palette.Accent),
					)
				})

				// Steps list
				ui.Column().Style(s.Width(s.Fill), s.Gap(5)).Children(func() {
					for _, item := range items {
						it := item
						ui.Row().Style(s.Width(s.Fill), s.Align(s.Start), s.Gap(8)).Children(func() {
							switch it.Status {
							case protocol.TodoStatusCompleted:
								ui.Icon(svgCheck).Style(
									s.Size(12.5),
									s.MarginTop(2.5),
									s.TextColor(emeraldBadgeTextColor()),
									s.NoShrink(true),
								)
								ui.Text(it.Title).Style(
									s.Grow(1),
									s.MinWidth(0),
									s.FontSize(12.5),
									s.TextColor(s.Palette.TextMuted),
									s.LineHeight(1.4),
								)
							case protocol.TodoStatusInProgress:
								ui.Box().Style(
									s.Size(7),
									s.Radius(999),
									s.MarginTop(5.5),
									s.MarginLeft(2.5),
									s.MarginRight(3),
									s.Background(s.Palette.Accent),
									s.NoShrink(true),
								)
								label := strings.TrimSpace(it.ActiveForm)
								if label == "" {
									label = it.Title
								}
								ui.Text(label).Style(
									s.Grow(1),
									s.MinWidth(0),
									s.FontSize(12.5),
									s.FontWeight(s.Medium),
									s.TextColor(s.Palette.Text),
									s.LineHeight(1.4),
								)
							default:
								ui.Box().Style(
									s.Size(7),
									s.Radius(999),
									s.MarginTop(5.5),
									s.MarginLeft(2.5),
									s.MarginRight(3),
									s.BorderWidth(1.5),
									s.BorderColor(textTertiaryColor()),
									s.NoShrink(true),
								)
								ui.Text(it.Title).Style(
									s.Grow(1),
									s.MinWidth(0),
									s.FontSize(12.5),
									s.TextColor(s.Palette.TextMuted),
									s.LineHeight(1.4),
								)
							}
						})
					}
				})
			})
	})
}
