package main

import (
	"context"
	"fmt"
	"strconv"
	"strings"
	"time"

	s "github.com/egoist/mygo/style"
	"github.com/egoist/mygo/ui"

	"github.com/eloxt/fairy/desktop/model"
	"github.com/eloxt/fairy/shared/protocol"
)

var scheduleKindOptions = []struct {
	Kind  protocol.ScheduleKind
	Label string
}{
	{Kind: protocol.ScheduleKindOnce, Label: "一次性"},
	{Kind: protocol.ScheduleKindDaily, Label: "每天"},
	{Kind: protocol.ScheduleKindWeekdays, Label: "工作日"},
	{Kind: protocol.ScheduleKindWeekly, Label: "每周"},
	{Kind: protocol.ScheduleKindMonthly, Label: "每月"},
}

var scheduleWeekdayPills = []struct {
	ISO   int
	Short string
	Label string
}{
	{ISO: 1, Short: "一", Label: "周一"},
	{ISO: 2, Short: "二", Label: "周二"},
	{ISO: 3, Short: "三", Label: "周三"},
	{ISO: 4, Short: "四", Label: "周四"},
	{ISO: 5, Short: "五", Label: "周五"},
	{ISO: 6, Short: "六", Label: "周六"},
	{ISO: 7, Short: "日", Label: "周日"},
}

func scheduleKindIndex(kind protocol.ScheduleKind) int {
	for i, item := range scheduleKindOptions {
		if item.Kind == kind {
			return i
		}
	}
	return 1 // default "每天"
}

func scheduleKindFromIndex(idx int) protocol.ScheduleKind {
	if idx >= 0 && idx < len(scheduleKindOptions) {
		return scheduleKindOptions[idx].Kind
	}
	return protocol.ScheduleKindDaily
}

func scheduleMonthDayValues() []string {
	out := make([]string, 0, 32)
	for d := 1; d <= 31; d++ {
		out = append(out, strconv.Itoa(d))
	}
	out = append(out, "last")
	return out
}

func scheduleMonthDayLabel(v string) string {
	if v == "last" {
		return "月末最后一天"
	}
	return v + " 日"
}

func deriveScheduleTitle(instruction string) string {
	firstLine := strings.TrimSpace(instruction)
	if idx := strings.IndexAny(firstLine, "\r\n"); idx >= 0 {
		firstLine = strings.TrimSpace(firstLine[:idx])
	}
	if firstLine == "" {
		return "定时提醒"
	}
	r := []rune(firstLine)
	if len(r) <= 24 {
		return firstLine
	}
	return string(r[:24]) + "…"
}

func sortedSelectedWeekdays(m map[int]bool) []int {
	var out []int
	for d := 1; d <= 7; d++ {
		if m[d] {
			out = append(out, d)
		}
	}
	return out
}

func scheduleCardDisplayText(sc protocol.ScheduleDTO) string {
	if inst := strings.TrimSpace(sc.Instruction); inst != "" {
		return inst
	}
	if t := strings.TrimSpace(sc.Title); t != "" {
		return t
	}
	return "定时提醒"
}

func scheduleMaxActiveLimit(sh *ShellUI) int {
	if sh != nil && sh.App != nil && sh.App.AdminSettings != nil {
		if cfg := sh.App.AdminSettings.Get(); cfg != nil && cfg.SchedulePolicy.MaxActivePerUser > 0 {
			return cfg.SchedulePolicy.MaxActivePerUser
		}
	}
	return protocol.DefaultMaxActiveSchedulesPerUser
}

// renderInspectorSchedulesTab renders the V2.3 right Inspector "提醒" tab:
// - Top compact toolbar: "当前助手" (default) / "全部助手" toggle + "+ 新建提醒"
// - Active & paused cards (bot attribution + click-to-jump in "全部助手" view,
//   enable/pause switch, edit/delete buttons, soft amber 3-failure auto-paused reason)
// - Bottom collapsible "已完成提醒（N 条）" section (collapsed by default)
// - Zero-Cron Create/Edit centered modal with strict schedModalGen async race guard.
func renderInspectorSchedulesTab(sh *ShellUI, bot protocol.BotDTO, bindings chatViewBindings) {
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

	scopeAll := ui.NewSignal(false) // false = 当前助手 (default), true = 全部助手
	completedExpanded := ui.NewSignal(false)
	actionErr := ui.NewSignal("")
	togglingIDs := ui.NewSignalFunc(map[string]bool{}, nil)

	// Delete confirmation dialog state
	deleteConfirmOpen := ui.NewSignal(false)
	deleteTarget := ui.NewSignal[*protocol.ScheduleDTO](nil)

	// Zero-Cron Create / Edit modal state
	modalOpen := ui.NewSignal(false)
	sh.BindBlockingModal(modalOpen)
	sh.BindBlockingModal(deleteConfirmOpen)
	modalMode := ui.NewSignal("create") // "create" | "edit"
	editingID := ui.NewSignal("")
	targetBotID := ui.NewSignal(bot.ID)
	instructionSig := ui.NewSignal("")
	kindIdx := ui.NewSignal(1) // 0=一次性, 1=每天, 2=工作日, 3=每周, 4=每月
	dateSig := ui.NewSignal("")
	timeSig := ui.NewSignal("08:30")
	weekdaysSig := ui.NewSignalFunc(map[int]bool{1: true}, nil)
	monthDaySig := ui.NewSignal("1")
	silentSig := ui.NewSignal(false)
	modalErr := ui.NewSignal("")
	modalSaving := ui.NewSignal(false)

	// Reset open dialogs, busy flags, and generation on account switch / logout.
	userWatchInit := false
	ui.Watch(sh.App.CurrentUser.Get, func(_, _ *protocol.UserDTO) {
		if !userWatchInit {
			userWatchInit = true
			return
		}
		schedModalGen++
		modalOpen.Set(false)
		deleteConfirmOpen.Set(false)
		deleteTarget.Set(nil)
		modalSaving.Set(false)
		modalErr.Set("")
		actionErr.Set("")
		togglingIDs.Set(map[string]bool{})
	})

	defaultOnceDate := func() string {
		tz := sh.App.LocalTimezone()
		loc := model.LoadLocationOrLocal(tz)
		return time.Now().In(loc).AddDate(0, 0, 1).Format("2006-01-02")
	}

	resetModal := func() {
		schedModalGen++
		modalMode.Set("create")
		editingID.Set("")
		targetBotID.Set(bot.ID)
		instructionSig.Set("")
		kindIdx.Set(1)
		dateSig.Set(defaultOnceDate())
		timeSig.Set("08:30")
		weekdaysSig.Set(map[int]bool{1: true})
		monthDaySig.Set("1")
		silentSig.Set(false)
		modalErr.Set("")
		modalSaving.Set(false)
	}

	modalOpenInit := false
	ui.Watch(modalOpen.Get, func(on, _ bool) {
		if !modalOpenInit {
			modalOpenInit = true
			return
		}
		if !on {
			resetModal()
		}
	})

	hydrateFromSchedule := func(sc protocol.ScheduleDTO) {
		if sc.BotID != "" {
			targetBotID.Set(sc.BotID)
		} else {
			targetBotID.Set(bot.ID)
		}
		instructionSig.Set(scheduleCardDisplayText(sc))
		kindIdx.Set(scheduleKindIndex(sc.Kind))
		tz := sc.Timezone
		if strings.TrimSpace(tz) == "" {
			tz = sh.App.LocalTimezone()
		}
		loc := model.LoadLocationOrLocal(tz)
		if sc.RunAt != nil && !sc.RunAt.IsZero() {
			lt := sc.RunAt.In(loc)
			dateSig.Set(lt.Format("2006-01-02"))
			if strings.TrimSpace(sc.TimeOfDay) == "" {
				timeSig.Set(lt.Format("15:04"))
			} else {
				timeSig.Set(sc.TimeOfDay)
			}
		} else {
			dateSig.Set(defaultOnceDate())
			if strings.TrimSpace(sc.TimeOfDay) != "" {
				timeSig.Set(sc.TimeOfDay)
			} else {
				timeSig.Set("08:30")
			}
		}
		wdMap := map[int]bool{}
		for _, d := range sc.Weekdays {
			if d >= 1 && d <= 7 {
				wdMap[d] = true
			}
		}
		if len(wdMap) == 0 {
			wdMap[1] = true
		}
		weekdaysSig.Set(wdMap)
		if sc.LastDayOfMonth {
			monthDaySig.Set("last")
		} else if sc.DayOfMonth != nil && *sc.DayOfMonth >= 1 && *sc.DayOfMonth <= 31 {
			monthDaySig.Set(strconv.Itoa(*sc.DayOfMonth))
		} else {
			monthDaySig.Set("1")
		}
		silentSig.Set(sh.App.ScheduleMetaFor(sc.ID).SilentIfNoChange)
	}

	openCreateModal := func(prefill *protocol.ScheduleDTO) {
		resetModal()
		if prefill != nil {
			hydrateFromSchedule(*prefill)
			// Recreating a past one-off schedule defaults to tomorrow if its original run_at is in the past.
			if prefill.Kind == protocol.ScheduleKindOnce {
				dateSig.Set(defaultOnceDate())
			}
		}
		modalMode.Set("create")
		modalOpen.Set(true)
	}

	openEditModal := func(sc protocol.ScheduleDTO) {
		resetModal()
		hydrateFromSchedule(sc)
		modalMode.Set("edit")
		editingID.Set(sc.ID)
		modalOpen.Set(true)
	}

	jumpToBot := func(botID string) {
		if strings.TrimSpace(botID) == "" {
			return
		}
		if bindings.IsStandalone {
			if botID != bot.ID {
				sh.OpenStandaloneBotWindow(botID)
			}
			return
		}
		sh.ActiveRoute.Set(RouteChat)
		if sh.App.SelectedBotID.Peek() == botID {
			return
		}
		go func(id string) {
			_ = sh.App.SelectBot(context.Background(), id)
		}(botID)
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

	submitModal := func() {
		if modalSaving.Peek() {
			return
		}
		if sh.App.OfflineMode.Peek() {
			modalErr.Set("当前处于离线只读模式，无法保存提醒")
			return
		}
		inst := strings.TrimSpace(instructionSig.Peek())
		if inst == "" {
			modalErr.Set("请输入提醒内容或指令")
			return
		}
		kind := scheduleKindFromIndex(kindIdx.Peek())
		hhmm := strings.TrimSpace(timeSig.Peek())
		dateVal := strings.TrimSpace(dateSig.Peek())
		wds := sortedSelectedWeekdays(weekdaysSig.Peek())
		mdVal := strings.TrimSpace(monthDaySig.Peek())
		lastDay := mdVal == "last"
		var dom int
		if !lastDay && mdVal != "" {
			dom, _ = strconv.Atoi(mdVal)
		}
		tz := sh.App.LocalTimezone()

		nextAt, err := model.ComputeScheduleNextRunPreview(kind, dateVal, hhmm, wds, dom, lastDay, tz, time.Now())
		if err != nil {
			modalErr.Set(err.Error())
			return
		}

		// Canonicalize HH:MM as zero-padded "HH:MM"
		h, m, _ := model.ParseHHMM(hhmm)
		canonTime := fmt.Sprintf("%02d:%02d", h, m)
		title := deriveScheduleTitle(inst)

		modalErr.Set("")
		modalSaving.Set(true)
		schedModalGen++
		myGen := schedModalGen
		startUID := currentAccountID()
		mode := modalMode.Peek()
		editID := editingID.Peek()
		chosenBotID := strings.TrimSpace(targetBotID.Peek())
		if chosenBotID == "" {
			chosenBotID = bot.ID
		}
		silentIfNoChange := silentSig.Peek()

		go func() {
			var saveErr error
			if mode == "edit" && editID != "" {
				req := protocol.UpdateScheduleRequest{
					Title:       &title,
					Instruction: &inst,
					Kind:        &kind,
					Timezone:    &tz,
				}
				switch kind {
				case protocol.ScheduleKindOnce:
					u := nextAt.UTC()
					req.RunAt = &u
					req.TimeOfDay = &canonTime
				case protocol.ScheduleKindDaily, protocol.ScheduleKindWeekdays:
					req.TimeOfDay = &canonTime
				case protocol.ScheduleKindWeekly:
					req.TimeOfDay = &canonTime
					req.Weekdays = &wds
				case protocol.ScheduleKindMonthly:
					req.TimeOfDay = &canonTime
					req.LastDayOfMonth = &lastDay
					if !lastDay && dom >= 1 && dom <= 31 {
						d := dom
						req.DayOfMonth = &d
					}
				}
				silentVal := silentIfNoChange
				_, saveErr = sh.App.UpdateScheduleWithSilent(sh.App.SessionContext(), editID, req, &silentVal)
			} else {
				req := protocol.CreateScheduleRequest{
					BotID:       chosenBotID,
					Title:       title,
					Instruction: inst,
					Kind:        kind,
					Timezone:    tz,
				}
				switch kind {
				case protocol.ScheduleKindOnce:
					u := nextAt.UTC()
					req.RunAt = &u
					req.TimeOfDay = canonTime
				case protocol.ScheduleKindDaily, protocol.ScheduleKindWeekdays:
					req.TimeOfDay = canonTime
				case protocol.ScheduleKindWeekly:
					req.TimeOfDay = canonTime
					req.Weekdays = wds
				case protocol.ScheduleKindMonthly:
					req.TimeOfDay = canonTime
					req.LastDayOfMonth = lastDay
					if !lastDay && dom >= 1 && dom <= 31 {
						d := dom
						req.DayOfMonth = &d
					}
				}
				_, saveErr = sh.App.CreateScheduleWithSilent(sh.App.SessionContext(), req, silentIfNoChange)
			}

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
		// 1. Top Compact Toolbar: "当前助手" (default) | "全部助手" + "+ 新建提醒"
		ui.Row().Style(
			s.Width(s.Fill),
			s.Align(s.Center),
			s.Justify(s.SpaceBetween),
			s.Gap(8),
		).Children(func() {
			ui.Row().Style(
				s.Background(subtleFillColor()),
				s.Radius(999),
				s.Padding(2),
				s.Align(s.Center),
				s.Gap(2),
			).Children(func() {
				renderScheduleScopeBtn(scopeAll, "当前助手", false)
				renderScheduleScopeBtn(scopeAll, "全部助手", true)
			})

			ui.ButtonBase().
				Label("新建提醒").
				Style(
					s.Padding(5, 10),
					s.Radius(999),
					s.Background(elevatedSurfaceColor()),
					s.BorderWidth(1),
					s.BorderColor(btnBorderColor()),
					s.Hover(s.Background(hoverSurfaceColor())),
					s.Pressed(s.Scale(0.96)),
					ui.Animate(&ui.Transition{Colors: true, Pose: true, Animation: animPress120}),
				).
				OnClick(func() {
					openCreateModal(nil)
				}).
				Children(func() {
					ui.Text("+ 新建提醒").Style(
						s.FontSize(11.5),
						s.FontWeight(s.Medium),
						s.TextColor(s.Palette.Text),
					)
				})
		})

		ui.Show(func() bool { return actionErr.Get() != "" }, func() {
			flatInlineNoticeSig(s.Palette.Danger, dangerSoftColor(), actionErr)
		})

		// 2. Active & Paused Cards + Collapsible Completed Section
		ui.Dynamic(func() {
			all := sh.App.Schedules.Get()
			schedMeta := sh.App.ScheduleMeta.Get()
			showAll := scopeAll.Get()
			bots := sh.App.Bots.Get()
			botMap := make(map[string]protocol.BotDTO, len(bots))
			for _, bItem := range bots {
				botMap[bItem.ID] = bItem
			}

			filterList := func(in []protocol.ScheduleDTO) []protocol.ScheduleDTO {
				if showAll {
					return in
				}
				var out []protocol.ScheduleDTO
				for _, item := range in {
					if item.BotID == bot.ID {
						out = append(out, item)
					}
				}
				return out
			}

			activeList := filterList(all.Active)
			pausedList := filterList(all.Paused)
			completedList := filterList(all.Completed)
			visibleMain := make([]protocol.ScheduleDTO, 0, len(activeList)+len(pausedList))
			visibleMain = append(visibleMain, activeList...)
			visibleMain = append(visibleMain, pausedList...)

			if len(visibleMain) == 0 {
				ui.Box().Style(
					s.Width(s.Fill),
					s.Padding(22, 10),
					s.Align(s.Center),
					s.Justify(s.Center),
				).Children(func() {
					ui.Text("暂无提醒 · 可点击右上角新建，或在聊天里直接告诉我「每天早上 8 点提醒我…」").Style(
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
							showAll,
							botMap[sc.BotID],
							togglingIDs,
							func(on bool, revert func()) { toggleSchedule(sc, on, revert) },
							func() { openEditModal(sc) },
							func() {
								cp := sc
								deleteTarget.Set(&cp)
								deleteConfirmOpen.Set(true)
							},
							func() { jumpToBot(sc.BotID) },
						)
					}
				})
			}

			// 3. Bottom Collapsible "已完成提醒（N 条）"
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
									sh,
									sc,
									showAll,
									botMap[sc.BotID],
									func() { openCreateModal(&sc) },
									func() {
										cp := sc
										deleteTarget.Set(&cp)
										deleteConfirmOpen.Set(true)
									},
									func() { jumpToBot(sc.BotID) },
								)
							}
						})
					})
				})
			}
		})
	})

	// 4. Zero-Cron Create / Edit Schedule Modal (420px)
	ui.Dialog(modalOpen, func(el ui.Element) {
		el.Style(modalPanelStyle(420, 560))

		ui.Row().Style(s.Width(s.Fill), s.Align(s.Center), s.Justify(s.SpaceBetween)).Children(func() {
			ui.Text(func() string {
				if modalMode.Get() == "edit" {
					return "编辑提醒"
				}
				return "新建提醒"
			}).Style(s.FontSize(16), s.FontWeight(s.Semibold), s.TextColor(s.Palette.Text))

			renderIconButton(sh, "关闭提醒弹窗", "关闭", "xmark", svgClose, 13, false, func() {
				modalOpen.Set(false)
			})
		})

		// Active limit warning in Create mode
		ui.Dynamic(func() {
			if modalMode.Get() != "create" {
				return
			}
			activeCount := len(sh.App.Schedules.Get().Active)
			limit := scheduleMaxActiveLimit(sh)
			if activeCount >= limit {
				flatInlineNotice(
					reauthBadgeTextColor(),
					reauthBadgeBgColor(),
					fmt.Sprintf("活跃提醒已达上限（%d 条），请先暂停或删除部分提醒", limit),
				)
			}
		})

		// 1) Instruction textarea
		ui.Field("提醒内容 / 指令", func() {
			ui.TextArea(instructionSig).
				Placeholder("例如：每天早上汇总我今天的日程和未读重要邮件").
				Label("提醒内容").
				Style(s.Width(s.Fill), s.MinHeight(72), s.MaxHeight(120))
		})

		// 2) Bot selector (ONLY when creating from "全部助手" scope)
		ui.Dynamic(func() {
			if modalMode.Get() != "create" || !scopeAll.Get() {
				return
			}
			bots := sh.App.Bots.Get()
			if len(bots) == 0 {
				return
			}
			ids := make([]string, 0, len(bots))
			names := make(map[string]string, len(bots))
			for _, bItem := range bots {
				ids = append(ids, bItem.ID)
				names[bItem.ID] = bItem.Name
			}
			ui.Field("归属助手", func() {
				ui.SelectNamed(targetBotID, ids, func(id string) string {
					if name, ok := names[id]; ok {
						return name
					}
					return id
				}).Label("归属助手").Style(s.Width(s.Fill))
			})
		})

		// 3) Recurrence frequency (5 zero-Cron options: 一次性 | 每天 | 工作日 | 每周 | 每月)
		ui.Column().Style(s.Width(s.Fill), s.Gap(8)).Children(func() {
			ui.Text("重复周期").Style(s.FontSize(12), s.FontWeight(s.Medium), s.TextColor(s.Palette.TextMuted))
			ui.Row().Style(s.Width(s.Fill), s.Gap(6), s.Wrap(true)).Children(func() {
				for idx, opt := range scheduleKindOptions {
					i := idx
					label := opt.Label
					ui.ButtonBase().
						Label("周期" + label).
						Style(
							s.Padding(5, 11),
							s.Radius(999),
							s.BorderWidth(1),
							s.Dynamic(func() s.Attr {
								if kindIdx.Get() == i {
									return s.Of(
										s.Background(s.LightDark(s.Hex("#171717"), s.Hex("#F2F2F2"))),
										s.BorderColor(s.Transparent),
									)
								}
								return s.Of(
									s.Background(elevatedSurfaceColor()),
									s.BorderColor(btnBorderColor()),
								)
							}),
							s.Pressed(s.Scale(0.96)),
							ui.Animate(&ui.Transition{Colors: true, Pose: true, Animation: animPress120}),
						).
						OnClick(func() {
							kindIdx.Set(i)
							modalErr.Set("")
						}).
						Children(func() {
							ui.Text(label).Style(s.Dynamic(func() s.Attr {
								if kindIdx.Get() == i {
									return s.Of(
										s.FontSize(12),
										s.FontWeight(s.Medium),
										s.TextColor(s.LightDark(s.Hex("#FFFFFF"), s.Hex("#141414"))),
									)
								}
								return s.Of(
									s.FontSize(12),
									s.FontWeight(s.Medium),
									s.TextColor(s.Palette.Text),
								)
							}))
						})
				}
			})
		})

		// 4) Kind-specific Zero-Cron Time / Date / Weekday / MonthDay controls
		ui.Dynamic(func() {
			kind := scheduleKindFromIndex(kindIdx.Get())
			switch kind {
			case protocol.ScheduleKindOnce:
				ui.Row().Style(s.Width(s.Fill), s.Gap(10)).Children(func() {
					ui.Box().Style(s.Grow(1), s.MinWidth(0)).Children(func() {
						ui.Field("日期", func() {
							ui.TextInput(dateSig).Placeholder("YYYY-MM-DD").Label("提醒日期").Style(s.Width(s.Fill), tnumAttr())
						})
					})
					ui.Box().Style(s.Width(130)).Children(func() {
						ui.Field("时间", func() {
							ui.TextInput(timeSig).Placeholder("09:30").Label("提醒时间").Style(s.Width(s.Fill), tnumAttr())
						})
					})
				})

			case protocol.ScheduleKindDaily:
				ui.Field("时间", func() {
					ui.TextInput(timeSig).Placeholder("08:30").Label("提醒时间").Style(s.Width(150), tnumAttr())
				})

			case protocol.ScheduleKindWeekdays:
				ui.Row().Style(s.Width(s.Fill), s.Align(s.End), s.Gap(12)).Children(func() {
					ui.Box().Style(s.Width(150)).Children(func() {
						ui.Field("时间", func() {
							ui.TextInput(timeSig).Placeholder("09:00").Label("提醒时间").Style(s.Width(s.Fill), tnumAttr())
						})
					})
					ui.Box().Style(
						s.Padding(6, 10),
						s.Radius(8),
						s.Background(subtleFillColor()),
					).Children(func() {
						ui.Text("周一至周五").Style(s.FontSize(12), s.TextColor(s.Palette.TextMuted))
					})
				})

			case protocol.ScheduleKindWeekly:
				ui.Column().Style(s.Width(s.Fill), s.Gap(8)).Children(func() {
					ui.Text("重复星期").Style(s.FontSize(12), s.FontWeight(s.Medium), s.TextColor(s.Palette.TextMuted))
					ui.Row().Style(s.Width(s.Fill), s.Gap(6)).Children(func() {
						for _, wp := range scheduleWeekdayPills {
							iso := wp.ISO
							short := wp.Short
							full := wp.Label
							ui.ButtonBase().
								Label(full).
								Style(
									s.Size(34),
									s.Radius(999),
									s.Align(s.Center),
									s.Justify(s.Center),
									s.BorderWidth(1),
									s.Dynamic(func() s.Attr {
										if weekdaysSig.Get()[iso] {
											return s.Of(
												s.Background(s.Palette.Accent),
												s.BorderColor(s.Transparent),
											)
										}
										return s.Of(
											s.Background(elevatedSurfaceColor()),
											s.BorderColor(btnBorderColor()),
										)
									}),
									s.Pressed(s.Scale(0.94)),
									ui.Animate(&ui.Transition{Colors: true, Pose: true, Animation: animPress120}),
								).
								OnClick(func() {
									cur := weekdaysSig.Peek()
									next := make(map[int]bool, len(cur)+1)
									for k, v := range cur {
										if v {
											next[k] = true
										}
									}
									if next[iso] {
										delete(next, iso)
									} else {
										next[iso] = true
									}
									weekdaysSig.Set(next)
									modalErr.Set("")
								}).
								Children(func() {
									ui.Text(short).Style(s.Dynamic(func() s.Attr {
										if weekdaysSig.Get()[iso] {
											return s.Of(s.FontSize(12), s.FontWeight(s.Semibold), s.TextColor(s.Palette.AccentText))
										}
										return s.Of(s.FontSize(12), s.FontWeight(s.Medium), s.TextColor(s.Palette.Text))
									}))
								})
						}
					})
					ui.Field("时间", func() {
						ui.TextInput(timeSig).Placeholder("09:00").Label("提醒时间").Style(s.Width(150), tnumAttr())
					})
				})

			case protocol.ScheduleKindMonthly:
				ui.Row().Style(s.Width(s.Fill), s.Gap(10)).Children(func() {
					ui.Box().Style(s.Grow(1), s.MinWidth(0)).Children(func() {
						ui.Field("每月日期", func() {
							ui.SelectNamed(monthDaySig, scheduleMonthDayValues(), scheduleMonthDayLabel).
								Label("每月日期").
								Style(s.Width(s.Fill))
						})
					})
					ui.Box().Style(s.Width(130)).Children(func() {
						ui.Field("时间", func() {
							ui.TextInput(timeSig).Placeholder("09:00").Label("提醒时间").Style(s.Width(s.Fill), tnumAttr())
						})
					})
				})
			}
		})

		// 4.5) V2.5-A Silent-if-no-change option (independent checkbox, default unchecked)
		ui.Column().Style(s.Width(s.Fill), s.Gap(4), s.PaddingTop(2)).Children(func() {
			ui.Checkbox(silentSig, "无异常或无新内容时静默不打扰").
				Label("无异常或无新内容时静默不打扰")
			ui.Show(silentSig, func() {
				ui.Text("例行检查无变化时仅记录巡检时间，不发消息也不弹通知").Style(
					s.FontSize(11.5),
					s.TextColor(s.Palette.TextMuted),
					s.LineHeight(1.45),
					s.PaddingLeft(22),
					ui.Animate(&ui.Transition{Opacity: true, Animation: animHover140}),
					s.Enter(s.Opacity(0)),
				)
			})
		})

		// 5) Local Timezone & Next Trigger Preview
		ui.Text(func() string {
			tz := sh.App.LocalTimezone()
			kind := scheduleKindFromIndex(kindIdx.Get())
			wds := sortedSelectedWeekdays(weekdaysSig.Get())
			mdVal := strings.TrimSpace(monthDaySig.Get())
			lastDay := mdVal == "last"
			var dom int
			if !lastDay && mdVal != "" {
				dom, _ = strconv.Atoi(mdVal)
			}
			nextAt, err := model.ComputeScheduleNextRunPreview(kind, dateSig.Get(), timeSig.Get(), wds, dom, lastDay, tz, time.Now())
			if err != nil {
				return fmt.Sprintf("按本地时间（%s）执行 · %s", tz, err.Error())
			}
			prefix := "首次"
			if modalMode.Get() == "edit" {
				prefix = "下次"
			}
			loc := model.LoadLocationOrLocal(tz)
			return fmt.Sprintf("按本地时间（%s）执行 · %s：%s", tz, prefix, model.FormatLocalTriggerTime(nextAt, loc, time.Now()))
		}).Style(
			s.FontSize(11.5),
			s.TextColor(textTertiaryColor()),
			s.LineHeight(1.45),
			tnumAttr(),
		)

		ui.Show(func() bool { return modalErr.Get() != "" }, func() {
			flatInlineNoticeSig(s.Palette.Danger, dangerSoftColor(), modalErr)
		})

		dialogFooter(
			sh,
			func() {
				ghostActionBtn(sh, "取消", func() {
					modalOpen.Set(false)
				})
			},
			func() {
				primaryActionBtn(sh, "保存", modalSaving, submitModal)
			},
		)
	})

	// 5. Delete Schedule Confirmation Dialog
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
				go func() {
					err := sh.App.DeleteSchedule(sh.App.SessionContext(), id)
					if err != nil {
						sh.App.RunOnUI(func() {
							if tabAlive && currentAccountID() == startUID {
								actionErr.Set(formatAdminAPIError(err))
							}
						})
					}
				}()
			},
		},
	)
}

func renderScheduleScopeBtn(scopeAll *ui.Signal[bool], label string, isAll bool) {
	ui.ButtonBase().
		Label("提醒范围" + label).
		Style(
			s.Padding(4, 9),
			s.Radius(999),
			s.Dynamic(func() s.Attr {
				if scopeAll.Get() == isAll {
					return sidebarSelectedStyle()
				}
				return s.Background(s.Transparent)
			}),
			ui.Animate(&ui.Transition{Colors: true, Shadow: true, Animation: animPress120}),
		).
		OnClick(func() {
			scopeAll.Set(isAll)
		}).
		Children(func() {
			ui.Text(label).Style(s.Dynamic(func() s.Attr {
				if scopeAll.Get() == isAll {
					return s.Of(s.FontSize(11.5), s.FontWeight(s.Semibold), s.TextColor(s.Palette.Text))
				}
				return s.Of(s.FontSize(11.5), s.FontWeight(s.Medium), s.TextColor(s.Palette.TextMuted))
			}))
		})
}

func renderScheduleCard(
	sh *ShellUI,
	sc protocol.ScheduleDTO,
	meta model.ScheduleV25Meta,
	showBotBadge bool,
	botMeta protocol.BotDTO,
	togglingIDs *ui.Signal[map[string]bool],
	onToggle func(bool, func()),
	onEdit func(),
	onDelete func(),
	onJumpBot func(),
) {
	isPaused := sc.Status == protocol.ScheduleStatusPaused
	isActive := sc.Status == protocol.ScheduleStatusActive
	swSig := ui.NewSignal(isActive)
	swInit := false
	swReverting := false
	ui.Watch(swSig.Get, func(on, prev bool) {
		if !swInit {
			swInit = true
			return
		}
		if swReverting {
			swReverting = false
			return
		}
		if on == prev {
			return
		}
		onToggle(on, func() {
			swReverting = true
			swSig.Set(!on)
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

	botName := strings.TrimSpace(sc.BotName)
	botIcon := sc.BotAvatarIcon
	botColor := sc.BotAvatarColor
	if botMeta.ID != "" {
		if strings.TrimSpace(botMeta.Name) != "" {
			botName = botMeta.Name
		}
		botIcon = botMeta.AvatarIcon
		botColor = botMeta.AvatarColor
	}
	if botName == "" {
		botName = "助手"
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
		s.BorderWidth(1),
		s.BorderColor(insetGroupBorderColor()),
		s.Padding(11, 12),
		s.Gap(6),
	).Children(func() {
		// In "全部助手" view: show 18px tinted Bot scene-symbol icon + Bot name, click jumps directly to that Bot.
		if showBotBadge {
			ui.ButtonBase().
				Label("跳转助手 " + botName).
				Style(
					s.Width(s.Fill),
					s.Align(s.Center),
					s.Justify(s.SpaceBetween),
					s.Padding(2, 4),
					s.Radius(6),
					s.Hover(s.Background(insetRowHoverColor())),
					ui.Animate(&ui.Transition{Colors: true, Animation: animPress120}),
				).
				OnClick(onJumpBot).
				Children(func() {
					ui.Row().Style(s.Align(s.Center), s.Gap(6), s.MinWidth(0), s.Grow(1)).Children(func() {
						renderBotAvatar(botIcon, botColor, 18, 16)
						ui.Text(botName).Style(
							s.FontSize(11.5),
							s.FontWeight(s.Medium),
							s.TextColor(s.Palette.TextMuted),
							s.SingleLine(true),
						)
					})
					renderIcon(sh, "chevron.right", svgChevronRight, 11, textTertiaryColor())
				})
		}

		// Main row: instruction summary + frequency/next trigger on left, compact switch on right
		ui.Row().Style(
			s.Width(s.Fill),
			s.Align(s.Start),
			s.Justify(s.SpaceBetween),
			s.Gap(8),
		).Children(func() {
			ui.Column().Style(s.Grow(1), s.MinWidth(0), s.Gap(4)).Children(func() {
				ui.Text(truncateText(scheduleCardDisplayText(sc), 64)).Style(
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

			ui.Box().Style(s.NoShrink(true), s.PaddingTop(1)).Children(func() {
				sw := fairySwitch(swSig, "").Label("启停提醒 " + truncateText(scheduleCardDisplayText(sc), 12))
				sw.Disabled(func() bool {
					return sh.App.OfflineMode.Get() || togglingIDs.Get()[sc.ID]
				})
			})
		})

		// Compact edit / delete action bar
		ui.Row().Style(
			s.Width(s.Fill),
			s.Align(s.Center),
			s.Justify(s.End),
			s.Gap(4),
		).Children(func() {
			renderIconButton(sh, "编辑提醒", "编辑提醒", "pencil", svgPencil, 12.5, false, onEdit)
			renderIconButton(sh, "删除提醒", "删除提醒", "trash", svgTrash, 12.5, false, onDelete)
		})

		// Soft amber banner when automatically paused after 3 consecutive failures
		if autoPausedNotice != "" {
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
		}
	})
}

func renderCompletedScheduleCard(
	sh *ShellUI,
	sc protocol.ScheduleDTO,
	showBotBadge bool,
	botMeta protocol.BotDTO,
	onRecreate func(),
	onDelete func(),
	onJumpBot func(),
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

	botName := strings.TrimSpace(sc.BotName)
	botIcon := sc.BotAvatarIcon
	botColor := sc.BotAvatarColor
	if botMeta.ID != "" {
		if strings.TrimSpace(botMeta.Name) != "" {
			botName = botMeta.Name
		}
		botIcon = botMeta.AvatarIcon
		botColor = botMeta.AvatarColor
	}
	if botName == "" {
		botName = "助手"
	}

	ui.Column().Label("已完成提醒卡片").Style(
		s.Width(s.Fill),
		s.Radius(10),
		s.Background(insetGroupBgColor()),
		s.BorderWidth(1),
		s.BorderColor(insetGroupBorderColor()),
		s.Padding(9, 11),
		s.Gap(5),
		s.Opacity(0.84),
	).Children(func() {
		if showBotBadge {
			ui.ButtonBase().
				Label("跳转助手 " + botName).
				Style(
					s.Width(s.Fill),
					s.Align(s.Center),
					s.Justify(s.Start),
					s.Gap(6),
					s.Padding(1, 2),
					s.Radius(5),
					s.Hover(s.Background(insetRowHoverColor())),
				).
				OnClick(onJumpBot).
				Children(func() {
					renderBotAvatar(botIcon, botColor, 16, 14)
					ui.Text(botName).Style(s.FontSize(11), s.TextColor(s.Palette.TextMuted), s.SingleLine(true))
				})
		}

		ui.Text(truncateText(scheduleCardDisplayText(sc), 64)).Style(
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

		ui.Row().Style(
			s.Width(s.Fill),
			s.Align(s.Center),
			s.Justify(s.End),
			s.Gap(6),
		).Children(func() {
			textLinkBtn("再次创建", s.Palette.Accent, onRecreate)
			renderIconButton(sh, "删除已完成提醒", "删除提醒", "trash", svgTrash, 12, false, onDelete)
		})
	})
}
