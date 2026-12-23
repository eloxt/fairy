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

// renderMemoryPanel is shared by both Bot Inspector (MemoryScopeBot) and Global Profile (MemoryScopeGlobal).
func renderMemoryPanel(sh *ShellUI, scope protocol.MemoryScope, botID *string, panel *model.MemoryPanelState) {
	tierFilter := ui.NewSignal("all") // "all" | "hot" | "cold"
	createOpen := ui.NewSignal(false)
	revisionsOpen := ui.NewSignal(false)
	blocklistOpen := ui.NewSignal(false)

	editOpen := ui.NewSignal(false)
	editingMem := ui.NewSignalFunc[*protocol.MemoryDTO](nil, nil)
	editContent := ui.NewSignal("")
	editPinned := ui.NewSignal(false)
	editTTLDays := ui.NewSignal("")
	editClearExpiry := ui.NewSignal(false)

	createContent := ui.NewSignal("")
	createPinned := ui.NewSignal(false)
	createTTLDays := ui.NewSignal("")

	title := "Bot 专属记忆"
	if scope == protocol.MemoryScopeGlobal {
		title = "全局个人画像（跨所有 Bot 共享）"
	}

	ui.Column().Style(s.Width(s.Fill), s.Gap(10)).Children(func() {
		// Title + Actions
		ui.Row().Style(s.Align(s.Center), s.Justify(s.SpaceBetween), s.Gap(6)).Children(func() {
			ui.Text(title).Style(s.FontSize(14), s.FontWeight(s.Bold))
			ui.Row().Style(s.Gap(4)).Children(func() {
				ui.PrimaryButton("+ 新增").OnClick(func() { createOpen.Set(true) })
				ui.Button("历史").OnClick(func() { revisionsOpen.Set(true) })
				ui.Button("黑名单").OnClick(func() { blocklistOpen.Set(true) })
			})
		})

		// Capacity Meter (ui.Meter: >=80% yellow warning, >=100% red soft-buffer)
		ui.Dynamic(func() {
			b := panel.Budget.Get()
			maxTok := b.MaxTokens
			if maxTok <= 0 {
				maxTok = 2500
			}
			maxCnt := b.MaxCount
			if maxCnt <= 0 {
				maxCnt = 100
			}
			ratio := b.UsageRatio
			if ratio == 0 && b.UsedTokens > 0 {
				ratio = float64(b.UsedTokens) / float64(maxTok)
			}
			if ratio > 1.2 {
				ratio = 1.2
			}

			ui.Column().Style(cardStyle(), s.Gap(6), s.Padding(10)).Children(func() {
				ui.Row().Style(s.Align(s.Center), s.Justify(s.SpaceBetween)).Children(func() {
					ui.Text("热记忆容量").Style(s.FontSize(12), s.FontWeight(s.Medium))
					ui.Textf("%d / %d tokens · %d / %d 条", b.UsedTokens, maxTok, b.UsedCount, maxCnt).Style(
						s.FontSize(11),
						s.TextColor(s.Palette.TextMuted),
					)
				})
				ui.Meter(ratio, 0, 1.2, &ui.MeterLevels{Warning: 0.8, Critical: 1.0}).
					Label("热记忆容量").
					Style(s.Width(s.Fill), s.Height(8))

				if b.InSoftBuffer || ratio >= 1.0 {
					ui.Text("已超出常规上限进入软缓冲区间，自动记忆提取已暂停，手动新增仍在缓冲上限内可用，建议清理或归档旧记忆。").Style(
						s.FontSize(11),
						s.TextColor(s.Palette.Danger),
					)
				} else if b.Warning || ratio >= 0.8 {
					ui.Text("热记忆已达 80% 预警线，建议定期清理或置顶关键信息。").Style(
						s.FontSize(11),
						s.TextColor(s.Palette.Warning),
					)
				}
			})
		})

		// Panel Error Banner (including ERR_MEMORY_BUDGET_EXCEEDED)
		ui.Show(func() bool { return panel.Error.Get() != "" }, func() {
			ui.Box().Style(subtleBannerStyle(s.Palette.Danger)).Children(func() {
				ui.Text(panel.Error).Style(s.FontSize(12), s.TextColor(s.Palette.Danger))
			})
		})

		// Tier filter bar
		ui.Row().Style(s.Gap(6)).Children(func() {
			filterBtn := func(id, label string) {
				ui.Button(label).Style(
					s.FontSize(11),
					s.When(func() bool { return tierFilter.Get() == id },
						s.Background(s.Palette.Accent),
						s.TextColor(s.Palette.AccentText),
					),
				).OnClick(func() { tierFilter.Set(id) })
			}
			filterBtn("all", "全部")
			filterBtn("hot", "热记忆")
			filterBtn("cold", "冷记忆")
		})

		// Memory cards
		ui.Dynamic(func() {
			mems := panel.Memories.Get()
			f := tierFilter.Get()
			var visible []protocol.MemoryDTO
			for _, m := range mems {
				if f == "hot" && m.Tier != protocol.MemoryTierHot {
					continue
				}
				if f == "cold" && m.Tier != protocol.MemoryTierCold {
					continue
				}
				visible = append(visible, m)
			}
			if len(visible) == 0 {
				ui.Text("暂无记忆条目").Style(s.FontSize(12), s.TextColor(s.Palette.TextMuted), s.Padding(12, 4))
				return
			}
			ui.Column().Style(s.Width(s.Fill), s.Gap(8)).Children(func() {
				for _, item := range visible {
					mem := item
					ui.Column().Style(cardStyle(), s.Padding(10), s.Gap(6)).Children(func() {
						ui.Text(mem.Content).Style(s.FontSize(13), s.LineHeight(1.45))
						ui.Row().Style(s.Align(s.Center), s.Justify(s.SpaceBetween), s.Gap(6), s.Wrap(true)).Children(func() {
							ui.Row().Style(s.Align(s.Center), s.Gap(4)).Children(func() {
								if mem.IsPinned {
									ui.Badge("已置顶").Style(s.Background(s.Palette.Accent), s.TextColor(s.Palette.AccentText))
								}
								ui.Badge(string(mem.Tier))
								ui.Badge(string(mem.Source))
								ui.Textf("v%d", mem.Version).Style(s.FontSize(10), s.TextColor(s.Palette.TextMuted))
								if mem.ExpiresAt != nil {
									ui.Textf("到期 %s", mem.ExpiresAt.Local().Format("01-02")).Style(s.FontSize(10), s.TextColor(s.Palette.Warning))
								}
							})
							ui.Row().Style(s.Gap(4)).Children(func() {
								ui.Button("编辑").Style(s.FontSize(11)).OnClick(func() {
									cp := mem
									editingMem.Set(&cp)
									editContent.Set(cp.Content)
									editPinned.Set(cp.IsPinned)
									editTTLDays.Set("")
									editClearExpiry.Set(false)
									editOpen.Set(true)
								})
								pinTxt := "置顶"
								if mem.IsPinned {
									pinTxt = "取消置顶"
								}
								ui.Button(pinTxt).Style(s.FontSize(11)).OnClick(func() {
									go func() {
										_, _ = sh.App.UpdateMemory(context.Background(), mem, mem.Content, !mem.IsPinned, mem.ExpiresAt, false)
									}()
								})
								ui.Button("删除").Style(s.FontSize(11), s.TextColor(s.Palette.Danger)).OnClick(func() {
									go func() { _ = sh.App.DeleteMemory(context.Background(), mem) }()
								})
							})
						})
					})
				}
			})
		})
	})

	// Create Memory Dialog
	ui.Dialog(createOpen, func(el ui.Element) {
		el.Style(s.Width(440), s.Padding(20), s.Gap(12))
		ui.Text("新增记忆 · "+title).Style(s.FontSize(16), s.FontWeight(s.Bold))
		ui.TextArea(createContent).Lines(3, 6).Placeholder("输入希望助手长期记住的事实或偏好…").Label("记忆内容")
		ui.Checkbox(createPinned, "置顶该记忆（防止自动归档为冷记忆）")
		ui.TextInput(createTTLDays).Placeholder("可选：有效期天数（留空表示长期有效）").Label("有效期（天）")
		ui.Row().Style(s.Justify(s.End), s.Gap(8)).Children(func() {
			ui.Button("取消").OnClick(func() { createOpen.Set(false) })
			ui.PrimaryButton("保存").OnClick(func() {
				text := strings.TrimSpace(createContent.Peek())
				if text == "" {
					return
				}
				var exp *time.Time
				if d, err := strconv.Atoi(strings.TrimSpace(createTTLDays.Peek())); err == nil && d > 0 {
					t := time.Now().UTC().AddDate(0, 0, d)
					exp = &t
				}
				req := protocol.CreateMemoryRequest{
					Scope:     scope,
					BotID:     botID,
					Content:   text,
					IsPinned:  createPinned.Peek(),
					ExpiresAt: exp,
				}
				go func() {
					if _, err := sh.App.CreateMemory(context.Background(), req); err == nil {
						sh.App.RunOnUI(func() {
							createContent.Set("")
							createPinned.Set(false)
							createTTLDays.Set("")
							createOpen.Set(false)
						})
					}
				}()
			})
		})
	})

	// Edit Memory Dialog (optimistic lock: 409 triggers MemoryConflictDialog without discarding draft)
	ui.Dialog(editOpen, func(el ui.Element) {
		el.Style(s.Width(460), s.Padding(20), s.Gap(12))
		ui.Text("编辑记忆").Style(s.FontSize(16), s.FontWeight(s.Bold))
		ui.TextArea(editContent).Lines(3, 6).Label("记忆内容")
		ui.Checkbox(editPinned, "置顶该记忆")
		ui.TextInput(editTTLDays).Placeholder("可选：重新设置有效期天数").Label("更新有效期（天）")
		ui.Checkbox(editClearExpiry, "清除过期时间（改为永久有效）")
		ui.Row().Style(s.Justify(s.End), s.Gap(8)).Children(func() {
			ui.Button("取消").OnClick(func() { editOpen.Set(false) })
			ui.PrimaryButton("保存修改").OnClick(func() {
				mem := editingMem.Peek()
				if mem == nil {
					return
				}
				var exp *time.Time
				if d, err := strconv.Atoi(strings.TrimSpace(editTTLDays.Peek())); err == nil && d > 0 {
					t := time.Now().UTC().AddDate(0, 0, d)
					exp = &t
				}
				clearExp := editClearExpiry.Peek()
				draftText := strings.TrimSpace(editContent.Peek())
				pinned := editPinned.Peek()
				go func() {
					_, err := sh.App.UpdateMemory(context.Background(), *mem, draftText, pinned, exp, clearExp)
					sh.App.RunOnUI(func() {
						if err == nil || sh.App.MemoryConflict.Peek() != nil {
							editOpen.Set(false)
						}
					})
				}()
			})
		})
	})

	// Revisions History Dialog
	ui.Dialog(revisionsOpen, func(el ui.Element) {
		el.Style(s.Width(540), s.MaxHeight(520), s.Padding(20), s.Gap(12))
		ui.Row().Style(s.Align(s.Center), s.Justify(s.SpaceBetween)).Children(func() {
			ui.Text("记忆修订历史与一键撤销").Style(s.FontSize(16), s.FontWeight(s.Bold))
			ui.Button("关闭").OnClick(func() { revisionsOpen.Set(false) })
		})
		ui.ScrollView().Style(s.Grow(1), s.Width(s.Fill), s.MaxHeight(400)).Children(func() {
			ui.Dynamic(func() {
				revs := panel.Revisions.Get()
				if len(revs) == 0 {
					ui.Text("暂无修订记录").Style(s.FontSize(12), s.TextColor(s.Palette.TextMuted))
					return
				}
				ui.Column().Style(s.Gap(8)).Children(func() {
					for _, rv := range revs {
						rev := rv
						ui.Row().Style(cardStyle(), s.Padding(10), s.Align(s.Center), s.Justify(s.SpaceBetween), s.Gap(8)).Children(func() {
							ui.Column().Style(s.Gap(2), s.Grow(1)).Children(func() {
								ui.Row().Style(s.Gap(6), s.Align(s.Center)).Children(func() {
									ui.Badge(string(rev.Action))
									ui.Text(string(rev.Actor)).Style(s.FontSize(11), s.TextColor(s.Palette.TextMuted))
									ui.Text(formatShortTime(rev.CreatedAt)).Style(s.FontSize(11), s.TextColor(s.Palette.TextMuted))
								})
								if rev.RevertedByRevisionID != nil {
									ui.Text("已撤销").Style(s.FontSize(11), s.TextColor(s.Palette.TextMuted))
								}
							})
							if rev.RevertedByRevisionID == nil && rev.Action != protocol.MemoryActionRevert {
								ui.Button("一键撤销").OnClick(func() {
									go func() { _ = sh.App.RevertRevision(context.Background(), rev.ID, scope, botID) }()
								})
							}
						})
					}
				})
			})
		})
	})

	// Blocklist Dialog ("不再记住" rules)
	ui.Dialog(blocklistOpen, func(el ui.Element) {
		el.Style(s.Width(520), s.MaxHeight(480), s.Padding(20), s.Gap(12))
		ui.Row().Style(s.Align(s.Center), s.Justify(s.SpaceBetween)).Children(func() {
			ui.Text("记忆黑名单（不再自动提取以下内容）").Style(s.FontSize(16), s.FontWeight(s.Bold))
			ui.Button("关闭").OnClick(func() { blocklistOpen.Set(false) })
		})
		ui.ScrollView().Style(s.Grow(1), s.Width(s.Fill), s.MaxHeight(360)).Children(func() {
			ui.Dynamic(func() {
				items := panel.Blocklist.Get()
				if len(items) == 0 {
					ui.Text("暂无黑名单规则").Style(s.FontSize(12), s.TextColor(s.Palette.TextMuted))
					return
				}
				ui.Column().Style(s.Gap(8)).Children(func() {
					for _, bi := range items {
						item := bi
						ui.Row().Style(cardStyle(), s.Padding(10), s.Align(s.Center), s.Justify(s.SpaceBetween), s.Gap(8)).Children(func() {
							ui.Column().Style(s.Gap(3), s.Grow(1)).Children(func() {
								ui.Text(item.IntentText).Style(s.FontSize(13), s.FontWeight(s.Medium))
								if len(item.NormalizedKeywords) > 0 {
									ui.Text("关键词："+strings.Join(item.NormalizedKeywords, ", ")).Style(s.FontSize(11), s.TextColor(s.Palette.TextMuted))
								}
							})
							ui.Button("删除规则").Style(s.TextColor(s.Palette.Danger)).OnClick(func() {
								go func() { _ = sh.App.DeleteBlocklistItem(context.Background(), item) }()
							})
						})
					}
				})
			})
		})
	})
}

// renderMemoryConflictDialog renders the 409 Optimistic Lock Conflict modal preserving user's draft.
func renderMemoryConflictDialog(sh *ShellUI) {
	open := ui.NewSignal(false)
	ui.Watch(func() bool { return sh.App.MemoryConflict.Get() != nil }, func(hasConflict, _ bool) {
		open.Set(hasConflict)
	})

	ui.Dialog(open, func(el ui.Element) {
		el.Style(s.Width(580), s.Padding(22), s.Gap(14))
		ui.Dynamic(func() {
			c := sh.App.MemoryConflict.Get()
			if c == nil {
				return
			}
			ui.Text("记忆保存冲突（409 版本冲突）").Style(s.FontSize(17), s.FontWeight(s.Bold), s.TextColor(s.Palette.Warning))
			ui.Text("该记忆已在其他设备或后台被更新。系统已完整保留您的未保存草稿，请选择处理方式：").Style(s.FontSize(12), s.TextColor(s.Palette.TextMuted))

			ui.Row().Style(s.Width(s.Fill), s.Gap(12)).Children(func() {
				ui.Column().Style(cardStyle(), s.Grow(1), s.Gap(6)).Children(func() {
					ui.Text("您的本地草稿（未丢失）").Style(s.FontSize(12), s.FontWeight(s.Bold), s.TextColor(s.Palette.Accent))
					ui.Text(c.DraftContent).Style(s.FontSize(13), s.LineHeight(1.4))
				})
				ui.Column().Style(cardStyle(), s.Grow(1), s.Gap(6)).Children(func() {
					ui.Textf("服务端最新版本 (v%d)", c.ServerLatest.Version).Style(s.FontSize(12), s.FontWeight(s.Bold))
					ui.Text(c.ServerLatest.Content).Style(s.FontSize(13), s.LineHeight(1.4))
				})
			})

			ui.Row().Style(s.Justify(s.End), s.Gap(8), s.MarginTop(4)).Children(func() {
				ui.Button("放弃草稿，采用服务端最新").OnClick(func() {
					sh.App.ResolveMemoryConflictUseLatest(context.Background())
				})
				ui.PrimaryButton(fmt.Sprintf("基于 v%d 覆盖提交我的草稿", c.ServerLatest.Version)).OnClick(func() {
					go func() { _ = sh.App.ResolveMemoryConflictOverwrite(context.Background()) }()
				})
			})
		})
	})
}
