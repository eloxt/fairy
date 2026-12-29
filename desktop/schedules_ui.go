package main

import (
	"fmt"
	"strings"
	"time"
	"unicode/utf8"

	s "github.com/egoist/mygo/style"
	"github.com/egoist/mygo/ui"

	"github.com/eloxt/fairy/desktop/model"
	"github.com/eloxt/fairy/shared/protocol"
)

const maxScheduleInstructionRunes = 2000

func scheduleCardDisplayText(sc protocol.ScheduleDTO) string {
	if inst := strings.TrimSpace(sc.Instruction); inst != "" {
		return inst
	}
	if t := strings.TrimSpace(sc.Title); t != "" {
		return t
	}
	return "定时提醒"
}

func formatScheduleNextRunField(sc protocol.ScheduleDTO, now time.Time) (string, bool) {
	switch sc.Status {
	case protocol.ScheduleStatusPaused:
		return "已暂停", true
	case protocol.ScheduleStatusCompleted:
		return "已结束", true
	default:
		if sc.NextRunAt != nil && !sc.NextRunAt.IsZero() {
			loc := model.LoadLocationOrLocal(sc.Timezone)
			return model.FormatLocalTriggerTime(*sc.NextRunAt, loc, now), false
		}
		return "待计算", true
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

	// Minimal 400x440 Schedule Detail modal state
	modalOpen := ui.NewSignal(false)
	sh.BindBlockingModal(modalOpen)
	sh.BindBlockingModal(deleteConfirmOpen)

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
		if !on && prev {
			resetModal()
		}
	})

	openDetailModal := func(sc protocol.ScheduleDTO) {
		resetModal()
		cp := sc
		detailSchedule.Set(&cp)
		txt := scheduleCardDisplayText(sc)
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
			actionErr.Set("当前处于离线只读模式")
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
			modalErr.Set("当前处于离线只读模式，无法保存提醒")
			return
		}
		inst := strings.TrimSpace(instructionSig.Peek())
		if inst == "" {
			modalErr.Set("请输入提醒指令")
			return
		}
		if utf8.RuneCountInString(inst) > maxScheduleInstructionRunes {
			modalErr.Set("提醒指令不能超过 2,000 个字符")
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
					ui.Text("暂无提醒 · 在聊天里直接告诉我「每天早上 8 点提醒我…」即可创建").Style(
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

			// Bottom Collapsible "已完成提醒（N 条）"
			if len(completedList) > 0 {
				ui.Column().Style(s.Width(s.Fill), s.Gap(8), s.PaddingTop(6)).Children(func() {
					ui.ButtonBase().
						Label("切换已完成提醒").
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
								return fmt.Sprintf("%s已完成提醒（%d 条）", prefix, len(completedList))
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

	// Minimal 400x440 "提醒详情" Modal
	ui.Dialog(modalOpen, func(el ui.Element) {
		el.Label("提醒详情弹窗").Style(modalPanelStyle(400, 440))

		// Top bar: title "提醒详情" + right × close button
		ui.Row().Style(s.Width(s.Fill), s.Align(s.Center), s.Justify(s.SpaceBetween)).Children(func() {
			ui.Text("提醒详情").Style(s.FontSize(16), s.FontWeight(s.Semibold), s.TextColor(s.Palette.Text))
			renderIconButton(sh, "关闭提醒详情", "关闭", "xmark", svgClose, 13, false, func() {
				modalOpen.Set(false)
			})
		})

		ui.Dynamic(func() {
			sc := detailSchedule.Get()
			if sc == nil {
				return
			}
			isCompleted := sc.Status == protocol.ScheduleStatusCompleted
			freqSummary := model.ScheduleFrequencySummary(*sc)
			nextRunText, nextMuted := formatScheduleNextRunField(*sc, time.Now())

			ui.Column().Style(s.Width(s.Fill), s.Gap(14)).Children(func() {
				// 1. 指令 section
				ui.Column().Style(s.Width(s.Fill), s.Gap(6)).Children(func() {
					ui.Text("指令").Style(s.FontSize(12), s.FontWeight(s.Medium), s.TextColor(s.Palette.TextMuted))
					if isCompleted {
						insetSubbox(func() {
							ui.Box().Style(s.Width(s.Fill), s.Padding(10, 12)).Children(func() {
								ui.Text(scheduleCardDisplayText(*sc)).Style(
									s.FontSize(13),
									s.TextColor(s.Palette.Text),
									s.LineHeight(1.5),
								)
							})
						})
					} else {
						ui.TextArea(instructionSig).
							Placeholder("输入提醒指令…").
							Label("指令").
							Style(
								s.Width(s.Fill),
								s.MinHeight(96),
								s.MaxHeight(168),
								s.FontSize(13),
								s.LineHeight(1.5),
							)
					}
				})

				// 2. Read-only schedule time info box (运行时间 + 下次运行时间)
				insetSubbox(func() {
					ui.Column().Style(s.Width(s.Fill), s.Padding(12, 14), s.Gap(10)).Children(func() {
						ui.Row().Style(s.Width(s.Fill), s.Align(s.Center), s.Justify(s.SpaceBetween), s.Gap(10)).Children(func() {
							ui.Text("运行时间").Style(s.FontSize(12.5), s.TextColor(s.Palette.TextMuted), s.NoShrink(true))
							ui.Text(freqSummary).Style(
								s.FontSize(12.5),
								s.FontWeight(s.Medium),
								s.TextColor(s.Palette.Text),
								s.SingleLine(true),
								tnumAttr(),
							)
						})

						ui.Box().Style(s.Width(s.Fill), s.Height(0), s.BorderWidth(0.5, 0, 0, 0), s.BorderColor(insetDividerColor()))

						ui.Row().Style(s.Width(s.Fill), s.Align(s.Center), s.Justify(s.SpaceBetween), s.Gap(10)).Children(func() {
							ui.Text("下次运行时间").Style(s.FontSize(12.5), s.TextColor(s.Palette.TextMuted), s.NoShrink(true))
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

				// 3. Inline error banner (on demand)
				ui.Show(func() bool { return modalErr.Get() != "" }, func() {
					flatInlineNoticeSig(s.Palette.Danger, dangerSoftColor(), modalErr)
				})
			})

			// Footer: left red 删除; right platform-ordered 取消/保存 (or 关闭 for completed)
			ui.Row().Style(
				s.Width(s.Fill),
				s.Align(s.Center),
				s.Justify(s.SpaceBetween),
				s.MarginTop(8),
				s.Gap(8),
			).Children(func() {
				delBtn := textLinkBtn("删除", s.Palette.Danger, func() {
					if sh.App.OfflineMode.Peek() || modalSaving.Peek() {
						return
					}
					cp := *sc
					deleteTarget.Set(&cp)
					deleteConfirmOpen.Set(true)
				})
				delBtn.Label("删除提醒").Disabled(func() bool {
					return sh.App.OfflineMode.Get() || modalSaving.Get()
				})

				ui.Row().Style(s.Align(s.Center), s.Gap(8)).Children(func() {
					if isCompleted {
						ghostActionBtn(sh, "关闭", func() {
							modalOpen.Set(false)
						})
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
					cancelFn := func() {
						ghostActionBtn(sh, "取消", func() {
							modalOpen.Set(false)
						})
					}
					saveFn := func() {
						primaryActionBtn(sh, "保存", saveDisabled, submitDetailEdit)
					}
					if sh != nil && !sh.IsMacOS() {
						saveFn()
						cancelFn()
					} else {
						cancelFn()
						saveFn()
					}
				})
			})
		})
	})

	// Delete Schedule Confirmation Dialog
	platformAlertDialog(
		sh,
		deleteConfirmOpen,
		"删除这条提醒？",
		func() string {
			if t := deleteTarget.Get(); t != nil {
				return fmt.Sprintf("删除后「%s」将不再触发，但已发送到聊天时间线的历史消息会保留。", truncateText(scheduleCardDisplayText(*t), 28))
			}
			return "删除后该提醒将不再触发，已发送的历史消息会保留。"
		},
		ui.AlertButton{Label: "取消"},
		ui.AlertButton{
			Label:       "确认删除",
			Destructive: true,
			OnClick: func() {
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
		},
	)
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
		subLine = "已暂停 · " + freqText
	} else if sc.NextRunAt != nil && !sc.NextRunAt.IsZero() {
		loc := model.LoadLocationOrLocal(sc.Timezone)
		subLine = fmt.Sprintf("%s · 下次：%s", freqText, model.FormatLocalTriggerTime(*sc.NextRunAt, loc, time.Now()))
	} else {
		subLine = freqText
	}

	autoPausedNotice := ""
	reason := model.FormatScheduleNote(sc.PauseReason)
	if isPaused && (sc.ConsecutiveFailures > 0 || (reason != "" && reason != "已手动暂停")) {
		autoPausedNotice = reason
		if autoPausedNotice == "" {
			autoPausedNotice = fmt.Sprintf("连续 %d 次失败已自动暂停", protocol.DefaultMaxConsecutiveFailures)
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

	ui.Column().Label("提醒卡片").Style(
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
				Label("查看提醒详情 " + truncateText(scheduleCardDisplayText(sc), 16)).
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
						ui.Text(truncateText(scheduleCardDisplayText(sc), 48)).Style(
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
				sw := fairySwitch(swSig, "").Label("启停提醒 " + truncateText(scheduleCardDisplayText(sc), 12))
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
	sc protocol.ScheduleDTO,
	onOpenDetail func(),
) {
	loc := model.LoadLocationOrLocal(sc.Timezone)
	doneTime := sc.UpdatedAt
	if sc.LastRunAt != nil && !sc.LastRunAt.IsZero() {
		doneTime = *sc.LastRunAt
	}
	sub := "已完成 · " + model.FormatLocalTriggerTime(doneTime, loc, time.Now())
	if note := model.FormatScheduleNote(sc.LastError); note != "" {
		sub = sub + " · " + note
	} else if note := model.FormatScheduleNote(sc.PauseReason); note != "" {
		sub = sub + " · " + note
	}

	ui.ButtonBase().
		Label("已完成提醒卡片 " + truncateText(scheduleCardDisplayText(sc), 16)).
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
				ui.Text(truncateText(scheduleCardDisplayText(sc), 48)).Style(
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
