package main

import (
	"context"
	"fmt"
	"strings"

	s "github.com/egoist/mygo/style"
	"github.com/egoist/mygo/ui"

	"github.com/eloxt/fairy/shared/protocol"
)

// renderToolQuestionsList renders structured ask_user_question cards attached to an assistant message
// (shared by Main Window and Standalone Single-Bot Window).
func renderToolQuestionsList(sh *ShellUI, bot protocol.BotDTO, questionsMemo *ui.Memo[[]protocol.ToolQuestionDTO]) {
	ui.Dynamic(func() {
		items := questionsMemo.Get()
		if len(items) == 0 {
			return
		}
		ui.Column().Style(s.Width(s.Fill), s.MaxWidth(480), s.Gap(8)).Children(func() {
			for _, q := range items {
				renderToolQuestionCard(sh, bot, q)
			}
		})
	})
}

func renderToolQuestionCard(sh *ShellUI, _ protocol.BotDTO, q protocol.ToolQuestionDTO) {
	if q.Status != protocol.ToolQuestionPending {
		renderToolQuestionSummaryCard(q)
		return
	}
	if len(q.Questions) == 0 {
		return
	}

	// Per-question selection state: optionIDs + otherSelected + otherText signal
	type questionDraft struct {
		selectedIDs   *ui.Signal[map[string]bool]
		otherSelected *ui.Signal[bool]
		otherText     *ui.Signal[string]
	}
	drafts := make([]questionDraft, len(q.Questions))
	for i := range q.Questions {
		drafts[i] = questionDraft{
			selectedIDs:   ui.NewSignalFunc(map[string]bool{}, nil),
			otherSelected: ui.NewSignal(false),
			otherText:     ui.NewSignal(""),
		}
	}

	paginated := len(q.Questions) >= 3
	pageIdx := ui.NewSignal(0)

	hasAnyAnswer := ui.NewMemo(func() bool {
		for _, d := range drafts {
			if len(d.selectedIDs.Get()) > 0 {
				return true
			}
			if d.otherSelected.Get() && strings.TrimSpace(d.otherText.Get()) != "" {
				return true
			}
		}
		return false
	})

	submitDisabled := func() bool {
		if sh.App.OfflineMode.Get() || sh.App.QuestionBusyIDs.Get()[q.ID] {
			return true
		}
		return !hasAnyAnswer.Get()
	}

	onSubmit := func() {
		if submitDisabled() {
			return
		}
		answers := make([]protocol.ToolQuestionAnswerDTO, 0, len(q.Questions))
		for qi, item := range q.Questions {
			d := drafts[qi]
			selMap := d.selectedIDs.Peek()
			var ids []string
			for _, opt := range item.Options {
				if selMap[opt.ID] {
					ids = append(ids, opt.ID)
				}
			}
			other := ""
			if d.otherSelected.Peek() {
				other = strings.TrimSpace(d.otherText.Peek())
			}
			if len(ids) == 0 && other == "" {
				continue
			}
			answers = append(answers, protocol.ToolQuestionAnswerDTO{
				QuestionID:        item.ID,
				SelectedOptionIDs: ids,
				OtherText:         other,
			})
		}
		if len(answers) == 0 {
			return
		}
		snap := q
		go func() {
			_, err := sh.App.AnswerToolQuestion(context.Background(), snap, answers)
			if err != nil && sh.App.OnToast != nil {
				sh.App.RunOnUI(func() {
					sh.App.OnToast("提交回答失败", formatAdminAPIError(err), "warning")
				})
			}
		}()
	}

	renderQuestionItem := func(qi int, item protocol.ToolQuestionItemDTO) {
		d := drafts[qi]
		modeLabel := "单选"
		if item.MultiSelect {
			modeLabel = "可多选"
		}

		ui.Column().Style(s.Width(s.Fill), s.Gap(8)).Children(func() {
			// Prompt header
			ui.Row().Style(s.Width(s.Fill), s.Align(s.Start), s.Justify(s.SpaceBetween), s.Gap(8)).Children(func() {
				ui.Text(item.Prompt).Style(
					s.Grow(1),
					s.MinWidth(0),
					s.FontSize(13.5),
					s.FontWeight(s.Semibold),
					s.TextColor(s.Palette.Text),
					s.LineHeight(1.45),
				)
				statusPill(modeLabel, mutedBadgeTextColor(), mutedBadgeBgColor())
			})

			// Option rows
			ui.Column().Style(s.Width(s.Fill), s.Gap(6)).Children(func() {
				for _, opt := range item.Options {
					o := opt
					ui.ButtonBase().
						Label(o.Label).
						Style(
							s.Width(s.Fill),
							s.Radius(10),
							s.Padding(10, 12),
							s.Align(s.Start),
							s.Gap(10),
							s.Dynamic(func() s.Attr {
								if d.selectedIDs.Get()[o.ID] {
									return s.Of(
										s.Background(s.LightDark(s.RGBA(22, 154, 86, 0.05), s.RGBA(52, 211, 153, 0.09))),
										s.BorderWidth(1.5),
										s.BorderColor(s.Palette.Accent),
									)
								}
								return s.Of(
									s.Background(canvasSurfaceColor()),
									s.BorderWidth(1),
									s.BorderColor(insetGroupBorderColor()),
								)
							}),
							s.Hover(s.BorderColor(s.Palette.Accent)),
						).
						OnClick(func() {
							cur := d.selectedIDs.Peek()
							if item.MultiSelect {
								next := make(map[string]bool, len(cur)+1)
								for k, v := range cur {
									next[k] = v
								}
								if next[o.ID] {
									delete(next, o.ID)
								} else {
									next[o.ID] = true
								}
								d.selectedIDs.Set(next)
							} else {
								d.selectedIDs.Set(map[string]bool{o.ID: true})
								d.otherSelected.Set(false)
							}
						}).
						Children(func() {
							renderQuestionOptionIndicator(item.MultiSelect, func() bool {
								return d.selectedIDs.Get()[o.ID]
							})
							ui.Column().Style(s.Grow(1), s.MinWidth(0), s.Gap(2)).Children(func() {
								ui.Row().Style(s.Align(s.Center), s.Wrap(true), s.Gap(6)).Children(func() {
									ui.Text(o.Label).Style(
										s.FontSize(13),
										s.FontWeight(s.Medium),
										s.TextColor(s.Palette.Text),
									)
									if o.Recommended {
										statusPill("推荐", emeraldBadgeTextColor(), emeraldBadgeBgColor())
									}
								})
								if desc := strings.TrimSpace(o.Description); desc != "" {
									ui.Text(desc).Style(
										s.FontSize(11.5),
										s.TextColor(s.Palette.TextMuted),
										s.LineHeight(1.4),
									)
								}
							})
						})
				}

				// Always-present "其他（自定义输入）" option
				ui.Column().Style(
					s.Width(s.Fill),
					s.Radius(10),
					s.Padding(10, 12),
					s.Gap(8),
					s.Dynamic(func() s.Attr {
						if d.otherSelected.Get() {
							return s.Of(
								s.Background(s.LightDark(s.RGBA(22, 154, 86, 0.05), s.RGBA(52, 211, 153, 0.09))),
								s.BorderWidth(1.5),
								s.BorderColor(s.Palette.Accent),
							)
						}
						return s.Of(
							s.Background(canvasSurfaceColor()),
							s.BorderWidth(1),
							s.BorderColor(insetGroupBorderColor()),
						)
					}),
				).Children(func() {
					ui.ButtonBase().
						Label("其他（自定义输入）").
						Style(s.Width(s.Fill), s.Align(s.Center), s.Gap(10)).
						OnClick(func() {
							if item.MultiSelect {
								d.otherSelected.Set(!d.otherSelected.Peek())
							} else {
								d.selectedIDs.Set(map[string]bool{})
								d.otherSelected.Set(true)
							}
						}).
						Children(func() {
							renderQuestionOptionIndicator(item.MultiSelect, d.otherSelected.Get)
							ui.Text("其他（自定义输入）").Style(
								s.FontSize(13),
								s.FontWeight(s.Medium),
								s.TextColor(s.Palette.Text),
							)
						})

					ui.Show(d.otherSelected, func() {
						inp := ui.TextInput(d.otherText).
							Placeholder("输入你的补充说明…").
							OnSubmit(onSubmit)
						inp.Label("其他自定义输入").Style(s.Width(s.Fill))
					})
				})
			})
		})
	}

	ui.Column().
		Label("结构化提问卡片").
		Style(
			s.Width(s.Fill),
			s.MaxWidth(480),
			s.Radius(14),
			s.Background(insetGroupBgColor()),
			s.BorderWidth(1),
			s.BorderColor(insetGroupBorderColor()),
			s.Padding(16),
			s.Gap(12),
		).
		Children(func() {
			if paginated {
				// Step indicator for 3-4 questions
				ui.Row().Style(s.Width(s.Fill), s.Align(s.Center), s.Justify(s.SpaceBetween), s.Gap(8)).Children(func() {
					ui.Text(func() string {
						return fmt.Sprintf("问题 %d / %d", pageIdx.Get()+1, len(q.Questions))
					}).Style(
						s.FontSize(11.5),
						s.FontWeight(s.Semibold),
						s.TextColor(s.Palette.TextMuted),
						tnumAttr(),
					)
					ui.Row().Style(s.Align(s.Center), s.Gap(8)).Children(func() {
						prevBtn := textLinkBtn("上一题", s.Palette.TextMuted, func() {
							if cur := pageIdx.Peek(); cur > 0 {
								pageIdx.Set(cur - 1)
							}
						})
						prevBtn.Disabled(func() bool { return pageIdx.Get() <= 0 })

						nextBtn := textLinkBtn("下一题", s.Palette.Accent, func() {
							if cur := pageIdx.Peek(); cur < len(q.Questions)-1 {
								pageIdx.Set(cur + 1)
							}
						})
						nextBtn.Disabled(func() bool { return pageIdx.Get() >= len(q.Questions)-1 })
					})
				})

				ui.Dynamic(func() {
					idx := pageIdx.Get()
					if idx < 0 || idx >= len(q.Questions) {
						return
					}
					renderQuestionItem(idx, q.Questions[idx])
				})
			} else {
				ui.Column().Style(s.Width(s.Fill), s.Gap(14)).Children(func() {
					for qi, item := range q.Questions {
						renderQuestionItem(qi, item)
					}
				})
			}

			// Footer: left free-reply hint + right primary submit button
			ui.Row().Style(
				s.Width(s.Fill),
				s.PaddingTop(4),
				s.Align(s.Center),
				s.Justify(s.SpaceBetween),
				s.Gap(10),
			).Children(func() {
				ui.Text("也可直接在下方输入框回复").Style(
					s.FontSize(11.5),
					s.TextColor(textTertiaryColor()),
				)
				primaryActionBtn(sh, "提交回答", submitDisabled, onSubmit)
			})
		})
}

func renderQuestionOptionIndicator(multi bool, isSelected func() bool) {
	radius := float32(999)
	if multi {
		radius = 4
	}
	ui.Box().Style(
		s.Size(16),
		s.Radius(radius),
		s.MarginTop(1.5),
		s.Align(s.Center),
		s.Justify(s.Center),
		s.NoShrink(true),
		s.Dynamic(func() s.Attr {
			if isSelected() {
				return s.Of(s.Background(s.Palette.Accent), s.BorderWidth(0))
			}
			return s.Of(s.Background(s.Transparent), s.BorderWidth(1.5), s.BorderColor(s.Palette.BorderStrong))
		}),
	).Children(func() {
		ui.Show(isSelected, func() {
			if multi {
				ui.Icon(svgCheck).Style(s.Size(10.5), s.TextColor(s.Hex("#FFFFFF")))
			} else {
				ui.Box().Style(s.Size(6), s.Radius(999), s.Background(s.Hex("#FFFFFF")))
			}
		})
	})
}

func renderToolQuestionSummaryCard(q protocol.ToolQuestionDTO) {
	pillLabel := "已回答"
	pillFg := emeraldBadgeTextColor()
	pillBg := emeraldBadgeBgColor()
	desaturated := false
	switch q.Status {
	case protocol.ToolQuestionAnsweredByMessage:
		pillLabel = "已通过对话回复"
	case protocol.ToolQuestionCanceled:
		pillLabel = "已取消"
		pillFg = mutedBadgeTextColor()
		pillBg = mutedBadgeBgColor()
		desaturated = true
	case protocol.ToolQuestionExpired:
		pillLabel = "已过期"
		pillFg = reauthBadgeTextColor()
		pillBg = reauthBadgeBgColor()
		desaturated = true
	}

	ansByQ := make(map[string]protocol.ToolQuestionAnswerDTO, len(q.Answers))
	for _, a := range q.Answers {
		ansByQ[a.QuestionID] = a
	}

	card := ui.Column().
		Label("提问已收敛摘要卡片").
		Style(
			s.Width(s.Fill),
			s.MaxWidth(480),
			s.Radius(14),
			s.Background(insetGroupBgColor()),
			s.BorderWidth(1),
			s.BorderColor(insetGroupBorderColor()),
			s.Padding(12, 14),
			s.Gap(6),
		)
	if desaturated {
		card.Style(s.Opacity(0.76))
	}

	card.Children(func() {
		ui.Row().Style(s.Width(s.Fill), s.Align(s.Center), s.Justify(s.SpaceBetween), s.Gap(8)).Children(func() {
			title := "已确认补充信息"
			if len(q.Questions) == 1 && strings.TrimSpace(q.Questions[0].Prompt) != "" {
				title = q.Questions[0].Prompt
			}
			ui.Text(title).Style(
				s.Grow(1),
				s.MinWidth(0),
				s.FontSize(13),
				s.FontWeight(s.Semibold),
				s.TextColor(s.Palette.Text),
				s.SingleLine(true),
			)
			statusPill(pillLabel, pillFg, pillBg)
		})

		if q.Status == protocol.ToolQuestionAnswered && len(q.Questions) > 0 {
			ui.Column().Style(s.Width(s.Fill), s.Gap(4)).Children(func() {
				for _, item := range q.Questions {
					a, ok := ansByQ[item.ID]
					if !ok {
						continue
					}
					labelByID := make(map[string]string, len(item.Options))
					for _, opt := range item.Options {
						labelByID[opt.ID] = opt.Label
					}
					var chosen []string
					for _, id := range a.SelectedOptionIDs {
						if lbl, exists := labelByID[id]; exists {
							chosen = append(chosen, lbl)
						} else if strings.TrimSpace(id) != "" {
							chosen = append(chosen, id)
						}
					}
					if other := strings.TrimSpace(a.OtherText); other != "" {
						chosen = append(chosen, other)
					}
					if len(chosen) == 0 {
						continue
					}
					line := strings.Join(chosen, "、")
					if len(q.Questions) > 1 {
						line = item.Prompt + "：" + line
					}
					ui.Text(line).Style(
						s.FontSize(12),
						s.TextColor(s.Palette.TextMuted),
						s.LineHeight(1.45),
					)
				}
			})
		}
	})
}
