package main

import (
	"context"
	"errors"
	"fmt"
	"strconv"
	"strings"
	"time"
	"unicode/utf8"

	s "github.com/egoist/mygo/style"
	"github.com/egoist/mygo/ui"

	"github.com/eloxt/fairy/desktop/model"
	"github.com/eloxt/fairy/shared/protocol"
)

const (
	memorySoftWarnRunes  = 400
	memoryHardLimitRunes = 1000
)

func looksLikeSecretContent(text string) bool {
	lower := strings.ToLower(text)
	for _, marker := range []string{
		"sk-", "ghp_", "gho_", "aiza", "akia", "-----begin ", "bearer ", "api_key=", "apikey=", "password=", "secret=",
	} {
		if strings.Contains(lower, marker) {
			return true
		}
	}
	return false
}

func formatMemoryActionError(err error) string {
	if err == nil {
		return ""
	}
	var apiErr *model.APIError
	if errors.As(err, &apiErr) && apiErr.Code == protocol.ErrMemoryBudgetExceeded {
		return "热记忆容量已满（含 +20% 软缓冲上限），无法保存。请先精简、删除或取消部分置顶记忆后再试。"
	}
	return err.Error()
}

func renderMemoryLengthAndSecretHints(contentSig *ui.Signal[string]) {
	ui.Dynamic(func() {
		txt := contentSig.Get()
		n := utf8.RuneCountInString(txt)
		countColor := s.Palette.TextMuted
		if n > memoryHardLimitRunes {
			countColor = s.Palette.Danger
		} else if n > memorySoftWarnRunes {
			countColor = s.Palette.Warning
		}
		ui.Row().Style(s.Width(s.Fill), s.Align(s.Center), s.Justify(s.SpaceBetween)).Children(func() {
			ui.Text("单条记忆上限 1,000 字符（超过 400 字建议精简）").Style(s.FontSize(11), s.TextColor(s.Palette.TextMuted))
			ui.Textf("%d / %d", n, memoryHardLimitRunes).Style(s.FontSize(11), s.FontWeight(s.Medium), s.TextColor(countColor))
		})

		if n > memoryHardLimitRunes {
			ui.Box().Style(subtleBannerStyle(s.Palette.Danger)).Children(func() {
				ui.Textf("内容已超出 1,000 字符上限（当前 %d 字），请精简至 1,000 字以内后再保存。", n).Style(
					s.FontSize(12), s.TextColor(s.Palette.Danger),
				)
			})
		} else if n > memorySoftWarnRunes {
			ui.Box().Style(subtleBannerStyle(s.Palette.Warning)).Children(func() {
				ui.Textf("当前内容已超过 400 字（%d 字），建议精简为更短的要点以节省热记忆预算。", n).Style(
					s.FontSize(12), s.TextColor(s.Palette.Warning),
				)
			})
		}

		if looksLikeSecretContent(txt) {
			ui.Box().Style(subtleBannerStyle(s.Palette.Warning)).Children(func() {
				ui.Text("提示：检测到内容疑似包含密钥或凭据，保存时服务端将自动脱敏处理。").Style(
					s.FontSize(12), s.TextColor(s.Palette.Warning),
				)
			})
		}
	})
}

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
	editErr := ui.NewSignal("")

	createContent := ui.NewSignal("")
	createPinned := ui.NewSignal(false)
	createTTLDays := ui.NewSignal("")
	createErr := ui.NewSignal("")

	title := "Bot 专属记忆"
	if scope == protocol.MemoryScopeGlobal {
		title = "全局个人画像（跨所有 Bot 共享）"
	}

	ui.Column().Style(s.Width(s.Fill), s.Gap(10)).Children(func() {
		// Title + Actions
		ui.Row().Style(s.Align(s.Center), s.Justify(s.SpaceBetween), s.Gap(6)).Children(func() {
			ui.Text(title).Style(s.FontSize(14), s.FontWeight(s.Bold))
			ui.Row().Style(s.Gap(4)).Children(func() {
				ui.PrimaryButton("+ 新增").OnClick(func() {
					createErr.Set("")
					createOpen.Set(true)
				})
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
					ui.Text("热记忆已超预算，已暂停后台自动学习，请精简或取消部分置顶后恢复（手动新增仍在 +20% 软缓冲上限内可用）。").Style(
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

		// Panel Warning Banner (redacted_secrets / soft_length_warn from CreateMemory)
		ui.Show(func() bool { return panel.Warning.Get() != "" }, func() {
			ui.Row().Style(subtleBannerStyle(s.Palette.Warning), s.Align(s.Center), s.Justify(s.SpaceBetween), s.Gap(8)).Children(func() {
				ui.Text(panel.Warning).Style(s.FontSize(12), s.TextColor(s.Palette.Warning), s.Grow(1))
				ui.Button("关闭").Style(s.FontSize(11)).OnClick(func() { panel.Warning.Set("") })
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
									editErr.Set("")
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

	// Create Memory Dialog (inline error & warning banners, live char count & 1000-char interception)
	ui.Dialog(createOpen, func(el ui.Element) {
		el.Style(s.Width(480), s.Padding(20), s.Gap(12))
		ui.Text("新增记忆 · "+title).Style(s.FontSize(16), s.FontWeight(s.Bold))
		ui.TextArea(createContent).Lines(4, 8).Placeholder("输入希望助手长期记住的事实或偏好…").Label("记忆内容")
		renderMemoryLengthAndSecretHints(createContent)

		ui.Show(func() bool { return createErr.Get() != "" }, func() {
			ui.Box().Style(subtleBannerStyle(s.Palette.Danger)).Children(func() {
				ui.Text(createErr).Style(s.FontSize(12), s.TextColor(s.Palette.Danger))
			})
		})

		ui.Checkbox(createPinned, "置顶该记忆（防止自动归档为冷记忆）")
		ui.TextInput(createTTLDays).Placeholder("可选：有效期天数（留空表示长期有效）").Label("有效期（天）")
		ui.Row().Style(s.Justify(s.End), s.Gap(8)).Children(func() {
			ui.Button("取消").OnClick(func() {
				createErr.Set("")
				createOpen.Set(false)
			})
			ui.PrimaryButton("保存").OnClick(func() {
				text := strings.TrimSpace(createContent.Peek())
				if text == "" {
					createErr.Set("记忆内容不能为空")
					return
				}
				if utf8.RuneCountInString(text) > memoryHardLimitRunes {
					createErr.Set("单条记忆不能超过 1,000 字符，请精简后再保存")
					return
				}
				createErr.Set("")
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
					_, err := sh.App.CreateMemory(context.Background(), req)
					sh.App.RunOnUI(func() {
						if err != nil {
							createErr.Set(formatMemoryActionError(err))
							return
						}
						createContent.Set("")
						createPinned.Set(false)
						createTTLDays.Set("")
						createErr.Set("")
						createOpen.Set(false)
					})
				}()
			})
		})
	})

	// Edit Memory Dialog (inline error & warning banners, 1000-char interception, 409 triggers ConflictDialog)
	ui.Dialog(editOpen, func(el ui.Element) {
		el.Style(s.Width(480), s.Padding(20), s.Gap(12))
		ui.Text("编辑记忆").Style(s.FontSize(16), s.FontWeight(s.Bold))
		ui.TextArea(editContent).Lines(4, 8).Label("记忆内容")
		renderMemoryLengthAndSecretHints(editContent)

		ui.Show(func() bool { return editErr.Get() != "" }, func() {
			ui.Box().Style(subtleBannerStyle(s.Palette.Danger)).Children(func() {
				ui.Text(editErr).Style(s.FontSize(12), s.TextColor(s.Palette.Danger))
			})
		})

		ui.Checkbox(editPinned, "置顶该记忆")
		ui.TextInput(editTTLDays).Placeholder("可选：重新设置有效期天数").Label("更新有效期（天）")
		ui.Checkbox(editClearExpiry, "清除过期时间（改为永久有效）")
		ui.Row().Style(s.Justify(s.End), s.Gap(8)).Children(func() {
			ui.Button("取消").OnClick(func() {
				editErr.Set("")
				editOpen.Set(false)
			})
			ui.PrimaryButton("保存修改").OnClick(func() {
				mem := editingMem.Peek()
				if mem == nil {
					return
				}
				draftText := strings.TrimSpace(editContent.Peek())
				if draftText == "" {
					editErr.Set("记忆内容不能为空")
					return
				}
				if utf8.RuneCountInString(draftText) > memoryHardLimitRunes {
					editErr.Set("单条记忆不能超过 1,000 字符，请精简后再保存")
					return
				}
				editErr.Set("")
				var exp *time.Time
				if d, err := strconv.Atoi(strings.TrimSpace(editTTLDays.Peek())); err == nil && d > 0 {
					t := time.Now().UTC().AddDate(0, 0, d)
					exp = &t
				}
				clearExp := editClearExpiry.Peek()
				pinned := editPinned.Peek()
				go func() {
					_, err := sh.App.UpdateMemory(context.Background(), *mem, draftText, pinned, exp, clearExp)
					sh.App.RunOnUI(func() {
						if err == nil || sh.App.MemoryConflict.Peek() != nil {
							editErr.Set("")
							editOpen.Set(false)
							return
						}
						editErr.Set(formatMemoryActionError(err))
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

// renderMemoryConflictDialog renders the 409 Optimistic Lock Conflict modal with an editable
// multiline TextArea so the user can merge their draft against the server's latest version.
func renderMemoryConflictDialog(sh *ShellUI) {
	open := ui.NewSignal(false)
	mergedDraft := ui.NewSignal("")
	conflictErr := ui.NewSignal("")

	syncFromConflict := func(c *model.MemoryConflictDraft) {
		if c != nil {
			mergedDraft.Set(c.DraftContent)
			conflictErr.Set("")
			open.Set(true)
		} else {
			open.Set(false)
		}
	}
	syncFromConflict(sh.App.MemoryConflict.Peek())

	ui.Watch(func() *model.MemoryConflictDraft { return sh.App.MemoryConflict.Get() }, func(c, _ *model.MemoryConflictDraft) {
		syncFromConflict(c)
	})

	ui.Dialog(open, func(el ui.Element) {
		el.Style(s.Width(640), s.Padding(22), s.Gap(14))
		ui.Dynamic(func() {
			c := sh.App.MemoryConflict.Get()
			if c == nil {
				return
			}
			ui.Text("记忆保存冲突（409 版本冲突）").Style(s.FontSize(17), s.FontWeight(s.Bold), s.TextColor(s.Palette.Warning))
			ui.Text("该记忆已在其他设备或后台被更新。您可以直接在下方编辑合并草稿，再基于最新版本提交：").Style(s.FontSize(12), s.TextColor(s.Palette.TextMuted))

			ui.Row().Style(s.Width(s.Fill), s.Gap(12)).Children(func() {
				ui.Column().Style(cardStyle(), s.Grow(1), s.Gap(8)).Children(func() {
					ui.Text("您的本地草稿（可编辑合并）").Style(s.FontSize(12), s.FontWeight(s.Bold), s.TextColor(s.Palette.Accent))
					ui.TextArea(mergedDraft).Lines(5, 10).Placeholder("编辑合并后的记忆内容…").Label("合并后的记忆内容")
					renderMemoryLengthAndSecretHints(mergedDraft)
				})
				ui.Column().Style(cardStyle(), s.Grow(1), s.Gap(8)).Children(func() {
					ui.Row().Style(s.Align(s.Center), s.Justify(s.SpaceBetween)).Children(func() {
						ui.Textf("服务端最新版本 (v%d)", c.ServerLatest.Version).Style(s.FontSize(12), s.FontWeight(s.Bold))
						ui.Button("追加到草稿").Style(s.FontSize(11)).OnClick(func() {
							cur := strings.TrimSpace(mergedDraft.Peek())
							if cur == "" {
								mergedDraft.Set(c.ServerLatest.Content)
							} else {
								mergedDraft.Set(cur + "\n" + c.ServerLatest.Content)
							}
						})
					})
					ui.Text(c.ServerLatest.Content).Selectable().Style(s.FontSize(13), s.LineHeight(1.4))
				})
			})

			ui.Show(func() bool { return conflictErr.Get() != "" }, func() {
				ui.Box().Style(subtleBannerStyle(s.Palette.Danger)).Children(func() {
					ui.Text(conflictErr).Style(s.FontSize(12), s.TextColor(s.Palette.Danger))
				})
			})

			ui.Row().Style(s.Justify(s.End), s.Gap(8), s.MarginTop(4)).Children(func() {
				ui.Button("放弃草稿，采用服务端最新").OnClick(func() {
					conflictErr.Set("")
					sh.App.ResolveMemoryConflictUseLatest(context.Background())
				})
				ui.PrimaryButton(fmt.Sprintf("基于 v%d 覆盖提交我的草稿", c.ServerLatest.Version)).OnClick(func() {
					trimmed := strings.TrimSpace(mergedDraft.Peek())
					if trimmed == "" {
						conflictErr.Set("记忆内容不能为空")
						return
					}
					if utf8.RuneCountInString(trimmed) > memoryHardLimitRunes {
						conflictErr.Set("单条记忆不能超过 1,000 字符，请精简后再保存")
						return
					}
					conflictErr.Set("")
					go func() {
						if err := sh.App.ResolveMemoryConflictSubmit(context.Background(), trimmed); err != nil {
							sh.App.RunOnUI(func() { conflictErr.Set(formatMemoryActionError(err)) })
						}
					}()
				})
			})
		})
	})
}
