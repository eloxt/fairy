package main

import (
	"strings"
	"time"
	"unicode/utf8"

	s "github.com/egoist/mygo/style"
	"github.com/egoist/mygo/ui"

	"github.com/eloxt/fairy/desktop/model"
	"github.com/eloxt/fairy/shared/protocol"
)

const maxScheduleInstructionRunes = 2000

func scheduleCardDisplayText(sh *ShellUI, sc protocol.ScheduleDTO) string {
	if inst := strings.TrimSpace(sc.Instruction); inst != "" {
		return inst
	}
	if t := strings.TrimSpace(sc.Title); t != "" {
		return t
	}
	return tr(sh, "sched.default_title")
}

func formatScheduleNextRunField(sh *ShellUI, sc protocol.ScheduleDTO, now time.Time) (string, bool) {
	switch sc.Status {
	case protocol.ScheduleStatusPaused:
		return tr(sh, "sched.status_paused"), true
	case protocol.ScheduleStatusCompleted:
		return tr(sh, "sched.status_completed"), true
	default:
		if sc.NextRunAt != nil && !sc.NextRunAt.IsZero() {
			loc := model.LoadLocationOrLocal(sc.Timezone)
			return model.FormatLocalTriggerTime(*sc.NextRunAt, loc, now), false
		}
		return tr(sh, "sched.status_pending_calc"), true
	}
}

// renderInspectorSchedulesTab renders the V5.9 §2 ultra-minimal right Inspector "提醒" tab:
//   - Fixed to current active bot (no scope switcher, no "+ 新建提醒" button, no bot badges)
//   - Active & paused cards with strictly isolated left detail-click hotzone and right fairySwitch
//   - Bottom collapsible "已完成提醒（N 条）" with clickable read-only cards
//   - Minimal 400x440 "提醒详情" modal with editable 指令 (active/paused) + read-only 运行时间 / 下次运行时间 + 删除/取消/保存
func renderInspectorSchedulesTab(sh *ShellUI, bot protocol.BotDTO, _ chatViewBindings) {
	tabAlive := true
	var schedModalGen uint64
	ui.OnCleanup(func() {
		tabAlive = false
		schedModalGen++
	})

	currentAccountID := func() string {
		if u := sh.App.CurrentUser.Peek(); u != nil {
			return u.ID
		}
		return ""
	}

	completedExpanded := ui.NewSignal(false)
	actionErr := ui.NewSignal("")
	togglingIDs := ui.NewSignalFunc(map[string]bool{}, nil)

	// Delete confirmation dialog state
	deleteConfirmOpen := ui.NewSignal(false)
	deleteTarget := ui.NewSignalFunc[*protocol.ScheduleDTO](nil, nil)

	// Minimal SM 400px Schedule Detail modal state (BindBlockingModal handled automatically by fairyModal/fairyAlert)
	modalOpen := ui.NewSignal(false)

	detailSchedule := ui.NewSignalFunc[*protocol.ScheduleDTO](nil, nil)
	instructionSig := ui.NewSignal("")
	baselineInstruction := ui.NewSignal("")
	modalErr := ui.NewSignal("")
	modalSaving := ui.NewSignal(false)

	// Reset open dialogs, busy flags, and generation on account switch / logout.
	lastObservedUserID := currentAccountID()
	ui.Watch(sh.App.CurrentUser.Get, func(u, _ *protocol.UserDTO) {
		uid := ""
		if u != nil {
			uid = u.ID
		}
		if uid == lastObservedUserID {
			return
		}
		lastObservedUserID = uid
		schedModalGen++
		modalOpen.Set(false)
		deleteConfirmOpen.Set(false)
		deleteTarget.Set(nil)
		detailSchedule.Set(nil)
		modalSaving.Set(false)
		modalErr.Set("")
		actionErr.Set("")
		togglingIDs.Set(map[string]bool{})
	})

	resetModal := func() {
		schedModalGen++
		detailSchedule.Set(nil)
		instructionSig.Set("")
		baselineInstruction.Set("")
		modalErr.Set("")
		modalSaving.Set(false)
	}

	ui.Watch(modalOpen.Get, func(on, prev bool) {
		if !on && prev && !modalSaving.Peek() {
			resetModal()
		}
	})

	openDetailModal := func(sc protocol.ScheduleDTO) {
		resetModal()
		cp := sc
		detailSchedule.Set(&cp)
		txt := scheduleCardDisplayText(sh, sc)
		instructionSig.Set(txt)
		baselineInstruction.Set(strings.TrimSpace(txt))
		modalErr.Set("")
		modalOpen.Set(true)
	}

	setToggling := func(id string, busy bool) {
		cur := togglingIDs.Peek()
		next := make(map[string]bool, len(cur)+1)
		for k, v := range cur {
			next[k] = v
		}
		if busy {
			next[id] = true
		} else {
			delete(next, id)
		}
		togglingIDs.Set(next)
	}

	toggleSchedule := func(sc protocol.ScheduleDTO, enable bool, revertSwitch func()) {
		if sh.App.OfflineMode.Peek() {
			if revertSwitch != nil {
				revertSwitch()
			}
			actionErr.Set(tr(sh, "sched.err_offline_readonly"))
			return
		}
		if togglingIDs.Peek()[sc.ID] {
			return
		}
		actionErr.Set("")
		setToggling(sc.ID, true)
		startUID := currentAccountID()
		go func(item protocol.ScheduleDTO, on bool) {
			_, err := sh.App.ToggleScheduleEnabled(sh.App.SessionContext(), item, on)
			sh.App.RunOnUI(func() {
				if !tabAlive || currentAccountID() != startUID {
					return
				}
				setToggling(item.ID, false)
				if err != nil {
					if revertSwitch != nil {
						revertSwitch()
					}
					actionErr.Set(formatAdminAPIError(err))
				}
			})
		}(sc, enable)
	}

	submitDetailEdit := func() {
		if modalSaving.Peek() {
			return
		}
		sc := detailSchedule.Peek()
		if sc == nil || sc.Status == protocol.ScheduleStatusCompleted {
			return
		}
		if sh.App.OfflineMode.Peek() {
			modalErr.Set(tr(sh, "sched.err_offline_save"))
			return
		}
		inst := strings.TrimSpace(instructionSig.Peek())
		if inst == "" {
			modalErr.Set(tr(sh, "sched.err_inst_required"))
			return
		}
		if utf8.RuneCountInString(inst) > maxScheduleInstructionRunes {
			modalErr.Set(tr(sh, "sched.err_inst_too_long"))
			return
		}
		if inst == baselineInstruction.Peek() {
			modalOpen.Set(false)
			return
		}

		modalErr.Set("")
		modalSaving.Set(true)
		schedModalGen++
		myGen := schedModalGen
		startUID := currentAccountID()
		editID := sc.ID

		go func() {
			// V5.9 §2.4: submit strictly {"instruction": "..."} so server re-derives Title & preserves NextRunAt.
			req := protocol.UpdateScheduleRequest{
				Instruction: &inst,
			}
			_, saveErr := sh.App.UpdateSchedule(sh.App.SessionContext(), editID, req)
			sh.App.RunOnUI(func() {
				if !tabAlive || !modalOpen.Peek() || schedModalGen != myGen || currentAccountID() != startUID {
					return
				}
				modalSaving.Set(false)
				if saveErr != nil {
					modalErr.Set(formatAdminAPIError(saveErr))
					return
				}
				modalOpen.Set(false)
			})
		}()
	}

	ui.Column().Style(s.Width(s.Fill), s.Gap(10)).Children(func() {
		ui.Show(func() bool { return actionErr.Get() != "" }, func() {
			flatInlineNoticeSig(s.Palette.Danger, dangerSoftColor(), actionErr)
		})

		// Active & Paused Cards (fixed strictly to current bot.ID) + Collapsible Completed Section
		ui.Dynamic(func() {
			_ = activeUILang(sh)
			all := sh.App.Schedules.Get()
			schedMeta := sh.App.ScheduleMeta.Get()

			filterForBot := func(in []protocol.ScheduleDTO) []protocol.ScheduleDTO {
				var out []protocol.ScheduleDTO
				for _, item := range in {
					if item.BotID == bot.ID {
						out = append(out, item)
					}
				}
				return out
			}

			activeList := filterForBot(all.Active)
			pausedList := filterForBot(all.Paused)
			completedList := filterForBot(all.Completed)
			visibleMain := make([]protocol.ScheduleDTO, 0, len(activeList)+len(pausedList))
			visibleMain = append(visibleMain, activeList...)
			visibleMain = append(visibleMain, pausedList...)

			if len(visibleMain) == 0 {
				ui.Box().Style(
					s.Width(s.Fill),
					s.Padding(28, 10),
					s.Align(s.Center),
					s.Justify(s.Center),
				).Children(func() {
					ui.Text(tr(sh, "sched.empty_hint")).Style(
						s.FontSize(12),
						s.TextColor(textTertiaryColor()),
						s.TextAlign(s.Center),
						s.LineHeight(1.55),
					)
				})
			} else {
				ui.Column().Style(s.Width(s.Fill), s.Gap(8)).Children(func() {
					for _, item := range visibleMain {
						sc := item
						renderScheduleCard(
							sh,
							sc,
							schedMeta[sc.ID],
							togglingIDs,
							func(on bool, revert func()) { toggleSchedule(sc, on, revert) },
							func() { openDetailModal(sc) },
						)
					}
				})
			}

			// Bottom Collapsible Completed Reminders
			if len(completedList) > 0 {
				ui.Column().Style(s.Width(s.Fill), s.Gap(8), s.PaddingTop(6)).Children(func() {
					ui.ButtonBase().
						Label(tr(sh, "sched.toggle_completed_a11y")).
						Style(
							s.Width(s.Fill),
							s.Padding(7, 10),
							s.Radius(9),
							s.Background(subtleFillColor()),
							s.Hover(s.Background(hoverSurfaceColor())),
							s.Align(s.Center),
							s.Justify(s.Start),
							s.Gap(6),
							ui.Animate(&ui.Transition{Colors: true, Animation: animPress120}),
						).
						OnClick(func() {
							completedExpanded.Set(!completedExpanded.Peek())
						}).
						Children(func() {
							ui.Text(func() string {
								prefix := "▸ "
								if completedExpanded.Get() {
									prefix = "▾ "
								}
								return trfLive(sh, "sched.completed_group", prefix, len(completedList))
							}).Style(
								s.FontSize(12),
								s.FontWeight(s.Medium),
								s.TextColor(s.Palette.TextMuted),
								tnumAttr(),
							)
						})

					ui.Show(completedExpanded, func() {
						ui.Column().Style(s.Width(s.Fill), s.Gap(6)).Children(func() {
							for _, item := range completedList {
								sc := item
								renderCompletedScheduleCard(
									sh,
									sc,
									func() { openDetailModal(sc) },
								)
							}
						})
					})
				})
			}
		})
	})

	// A-07: V6.1 SM 400px Reminder Detail Modal
	fairyModal(sh, ModalSpec{
		Open:       modalOpen,
		Size:       ModalSizeSM,
		Title:      func() string { return trLive(sh, "sched.detail_title") },
		Scrollable: true,
		Saving:     modalSaving,
		Body: func(_ ui.Element) {
			didFocusInstruction := false
			ui.Dynamic(func() {
				_ = activeUILang(sh)
				sc := detailSchedule.Get()
				if sc == nil {
					return
				}
				isCompleted := sc.Status == protocol.ScheduleStatusCompleted
				freqSummary := model.ScheduleFrequencySummary(*sc)
				nextRunText, nextMuted := formatScheduleNextRunField(sh, *sc, time.Now())

				ui.Column().Style(s.Width(s.Fill), s.Gap(13)).Children(func() {
					// 1. Instruction section
					modalField(tr(sh, "sched.field_instruction"), func() {
						if isCompleted {
							modalWell(func() {
								ui.Text(scheduleCardDisplayText(sh, *sc)).Style(
									s.FontSize(13),
									s.TextColor(s.Palette.Text),
									s.LineHeight(1.5),
								)
							})
						} else {
							ta := fairyTextArea(instructionSig).
								Placeholder(tr(sh, "sched.field_instruction_ph"))
							ta.Label(tr(sh, "sched.field_instruction")).
								Style(
									s.Width(s.Fill),
									s.MinHeight(96),
									s.MaxHeight(168),
									s.FontSize(13),
									s.LineHeight(1.5),
								)
							if !didFocusInstruction {
								didFocusInstruction = true
								ta.Focus()
							}
						}
					})

					// 2. Read-only schedule time info well (single 12/14 padding, zero double-padding)
					modalWell(func() {
						ui.Row().Style(s.Width(s.Fill), s.Align(s.Center), s.Justify(s.SpaceBetween), s.Gap(10)).Children(func() {
							ui.Text(tr(sh, "sched.field_run_time")).Style(s.FontSize(12.5), s.TextColor(s.Palette.TextMuted), s.NoShrink(true))
							ui.Text(freqSummary).Style(
								s.FontSize(12.5),
								s.FontWeight(s.Medium),
								s.TextColor(s.Palette.Text),
								s.SingleLine(true),
								tnumAttr(),
							)
						})

						hairlineDivider()

						ui.Row().Style(s.Width(s.Fill), s.Align(s.Center), s.Justify(s.SpaceBetween), s.Gap(10)).Children(func() {
							ui.Text(tr(sh, "sched.field_next_run")).Style(s.FontSize(12.5), s.TextColor(s.Palette.TextMuted), s.NoShrink(true))
							valCol := s.Palette.Text
							if nextMuted {
								valCol = s.Palette.TextMuted
							}
							ui.Text(nextRunText).Style(
								s.FontSize(12.5),
								s.FontWeight(s.Medium),
								s.TextColor(valCol),
								s.SingleLine(true),
								tnumAttr(),
							)
						})
					})
				})
			})
		},
		Banners: func() {
			ui.Show(func() bool { return modalErr.Get() != "" }, func() {
				flatInlineNoticeSig(s.Palette.Danger, dangerSoftColor(), modalErr)
			})
		},
		CustomFooter: func() {
			ui.Dynamic(func() {
				_ = activeUILang(sh)
				sc := detailSchedule.Get()
				if sc == nil {
					return
				}
				isCompleted := sc.Status == protocol.ScheduleStatusCompleted
				leftFn := func() {
					delBtn := textLinkBtn(tr(sh, "common.delete"), s.Palette.Danger, func() {
						if sh.App.OfflineMode.Peek() || modalSaving.Peek() {
							return
						}
						cp := *sc
						deleteTarget.Set(&cp)
						deleteConfirmOpen.Set(true)
					})
					delBtn.Label(tr(sh, "sched.delete_a11y")).Disabled(func() bool {
						return sh.App.OfflineMode.Get() || modalSaving.Get()
					})
				}
				if isCompleted {
					// Completed state: Header × is sole close entry; Footer keeps only left red delete link.
					fairyModalFooter(sh, true, leftFn, nil, nil)
					return
				}
				saveDisabled := func() bool {
					if sh.App.OfflineMode.Get() || modalSaving.Get() {
						return true
					}
					trimmed := strings.TrimSpace(instructionSig.Get())
					if trimmed == "" || utf8.RuneCountInString(trimmed) > maxScheduleInstructionRunes {
						return true
					}
					return trimmed == baselineInstruction.Get()
				}
				fairyModalFooter(sh, true, leftFn,
					func() {
						ghostActionBtnDisabled(sh, tr(sh, "common.cancel"), nil, modalSaving, func() {
							if modalSaving.Peek() {
								return
							}
							modalOpen.Set(false)
						})
					},
					func() {
						primaryActionBtnDyn(sh, tr(sh, "common.save"), func() string {
							if modalSaving.Get() {
								return trLive(sh, "common.saving")
							}
							return trLive(sh, "common.save")
						}, saveDisabled, submitDetailEdit)
					},
				)
			})
		},
	})

	// A-08: Delete Schedule Confirmation Alert (nested scrim steps down automatically over A-07)
	fairyAlert(sh, AlertSpec{
		Open:     deleteConfirmOpen,
		Severity: AlertDestructive,
		Icon:     svgTrash,
		IsNested: true,
		Title:    func() string { return trLive(sh, "sched.delete_title") },
		Message: func() string {
			if t := deleteTarget.Get(); t != nil {
				return trfLive(sh, "sched.delete_msg_named", truncateText(scheduleCardDisplayText(sh, *t), 28))
			}
			return trLive(sh, "sched.delete_msg_default")
		},
		CancelLabelFn:  func() string { return trLive(sh, "common.cancel") },
		PrimaryLabelFn: func() string { return trLive(sh, "sched.delete_btn") },
		OnPrimary: func() {
			target := deleteTarget.Peek()
			if target == nil {
				return
			}
			id := target.ID
			startUID := currentAccountID()
			schedModalGen++
			myGen := schedModalGen
			go func() {
				err := sh.App.DeleteSchedule(sh.App.SessionContext(), id)
				sh.App.RunOnUI(func() {
					if !tabAlive || currentAccountID() != startUID {
						return
					}
					if err != nil {
						if modalOpen.Peek() && schedModalGen == myGen {
							modalErr.Set(formatAdminAPIError(err))
						} else {
							actionErr.Set(formatAdminAPIError(err))
						}
						return
					}
					if schedModalGen == myGen {
						modalOpen.Set(false)
					}
				})
			}()
		},
	})
}

func renderScheduleCard(
	sh *ShellUI,
	sc protocol.ScheduleDTO,
	meta model.ScheduleV25Meta,
	togglingIDs *ui.Signal[map[string]bool],
	onToggle func(bool, func()),
	onOpenDetail func(),
) {
	isPaused := sc.Status == protocol.ScheduleStatusPaused
	expectedEnabled := sc.Status == protocol.ScheduleStatusActive
	swSig := ui.NewSignal(expectedEnabled)
	ui.Watch(swSig.Get, func(on, _ bool) {
		if on == expectedEnabled {
			return
		}
		onToggle(on, func() {
			swSig.Set(expectedEnabled)
		})
	})

	freqText := model.ScheduleFrequencySummary(sc)
	var subLine string
	if isPaused {
		subLine = trf(sh, "sched.sub_paused", freqText)
	} else if sc.NextRunAt != nil && !sc.NextRunAt.IsZero() {
		loc := model.LoadLocationOrLocal(sc.Timezone)
		subLine = trf(sh, "sched.sub_next", freqText, model.FormatLocalTriggerTime(*sc.NextRunAt, loc, time.Now()))
	} else {
		subLine = freqText
	}

	autoPausedNotice := ""
	reason := model.FormatScheduleNote(sc.PauseReason)
	isManualPause := strings.EqualFold(strings.TrimSpace(sc.PauseReason), "manual") ||
		reason == trLang(model.LangZhHans, "sched.pause_manual") ||
		reason == trLang(model.LangEn, "sched.pause_manual")
	if isPaused && (sc.ConsecutiveFailures > 0 || (reason != "" && !isManualPause)) {
		autoPausedNotice = reason
		if autoPausedNotice == "" {
			autoPausedNotice = trf(sh, "sched.auto_paused_failures", protocol.DefaultMaxConsecutiveFailures)
		}
	}
	lastCheckLine := ""
	if autoPausedNotice == "" {
		lastCheckLine = model.FormatScheduleLastCheckLine(meta, sc.Timezone, time.Now())
	}

	titleCol := s.Palette.Text
	if isPaused {
		titleCol = s.Palette.TextMuted
	}

	ui.Column().Label(tr(sh, "sched.card_a11y")).Style(
		s.Width(s.Fill),
		s.Radius(10),
		s.Background(insetGroupBgColor()),
		s.BorderWidth(0.5),
		s.BorderColor(hairlineDefaultColor()),
		elevation1Shadow(),
		s.Overflow(s.Clip),
	).Children(func() {
		// Strictly isolated hotzones: left ButtonBase opens detail modal; right sibling Box hosts fairySwitch.
		ui.Row().Style(
			s.Width(s.Fill),
			s.Align(s.Center),
		).Children(func() {
			ui.ButtonBase().
				Label(trf(sh, "sched.view_detail_a11y", truncateText(scheduleCardDisplayText(sh, sc), 16))).
				Style(
					s.Grow(1),
					s.MinWidth(0),
					s.Padding(11, 8, 11, 12),
					s.Align(s.Start),
					s.Justify(s.Start),
					s.Cursor(s.CursorPointer),
					s.Hover(s.Background(insetRowHoverColor())),
					ui.Animate(&ui.Transition{Colors: true, Animation: animPress120}),
				).
				OnClick(onOpenDetail).
				Children(func() {
					ui.Column().Style(s.Width(s.Fill), s.MinWidth(0), s.Gap(4)).Children(func() {
						ui.Text(truncateText(scheduleCardDisplayText(sh, sc), 48)).Style(
							s.FontSize(13),
							s.FontWeight(s.Medium),
							s.TextColor(titleCol),
							s.LineHeight(1.4),
						)
						ui.Text(subLine).Style(
							s.FontSize(11.5),
							s.TextColor(s.Palette.TextMuted),
							s.LineHeight(1.35),
							tnumAttr(),
						)
						if lastCheckLine != "" {
							ui.Text(lastCheckLine).Style(
								s.FontSize(11.5),
								s.TextColor(s.Palette.TextMuted),
								s.LineHeight(1.35),
								tnumAttr(),
							)
						}
					})
				})

			ui.Box().Style(s.Padding(0, 12, 0, 4), s.NoShrink(true)).Children(func() {
				sw := fairySwitch(swSig, "").Label(trf(sh, "sched.toggle_a11y", truncateText(scheduleCardDisplayText(sh, sc), 12)))
				sw.Disabled(func() bool {
					return sh.App.OfflineMode.Get() || togglingIDs.Get()[sc.ID]
				})
			})
		})

		// Soft amber banner when automatically paused after 3 consecutive failures
		if autoPausedNotice != "" {
			ui.Box().Style(
				s.Width(s.Fill),
				s.Padding(0, 10, 10, 10),
			).Children(func() {
				ui.Box().Style(
					s.Width(s.Fill),
					s.Radius(7),
					s.Background(warnSoftColor()),
					s.Padding(6, 9),
				).Children(func() {
					ui.Text(autoPausedNotice).Style(
						s.FontSize(11.5),
						s.TextColor(reauthBadgeTextColor()),
						s.LineHeight(1.4),
					)
				})
			})
		}
	})
}

func renderCompletedScheduleCard(
	sh *ShellUI,
	sc protocol.ScheduleDTO,
	onOpenDetail func(),
) {
	loc := model.LoadLocationOrLocal(sc.Timezone)
	doneTime := sc.UpdatedAt
	if sc.LastRunAt != nil && !sc.LastRunAt.IsZero() {
		doneTime = *sc.LastRunAt
	}
	sub := trf(sh, "sched.completed_sub", model.FormatLocalTriggerTime(doneTime, loc, time.Now()))
	if note := model.FormatScheduleNote(sc.LastError); note != "" {
		sub = sub + " · " + note
	} else if note := model.FormatScheduleNote(sc.PauseReason); note != "" {
		sub = sub + " · " + note
	}

	ui.ButtonBase().
		Label(trf(sh, "sched.completed_card_a11y", truncateText(scheduleCardDisplayText(sh, sc), 16))).
		Style(
			s.Width(s.Fill),
			s.Radius(10),
			s.Background(insetGroupBgColor()),
			s.BorderWidth(0.5),
			s.BorderColor(hairlineDefaultColor()),
			elevation1Shadow(),
			s.Padding(10, 12),
			s.Opacity(0.84),
			s.Align(s.Start),
			s.Justify(s.Start),
			s.Cursor(s.CursorPointer),
			s.Hover(s.Background(insetRowHoverColor())),
			ui.Animate(&ui.Transition{Colors: true, Animation: animPress120}),
		).
		OnClick(onOpenDetail).
		Children(func() {
			ui.Column().Style(s.Width(s.Fill), s.MinWidth(0), s.Gap(4)).Children(func() {
				ui.Text(truncateText(scheduleCardDisplayText(sh, sc), 48)).Style(
					s.FontSize(12.5),
					s.TextColor(s.Palette.TextMuted),
					s.LineHeight(1.4),
				)
				ui.Text(sub).Style(
					s.FontSize(11),
					s.TextColor(textTertiaryColor()),
					s.LineHeight(1.35),
					tnumAttr(),
				)
			})
		})
}
