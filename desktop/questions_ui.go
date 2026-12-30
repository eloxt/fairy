package main

import (
	"context"
	"strconv"
	"strings"

	s "github.com/egoist/mygo/style"
	"github.com/egoist/mygo/ui"

	"github.com/eloxt/fairy/shared/protocol"
)

type questionItemDraft struct {
	selectedIDs   *ui.Signal[map[string]bool]
	otherSelected *ui.Signal[bool]
	otherText     *ui.Signal[string]
}

// questionCardDraft persists user in-progress selections, custom "Other" text, active page,
// and collapsed state on ShellUI keyed by question ID so scroll recycling or streaming rebuilds
// never wipe unsaved answers (P0-4).
type questionCardDraft struct {
	items     []questionItemDraft
	pageIdx   *ui.Signal[int]
	collapsed *ui.Signal[bool]
}

func (sh *ShellUI) getOrCreateQuestionDraft(q protocol.ToolQuestionDTO) *questionCardDraft {
	n := len(q.Questions)
	makeFresh := func() *questionCardDraft {
		items := make([]questionItemDraft, n)
		for i := range items {
			items[i] = questionItemDraft{
				selectedIDs:   ui.NewSignalFunc(map[string]bool{}, nil),
				otherSelected: ui.NewSignal(false),
				otherText:     ui.NewSignal(""),
			}
		}
		return &questionCardDraft{
			items:     items,
			pageIdx:   ui.NewSignal(0),
			collapsed: ui.NewSignal(false),
		}
	}
	if sh == nil || strings.TrimSpace(q.ID) == "" {
		return makeFresh()
	}
	sh.questionDraftsMu.Lock()
	defer sh.questionDraftsMu.Unlock()
	if sh.questionDrafts == nil {
		sh.questionDrafts = make(map[string]*questionCardDraft)
	}
	if existing, ok := sh.questionDrafts[q.ID]; ok && len(existing.items) == n {
		return existing
	}
	d := makeFresh()
	sh.questionDrafts[q.ID] = d
	return d
}

// renderToolQuestionsList renders structured ask_user_question cards attached to an assistant message
// (shared by Main Window and Standalone Single-Bot Window).
func renderToolQuestionsList(sh *ShellUI, bot protocol.BotDTO, questionsMemo *ui.Memo[[]protocol.ToolQuestionDTO]) {
	ui.Dynamic(func() {
		_ = activeUILang(sh)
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

var questionDigitKeys = []ui.Key{
	ui.Key1, ui.Key2, ui.Key3, ui.Key4, ui.Key5,
	ui.Key6, ui.Key7, ui.Key8, ui.Key9,
}

func renderToolQuestionCard(sh *ShellUI, _ protocol.BotDTO, q protocol.ToolQuestionDTO) {
	if q.Status != protocol.ToolQuestionPending {
		if sh != nil {
			sh.deleteQuestionDraft(q.ID)
		}
		renderToolQuestionSummaryCard(sh, q)
		return
	}
	if len(q.Questions) == 0 {
		return
	}

	cardDraft := sh.getOrCreateQuestionDraft(q)
	drafts := cardDraft.items
	pageIdx := cardDraft.pageIdx
	collapsed := cardDraft.collapsed
	paginated := len(q.Questions) >= 3

	isItemAnswered := func(d questionItemDraft, reactive bool) bool {
		if reactive {
			if len(d.selectedIDs.Get()) > 0 {
				return true
			}
			return d.otherSelected.Get() && strings.TrimSpace(d.otherText.Get()) != ""
		}
		if len(d.selectedIDs.Peek()) > 0 {
			return true
		}
		return d.otherSelected.Peek() && strings.TrimSpace(d.otherText.Peek()) != ""
	}

	answeredCountMemo := ui.NewMemo(func() int {
		n := 0
		for _, d := range drafts {
			if isItemAnswered(d, true) {
				n++
			}
		}
		return n
	})

	hasAnyAnswer := ui.NewMemo(func() bool {
		return answeredCountMemo.Get() > 0
	})

	firstUnansweredIdx := func(afterIdx int) int {
		for offset := 1; offset <= len(drafts); offset++ {
			idx := (afterIdx + offset) % len(drafts)
			if !isItemAnswered(drafts[idx], false) {
				return idx
			}
		}
		return -1
	}

	isBusyOrOffline := func() bool {
		if sh == nil || sh.App == nil {
			return false
		}
		return sh.App.OfflineMode.Get() || sh.App.QuestionBusyIDs.Get()[q.ID]
	}

	submitDisabled := func() bool {
		if isBusyOrOffline() {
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
					sh.App.OnToast(trPeek(sh, "question.toast_submit_failed"), formatAdminAPIError(err), "warning")
				})
			}
		}()
	}

	onCancel := func() {
		if isBusyOrOffline() {
			return
		}
		snap := q
		go func() {
			_, err := sh.App.CancelToolQuestion(context.Background(), snap)
			if err != nil && sh.App.OnToast != nil {
				sh.App.RunOnUI(func() {
					sh.App.OnToast(trPeek(sh, "question.toast_cancel_failed"), formatAdminAPIError(err), "warning")
				})
			}
		}()
	}

	toggleOption := func(qi int, optID string, multi bool) {
		if qi < 0 || qi >= len(drafts) {
			return
		}
		d := drafts[qi]
		cur := d.selectedIDs.Peek()
		if multi {
			next := make(map[string]bool, len(cur)+1)
			for k, v := range cur {
				next[k] = v
			}
			if next[optID] {
				delete(next, optID)
			} else {
				next[optID] = true
			}
			d.selectedIDs.Set(next)
		} else {
			d.selectedIDs.Set(map[string]bool{optID: true})
			d.otherSelected.Set(false)
		}
	}

	toggleOther := func(qi int, multi bool) {
		if qi < 0 || qi >= len(drafts) {
			return
		}
		d := drafts[qi]
		if multi {
			d.otherSelected.Set(!d.otherSelected.Peek())
		} else {
			d.selectedIDs.Set(map[string]bool{})
			d.otherSelected.Set(true)
		}
	}

	// Keyboard shortcuts 1..9 select options on the active question when no text input is focused
	// and the card is expanded on the Chat route (P1-5).
	for digitIdx, key := range questionDigitKeys {
		optIdx := digitIdx
		ui.Shortcut(0, key, func() {
			if collapsed.Peek() || isBusyOrOffline() {
				return
			}
			if sh != nil && sh.ActiveRoute != nil && sh.ActiveRoute.Peek() != RouteChat {
				return
			}
			if sh != nil && sh.HasBlockingModalOpen() {
				return
			}
			qi := 0
			if paginated {
				qi = pageIdx.Peek()
			}
			if qi < 0 || qi >= len(q.Questions) {
				return
			}
			item := q.Questions[qi]
			if optIdx < len(item.Options) {
				toggleOption(qi, item.Options[optIdx].ID, item.MultiSelect)
				return
			}
			if optIdx == len(item.Options) {
				toggleOther(qi, item.MultiSelect)
			}
		})
	}

	renderKeycap := func(num int) {
		if num < 1 || num > 9 {
			return
		}
		ui.Box().Style(
			s.MinWidth(18),
			s.Height(18),
			s.Padding(0, 4),
			s.Radius(5),
			s.Background(mutedBadgeBgColor()),
			s.BorderWidth(0.5),
			s.BorderColor(hairlineDefaultColor()),
			s.Align(s.Center),
			s.Justify(s.Center),
			s.NoShrink(true),
		).Children(func() {
			ui.Text(strconv.Itoa(num)).Style(
				s.FontSize(10.5),
				s.FontWeight(s.Semibold),
				s.TextColor(s.Palette.TextMuted),
				tnumAttr(),
			)
		})
	}

	renderQuestionItem := func(qi int, item protocol.ToolQuestionItemDTO) {
		d := drafts[qi]
		modeLabel := tr(sh, "question.mode_single")
		if item.MultiSelect {
			modeLabel = tr(sh, "question.mode_multi")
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

			// Option rows wrapped in bounded 260px ScrollView so many/long options never clip footer (P0-4)
			ui.ScrollView().Style(
				s.Width(s.Fill),
				s.MaxHeight(260),
			).Children(func() {
				ui.Column().Style(s.Width(s.Fill), s.Gap(6)).Children(func() {
					for oi, opt := range item.Options {
						o := opt
						keyNum := oi + 1
						ui.ButtonBase().
							Label(o.Label).
							Style(
								s.Width(s.Fill),
								s.Radius(8),
								s.Padding(9, 12),
								s.Align(s.Start),
								s.Gap(10),
								s.Dynamic(func() s.Attr {
									if d.selectedIDs.Get()[o.ID] {
										return s.Of(
											s.Background(s.LightDark(s.RGBA(0, 0, 0, 0.045), s.RGBA(255, 255, 255, 0.065))),
											s.BorderWidth(1),
											s.BorderColor(s.Palette.Accent),
										)
									}
									return s.Of(
										s.Background(subtleFillColor()),
										s.BorderWidth(0.5),
										s.BorderColor(hairlineSubtleColor()),
									)
								}),
								s.Hover(s.BorderColor(s.Palette.Accent)),
							).
							OnClick(func() {
								toggleOption(qi, o.ID, item.MultiSelect)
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
											statusPill(tr(sh, "common.recommended"), activeNeutralBadgeTextColor(), activeNeutralBadgeBgColor())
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
								if !paginated && qi == 0 || paginated {
									renderKeycap(keyNum)
								}
							})
					}

					// Always-present "Other (custom)" option with AutoFocus + IME-safe Enter (P1-5)
					ui.Column().Style(
						s.Width(s.Fill),
						s.Radius(8),
						s.Padding(9, 12),
						s.Gap(8),
						s.Dynamic(func() s.Attr {
							if d.otherSelected.Get() {
								return s.Of(
									s.Background(s.LightDark(s.RGBA(0, 0, 0, 0.045), s.RGBA(255, 255, 255, 0.065))),
									s.BorderWidth(1),
									s.BorderColor(s.Palette.Accent),
								)
							}
							return s.Of(
								s.Background(subtleFillColor()),
								s.BorderWidth(0.5),
								s.BorderColor(hairlineSubtleColor()),
							)
						}),
					).Children(func() {
						ui.ButtonBase().
							Label(tr(sh, "question.other_option")).
							Style(s.Width(s.Fill), s.Align(s.Center), s.Justify(s.SpaceBetween), s.Gap(10)).
							OnClick(func() {
								toggleOther(qi, item.MultiSelect)
							}).
							Children(func() {
								ui.Row().Style(s.Align(s.Center), s.Gap(10)).Children(func() {
									renderQuestionOptionIndicator(item.MultiSelect, d.otherSelected.Get)
									ui.Text(tr(sh, "question.other_option")).Style(
										s.FontSize(13),
										s.FontWeight(s.Medium),
										s.TextColor(s.Palette.Text),
									)
								})
								if (!paginated && qi == 0) || paginated {
									renderKeycap(len(item.Options) + 1)
								}
							})

						ui.Show(d.otherSelected, func() {
							var inp *ui.TextInputElement
							inp = fairyTextInput(d.otherText).
								Placeholder(tr(sh, "question.other_placeholder")).
								OnSubmit(func() {
									if inp != nil && inp.Composing() {
										return
									}
									if paginated {
										if nextUn := firstUnansweredIdx(qi); nextUn >= 0 {
											pageIdx.Set(nextUn)
											return
										}
									}
									onSubmit()
								})
							inp.AutoFocus()
							inp.Label(tr(sh, "question.other_input_a11y")).Style(s.Width(s.Fill))
						})
					})
				})
			})
		})
	}

	ui.Dynamic(func() {
		_ = activeUILang(sh)
		if collapsed.Get() {
			// Folded one-line summary bar preserving in-progress draft in ShellUI (P1-5)
			ui.ButtonBase().
				Label(tr(sh, "question.expand_pending_a11y")).
				Style(
					s.Width(s.Fill),
					s.MaxWidth(480),
					s.Radius(12),
					s.Background(insetGroupBgColor()),
					s.BorderWidth(0.5),
					s.BorderColor(hairlineDefaultColor()),
					elevation1Shadow(),
					s.Hover(s.Background(insetRowHoverColor())),
					s.Padding(9, 14),
					s.Align(s.Center),
					s.Justify(s.SpaceBetween),
					s.Gap(8),
				).
				OnClick(func() {
					collapsed.Set(false)
				}).
				Children(func() {
					ui.Row().Style(s.Grow(1), s.MinWidth(0), s.Align(s.Center), s.Gap(8)).Children(func() {
						statusPill(tr(sh, "question.pill_pending"), activeNeutralBadgeTextColor(), activeNeutralBadgeBgColor())
						title := strings.TrimSpace(q.Questions[0].Prompt)
						if title == "" {
							title = tr(sh, "question.default_title")
						}
						ui.Text(title).Style(
							s.Grow(1),
							s.MinWidth(0),
							s.FontSize(12.5),
							s.FontWeight(s.Medium),
							s.TextColor(s.Palette.Text),
							s.SingleLine(true),
						)
					})
					ui.Text(func() string {
						return trfLive(sh, "question.selected_expand", answeredCountMemo.Get(), len(q.Questions))
					}).Style(
						s.FontSize(11.5),
						s.TextColor(s.Palette.Accent),
						tnumAttr(),
						s.NoShrink(true),
					)
				})
			return
		}

		ui.Column().
			Label(tr(sh, "question.card_a11y")).
			Style(
				s.Width(s.Fill),
				s.MaxWidth(480),
				s.Radius(12),
				s.Background(insetGroupBgColor()),
				s.BorderWidth(0.5),
				s.BorderColor(hairlineDefaultColor()),
				elevation1Shadow(),
				s.Padding(16),
				s.Gap(12),
			).
			Children(func() {
				// Top header bar: step nav (when paginated) or title + right collapse button
				ui.Row().Style(s.Width(s.Fill), s.Align(s.Center), s.Justify(s.SpaceBetween), s.Gap(8)).Children(func() {
					if paginated {
						ui.Row().Style(s.Align(s.Center), s.Gap(8)).Children(func() {
							ui.Text(func() string {
								return trfLive(sh, "question.page_header", pageIdx.Get()+1, len(q.Questions))
							}).Style(
								s.FontSize(11.5),
								s.FontWeight(s.Semibold),
								s.TextColor(s.Palette.TextMuted),
								tnumAttr(),
							)
							ui.Text(func() string {
								return trfLive(sh, "question.answered_count", answeredCountMemo.Get(), len(q.Questions))
							}).Style(
								s.FontSize(11),
								s.TextColor(textTertiaryColor()),
								tnumAttr(),
							)
						})
					} else {
						ui.Text(func() string {
							if len(q.Questions) > 1 {
								return trfLive(sh, "question.multi_header", len(q.Questions), answeredCountMemo.Get(), len(q.Questions))
							}
							return trLive(sh, "question.single_header")
						}).Style(
							s.FontSize(11.5),
							s.FontWeight(s.Medium),
							s.TextColor(s.Palette.TextMuted),
							tnumAttr(),
						)
					}

					ui.Row().Style(s.Align(s.Center), s.Gap(8), s.NoShrink(true)).Children(func() {
						if paginated {
							prevBtn := textLinkBtn(tr(sh, "question.prev"), s.Palette.TextMuted, func() {
								if cur := pageIdx.Peek(); cur > 0 {
									pageIdx.Set(cur - 1)
								}
							})
							prevBtn.Disabled(func() bool { return pageIdx.Get() <= 0 })

							nextBtn := textLinkBtn(tr(sh, "question.next"), s.Palette.Accent, func() {
								cur := pageIdx.Peek()
								if cur < len(q.Questions)-1 {
									pageIdx.Set(cur + 1)
									return
								}
								if un := firstUnansweredIdx(cur); un >= 0 {
									pageIdx.Set(un)
								}
							})
							nextBtn.Disabled(func() bool {
								return pageIdx.Get() >= len(q.Questions)-1 && answeredCountMemo.Get() >= len(q.Questions)
							})
						}
						textLinkBtn(tr(sh, "approval.collapse"), s.Palette.TextMuted, func() {
							collapsed.Set(true)
						})
					})
				})

				if paginated {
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

				// Footer (D-3): compact verbs Skip / Next (1/3) / Submit + Grow(1)+MinWidth(0) left hint slot
				ui.Row().Style(
					s.Width(s.Fill),
					s.PaddingTop(4),
					s.Align(s.Center),
					s.Justify(s.SpaceBetween),
					s.Gap(8),
				).Children(func() {
					ui.Row().Style(s.Grow(1), s.MinWidth(0), s.Align(s.Center), s.Gap(10)).Children(func() {
						cancelBtn := ghostActionBtn(sh, tr(sh, "question.skip_cancel"), onCancel)
						cancelBtn.Disabled(isBusyOrOffline)
						ui.Text(tr(sh, "question.reply_in_chat_hint")).Style(
							s.Grow(1),
							s.MinWidth(0),
							s.FontSize(11),
							s.TextColor(textTertiaryColor()),
							s.SingleLine(true),
						)
					})

					ui.Row().Style(s.Align(s.Center), s.Gap(8), s.NoShrink(true)).Children(func() {
						if paginated {
							ui.Show(func() bool {
								ans := answeredCountMemo.Get()
								return ans > 0 && ans < len(q.Questions)
							}, func() {
								ui.ButtonBase().
									Label(tr(sh, "question.jump_next_a11y")).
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
										s.NoShrink(true),
									).
									OnClick(func() {
										if un := firstUnansweredIdx(pageIdx.Peek()); un >= 0 {
											pageIdx.Set(un)
										}
									}).
									Children(func() {
										ui.Text(func() string {
											return trfLive(sh, "question.next_progress", answeredCountMemo.Get(), len(q.Questions))
										}).Style(
											s.FontSize(12),
											s.FontWeight(s.Medium),
											s.TextColor(s.Palette.Accent),
											tnumAttr(),
										)
									})
							})
						}
						primaryActionBtn(sh, tr(sh, "question.submit"), submitDisabled, onSubmit)
					})
				})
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
				ui.Icon(svgCheck).Style(s.Size(10.5), s.TextColor(s.Palette.AccentText))
			} else {
				ui.Box().Style(s.Size(6), s.Radius(999), s.Background(s.Palette.AccentText))
			}
		})
	})
}

func renderToolQuestionSummaryCard(sh *ShellUI, q protocol.ToolQuestionDTO) {
	pillLabel := tr(sh, "question.pill_answered")
	pillFg := activeNeutralBadgeTextColor()
	pillBg := activeNeutralBadgeBgColor()
	desaturated := false
	switch q.Status {
	case protocol.ToolQuestionAnsweredByMessage:
		pillLabel = tr(sh, "question.pill_answered_msg")
	case protocol.ToolQuestionCanceled:
		pillLabel = tr(sh, "approval.pill_canceled")
		pillFg = mutedBadgeTextColor()
		pillBg = mutedBadgeBgColor()
		desaturated = true
	case protocol.ToolQuestionExpired:
		pillLabel = tr(sh, "question.pill_expired")
		pillFg = reauthBadgeTextColor()
		pillBg = reauthBadgeBgColor()
		desaturated = true
	}

	ansByQ := make(map[string]protocol.ToolQuestionAnswerDTO, len(q.Answers))
	for _, a := range q.Answers {
		ansByQ[a.QuestionID] = a
	}

	card := ui.Column().
		Label(tr(sh, "question.summary_card_a11y")).
		Style(
			s.Width(s.Fill),
			s.MaxWidth(480),
			s.Radius(12),
			s.Background(insetGroupBgColor()),
			s.BorderWidth(0.5),
			s.BorderColor(hairlineDefaultColor()),
			elevation1Shadow(),
			s.Padding(12, 14),
			s.Gap(6),
		)
	if desaturated {
		card.Style(s.Opacity(0.76))
	}

	card.Children(func() {
		ui.Row().Style(s.Width(s.Fill), s.Align(s.Center), s.Justify(s.SpaceBetween), s.Gap(8)).Children(func() {
			title := tr(sh, "question.summary_title")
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

		if q.Status == protocol.ToolQuestionAnswered && len(q.Answers) > 0 {
			ui.Column().Style(s.Width(s.Fill), s.Gap(4)).Children(func() {
				for _, item := range q.Questions {
					ans, ok := ansByQ[item.ID]
					if !ok {
						continue
					}
					optLabel := make(map[string]string, len(item.Options))
					for _, o := range item.Options {
						optLabel[o.ID] = o.Label
					}
					var chosen []string
					for _, id := range ans.SelectedOptionIDs {
						if l := optLabel[id]; l != "" {
							chosen = append(chosen, l)
						} else if id != "" {
							chosen = append(chosen, id)
						}
					}
					if strings.TrimSpace(ans.OtherText) != "" {
						chosen = append(chosen, strings.TrimSpace(ans.OtherText))
					}
					if len(chosen) == 0 {
						continue
					}
					ui.Row().Style(s.Width(s.Fill), s.Align(s.Start), s.Gap(6)).Children(func() {
						if len(q.Questions) > 1 {
							ui.Text(trf(sh, "question.prompt_colon", item.Prompt)).Style(
								s.FontSize(12),
								s.TextColor(s.Palette.TextMuted),
								s.NoShrink(true),
							)
						}
						ui.Text(strings.Join(chosen, tr(sh, "question.list_sep"))).Style(
							s.Grow(1),
							s.MinWidth(0),
							s.FontSize(12),
							s.TextColor(s.Palette.Text),
							s.LineHeight(1.4),
						)
					})
				}
			})
		}
	})
}
