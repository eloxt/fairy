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
	memoryRevealHintRunes = 350
	memorySoftWarnRunes   = 400
	memoryHardLimitRunes  = 1000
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

func formatMemoryPanelWarning(raw string) string {
	raw = strings.TrimSpace(raw)
	if raw == "" {
		return ""
	}
	parts := strings.Split(raw, "；")
	out := make([]string, 0, len(parts))
	for _, p := range parts {
		p = strings.TrimSpace(p)
		if p == "" {
			continue
		}
		switch {
		case strings.Contains(p, "脱敏") || strings.Contains(p, "密码或密钥"):
			out = append(out, "已自动隐藏疑似密码或密钥内容")
		case strings.Contains(p, "400") || strings.Contains(p, "拆成几条"):
			out = append(out, "内容较长，建议拆成几条")
		default:
			out = append(out, p)
		}
	}
	return strings.Join(out, "；")
}

func formatMemoryActionError(err error) string {
	if err == nil {
		return ""
	}
	var apiErr *model.APIError
	if errors.As(err, &apiErr) {
		lower := strings.ToLower(apiErr.Message + " " + string(apiErr.Code))
		if apiErr.Code == protocol.ErrMemoryBudgetExceeded ||
			(apiErr.StatusCode == 422 && (strings.Contains(lower, "budget") || strings.Contains(lower, "buffer") || strings.Contains(lower, "token") || strings.Contains(lower, "full") || strings.Contains(lower, "limit"))) {
			return "记忆已满，请先清理几条后再添加"
		}
	}
	lower := strings.ToLower(err.Error())
	if strings.Contains(lower, "soft buffer") || strings.Contains(lower, "memory_budget_exceeded") || strings.Contains(lower, "hot memory full") || strings.Contains(lower, "token limit") {
		return "记忆已满，请先清理几条后再添加"
	}
	return err.Error()
}

func extractSnapshotText(snap any) string {
	switch v := snap.(type) {
	case nil:
		return ""
	case string:
		return strings.TrimSpace(v)
	case protocol.MemoryDTO:
		return strings.TrimSpace(v.Content)
	case *protocol.MemoryDTO:
		if v == nil {
			return ""
		}
		return strings.TrimSpace(v.Content)
	case map[string]any:
		for _, want := range []string{"content", "intent_text", "intenttext", "summary"} {
			for k, raw := range v {
				if strings.EqualFold(k, want) {
					if sVal, ok := raw.(string); ok && strings.TrimSpace(sVal) != "" {
						return strings.TrimSpace(sVal)
					}
				}
			}
		}
		for _, want := range []string{"memories", "items"} {
			for k, raw := range v {
				if strings.EqualFold(k, want) {
					if arr, ok := raw.([]any); ok {
						for _, item := range arr {
							if txt := extractSnapshotText(item); txt != "" {
								return txt
							}
						}
					}
				}
			}
		}
	case []any:
		for _, item := range v {
			if txt := extractSnapshotText(item); txt != "" {
				return txt
			}
		}
	}
	return ""
}

func extractRevisionSummary(rev protocol.MemoryRevisionDTO) string {
	if txt := extractSnapshotText(rev.AfterSnapshot); txt != "" {
		return truncateText(txt, 72)
	}
	if txt := extractSnapshotText(rev.BeforeSnapshot); txt != "" {
		return truncateText(txt, 72)
	}
	return ""
}

func formatRuneCount(n int) string {
	str := strconv.Itoa(n)
	if len(str) <= 3 {
		return str
	}
	var b strings.Builder
	rem := len(str) % 3
	if rem > 0 {
		b.WriteString(str[:rem])
		b.WriteByte(',')
	}
	for i := rem; i < len(str); i += 3 {
		if i > rem {
			b.WriteByte(',')
		}
		b.WriteString(str[i : i+3])
	}
	return b.String()
}

// renderMemoryLengthAndSecretHints implements PRD v1.4 progressive character disclosure:
// <350: hidden; 350..400: light gray "N / 1,000"; 401..1000: amber soft suggestion; >1000: red hard block.
func renderMemoryLengthAndSecretHints(contentSig *ui.Signal[string]) {
	ui.Dynamic(func() {
		txt := contentSig.Get()
		n := utf8.RuneCountInString(txt)

		if n >= memoryRevealHintRunes {
			var msg string
			var col s.Color
			switch {
			case n > memoryHardLimitRunes:
				msg = "超出字数限制（最多 1,000 字）"
				col = memoryDangerColor()
			case n > memorySoftWarnRunes:
				msg = fmt.Sprintf("内容较长，建议拆成几条（%s / 1,000）", formatRuneCount(n))
				col = memoryWarnColor()
			default:
				msg = fmt.Sprintf("%s / 1,000", formatRuneCount(n))
				col = textTertiaryColor()
			}

			ui.Row().Style(s.Width(s.Fill), s.Justify(s.End), s.Align(s.Center)).Children(func() {
				ui.Text(msg).Style(
					s.FontSize(11.5),
					s.FontWeight(s.Medium),
					s.TextColor(col),
					tnumAttr(),
				)
			})
		}

		if looksLikeSecretContent(txt) {
			flatInlineNotice(memoryWarnColor(), warnSoftColor(),
				"疑似包含密码或密钥内容，保存时将自动隐藏")
		}
	})
}

// renderMemoryPanel renders the V4.3 de-technified flat hairline memory list shared by Bot Inspector & Global Profile.
// compact=true is used in the 272px right Inspector; compact=false is used in the Settings Global Profile view.
func renderMemoryPanel(sh *ShellUI, scope protocol.MemoryScope, botID *string, panel *model.MemoryPanelState, compact bool, sourceWindowID string) {
	olderMemoriesExpanded := ui.NewSignal(false)
	createOpen := ui.NewSignal(false)
	revisionsOpen := ui.NewSignal(false)
	blocklistOpen := ui.NewSignal(false)
	revBusyID := ui.NewSignal("")
	revErr := ui.NewSignal("")

	editOpen := ui.NewSignal(false)
	sh.BindBlockingModal(createOpen)
	sh.BindBlockingModal(editOpen)
	sh.BindBlockingModal(revisionsOpen)
	sh.BindBlockingModal(blocklistOpen)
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
	emptyHint := "该助手记住的重要信息会显示在这里"
	if scope == protocol.MemoryScopeGlobal {
		scopeTitle = "全局画像"
		emptyHint = "关于你的通用偏好会显示在这里"
	}

	hotCountMemo := ui.NewMemo(func() int {
		n := 0
		for _, m := range panel.Memories.Get() {
			if m.Tier != protocol.MemoryTierCold {
				n++
			}
		}
		return n
	})

	// Cleanly reset Create Memory form state whenever dialog closes
	createOpenInit := false
	ui.Watch(createOpen.Get, func(on, _ bool) {
		if !createOpenInit {
			createOpenInit = true
			return
		}
		if !on {
			createContent.Set("")
			createPinned.Set(false)
			createTTLDays.Set("")
			createErr.Set("")
			createSaving.Set(false)
		}
	})

	// Cleanly reset Edit Memory error state whenever dialog closes
	editOpenInit := false
	ui.Watch(editOpen.Get, func(on, _ bool) {
		if !editOpenInit {
			editOpenInit = true
			return
		}
		if !on {
			editErr.Set("")
			editSaving.Set(false)
		}
	})

	// Cleanly reset Revision dialog error state whenever dialog closes
	revisionsOpenInit := false
	ui.Watch(revisionsOpen.Get, func(on, _ bool) {
		if !revisionsOpenInit {
			revisionsOpenInit = true
			return
		}
		if !on {
			revErr.Set("")
			revBusyID.Set("")
		}
	})

	// Minimalist 3px Capacity Bar memo (shared by compact Inspector and V4.6 Inset Grouped Global Profile)
	type memoryBudgetView struct {
		FillPercent float32
		IsFull      bool
		IsWarn      bool
	}
	budgetMemo := ui.NewMemo(func() memoryBudgetView {
		b := panel.Budget.Get()
		maxTok := b.MaxTokens
		if maxTok <= 0 {
			maxTok = 2500
		}
		maxCnt := b.MaxCount
		if maxCnt <= 0 {
			maxCnt = 100
		}
		ratio := float64(b.UsedTokens) / float64(maxTok)
		if cntRatio := float64(b.UsedCount) / float64(maxCnt); cntRatio > ratio {
			ratio = cntRatio
		}
		if b.UsageRatio > ratio {
			ratio = b.UsageRatio
		}
		fillPct := ratio
		if fillPct < 0 {
			fillPct = 0
		}
		if fillPct > 1.0 {
			fillPct = 1.0
		}
		isFull := b.InSoftBuffer || ratio >= 1.0
		isWarn := !isFull && (b.Warning || ratio >= 0.8)
		return memoryBudgetView{
			FillPercent: float32(fillPct * 100),
			IsFull:      isFull,
			IsWarn:      isWarn,
		}
	})

	renderCapacityBar := func() {
		ui.Column().Style(
			s.Width(s.Fill),
			s.Gap(6),
		).Children(func() {
			// Crisp 3px rounded progress bar (never rebuilt on budget change so animCapBar240 interpolates smoothly)
			ui.Box().Label("记忆容量").Style(
				s.Width(s.Fill),
				s.Height(3),
				s.Radius(99),
				s.Background(subtleFillColor()),
				s.Overflow(s.Clip),
			).Children(func() {
				ui.Box().Label("记忆容量进度").Style(
					s.Height(s.Fill),
					s.Radius(99),
					ui.Animate(&ui.Transition{Width: true, Colors: true, Animation: animCapBar240}),
					s.Dynamic(func() s.Attr {
						bv := budgetMemo.Get()
						barCol := s.Palette.Accent
						if scope == protocol.MemoryScopeBot && botID != nil && *botID != "" {
							barCol = botAccentColor(sh, *botID)
						}
						if bv.IsFull {
							barCol = memoryDangerColor()
						} else if bv.IsWarn {
							barCol = memoryWarnColor()
						}
						return s.Of(
							s.Width(s.Percent(bv.FillPercent)),
							s.Background(barCol),
						)
					}),
				)
			})

			ui.Show(func() bool { return budgetMemo.Get().IsFull }, func() {
				ui.Text("记忆已满 · 已暂停自动记录，请删除或取消置顶部分记忆").Style(
					s.FontSize(11.5),
					s.TextColor(memoryDangerColor()),
					s.LineHeight(1.45),
				)
			})
			ui.Show(func() bool { return budgetMemo.Get().IsWarn }, func() {
				ui.Text("记忆快满了").Style(
					s.FontSize(11.5),
					s.TextColor(memoryWarnColor()),
					s.LineHeight(1.45),
				)
			})
		})
	}

	openEditDialog := func(mem protocol.MemoryDTO) {
		cp := mem
		editingMem.Set(&cp)
		editContent.Set(cp.Content)
		editPinned.Set(cp.IsPinned)
		editTTLDays.Set("")
		editClearExpiry.Set(false)
		editErr.Set("")
		editOpen.Set(true)
	}

	renderMemRowContent := func(mem protocol.MemoryDTO, older bool, meta model.MemoryV25Meta) {
		textCol := s.Palette.Text
		if older {
			textCol = s.Palette.TextMuted
		}
		var archiveReasonLabel string
		if older {
			archiveReasonLabel = model.FormatArchivedReasonLabel(meta.ArchivedReason)
		}
		ui.Text(mem.Content).Style(
			s.FontSize(13),
			s.LineHeight(1.52),
			s.TextColor(textCol),
		)

		// Footer: Pinned / Archive reason / Expiry cue ONLY on left; hover actions on right
		ui.Row().Style(s.Width(s.Fill), s.Align(s.Center), s.Justify(s.SpaceBetween), s.Gap(8)).Children(func() {
			ui.Row().Style(s.Align(s.Center), s.Gap(6)).Children(func() {
				if !older && mem.IsPinned {
					ui.Row().Style(s.Align(s.Center), s.Gap(3)).Children(func() {
						renderIcon(sh, "pin", svgPin, 11, textTertiaryColor())
						ui.Text("已置顶").Style(s.FontSize(11), s.TextColor(textTertiaryColor()))
					})
				}
				if older && archiveReasonLabel != "" {
					ui.Text(archiveReasonLabel).Style(s.FontSize(11), s.TextColor(textTertiaryColor()))
				}
				if mem.ExpiresAt != nil {
					ui.Text(formatExpiryCleanLabel(mem.ExpiresAt)).Style(
						s.FontSize(11), s.TextColor(textTertiaryColor()), tnumAttr(),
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
				if older {
					ui.Dynamic(func() {
						offline := sh.App.OfflineMode.Get()
						restoring := sh.App.MemoryRestoreBusyIDs.Get()[mem.ID]
						lbl := "恢复"
						if restoring {
							lbl = "恢复中…"
						}
						btn := textLinkBtn(lbl, s.Palette.Accent, func() {
							if sh.App.OfflineMode.Peek() {
								panel.Error.Set("当前处于离线只读模式，暂无法恢复记忆")
								return
							}
							if sh.App.MemoryRestoreBusyIDs.Peek()[mem.ID] {
								return
							}
							go func() {
								_, _ = sh.App.RestoreMemory(sh.App.SessionContext(), mem)
							}()
						})
						btn.Disabled(offline || restoring)
					})
				} else {
					pinTxt := "置顶"
					nextPin := true
					if mem.IsPinned {
						pinTxt = "取消置顶"
						nextPin = false
					}
					textLinkBtn(pinTxt, s.Palette.TextMuted, func() {
						if sh.App.OfflineMode.Peek() {
							panel.Error.Set("当前处于离线只读模式，暂无法修改记忆")
							return
						}
						go func() {
							_, _ = sh.App.UpdateMemoryFromWindow(sh.App.SessionContext(), sourceWindowID, mem, mem.Content, nextPin, mem.ExpiresAt, false)
						}()
					})
				}
				textLinkBtn("编辑", s.Palette.TextMuted, func() {
					if sh.App.OfflineMode.Peek() {
						panel.Error.Set("当前处于离线只读模式，暂无法编辑记忆")
						return
					}
					openEditDialog(mem)
				})
				textLinkBtn("删除", memoryDangerColor(), func() {
					if sh.App.OfflineMode.Peek() {
						panel.Error.Set("当前处于离线只读模式，暂无法删除记忆")
						return
					}
					go func() { _ = sh.App.DeleteMemory(sh.App.SessionContext(), mem) }()
				})
			})
		})
	}

	renderPanelNotices := func() {
		ui.Show(func() bool { return panel.Warning.Get() != "" }, func() {
			ui.Row().Style(
				s.Width(s.Fill),
				s.Background(warnSoftColor()),
				s.Radius(8),
				s.Padding(8, 12),
				s.Align(s.Center),
				s.Justify(s.SpaceBetween),
				s.Gap(6),
			).Children(func() {
				ui.Text(func() string {
					return formatMemoryPanelWarning(panel.Warning.Get())
				}).Style(s.FontSize(11.5), s.TextColor(memoryWarnColor()), s.Grow(1))
				renderIconButton(sh, "关闭提示", "关闭", "xmark", svgClose, 11, false, func() {
					panel.Warning.Set("")
				})
			})
		})
		ui.Show(func() bool { return panel.Error.Get() != "" }, func() {
			flatInlineNoticeSig(memoryDangerColor(), dangerSoftColor(), panel.Error)
		})
	}

	if !compact {
		// V4.6 Settings -> Global Profile: macOS Inset Grouped Style (0 full-width lines, 100% de-technified)
		ui.Column().Style(s.Width(s.Fill), s.Gap(20)).Children(func() {
			// Top header: title + count on left, 3 borderless actions on right
			ui.Row().Style(s.Width(s.Fill), s.Align(s.Center), s.Justify(s.SpaceBetween), s.Gap(12)).Children(func() {
				ui.Row().Style(s.Align(s.Center), s.Gap(8)).Children(func() {
					ui.Text("全局画像").Style(s.FontSize(20), s.FontWeight(s.Semibold), s.TextColor(s.Palette.Text))
					ui.Show(func() bool { return hotCountMemo.Get() > 0 }, func() {
						ui.Text(func() string {
							return fmt.Sprintf("%d 条记忆", hotCountMemo.Get())
						}).Style(s.FontSize(12.5), s.TextColor(textTertiaryColor()), tnumAttr())
					})
				})
				ui.Row().Style(s.Align(s.Center), s.Gap(6)).Children(func() {
					textLinkBtn("变更历史", s.Palette.TextMuted, func() {
						revisionsOpen.Set(true)
					})
					textLinkBtn("不再记住", s.Palette.TextMuted, func() {
						blocklistOpen.Set(true)
					})
					textLinkBtn("+ 新增", s.Palette.Accent, func() {
						createErr.Set("")
						createOpen.Set(true)
					}).Label("新增记忆")
				})
			})

			renderPanelNotices()

			// Primary Inset Group: capacity bar + hot memories separated by 16px-indented dividers
			insetGroup(func() {
				ui.Box().Style(s.Width(s.Fill), s.Padding(14, 16, 12, 16)).Children(func() {
					renderCapacityBar()
				})

				ui.Dynamic(func() {
					mems := panel.Memories.Get()
					var pinnedHot, normalHot []protocol.MemoryDTO
					for _, m := range mems {
						if m.Tier == protocol.MemoryTierCold {
							continue
						}
						if m.IsPinned {
							pinnedHot = append(pinnedHot, m)
						} else {
							normalHot = append(normalHot, m)
						}
					}
					hotMems := append(pinnedHot, normalHot...)

					if len(hotMems) == 0 {
						loading := panel.Loading != nil && panel.Loading.Get()
						hint := emptyHint
						if loading {
							hint = "正在加载记忆…"
						}
						ui.Row().Style(s.Width(s.Fill), s.Justify(s.Center), s.Padding(24, 16, 32, 16)).Children(func() {
							ui.Text(hint).Style(s.FontSize(12.5), s.TextColor(textTertiaryColor()), s.TextAlign(s.Center))
						})
						return
					}

					ui.Column().Style(s.Width(s.Fill)).Children(func() {
						for idx, item := range hotMems {
							if idx > 0 {
								insetGroupDivider()
							}
							ui.Column().Group().Style(
								s.Width(s.Fill),
								s.Padding(12, 16),
								s.Hover(s.Background(insetRowHoverColor())),
								ui.Animate(&ui.Transition{Colors: true, Animation: animPress120}),
								s.Gap(5),
							).Children(func() {
								renderMemRowContent(item, false, model.MemoryV25Meta{})
							})
						}
					})
				})
			})

			// Independent collapsible Inset Group for older memories (shown only when cold memories exist)
			ui.Dynamic(func() {
				mems := panel.Memories.Get()
				var memMeta map[string]model.MemoryV25Meta
				if panel.MemoryMeta != nil {
					memMeta = panel.MemoryMeta.Get()
				}
				var coldMems []protocol.MemoryDTO
				for _, m := range mems {
					if m.Tier == protocol.MemoryTierCold {
						coldMems = append(coldMems, m)
					}
				}
				if len(coldMems) == 0 {
					return
				}

				foldLabel := fmt.Sprintf("更多较早记忆（%d 条）", len(coldMems))
				insetGroup(func() {
					ui.ButtonBase().
						Label(foldLabel).
						Style(
							s.Width(s.Fill),
							s.Padding(13, 16),
							s.Align(s.Center),
							s.Justify(s.Start),
							s.Gap(6),
							s.Hover(s.Background(insetRowHoverColor())),
							ui.Animate(&ui.Transition{Colors: true, Animation: animPress120}),
						).
						OnClick(func() {
							olderMemoriesExpanded.Set(!olderMemoriesExpanded.Peek())
						}).
						Children(func() {
							ui.Text(func() string {
								if olderMemoriesExpanded.Get() {
									return "▾"
								}
								return "▸"
							}).Style(s.FontSize(11), s.TextColor(s.Palette.TextMuted))
							ui.Text(foldLabel).Style(s.FontSize(12.5), s.FontWeight(s.Medium), s.TextColor(s.Palette.TextMuted), tnumAttr())
						})

					ui.Show(olderMemoriesExpanded, func() {
						ui.Column().Style(s.Width(s.Fill)).Children(func() {
							for _, item := range coldMems {
								insetGroupDivider()
								ui.Column().Group().Style(
									s.Width(s.Fill),
									s.Padding(12, 16),
									s.Hover(s.Background(insetRowHoverColor())),
									ui.Animate(&ui.Transition{Colors: true, Animation: animPress120}),
									s.Gap(5),
								).Children(func() {
									renderMemRowContent(item, true, memMeta[item.ID])
								})
							}
						})
					})
				})
			})
		})
	} else {
		// Compact 272px Bot Inspector memory panel
		ui.Column().Style(s.Width(s.Fill), s.Gap(8)).Children(func() {
			renderCapacityBar()
			renderPanelNotices()

			// Compact Toolbar Row: left "N 条记忆" (hidden when N==0), right 3 borderless icon buttons
			ui.Row().Style(s.Width(s.Fill), s.Align(s.Center), s.Justify(s.SpaceBetween), s.Gap(6)).Children(func() {
				ui.Box().Style(s.Align(s.Center)).Children(func() {
					ui.Show(func() bool { return hotCountMemo.Get() > 0 }, func() {
						ui.Text(func() string {
							return fmt.Sprintf("%d 条记忆", hotCountMemo.Get())
						}).Style(
							s.FontSize(11.5),
							s.TextColor(textTertiaryColor()),
							tnumAttr(),
						)
					})
				})
				ui.Row().Style(s.Align(s.Center), s.Gap(2)).Children(func() {
					renderIconButton(sh, "变更历史", "变更历史", "clock.arrow.circlepath", svgHistory, 14, false, func() {
						revisionsOpen.Set(true)
					})
					renderIconButton(sh, "不再记住", "不再记住", "nosign", svgBan, 14, false, func() {
						blocklistOpen.Set(true)
					})
					renderIconButton(sh, "新增记忆", "新增记忆", "plus", svgPlus, 15, false, func() {
						createErr.Set("")
						createOpen.Set(true)
					})
				})
			})

			renderCompactMemRow := func(mem protocol.MemoryDTO, older bool, meta model.MemoryV25Meta) {
				ui.Column().Group().Style(
					s.Width(s.Fill),
					s.Padding(10, 4),
					s.Radius(6),
					s.BorderWidth(1, 0, 0, 0),
					s.BorderColor(s.Palette.Border),
					s.Hover(s.Background(s.Palette.SurfaceHover)),
					s.Gap(5),
				).Children(func() {
					renderMemRowContent(mem, older, meta)
				})
			}

			ui.Dynamic(func() {
				mems := panel.Memories.Get()
				var memMeta map[string]model.MemoryV25Meta
				if panel.MemoryMeta != nil {
					memMeta = panel.MemoryMeta.Get()
				}
				var pinnedHot, normalHot, coldMems []protocol.MemoryDTO
				for _, m := range mems {
					if m.Tier == protocol.MemoryTierCold {
						coldMems = append(coldMems, m)
						continue
					}
					if m.IsPinned {
						pinnedHot = append(pinnedHot, m)
					} else {
						normalHot = append(normalHot, m)
					}
				}
				hotMems := append(pinnedHot, normalHot...)

				if len(hotMems) == 0 && len(coldMems) == 0 {
					loading := panel.Loading != nil && panel.Loading.Get()
					hint := emptyHint
					if loading {
						hint = "正在加载记忆…"
					}
					ui.Row().Style(s.Width(s.Fill), s.Justify(s.Center), s.Padding(24, 8)).Children(func() {
						ui.Text(hint).Style(s.FontSize(12), s.TextColor(textTertiaryColor()), s.TextAlign(s.Center))
					})
					return
				}

				ui.Column().Style(s.Width(s.Fill)).Children(func() {
					for _, item := range hotMems {
						renderCompactMemRow(item, false, model.MemoryV25Meta{})
					}

					if len(coldMems) > 0 {
						foldLabel := fmt.Sprintf("更多较早记忆（%d 条）", len(coldMems))
						ui.ButtonBase().
							Label(foldLabel).
							Style(
								s.Width(s.Fill),
								s.Padding(11, 4),
								s.BorderWidth(1, 0, 0, 0),
								s.BorderColor(s.Palette.Border),
								s.Align(s.Center),
								s.Justify(s.Start),
								s.Gap(6),
								s.Hover(s.Background(s.Palette.SurfaceHover)),
							).
							OnClick(func() {
								olderMemoriesExpanded.Set(!olderMemoriesExpanded.Peek())
							}).
							Children(func() {
								ui.Text(func() string {
									if olderMemoriesExpanded.Get() {
										return "▾"
									}
									return "▸"
								}).Style(s.FontSize(11), s.TextColor(s.Palette.TextMuted))
								ui.Text(foldLabel).Style(s.FontSize(12), s.TextColor(s.Palette.TextMuted), tnumAttr())
							})

						ui.Show(olderMemoriesExpanded, func() {
							ui.Column().Style(s.Width(s.Fill)).Children(func() {
								for _, item := range coldMems {
									renderCompactMemRow(item, true, memMeta[item.ID])
								}
							})
						})
					}
				})
			})
		})
	}

	// Create Memory Dialog (progressive char reveal >=350, amber >400, red & disabled >1000, de-technified 422 error)
	ui.Dialog(createOpen, func(el ui.Element) {
		el.Style(modalPanelStyle(480, 540))
		ui.Text("新增记忆 · "+scopeTitle).Style(s.FontSize(16), s.FontWeight(s.Semibold))

		ui.ScrollView().Style(s.Width(s.Fill), s.MaxHeight(390)).Children(func() {
			ui.Column().Style(s.Width(s.Fill), s.Gap(10)).Children(func() {
				ui.Field("记忆内容", func() {
					ui.TextArea(createContent).Lines(4, 8).Placeholder("写下希望助手记住的内容…").Style(s.Width(s.Fill))
				})
				renderMemoryLengthAndSecretHints(createContent)

				ui.Show(func() bool { return createErr.Get() != "" }, func() {
					flatInlineNoticeSig(memoryDangerColor(), dangerSoftColor(), createErr)
				})

				kvRow("置顶记忆", func() {
					ui.Switch(createPinned, "")
				})
				ui.Field("有效期（天）", func() {
					ui.TextInput(createTTLDays).Placeholder("留空表示长期有效").Style(s.Width(s.Fill))
				})
			})
		})

		createSaveDisabled := func() bool {
			return createSaving.Get() || utf8.RuneCountInString(createContent.Get()) > memoryHardLimitRunes
		}

		dialogFooter(sh,
			func() {
				ghostActionBtn(sh, "取消", func() {
					createErr.Set("")
					createOpen.Set(false)
				})
			},
			func() {
				primaryActionBtn(sh, "保存", createSaveDisabled, func() {
					if createSaving.Peek() {
						return
					}
					text := strings.TrimSpace(createContent.Peek())
					if text == "" {
						createErr.Set("记忆内容不能为空")
						return
					}
					if utf8.RuneCountInString(text) > memoryHardLimitRunes {
						createErr.Set("超出字数限制（最多 1,000 字）")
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

	// Edit Memory Dialog (progressive char reveal, red & disabled >1000, 409 triggers ConflictDialog)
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
					flatInlineNoticeSig(memoryDangerColor(), dangerSoftColor(), editErr)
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

		editSaveDisabled := func() bool {
			return editSaving.Get() || utf8.RuneCountInString(editContent.Get()) > memoryHardLimitRunes
		}

		dialogFooter(sh,
			func() {
				ghostActionBtn(sh, "取消", func() {
					editErr.Set("")
					editOpen.Set(false)
				})
			},
			func() {
				primaryActionBtn(sh, "保存修改", editSaveDisabled, func() {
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
						editErr.Set("超出字数限制（最多 1,000 字）")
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
						_, err := sh.App.UpdateMemoryFromWindow(context.Background(), sourceWindowID, *mem, draftText, pinned, exp, clearExp)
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

	// Change History Dialog (V4.3 / V2.5-A de-technified: 新增/修改/删除/自动归档/自动整合/已撤销 + relative time + summary + 撤销)
	ui.Dialog(revisionsOpen, func(el ui.Element) {
		el.Style(modalPanelStyle(520, 520))
		ui.Row().Style(s.Width(s.Fill), s.Align(s.Center), s.Justify(s.SpaceBetween)).Children(func() {
			ui.Text("变更历史").Style(s.FontSize(16), s.FontWeight(s.Semibold))
			renderIconButton(sh, "关闭", "关闭", "xmark", svgClose, 13, false, func() {
				revisionsOpen.Set(false)
			})
		})
		ui.Show(func() bool { return revErr.Get() != "" }, func() {
			flatInlineNoticeSig(memoryDangerColor(), dangerSoftColor(), revErr)
		})
		hairlineDivider()
		ui.ScrollView().Style(s.Grow(1), s.Width(s.Fill), s.MaxHeight(400)).Children(func() {
			ui.Dynamic(func() {
				revs := panel.Revisions.Get()
				busyID := revBusyID.Get()
				appRevertBusy := sh.App.MemoryRevertBusyIDs.Get()
				offline := sh.App.OfflineMode.Get()
				if len(revs) == 0 {
					ui.Text("暂无变更记录").Style(s.FontSize(12), s.TextColor(textTertiaryColor()), s.Padding(12, 0))
					return
				}
				ui.Column().Style(s.Width(s.Fill)).Children(func() {
					for idx, rv := range revs {
						rev := rv
						bw := s.BorderWidth(0, 0, 1, 0)
						if idx == len(revs)-1 {
							bw = s.BorderWidth(0)
						}
						actionText := memoryActionLabel(rev.Action)
						if rev.RevertedByRevisionID != nil {
							actionText = "已撤销"
						}
						relTime := formatRelativeTime(rev.CreatedAt)
						headline := actionText
						if relTime != "" {
							headline = actionText + " · " + relTime
						}
						summary := extractRevisionSummary(rev)

						ui.Row().Style(
							s.Width(s.Fill),
							s.Padding(10, 0),
							bw,
							s.BorderColor(s.Palette.Border),
							s.Align(s.Center),
							s.Justify(s.SpaceBetween),
							s.Gap(10),
						).Children(func() {
							ui.Column().Style(s.Gap(3), s.Grow(1), s.MinWidth(0)).Children(func() {
								ui.Text(headline).Style(s.FontSize(12.5), s.FontWeight(s.Medium), tnumAttr())
								if summary != "" {
									ui.Text(summary).Style(s.FontSize(12), s.TextColor(s.Palette.TextMuted), s.LineHeight(1.45))
								}
							})
							if rev.RevertedByRevisionID == nil && rev.Action != protocol.MemoryActionRevert {
								isRevBusy := busyID == rev.ID || appRevertBusy[rev.ID]
								anyRevBusy := busyID != "" || len(appRevertBusy) > 0
								lbl := "撤销"
								if isRevBusy {
									lbl = "撤销中…"
								}
								btn := ghostActionBtn(sh, lbl, func() {
									if revBusyID.Peek() != "" || len(sh.App.MemoryRevertBusyIDs.Peek()) > 0 {
										return
									}
									if sh.App.OfflineMode.Peek() {
										revErr.Set("当前处于离线只读模式，暂无法撤销记忆变更")
										return
									}
									revErr.Set("")
									revBusyID.Set(rev.ID)
									go func(rID string) {
										err := sh.App.RevertRevision(sh.App.SessionContext(), rID, scope, botID)
										sh.App.RunOnUI(func() {
											if revBusyID.Peek() == rID {
												revBusyID.Set("")
											}
											if err != nil {
												revErr.Set("撤销失败：" + formatMemoryActionError(err))
											}
										})
									}(rev.ID)
								})
								btn.Disabled(offline || anyRevBusy)
							}
						})
					}
				})
			})
		})
	})

	// 「不再记住」Dialog (V4.3 de-technified replacement for 遗忘屏蔽列表 / 黑名单)
	ui.Dialog(blocklistOpen, func(el ui.Element) {
		el.Style(modalPanelStyle(500, 480))
		ui.Row().Style(s.Width(s.Fill), s.Align(s.Center), s.Justify(s.SpaceBetween)).Children(func() {
			ui.Text("不再记住").Style(s.FontSize(16), s.FontWeight(s.Semibold))
			renderIconButton(sh, "关闭", "关闭", "xmark", svgClose, 13, false, func() {
				blocklistOpen.Set(false)
			})
		})
		hairlineDivider()
		ui.ScrollView().Style(s.Grow(1), s.Width(s.Fill), s.MaxHeight(360)).Children(func() {
			ui.Dynamic(func() {
				items := panel.Blocklist.Get()
				if len(items) == 0 {
					ui.Text("暂无「不再记住」的内容").Style(s.FontSize(12), s.TextColor(textTertiaryColor()), s.Padding(12, 0))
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
							ui.Text(item.IntentText).Style(s.FontSize(12.5), s.FontWeight(s.Medium), s.Grow(1), s.MinWidth(0))
							ghostActionBtn(sh, "恢复允许记录", func() {
								go func() { _ = sh.App.DeleteBlocklistItem(context.Background(), item) }()
							})
						})
					}
				})
			})
		})
	})
}

// renderMemoryConflictDialog renders the 409 Optimistic Lock Conflict modal scoped to windowID
// ("" = main window, "standalone:<botID>" = standalone window) so only the originating window
// displays the modal and open windows never show duplicate dialogs.
func renderMemoryConflictDialog(sh *ShellUI, windowID string) {
	matchesWindow := func(c *model.MemoryConflictDraft) bool {
		return c != nil && c.SourceWindowID == windowID
	}
	initialConflict := sh.App.MemoryConflict.Peek()
	initialDraft := ""
	if matchesWindow(initialConflict) {
		initialDraft = initialConflict.DraftContent
	}
	open := ui.NewSignal(matchesWindow(initialConflict))
	mergedDraft := ui.NewSignal(initialDraft)
	conflictErr := ui.NewSignal("")
	submitting := ui.NewSignal(false)

	syncFromConflict := func(c *model.MemoryConflictDraft) {
		if matchesWindow(c) {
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

	// Clear stale MemoryConflict when user dismisses the dialog via Escape or backdrop click (V3-P1-4),
	// scoped strictly to conflicts belonging to this window.
	openInit := false
	ui.Watch(open.Get, func(on, _ bool) {
		if !openInit {
			openInit = true
			return
		}
		if !on && matchesWindow(sh.App.MemoryConflict.Peek()) {
			sh.App.SetMemoryConflict(nil)
		}
	})

	ui.Dialog(open, func(el ui.Element) {
		el.Style(modalPanelStyle(640, 540))
		ui.Dynamic(func() {
			c := sh.App.MemoryConflict.Get()
			if !matchesWindow(c) {
				return
			}
			ui.Text("记忆内容有更新").Style(s.FontSize(16), s.FontWeight(s.Semibold), s.TextColor(s.Palette.Warning))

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
								ui.Text("当前最新内容").Style(
									s.FontSize(12), s.FontWeight(s.Semibold), s.TextColor(s.Palette.TextMuted),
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
					ghostActionBtn(sh, "放弃修改，保留最新", func() {
						conflictErr.Set("")
						sh.App.ResolveMemoryConflictUseLatest(context.Background())
					})
				},
				func() {
					conflictSaveDisabled := func() bool {
						return submitting.Get() || utf8.RuneCountInString(mergedDraft.Get()) > memoryHardLimitRunes
					}
					primaryActionBtn(sh, "覆盖保存我的内容", conflictSaveDisabled, func() {
						if submitting.Peek() {
							return
						}
						trimmed := strings.TrimSpace(mergedDraft.Peek())
						if trimmed == "" {
							conflictErr.Set("记忆内容不能为空")
							return
						}
						if utf8.RuneCountInString(trimmed) > memoryHardLimitRunes {
							conflictErr.Set("超出字数限制（最多 1,000 字）")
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
