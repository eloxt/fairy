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
	return model.FormatMemoryActionError(err)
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
	blockBusyID := ui.NewSignal("")
	blockErr := ui.NewSignal("")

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
		if !on && !createSaving.Peek() {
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
		if !on && !editSaving.Peek() {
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
			typoBody(sh.IsMacOS()),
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

			// Primary Inset Group: hot memories separated by 16px-indented dividers
			insetGroup(func() {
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
						ui.Row().Style(s.Width(s.Fill), s.Justify(s.Center), s.Padding(28, 16)).Children(func() {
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
		// Compact Bot Inspector memory panel
		ui.Column().Style(s.Width(s.Fill), s.Gap(8)).Children(func() {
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
					s.Padding(10, 12),
					s.Hover(s.Background(insetRowHoverColor())),
					ui.Animate(&ui.Transition{Colors: true, Animation: animPress120}),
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
					insetGroup(func() {
						ui.Row().Style(s.Width(s.Fill), s.Justify(s.Center), s.Padding(24, 12)).Children(func() {
							ui.Text(hint).Style(s.FontSize(12), s.TextColor(textTertiaryColor()), s.TextAlign(s.Center))
						})
					})
					return
				}

				ui.Column().Style(s.Width(s.Fill), s.Gap(10)).Children(func() {
					if len(hotMems) > 0 {
						insetGroup(func() {
							for idx, item := range hotMems {
								if idx > 0 {
									insetGroupDivider()
								}
								renderCompactMemRow(item, false, model.MemoryV25Meta{})
							}
						})
					}

					if len(coldMems) > 0 {
						foldLabel := fmt.Sprintf("更多较早记忆（%d 条）", len(coldMems))
						insetGroup(func() {
							ui.ButtonBase().
								Label(foldLabel).
								Style(
									s.Width(s.Fill),
									s.Padding(10, 12),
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
									ui.Text(foldLabel).Style(s.FontSize(12), s.FontWeight(s.Medium), s.TextColor(s.Palette.TextMuted), tnumAttr())
								})

							ui.Show(olderMemoriesExpanded, func() {
								ui.Column().Style(s.Width(s.Fill)).Children(func() {
									for _, item := range coldMems {
										insetGroupDivider()
										renderCompactMemRow(item, true, memMeta[item.ID])
									}
								})
							})
						})
					}
				})
			})
		})
	}

	// A-09: Create Memory Modal (MD 480, top-aligned labels + fairySwitch, empty disables Save)
	createSaveDisabled := func() bool {
		if createSaving.Get() {
			return true
		}
		trimmed := strings.TrimSpace(createContent.Get())
		return trimmed == "" || utf8.RuneCountInString(trimmed) > memoryHardLimitRunes
	}
	fairyModal(sh, ModalSpec{
		Open:       createOpen,
		Size:       ModalSizeMD,
		Title:      "新增记忆 · " + scopeTitle,
		Scrollable: true,
		Saving:     createSaving,
		Body: func(_ ui.Element) {
			modalField("记忆内容", func() {
				ta := ui.TextArea(createContent).Lines(4, 8).Placeholder("写下希望助手记住的内容…")
				ta.Label("记忆内容").Style(s.Width(s.Fill))
				ta.Focus()
			})
			renderMemoryLengthAndSecretHints(createContent)

			modalSwitchRow("置顶记忆", createPinned, "")

			modalField("有效期（天）", func() {
				ui.TextInput(createTTLDays).Placeholder("留空表示长期有效").Label("有效期（天）").Style(modalInputStyle())
			})
		},
		Banners: func() {
			ui.Show(func() bool { return createErr.Get() != "" }, func() {
				flatInlineNoticeSig(memoryDangerColor(), dangerSoftColor(), createErr)
			})
		},
		FooterSecondary: func() {
			ghostActionBtnDisabled(sh, "取消", nil, createSaving, func() {
				if createSaving.Peek() {
					return
				}
				createErr.Set("")
				createOpen.Set(false)
			})
		},
		FooterPrimary: func() {
			primaryActionBtnDyn(sh, "保存", func() string {
				if createSaving.Get() {
					return "保存中…"
				}
				return "保存"
			}, createSaveDisabled, func() {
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
	})

	// A-10: Edit Memory Modal (MD 480, clearing expiry auto-disables TTL input, unified "保存" verb)
	editSaveDisabled := func() bool {
		if editSaving.Get() {
			return true
		}
		trimmed := strings.TrimSpace(editContent.Get())
		return trimmed == "" || utf8.RuneCountInString(trimmed) > memoryHardLimitRunes
	}
	fairyModal(sh, ModalSpec{
		Open:       editOpen,
		Size:       ModalSizeMD,
		Title:      "编辑记忆",
		Scrollable: true,
		Saving:     editSaving,
		Body: func(_ ui.Element) {
			modalField("记忆内容", func() {
				ta := ui.TextArea(editContent).Lines(4, 8)
				ta.Label("记忆内容").Style(s.Width(s.Fill))
				ta.Focus()
			})
			renderMemoryLengthAndSecretHints(editContent)

			modalSwitchRow("置顶记忆", editPinned, "")

			modalField("更新有效期（天）", func() {
				ttlInput := ui.TextInput(editTTLDays).Placeholder("留空保持原有效期")
				ttlInput.Label("更新有效期（天）").
					Disabled(editClearExpiry).
					Style(modalInputStyle(), s.Disabled(s.Opacity(0.45)))
			})

			modalSwitchRow("清除过期时间", editClearExpiry, "")
		},
		Banners: func() {
			ui.Show(func() bool { return editErr.Get() != "" }, func() {
				flatInlineNoticeSig(memoryDangerColor(), dangerSoftColor(), editErr)
			})
		},
		FooterSecondary: func() {
			ghostActionBtnDisabled(sh, "取消", nil, editSaving, func() {
				if editSaving.Peek() {
					return
				}
				editErr.Set("")
				editOpen.Set(false)
			})
		},
		FooterPrimary: func() {
			primaryActionBtnDyn(sh, "保存", func() string {
				if editSaving.Get() {
					return "保存中…"
				}
				return "保存"
			}, editSaveDisabled, func() {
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
				clearExp := editClearExpiry.Peek()
				var exp *time.Time
				if !clearExp {
					if d, err := strconv.Atoi(strings.TrimSpace(editTTLDays.Peek())); err == nil && d > 0 {
						t := time.Now().UTC().AddDate(0, 0, d)
						exp = &t
					}
				}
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
	})

	// A-11: Change History Modal (MD 480, 0.5dip list dividers, semantic action pills, Header × sole close)
	fairyModal(sh, ModalSpec{
		Open:       revisionsOpen,
		Size:       ModalSizeMD,
		Title:      "变更历史",
		Scrollable: true,
		Body: func(_ ui.Element) {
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
						bw := s.BorderWidth(0, 0, 0.5, 0)
						if idx == len(revs)-1 {
							bw = s.BorderWidth(0)
						}
						actionText := memoryActionLabel(rev.Action)
						pillFg, pillBg := mutedBadgeTextColor(), mutedBadgeBgColor()
						switch rev.Action {
						case protocol.MemoryActionCreate, protocol.MemoryActionRestore:
							pillFg, pillBg = successBadgeTextColor(), successBadgeBgColor()
						case protocol.MemoryActionDelete, protocol.MemoryActionForget:
							pillFg, pillBg = s.Palette.Danger, dangerSoftColor()
						case protocol.MemoryActionArchive, model.MemoryActionSleepArchive, model.MemoryActionSleepMerge:
							pillFg, pillBg = reauthBadgeTextColor(), reauthBadgeBgColor()
						}
						if rev.RevertedByRevisionID != nil {
							actionText = "已撤销"
							pillFg, pillBg = mutedBadgeTextColor(), mutedBadgeBgColor()
						}
						relTime := formatRelativeTime(rev.CreatedAt)
						summary := extractRevisionSummary(rev)

						ui.Row().Style(
							s.Width(s.Fill),
							s.Padding(10, 0),
							bw,
							s.BorderColor(hairlineSubtleColor()),
							s.Align(s.Center),
							s.Justify(s.SpaceBetween),
							s.Gap(10),
						).Children(func() {
							ui.Column().Style(s.Gap(4), s.Grow(1), s.MinWidth(0)).Children(func() {
								ui.Row().Style(s.Align(s.Center), s.Gap(6)).Children(func() {
									statusPill(actionText, pillFg, pillBg)
									if relTime != "" {
										ui.Text(relTime).Style(s.FontSize(11.5), s.TextColor(s.Palette.TextMuted), tnumAttr())
									}
								})
								if summary != "" {
									ui.Text(summary).Style(s.FontSize(12), s.TextColor(s.Palette.Text), s.LineHeight(1.45))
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
		},
		Banners: func() {
			ui.Show(func() bool { return revErr.Get() != "" }, func() {
				flatInlineNoticeSig(memoryDangerColor(), dangerSoftColor(), revErr)
			})
		},
	})

	// A-12: 「不再记住」Modal (MD 480, subtitle, 0.5dip list dividers, loading/error/offline guard, Header × sole close)
	blockOpenInit := false
	ui.Watch(blocklistOpen.Get, func(on, _ bool) {
		if !blockOpenInit {
			blockOpenInit = true
			return
		}
		if !on {
			blockErr.Set("")
			blockBusyID.Set("")
		}
	})
	fairyModal(sh, ModalSpec{
		Open:       blocklistOpen,
		Size:       ModalSizeMD,
		Title:      "不再记住",
		Subtitle:   "助手将跳过自动记录以下主题或偏好，可随时恢复",
		Scrollable: true,
		Body: func(_ ui.Element) {
			ui.Dynamic(func() {
				items := panel.Blocklist.Get()
				busyID := blockBusyID.Get()
				offline := sh.App.OfflineMode.Get()
				if len(items) == 0 {
					ui.Text("暂无「不再记住」的内容").Style(s.FontSize(12), s.TextColor(textTertiaryColor()), s.Padding(12, 0))
					return
				}
				ui.Column().Style(s.Width(s.Fill)).Children(func() {
					for idx, bi := range items {
						item := bi
						bw := s.BorderWidth(0, 0, 0.5, 0)
						if idx == len(items)-1 {
							bw = s.BorderWidth(0)
						}
						isBusy := busyID == item.ID
						anyBusy := busyID != ""
						lbl := "恢复允许记录"
						if isBusy {
							lbl = "恢复中…"
						}
						ui.Row().Style(
							s.Width(s.Fill),
							s.Padding(10, 0),
							bw,
							s.BorderColor(hairlineSubtleColor()),
							s.Align(s.Center),
							s.Justify(s.SpaceBetween),
							s.Gap(10),
						).Children(func() {
							ui.Text(item.IntentText).Style(s.FontSize(12.5), s.FontWeight(s.Medium), s.Grow(1), s.MinWidth(0))
							btn := ghostActionBtn(sh, lbl, func() {
								if blockBusyID.Peek() != "" {
									return
								}
								if sh.App.OfflineMode.Peek() {
									blockErr.Set("当前处于离线只读模式，暂无法恢复")
									return
								}
								blockErr.Set("")
								blockBusyID.Set(item.ID)
								go func(target protocol.MemoryBlocklistDTO) {
									err := sh.App.DeleteBlocklistItem(context.Background(), target)
									sh.App.RunOnUI(func() {
										if blockBusyID.Peek() == target.ID {
											blockBusyID.Set("")
										}
										if err != nil {
											blockErr.Set("恢复失败：" + formatMemoryActionError(err))
										}
									})
								}(item)
							})
							btn.Disabled(offline || anyBusy)
						})
					}
				})
			})
		},
		Banners: func() {
			ui.Show(func() bool { return blockErr.Get() != "" }, func() {
				flatInlineNoticeSig(memoryDangerColor(), dangerSoftColor(), blockErr)
			})
		},
	})
}

// renderMemoryConflictDialog renders the A-13 409 Optimistic Lock Conflict modal (XL 680) scoped to windowID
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
			submitting.Set(false)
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
		if !on && !submitting.Peek() && matchesWindow(sh.App.MemoryConflict.Peek()) {
			sh.App.SetMemoryConflict(nil)
		}
	})

	conflictSaveDisabled := func() bool {
		if submitting.Get() {
			return true
		}
		trimmed := strings.TrimSpace(mergedDraft.Get())
		return trimmed == "" || utf8.RuneCountInString(trimmed) > memoryHardLimitRunes
	}

	fairyModal(sh, ModalSpec{
		Open:       open,
		Size:       ModalSizeXL,
		Title:      "记忆内容有更新",
		Subtitle:   "该条记忆已在其他位置修改，请对比并合并要保留的内容",
		Scrollable: true,
		Saving:     submitting,
		Body: func(_ ui.Element) {
			ui.Dynamic(func() {
				c := sh.App.MemoryConflict.Get()
				if !matchesWindow(c) {
					return
				}
				ui.Row().Style(s.Width(s.Fill), s.Gap(16), s.Align(s.Start)).Children(func() {
					ui.Column().Style(s.Grow(1), s.MinWidth(0), s.Gap(8)).Children(func() {
						modalField("合并后的记忆内容", func() {
							ta := ui.TextArea(mergedDraft).Lines(5, 10).Placeholder("编辑合并后的记忆内容…")
							ta.Label("合并后的记忆内容").Style(s.Width(s.Fill))
							ta.Focus()
						})
						renderMemoryLengthAndSecretHints(mergedDraft)
					})

					ui.Column().Style(
						s.Grow(1),
						s.MinWidth(0),
						s.BorderWidth(0, 0, 0, 0.5),
						s.BorderColor(hairlineSubtleColor()),
						s.PaddingLeft(16),
						s.Gap(8),
					).Children(func() {
						modalWell(func() {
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
				})
			})
		},
		Banners: func() {
			ui.Show(func() bool { return conflictErr.Get() != "" }, func() {
				flatInlineNoticeSig(s.Palette.Danger, dangerSoftColor(), conflictErr)
			})
		},
		FooterSecondary: func() {
			ghostActionBtnDisabled(sh, "放弃修改", nil, submitting, func() {
				if submitting.Peek() {
					return
				}
				conflictErr.Set("")
				sh.App.ResolveMemoryConflictUseLatest(context.Background())
			})
		},
		FooterPrimary: func() {
			primaryActionBtnDyn(sh, "覆盖保存", func() string {
				if submitting.Get() {
					return "保存中…"
				}
				return "覆盖保存"
			}, conflictSaveDisabled, func() {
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
	})
}
