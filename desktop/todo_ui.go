package main

import (
	"strings"

	s "github.com/egoist/mygo/style"
	"github.com/egoist/mygo/ui"

	"github.com/eloxt/fairy/shared/protocol"
)

// renderTodoProgressCard renders the todo_write progress strip anchored at the top of an assistant turn (P2-3).
// Collapse state persists on ShellUI by msgID across list virtualization unmount/remount, supports
// manual collapse/expand even while running, auto-collapses once when all steps complete, wraps steps
// in a 220px ScrollView, and subtly tints the in_progress row.
func renderTodoProgressCard(sh *ShellUI, msgID string, todoItemsMemo *ui.Memo[[]protocol.TodoItemDTO]) {
	initialItems := todoItemsMemo.Peek()
	initialAllDone := len(initialItems) > 0
	for _, it := range initialItems {
		if it.Status != protocol.TodoStatusCompleted {
			initialAllDone = false
			break
		}
	}
	var collapsedSig *ui.Signal[bool]
	if sh != nil && msgID != "" {
		collapsedSig = sh.todoCollapsedSignal(msgID, initialAllDone)
	} else {
		collapsedSig = ui.NewSignal(initialAllDone)
	}

	allDoneMemo := ui.NewMemo(func() bool {
		items := todoItemsMemo.Get()
		if len(items) == 0 {
			return false
		}
		for _, it := range items {
			if it.Status != protocol.TodoStatusCompleted {
				return false
			}
		}
		return true
	})

	watchInit := false
	ui.Watch(allDoneMemo.Get, func(done, prev bool) {
		if !watchInit {
			watchInit = true
			return
		}
		if done && !prev {
			collapsedSig.Set(true)
		}
	})

	inProgressRowTint := s.LightDark(s.RGBA(0, 0, 0, 0.04), s.RGBA(255, 255, 255, 0.06))

	ui.Dynamic(func() {
		_ = activeUILang(sh)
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

		// Collapsed compact summary pill (both when all steps complete OR manually collapsed while running)
		if collapsedSig.Get() {
			pillLabel := trf(sh, "todo.progress_collapsed", doneCount, len(items))
			btnAccessLabel := tr(sh, "todo.expand_list")
			if allDone {
				pillLabel = trCount(sh, len(items), "todo.all_done_collapsed_one", "todo.all_done_collapsed", len(items))
				btnAccessLabel = tr(sh, "todo.expand_done")
			}
			ui.ButtonBase().
				Label(btnAccessLabel).
				Style(
					s.Width(s.Fill),
					s.MaxWidth(520),
					s.Radius(12),
					s.Background(insetGroupBgColor()),
					s.BorderWidth(0.5),
					s.BorderColor(hairlineDefaultColor()),
					elevation1Shadow(),
					s.Hover(s.Background(insetRowHoverColor())),
					s.Padding(8, 12),
					s.Align(s.Center),
					s.Justify(s.SpaceBetween),
					s.Gap(8),
					ui.Animate(&ui.Transition{Opacity: true, Colors: true, Animation: animHover150}),
				).
				OnClick(func() {
					collapsedSig.Set(false)
				}).
				Children(func() {
					ui.Row().Style(s.Align(s.Center), s.Gap(7)).Children(func() {
						if allDone {
							ui.Icon(svgCheck).Style(
								s.Size(13),
								s.TextColor(s.Palette.Success),
								s.NoShrink(true),
							)
						} else {
							statusDot(s.Palette.Accent)
						}
						ui.Text(pillLabel).Style(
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
			Label(tr(sh, "todo.list_a11y")).
			Style(
				s.Width(s.Fill),
				s.MaxWidth(520),
				s.Radius(12),
				s.Background(insetGroupBgColor()),
				s.BorderWidth(0.5),
				s.BorderColor(hairlineDefaultColor()),
				elevation1Shadow(),
				s.Padding(11, 14),
				s.Gap(8),
				ui.Animate(&ui.Transition{Opacity: true, Animation: animHover150}),
			).
			Children(func() {
				// Top header: title + fraction + manual collapse link (available both running and done)
				ui.Row().Style(s.Width(s.Fill), s.Align(s.Center), s.Justify(s.SpaceBetween), s.Gap(8)).Children(func() {
					ui.Text(tr(sh, "todo.title")).Style(
						s.FontSize(12.5),
						s.FontWeight(s.Semibold),
						s.TextColor(s.Palette.Text),
					)
					ui.Row().Style(s.Align(s.Center), s.Gap(8)).Children(func() {
						ui.Textf("%d / %d", doneCount, len(items)).Style(
							s.FontSize(12),
							s.FontWeight(s.Medium),
							s.TextColor(s.Palette.TextMuted),
							tnumAttr(),
						)
						textLinkBtn(tr(sh, "todo.collapse"), s.Palette.TextMuted, func() {
							collapsedSig.Set(true)
						})
					})
				})

				// 3px rounded monochrome progress bar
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

				// Steps list bounded to 220px ScrollView
				ui.ScrollView().Style(s.Width(s.Fill), s.MaxHeight(220)).Children(func() {
					ui.Column().Style(s.Width(s.Fill), s.Gap(4)).Children(func() {
						for _, item := range items {
							it := item
							row := ui.Row().Style(
								s.Width(s.Fill),
								s.Align(s.Start),
								s.Gap(8),
								s.Radius(7),
								s.Padding(3, 6),
							)
							if it.Status == protocol.TodoStatusInProgress {
								row.Style(s.Background(inProgressRowTint))
							}
							row.Children(func() {
								switch it.Status {
								case protocol.TodoStatusCompleted:
									ui.Icon(svgCheck).Style(
										s.Size(12.5),
										s.MarginTop(2.5),
										s.TextColor(s.Palette.Success),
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
	})
}
