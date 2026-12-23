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

// renderMemoryLengthAndSecretHints shows a right-aligned tabular char counter (N / 1000)
// plus inline soft (>400), hard (>1000), and secret-redaction hints.
func renderMemoryLengthAndSecretHints(contentSig *ui.Signal[string]) {
	ui.Dynamic(func() {
		txt := contentSig.Get()
		n := utf8.RuneCountInString(txt)
		countColor := textTertiaryColor()
		suffix := ""
		if n > memoryHardLimitRunes {
			countColor = s.Palette.Danger
			suffix = " · 超出上限"
		} else if n > memorySoftWarnRunes {
			countColor = s.Palette.Warning
			suffix = " · 建议精简/拆条"
		}

		ui.Row().Style(s.Width(s.Fill), s.Justify(s.End), s.Align(s.Center)).Children(func() {
			ui.Textf("%d / %d%s", n, memoryHardLimitRunes, suffix).Style(
				s.FontSize(11),
				s.FontWeight(s.Medium),
				s.TextColor(countColor),
				tnumAttr(),
			)
		})

		if n > memoryHardLimitRunes {
			flatInlineNotice(s.Palette.Danger, dangerSoftColor(),
				fmt.Sprintf("已超出 1,000 字符上限（当前 %d 字），请精简至 1,000 字以内后再保存。", n))
		} else if n > memorySoftWarnRunes {
			flatInlineNotice(s.Palette.Warning, warnSoftColor(),
				fmt.Sprintf("当前已超过 400 字（%d 字），建议精简或拆条以节省热记忆预算。", n))
		}

		if looksLikeSecretContent(txt) {
			flatInlineNotice(s.Palette.Warning, warnSoftColor(),
				"检测到疑似密钥或凭据，保存时服务端将自动脱敏。")
		}
	})
}

// renderMemoryPanel renders the flat hairline memory list shared by Bot Inspector & Global Profile.
// compact=true is used in the 282px right Inspector; compact=false is used in the Settings Global Profile view.
func renderMemoryPanel(sh *ShellUI, scope protocol.MemoryScope, botID *string, panel *model.MemoryPanelState, compact bool) {
	tierIdx := ui.NewSignal(0) // 0=全部, 1=热, 2=冷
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
	editSaving := ui.NewSignal(false)

	createContent := ui.NewSignal("")
	createPinned := ui.NewSignal(false)
	createTTLDays := ui.NewSignal("")
	createErr := ui.NewSignal("")
	createSaving := ui.NewSignal(false)

	scopeTitle := "助手记忆"
	if scope == protocol.MemoryScopeGlobal {
		scopeTitle = "全局画像"
	}

	ui.Column().Style(s.Width(s.Fill), s.Gap(8)).Children(func() {
		// Global Profile header row (Inspector already has Segmented header so omits redundant H1)
		if !compact {
			ui.Row().Style(s.Width(s.Fill), s.Align(s.Center), s.Justify(s.SpaceBetween), s.MarginBottom(10)).Children(func() {
				ui.Text("全局画像").Style(s.FontSize(18), s.FontWeight(s.Semibold), s.TextColor(s.Palette.Text))
				ui.Row().Style(s.Align(s.Center), s.Gap(6)).Children(func() {
					ghostActionBtn(sh, "修订历史", func() { revisionsOpen.Set(true) })
					ghostActionBtn(sh, "遗忘屏蔽列表", func() { blocklistOpen.Set(true) })
					primaryActionBtn(sh, "新增记忆", nil, func() {
						createErr.Set("")
						createOpen.Set(true)
					})
				})
			})
		}

		// Flat Hairline Capacity Meter (persistent track & fill Box so 240ms Width/Colors transition animates cleanly)
		type memoryBudgetView struct {
			UsedTokens   int
			MaxTokens    int
			UsedCount    int
			FillPercent  float32
			InSoftBuffer bool
			Warning      bool
		}
		budgetMemo := ui.NewMemo(func() memoryBudgetView {
			b := panel.Budget.Get()
			maxTok := b.MaxTokens
			if maxTok <= 0 {
				maxTok = 2500
			}
			ratio := b.UsageRatio
			if ratio == 0 && b.UsedTokens > 0 {
				ratio = float64(b.UsedTokens) / float64(maxTok)
			}
			fillPct := ratio
			if fillPct < 0 {
				fillPct = 0
			}
			if fillPct > 1.0 {
				fillPct = 1.0
			}
			return memoryBudgetView{
				UsedTokens:   b.UsedTokens,
				MaxTokens:    maxTok,
				UsedCount:    b.UsedCount,
				FillPercent:  float32(fillPct * 100),
				InSoftBuffer: b.InSoftBuffer || ratio >= 1.0,
				Warning:      b.Warning || ratio >= 0.8,
			}
		})
		botIsDefaultMemo := ui.NewMemo(func() bool {
			if scope != protocol.MemoryScopeBot || botID == nil || *botID == "" {
				return false
			}
			for _, item := range sh.App.Bots.Get() {
				if item.ID == *botID {
					return item.IsDefault
				}
			}
			return false
		})

		ui.Column().Style(
			s.Width(s.Fill),
			s.PaddingBottom(10),
			s.BorderWidth(0, 0, 1, 0),
			s.BorderColor(s.Palette.Border),
			s.Gap(6),
		).Children(func() {
			// Crisp 4px progress bar (never rebuilt on budget change so animCapBar240 interpolates smoothly)
			ui.Box().Label("热记忆容量").Style(
				s.Width(s.Fill),
				s.Height(4),
				s.Radius(99),
				s.Background(subtleFillColor()),
				s.Overflow(s.Clip),
			).Children(func() {
				ui.Box().Label("热记忆容量进度").Style(
					s.Height(s.Fill),
					s.Radius(99),
					ui.Animate(&ui.Transition{Width: true, Colors: true, Animation: animCapBar240}),
					s.Dynamic(func() s.Attr {
						bv := budgetMemo.Get()
						barCol := s.Palette.Accent
						if scope == protocol.MemoryScopeBot && botID != nil && *botID != "" {
							barCol = botAccentColor(sh, *botID, botIsDefaultMemo.Get())
						}
						if bv.InSoftBuffer {
							barCol = s.Palette.Danger
						} else if bv.Warning {
							barCol = s.Palette.Warning
						}
						return s.Of(
							s.Width(s.Percent(bv.FillPercent)),
							s.Background(barCol),
						)
					}),
				)
			})

			ui.Row().Style(s.Width(s.Fill), s.Align(s.Center), s.Justify(s.SpaceBetween)).Children(func() {
				ui.Text(func() string {
					bv := budgetMemo.Get()
					return fmt.Sprintf("%d / %d tokens", bv.UsedTokens, bv.MaxTokens)
				}).Style(
					s.FontSize(11),
					s.TextColor(textTertiaryColor()),
					tnumAttr(),
				)
				ui.Text(func() string {
					return fmt.Sprintf("%d 条", budgetMemo.Get().UsedCount)
				}).Style(
					s.FontSize(11),
					s.TextColor(textTertiaryColor()),
					tnumAttr(),
				)
			})

			ui.Show(func() bool { return budgetMemo.Get().InSoftBuffer }, func() {
				ui.Text("热记忆已超预算，已暂停后台自动学习，请精简或取消部分置顶后恢复").Style(
					s.FontSize(11),
					s.TextColor(s.Palette.Danger),
					s.LineHeight(1.4),
				)
			})
			ui.Show(func() bool {
				bv := budgetMemo.Get()
				return !bv.InSoftBuffer && bv.Warning
			}, func() {
				ui.Text("热记忆已达 80% 预警线，建议精简或取消部分置顶").Style(
					s.FontSize(11),
					s.TextColor(s.Palette.Warning),
					s.LineHeight(1.4),
				)
			})
		})

		// Panel Warning / Error Notices (only shown on exception)
		ui.Show(func() bool { return panel.Warning.Get() != "" }, func() {
			ui.Row().Style(
				s.Width(s.Fill),
				s.Background(warnSoftColor()),
				s.Radius(6),
				s.Padding(7, 10),
				s.Align(s.Center),
				s.Justify(s.SpaceBetween),
				s.Gap(6),
			).Children(func() {
				ui.Text(panel.Warning).Style(s.FontSize(11.5), s.TextColor(s.Palette.Warning), s.Grow(1))
				renderIconButton(sh, "关闭提示", "关闭", "xmark", svgClose, 11, false, func() {
					panel.Warning.Set("")
				})
			})
		})
		ui.Show(func() bool { return panel.Error.Get() != "" }, func() {
			flatInlineNoticeSig(s.Palette.Danger, dangerSoftColor(), panel.Error)
		})

		// Toolbar: ui.Segmented (全部 / 热 / 冷) + 3 icon buttons (in compact Inspector)
		ui.Row().Style(s.Width(s.Fill), s.Align(s.Center), s.Justify(s.SpaceBetween), s.Gap(6)).Children(func() {
			ui.Segmented(tierIdx, "全部", "热", "冷").Label("记忆层级筛选")
			if compact {
				ui.Row().Style(s.Align(s.Center), s.Gap(1)).Children(func() {
					renderIconButton(sh, "修订历史", "修订历史", "clock.arrow.circlepath", svgHistory, 14, false, func() {
						revisionsOpen.Set(true)
					})
					renderIconButton(sh, "遗忘屏蔽列表", "遗忘屏蔽列表", "nosign", svgBan, 14, false, func() {
						blocklistOpen.Set(true)
					})
					renderIconButton(sh, "新增记忆", "新增记忆", "plus", svgPlus, 15, false, func() {
						createErr.Set("")
						createOpen.Set(true)
					})
				})
			}
		})

		// Flat Hairline Memory List (ZERO cards, ZERO badge soup!)
		ui.Dynamic(func() {
			mems := panel.Memories.Get()
			f := tierIdx.Get()
			var visible []protocol.MemoryDTO
			for _, m := range mems {
				if f == 1 && m.Tier != protocol.MemoryTierHot {
					continue
				}
				if f == 2 && m.Tier != protocol.MemoryTierCold {
					continue
				}
				visible = append(visible, m)
			}
			if len(visible) == 0 {
				ui.Text("暂无记忆").Style(s.FontSize(12), s.TextColor(textTertiaryColor()), s.Padding(16, 4))
				return
			}

			ui.Column().Style(s.Width(s.Fill)).Children(func() {
				for idx, item := range visible {
					mem := item
					isLast := idx == len(visible)-1
					borderW := s.BorderWidth(0, 0, 1, 0)
					if isLast {
						borderW = s.BorderWidth(0)
					}

					ui.Column().Group().Style(
						s.Width(s.Fill),
						s.Padding(10, 6),
						s.Radius(6),
						borderW,
						s.BorderColor(s.Palette.Border),
						s.Hover(s.Background(s.Palette.SurfaceHover)),
						s.Gap(5),
					).Children(func() {
						ui.Text(mem.Content).Style(
							s.FontSize(12.5),
							s.LineHeight(1.52),
							s.TextColor(s.Palette.Text),
						)

						// Footer: Exception cues ONLY on left (Pin / Cold / Expiry); hover actions on right
						ui.Row().Style(s.Width(s.Fill), s.Align(s.Center), s.Justify(s.SpaceBetween), s.Gap(8)).Children(func() {
							ui.Row().Style(s.Align(s.Center), s.Gap(6)).Children(func() {
								if mem.IsPinned {
									ui.Row().Style(s.Align(s.Center), s.Gap(3)).Children(func() {
										renderIcon(sh, "pin", svgPin, 11, s.Palette.Accent)
										ui.Text("置顶").Style(s.FontSize(11), s.TextColor(textTertiaryColor()))
									})
								}
								if mem.Tier == protocol.MemoryTierCold {
									coldTxt := "冷归档"
									if mem.ExpiresAt != nil {
										coldTxt = "冷归档 · " + mem.ExpiresAt.Local().Format("01-02") + " 到期"
									}
									ui.Text(coldTxt).Style(s.FontSize(11), s.TextColor(textTertiaryColor()), tnumAttr())
								} else if mem.ExpiresAt != nil {
									ui.Text(mem.ExpiresAt.Local().Format("01-02") + " 到期").Style(
										s.FontSize(11), s.TextColor(s.Palette.Warning), tnumAttr(),
									)
								}
							})

							ui.Row().Style(
								s.Align(s.Center),
								s.Gap(6),
								s.Opacity(0),
								s.GroupHover(s.Opacity(1)),
								ui.Animate(&ui.Transition{Opacity: true, Animation: animHover150}),
							).Children(func() {
								textLinkBtn("编辑", s.Palette.Accent, func() {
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
								textLinkBtn(pinTxt, textTertiaryColor(), func() {
									go func() {
										_, _ = sh.App.UpdateMemory(context.Background(), mem, mem.Content, !mem.IsPinned, mem.ExpiresAt, false)
									}()
								})
								textLinkBtn("遗忘", textTertiaryColor(), func() {
									go func() { _ = sh.App.DeleteMemory(context.Background(), mem) }()
								})
							})
						})
					})
				}
			})
		})
	})

	// Create Memory Dialog (visible ui.Form/ui.Field, live char counter, 1000-char interception, inline error)
	ui.Dialog(createOpen, func(el ui.Element) {
		el.Style(modalPanelStyle(480, 540))
		ui.Text("新增记忆 · "+scopeTitle).Style(s.FontSize(16), s.FontWeight(s.Semibold))

		ui.ScrollView().Style(s.Width(s.Fill), s.MaxHeight(390)).Children(func() {
			ui.Column().Style(s.Width(s.Fill), s.Gap(10)).Children(func() {
				ui.Field("记忆内容", func() {
					ui.TextArea(createContent).Lines(4, 8).Placeholder("输入希望长期记住的事实或偏好…").Style(s.Width(s.Fill))
				})
				renderMemoryLengthAndSecretHints(createContent)

				ui.Show(func() bool { return createErr.Get() != "" }, func() {
					flatInlineNoticeSig(s.Palette.Danger, dangerSoftColor(), createErr)
				})

				kvRow("置顶记忆", func() {
					ui.Switch(createPinned, "")
				})
				ui.Field("有效期（天）", func() {
					ui.TextInput(createTTLDays).Placeholder("留空表示长期有效").Style(s.Width(s.Fill))
				})
			})
		})

		dialogFooter(sh,
			func() {
				ghostActionBtn(sh, "取消", func() {
					createErr.Set("")
					createOpen.Set(false)
				})
			},
			func() {
				primaryActionBtn(sh, "保存", createSaving, func() {
					if createSaving.Peek() {
						return
					}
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
					createSaving.Set(true)
					go func() {
						_, err := sh.App.CreateMemory(context.Background(), req)
						sh.App.RunOnUI(func() {
							createSaving.Set(false)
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
			},
		)
	})

	// Edit Memory Dialog (visible ui.Field, live char counter, 1000-char interception, 409 triggers ConflictDialog)
	ui.Dialog(editOpen, func(el ui.Element) {
		el.Style(modalPanelStyle(480, 540))
		ui.Text("编辑记忆").Style(s.FontSize(16), s.FontWeight(s.Semibold))

		ui.ScrollView().Style(s.Width(s.Fill), s.MaxHeight(390)).Children(func() {
			ui.Column().Style(s.Width(s.Fill), s.Gap(10)).Children(func() {
				ui.Field("记忆内容", func() {
					ui.TextArea(editContent).Lines(4, 8).Style(s.Width(s.Fill))
				})
				renderMemoryLengthAndSecretHints(editContent)

				ui.Show(func() bool { return editErr.Get() != "" }, func() {
					flatInlineNoticeSig(s.Palette.Danger, dangerSoftColor(), editErr)
				})

				kvRow("置顶记忆", func() {
					ui.Switch(editPinned, "")
				})
				ui.Field("更新有效期（天）", func() {
					ui.TextInput(editTTLDays).Placeholder("留空保持原有效期").Style(s.Width(s.Fill))
				})
				kvRow("清除过期时间", func() {
					ui.Switch(editClearExpiry, "")
				})
			})
		})

		dialogFooter(sh,
			func() {
				ghostActionBtn(sh, "取消", func() {
					editErr.Set("")
					editOpen.Set(false)
				})
			},
			func() {
				primaryActionBtn(sh, "保存修改", editSaving, func() {
					if editSaving.Peek() {
						return
					}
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
					editSaving.Set(true)
					go func() {
						_, err := sh.App.UpdateMemory(context.Background(), *mem, draftText, pinned, exp, clearExp)
						sh.App.RunOnUI(func() {
							editSaving.Set(false)
							var conflictErr *model.MemoryConflictError
							if err == nil || errors.As(err, &conflictErr) {
								editErr.Set("")
								editOpen.Set(false)
								return
							}
							editErr.Set(formatMemoryActionError(err))
						})
					}()
				})
			},
		)
	})

	// Revisions History Dialog (Flat hairline rows, natural Chinese labels)
	ui.Dialog(revisionsOpen, func(el ui.Element) {
		el.Style(modalPanelStyle(520, 520))
		ui.Row().Style(s.Width(s.Fill), s.Align(s.Center), s.Justify(s.SpaceBetween)).Children(func() {
			ui.Text("修订历史 · "+scopeTitle).Style(s.FontSize(16), s.FontWeight(s.Semibold))
			renderIconButton(sh, "关闭", "关闭", "xmark", svgClose, 13, false, func() {
				revisionsOpen.Set(false)
			})
		})
		hairlineDivider()
		ui.ScrollView().Style(s.Grow(1), s.Width(s.Fill), s.MaxHeight(400)).Children(func() {
			ui.Dynamic(func() {
				revs := panel.Revisions.Get()
				if len(revs) == 0 {
					ui.Text("暂无修订记录").Style(s.FontSize(12), s.TextColor(textTertiaryColor()), s.Padding(12, 0))
					return
				}
				ui.Column().Style(s.Width(s.Fill)).Children(func() {
					for idx, rv := range revs {
						rev := rv
						bw := s.BorderWidth(0, 0, 1, 0)
						if idx == len(revs)-1 {
							bw = s.BorderWidth(0)
						}
						ui.Row().Style(
							s.Width(s.Fill),
							s.Padding(10, 0),
							bw,
							s.BorderColor(s.Palette.Border),
							s.Align(s.Center),
							s.Justify(s.SpaceBetween),
							s.Gap(10),
						).Children(func() {
							ui.Column().Style(s.Gap(2), s.Grow(1)).Children(func() {
								ui.Row().Style(s.Gap(8), s.Align(s.Center)).Children(func() {
									ui.Text(memoryActionLabel(rev.Action)).Style(s.FontSize(12.5), s.FontWeight(s.Medium))
									ui.Text(memoryActorLabel(rev.Actor)).Style(s.FontSize(11.5), s.TextColor(s.Palette.TextMuted))
									ui.Text(formatShortTime(rev.CreatedAt)).Style(s.FontSize(11), s.TextColor(textTertiaryColor()), tnumAttr())
								})
								if rev.RevertedByRevisionID != nil {
									ui.Text("已撤销").Style(s.FontSize(11), s.TextColor(textTertiaryColor()))
								}
							})
							if rev.RevertedByRevisionID == nil && rev.Action != protocol.MemoryActionRevert {
								textLinkBtn("撤销", s.Palette.Accent, func() {
									go func() { _ = sh.App.RevertRevision(context.Background(), rev.ID, scope, botID) }()
								})
							}
						})
					}
				})
			})
		})
	})

	// 遗忘屏蔽列表 Dialog (Flat hairline rows, unified V3 naming)
	ui.Dialog(blocklistOpen, func(el ui.Element) {
		el.Style(modalPanelStyle(500, 480))
		ui.Row().Style(s.Width(s.Fill), s.Align(s.Center), s.Justify(s.SpaceBetween)).Children(func() {
			ui.Text("遗忘屏蔽列表").Style(s.FontSize(16), s.FontWeight(s.Semibold))
			renderIconButton(sh, "关闭", "关闭", "xmark", svgClose, 13, false, func() {
				blocklistOpen.Set(false)
			})
		})
		hairlineDivider()
		ui.ScrollView().Style(s.Grow(1), s.Width(s.Fill), s.MaxHeight(360)).Children(func() {
			ui.Dynamic(func() {
				items := panel.Blocklist.Get()
				if len(items) == 0 {
					ui.Text("暂无屏蔽规则").Style(s.FontSize(12), s.TextColor(textTertiaryColor()), s.Padding(12, 0))
					return
				}
				ui.Column().Style(s.Width(s.Fill)).Children(func() {
					for idx, bi := range items {
						item := bi
						bw := s.BorderWidth(0, 0, 1, 0)
						if idx == len(items)-1 {
							bw = s.BorderWidth(0)
						}
						ui.Row().Style(
							s.Width(s.Fill),
							s.Padding(10, 0),
							bw,
							s.BorderColor(s.Palette.Border),
							s.Align(s.Center),
							s.Justify(s.SpaceBetween),
							s.Gap(10),
						).Children(func() {
							ui.Column().Style(s.Gap(3), s.Grow(1)).Children(func() {
								ui.Text(item.IntentText).Style(s.FontSize(12.5), s.FontWeight(s.Medium))
								if len(item.NormalizedKeywords) > 0 {
									ui.Text("关键词："+strings.Join(item.NormalizedKeywords, "、")).Style(
										s.FontSize(11), s.TextColor(textTertiaryColor()),
									)
								}
							})
							textLinkBtn("移除", s.Palette.Danger, func() {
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
	initialConflict := sh.App.MemoryConflict.Peek()
	initialDraft := ""
	if initialConflict != nil {
		initialDraft = initialConflict.DraftContent
	}
	open := ui.NewSignal(initialConflict != nil)
	mergedDraft := ui.NewSignal(initialDraft)
	conflictErr := ui.NewSignal("")
	submitting := ui.NewSignal(false)

	syncFromConflict := func(c *model.MemoryConflictDraft) {
		if c != nil {
			mergedDraft.Set(c.DraftContent)
			conflictErr.Set("")
			submitting.Set(false)
			open.Set(true)
		} else {
			open.Set(false)
		}
	}

	ui.Watch(func() *model.MemoryConflictDraft { return sh.App.MemoryConflict.Get() }, func(c, _ *model.MemoryConflictDraft) {
		syncFromConflict(c)
	})

	// Clear stale MemoryConflict when user dismisses the dialog via Escape or backdrop click (V3-P1-4)
	openInit := false
	ui.Watch(open.Get, func(on, _ bool) {
		if !openInit {
			openInit = true
			return
		}
		if !on && sh.App.MemoryConflict.Peek() != nil {
			sh.App.MemoryConflict.Set(nil)
		}
	})

	ui.Dialog(open, func(el ui.Element) {
		el.Style(modalPanelStyle(640, 540))
		ui.Dynamic(func() {
			c := sh.App.MemoryConflict.Get()
			if c == nil {
				return
			}
			ui.Text("记忆保存冲突（409 版本冲突）").Style(s.FontSize(16), s.FontWeight(s.Semibold), s.TextColor(s.Palette.Warning))

			ui.ScrollView().Style(s.Width(s.Fill), s.MaxHeight(380)).Children(func() {
				ui.Column().Style(s.Width(s.Fill), s.Gap(12)).Children(func() {
					ui.Row().Style(s.Width(s.Fill), s.Gap(16), s.Align(s.Start)).Children(func() {
						ui.Column().Style(s.Grow(1), s.MinWidth(0), s.Gap(8)).Children(func() {
							ui.Field("合并后的记忆内容", func() {
								ui.TextArea(mergedDraft).Lines(5, 10).Placeholder("编辑合并后的记忆内容…").Style(s.Width(s.Fill))
							})
							renderMemoryLengthAndSecretHints(mergedDraft)
						})

						ui.Column().Style(
							s.Grow(1),
							s.MinWidth(0),
							s.BorderWidth(0, 0, 0, 1),
							s.BorderColor(s.Palette.Border),
							s.PaddingLeft(16),
							s.Gap(8),
						).Children(func() {
							ui.Row().Style(s.Width(s.Fill), s.Align(s.Center), s.Justify(s.SpaceBetween)).Children(func() {
								ui.Textf("服务端最新版本 (v%d)", c.ServerLatest.Version).Style(
									s.FontSize(12), s.FontWeight(s.Semibold), s.TextColor(s.Palette.TextMuted), tnumAttr(),
								)
								textLinkBtn("追加到草稿", s.Palette.Accent, func() {
									cur := strings.TrimSpace(mergedDraft.Peek())
									if cur == "" {
										mergedDraft.Set(c.ServerLatest.Content)
									} else {
										mergedDraft.Set(cur + "\n" + c.ServerLatest.Content)
									}
								})
							})
							ui.Text(c.ServerLatest.Content).Selectable().Style(
								s.FontSize(12.5), s.LineHeight(1.5), s.TextColor(s.Palette.Text),
							)
						})
					})

					ui.Show(func() bool { return conflictErr.Get() != "" }, func() {
						flatInlineNoticeSig(s.Palette.Danger, dangerSoftColor(), conflictErr)
					})
				})
			})

			dialogFooter(sh,
				func() {
					ghostActionBtn(sh, "放弃草稿，采用服务端最新", func() {
						conflictErr.Set("")
						sh.App.ResolveMemoryConflictUseLatest(context.Background())
					})
				},
				func() {
					primaryActionBtn(sh, fmt.Sprintf("基于 v%d 覆盖提交我的草稿", c.ServerLatest.Version), submitting, func() {
						if submitting.Peek() {
							return
						}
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
						submitting.Set(true)
						go func() {
							err := sh.App.ResolveMemoryConflictSubmit(context.Background(), trimmed)
							sh.App.RunOnUI(func() {
								submitting.Set(false)
								if err != nil {
									conflictErr.Set(formatMemoryActionError(err))
								}
							})
						}()
					})
				},
			)
		})
	})
}
