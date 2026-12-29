package main

import (
	"errors"
	"fmt"
	"strconv"
	"strings"
	"sync/atomic"
	"time"
	"unicode/utf8"

	s "github.com/egoist/mygo/style"
	"github.com/egoist/mygo/ui"

	"github.com/eloxt/fairy/desktop/model"
	"github.com/eloxt/fairy/shared/prompttmpl"
	"github.com/eloxt/fairy/shared/protocol"
)

func formatPromptCommaInt(n int) string {
	neg := n < 0
	if neg {
		n = -n
	}
	raw := strconv.Itoa(n)
	if len(raw) <= 3 {
		if neg {
			return "-" + raw
		}
		return raw
	}
	var b strings.Builder
	if neg {
		b.WriteByte('-')
	}
	rem := len(raw) % 3
	if rem > 0 {
		b.WriteString(raw[:rem])
		if len(raw) > rem {
			b.WriteByte(',')
		}
	}
	for i := rem; i < len(raw); i += 3 {
		if i > rem {
			b.WriteByte(',')
		}
		b.WriteString(raw[i : i+3])
	}
	return b.String()
}

func mapPromptHighlightsToTextRanges(raw string, spans []prompttmpl.HighlightSpan) []ui.TextRange {
	if len(spans) == 0 {
		return nil
	}
	var normToRaw []int
	if strings.ContainsRune(raw, '\r') {
		rawRunes := []rune(raw)
		normToRaw = make([]int, 0, len(rawRunes)+1)
		for i := 0; i < len(rawRunes); {
			normToRaw = append(normToRaw, i)
			if rawRunes[i] == '\r' && i+1 < len(rawRunes) && rawRunes[i+1] == '\n' {
				i += 2
			} else {
				i++
			}
		}
		normToRaw = append(normToRaw, len(rawRunes))
	}
	mapIdx := func(normIdx int) int {
		if normToRaw == nil {
			return normIdx
		}
		if normIdx < 0 {
			return 0
		}
		if normIdx >= len(normToRaw) {
			return normToRaw[len(normToRaw)-1]
		}
		return normToRaw[normIdx]
	}

	out := make([]ui.TextRange, 0, len(spans))
	for _, sp := range spans {
		st := mapIdx(sp.StartRune)
		en := mapIdx(sp.EndRune)
		if en <= st {
			continue
		}
		switch sp.Kind {
		case prompttmpl.HighlightValidPlaceholder:
			out = append(out, ui.TextRange{
				Start:      st,
				End:        en,
				Color:      promptRangeValidTextColor(),
				Weight:     s.Semibold,
				Background: promptRangeValidBgColor(),
				Radius:     4,
				PaddingX:   2,
			})
		case prompttmpl.HighlightSyntaxError:
			out = append(out, ui.TextRange{
				Start:       st,
				End:         en,
				Color:       promptRangeErrorTextColor(),
				Weight:      s.Semibold,
				Background:  promptRangeErrorBgColor(),
				Radius:      4,
				BorderWidth: 1,
				BorderColor: promptRangeErrorTextColor(),
				PaddingX:    2,
			})
		}
	}
	return out
}

func formatPromptMetaSummary(dto *protocol.AdminSystemPromptDTO) string {
	if dto == nil {
		return "内置默认模板（未自定义）"
	}
	parts := make([]string, 0, 3)
	if dto.Version > 0 {
		if dto.IsDefault {
			parts = append(parts, fmt.Sprintf("v%d（已恢复默认）", dto.Version))
		} else {
			parts = append(parts, fmt.Sprintf("v%d", dto.Version))
		}
	} else {
		parts = append(parts, "内置默认（未自定义）")
	}
	if dto.UpdatedAt != nil && !dto.UpdatedAt.IsZero() {
		parts = append(parts, "更新于 "+dto.UpdatedAt.Local().Format("2006-01-02 15:04"))
	}
	if name := strings.TrimSpace(dto.UpdatedByName); name != "" {
		parts = append(parts, "操作人："+name)
	}
	if len(parts) == 0 {
		return "内置默认模板"
	}
	return strings.Join(parts, " · ")
}

func renderAdminSystemPromptSection(sh *ShellUI) {
	var sectionAlive atomic.Bool
	sectionAlive.Store(true)
	var loadGen uint64
	var saveGen uint64
	var resetGen uint64
	var previewGen uint64
	var copyGen uint64

	ui.OnCleanup(func() {
		sectionAlive.Store(false)
		loadGen++
		saveGen++
		resetGen++
		previewGen++
		copyGen++
	})

	currentAccountID := func() string {
		if sh == nil || sh.App == nil {
			return ""
		}
		if u := sh.App.CurrentUser.Peek(); u != nil {
			return u.ID
		}
		return ""
	}

	peekDTO := func() *protocol.AdminSystemPromptDTO {
		if sh == nil || sh.App == nil || sh.App.AdminSystemPrompt == nil {
			return nil
		}
		return sh.App.AdminSystemPrompt.Peek()
	}

	defaultTemplateText := func() string {
		if dto := peekDTO(); dto != nil && strings.TrimSpace(dto.DefaultTemplate) != "" {
			return dto.DefaultTemplate
		}
		return prompttmpl.DefaultSystemPromptTemplate
	}

	initTemplate := prompttmpl.DefaultSystemPromptTemplate
	if dto := peekDTO(); dto != nil && strings.TrimSpace(dto.Template) != "" {
		initTemplate = dto.Template
	}

	draftSig := ui.NewSignal(initTemplate)
	savedTemplateSig := ui.NewSignal(initTemplate)
	applyNowSig := ui.NewSignal(false)
	hoveredPlaceholderKey := ui.NewSignal("")

	savingSig := ui.NewSignal(false)
	resettingSig := ui.NewSignal(false)
	loadingLatestSig := ui.NewSignal(false)

	savedNoteSig := ui.NewSignal("")
	errNoteSig := ui.NewSignal("")
	conflictMsgSig := ui.NewSignal("")
	serverBlockersSig := ui.NewSignalFunc([]prompttmpl.ValidationIssue(nil), nil)

	// 3 Blocking Modals
	previewModalOpen := ui.NewSignal(false)
	warningConfirmOpen := ui.NewSignal(false)
	resetModalOpen := ui.NewSignal(false)

	sh.BindBlockingModal(previewModalOpen)
	sh.BindBlockingModal(warningConfirmOpen)
	sh.BindBlockingModal(resetModalOpen)

	// Preview modal signals
	previewEmptyProcSig := ui.NewSignal(false)
	previewRenderedSig := ui.NewSignal("")
	previewRuneCountSig := ui.NewSignal(0)
	previewEstTokensSig := ui.NewSignal(0)
	previewLoadingSig := ui.NewSignal(false)
	previewCopiedSig := ui.NewSignal(false)

	// Sync initial server DTO arrival into draft when user hasn't edited yet.
	// P1-6: Compare against lastSyncedTemplate instead of a boolean flag because MyGo
	// ui.Watch defers downstream flush() until after the outer Watch callback returns.
	userEditedDraft := false
	lastSyncedTemplate := initTemplate

	draftInit := false
	ui.Watch(draftSig.Get, func(cur, _ string) {
		if !draftInit {
			draftInit = true
			return
		}
		if cur == lastSyncedTemplate {
			return
		}
		lastSyncedTemplate = cur
		userEditedDraft = true
		savedNoteSig.Set("")
		errNoteSig.Set("")
		serverBlockersSig.Set(nil)
	})

	dtoWatchInit := false
	ui.Watch(func() *protocol.AdminSystemPromptDTO {
		if sh == nil || sh.App == nil || sh.App.AdminSystemPrompt == nil {
			return nil
		}
		return sh.App.AdminSystemPrompt.Get()
	}, func(dto, _ *protocol.AdminSystemPromptDTO) {
		if !dtoWatchInit {
			dtoWatchInit = true
			if dto == nil {
				return
			}
		}
		if dto == nil {
			return
		}
		tpl := dto.Template
		if strings.TrimSpace(tpl) == "" {
			tpl = defaultTemplateText()
		}
		savedTemplateSig.Set(tpl)
		if !userEditedDraft {
			lastSyncedTemplate = tpl
			draftSig.Set(tpl)
		}
	})

	// One-shot lazy fetch on mount if AdminSystemPrompt is not yet loaded.
	if sh != nil && sh.App != nil && sh.App.Client != nil && peekDTO() == nil {
		loadGen++
		gen := loadGen
		startUID := currentAccountID()
		sessCtx := sh.App.SessionContext()
		go func() {
			_, _ = sh.App.LoadAdminSystemPrompt(sessCtx)
			sh.App.RunOnUI(func() {
				if !sectionAlive.Load() || loadGen != gen || currentAccountID() != startUID {
					return
				}
			})
		}()
	}

	// Reset local state cleanly on account switch.
	userWatchInit := false
	ui.Watch(sh.App.CurrentUser.Get, func(_, _ *protocol.UserDTO) {
		if !userWatchInit {
			userWatchInit = true
			return
		}
		loadGen++
		saveGen++
		resetGen++
		previewGen++
		copyGen++
		savingSig.Set(false)
		resettingSig.Set(false)
		loadingLatestSig.Set(false)
		savedNoteSig.Set("")
		errNoteSig.Set("")
		conflictMsgSig.Set("")
		serverBlockersSig.Set(nil)
		applyNowSig.Set(false)
		previewModalOpen.Set(false)
		warningConfirmOpen.Set(false)
		resetModalOpen.Set(false)
		previewCopiedSig.Set(false)
		userEditedDraft = false
		lastSyncedTemplate = draftSig.Peek()
	})

	validationMemo := ui.NewMemoFunc(func() prompttmpl.ValidationResult {
		return prompttmpl.ValidateTemplate(draftSig.Get())
	}, nil)

	highlightRangesMemo := ui.NewMemoFunc(func() []ui.TextRange {
		raw := draftSig.Get()
		val := validationMemo.Get()
		return mapPromptHighlightsToTextRanges(raw, val.Highlights)
	}, nil)

	isDirtyMemo := ui.NewMemo(func() bool {
		return prompttmpl.NormalizeTemplate(draftSig.Get()) != prompttmpl.NormalizeTemplate(savedTemplateSig.Get())
	})

	saveDisabledMemo := ui.NewMemo(func() bool {
		if savingSig.Get() || resettingSig.Get() {
			return true
		}
		if len(validationMemo.Get().Blockers) > 0 {
			return true
		}
		if !isDirtyMemo.Get() && !applyNowSig.Get() {
			return true
		}
		return false
	})

	resetDisabledMemo := ui.NewMemo(func() bool {
		if savingSig.Get() || resettingSig.Get() {
			return true
		}
		var dto *protocol.AdminSystemPromptDTO
		if sh != nil && sh.App != nil && sh.App.AdminSystemPrompt != nil {
			dto = sh.App.AdminSystemPrompt.Get()
		}
		isDefault := dto == nil || dto.IsDefault
		return isDefault && !isDirtyMemo.Get()
	})

	sampleBotName := func() string {
		if sh != nil && sh.App != nil && sh.App.Bots != nil {
			bots := sh.App.Bots.Peek()
			if len(bots) > 0 && strings.TrimSpace(bots[0].Name) != "" {
				return strings.TrimSpace(bots[0].Name)
			}
		}
		return "Fairy"
	}

	sampleTimezone := func() string {
		if sh != nil && sh.App != nil {
			if tz := strings.TrimSpace(sh.App.LocalTimezone()); tz != "" {
				return tz
			}
		}
		return "Asia/Shanghai"
	}

	refreshPreview := func() {
		draft := draftSig.Peek()
		emptyProc := previewEmptyProcSig.Peek()
		botName := sampleBotName()
		tz := sampleTimezone()

		// Instant deterministic local render so preview opens and toggles with 0ms latency.
		vars := prompttmpl.DefaultPreviewVars(time.Now(), botName, tz, emptyProc)
		localRendered, _ := prompttmpl.RenderTemplate(draft, vars)
		previewRenderedSig.Set(localRendered)
		previewRuneCountSig.Set(utf8.RuneCountInString(localRendered))
		previewEstTokensSig.Set(prompttmpl.EstimateTokens(localRendered))

		if sh == nil || sh.App == nil || sh.App.Client == nil {
			previewLoadingSig.Set(false)
			return
		}
		previewGen++
		gen := previewGen
		startUID := currentAccountID()
		sessCtx := sh.App.SessionContext()
		previewLoadingSig.Set(true)
		req := protocol.PreviewAdminSystemPromptRequest{
			Template:        draft,
			BotName:         botName,
			Timezone:        tz,
			EmptyProcedural: emptyProc,
		}
		go func() {
			resp, err := sh.App.PreviewAdminSystemPrompt(sessCtx, req)
			sh.App.RunOnUI(func() {
				if !sectionAlive.Load() || previewGen != gen || currentAccountID() != startUID {
					return
				}
				previewLoadingSig.Set(false)
				if err != nil {
					return
				}
				previewRenderedSig.Set(resp.Rendered)
				if resp.RuneCount > 0 || resp.Rendered == "" {
					previewRuneCountSig.Set(resp.RuneCount)
				} else {
					previewRuneCountSig.Set(utf8.RuneCountInString(resp.Rendered))
				}
				if resp.EstTokens > 0 || resp.Rendered == "" {
					previewEstTokensSig.Set(resp.EstTokens)
				} else {
					previewEstTokensSig.Set(prompttmpl.EstimateTokens(resp.Rendered))
				}
			})
		}()
	}

	emptyProcInit := false
	ui.Watch(previewEmptyProcSig.Get, func(_, _ bool) {
		if !emptyProcInit {
			emptyProcInit = true
			return
		}
		if previewModalOpen.Peek() {
			refreshPreview()
		}
	})

	executeSave := func() {
		if savingSig.Peek() || resettingSig.Peek() {
			return
		}
		draft := draftSig.Peek()
		val := prompttmpl.ValidateTemplate(draft)
		if len(val.Blockers) > 0 {
			return
		}
		savedNoteSig.Set("")
		errNoteSig.Set("")
		conflictMsgSig.Set("")
		serverBlockersSig.Set(nil)

		var expVer *int64
		if dto := peekDTO(); dto != nil {
			v := dto.Version
			expVer = &v
		}
		req := protocol.UpdateAdminSystemPromptRequest{
			Template:         prompttmpl.NormalizeTemplate(draft),
			ApplyImmediately: applyNowSig.Peek(),
			ExpectedVersion:  expVer,
		}

		saveGen++
		gen := saveGen
		startUID := currentAccountID()
		sessCtx := sh.App.SessionContext()
		savingSig.Set(true)
		go func() {
			updated, err := sh.App.UpdateAdminSystemPrompt(sessCtx, req)
			sh.App.RunOnUI(func() {
				if !sectionAlive.Load() || saveGen != gen || currentAccountID() != startUID {
					return
				}
				savingSig.Set(false)
				if err != nil {
					var conflictErr *model.AdminSystemPromptConflictError
					if errors.As(err, &conflictErr) && conflictErr != nil {
						if conflictErr.CurrentVersion > 0 {
							conflictMsgSig.Set(fmt.Sprintf("版本冲突：系统提示词已被其他管理员更新为 v%d，当前编辑草稿已保留。", conflictErr.CurrentVersion))
						} else {
							conflictMsgSig.Set("版本冲突：系统提示词已被其他管理员更新，当前编辑草稿已保留。")
						}
						return
					}
					var valErr *model.AdminSystemPromptValidationError
					if errors.As(err, &valErr) && valErr != nil && len(valErr.Blockers) > 0 {
						serverBlockersSig.Set(valErr.Blockers)
						errNoteSig.Set(valErr.Error())
						return
					}
					errNoteSig.Set("保存失败：" + formatAdminAPIError(err))
					return
				}
				wasApplyNow := req.ApplyImmediately
				lastSyncedTemplate = updated.Template
				draftSig.Set(updated.Template)
				savedTemplateSig.Set(updated.Template)
				userEditedDraft = false
				applyNowSig.Set(false)
				conflictMsgSig.Set("")
				serverBlockersSig.Set(nil)
				errNoteSig.Set("")
				if wasApplyNow {
					savedNoteSig.Set(fmt.Sprintf("已保存（v%d），所有活跃会话将在下一轮生效", updated.Version))
				} else {
					savedNoteSig.Set(fmt.Sprintf("已保存（v%d），新话题将自动应用", updated.Version))
				}
			})
		}()
	}

	executeReset := func() {
		if resettingSig.Peek() || savingSig.Peek() {
			return
		}
		savedNoteSig.Set("")
		errNoteSig.Set("")
		conflictMsgSig.Set("")
		serverBlockersSig.Set(nil)

		resetGen++
		gen := resetGen
		startUID := currentAccountID()
		sessCtx := sh.App.SessionContext()
		resettingSig.Set(true)
		req := protocol.ResetAdminSystemPromptRequest{
			ApplyImmediately: applyNowSig.Peek(),
		}
		go func() {
			resetDTO, err := sh.App.ResetAdminSystemPrompt(sessCtx, req)
			sh.App.RunOnUI(func() {
				if !sectionAlive.Load() || resetGen != gen || currentAccountID() != startUID {
					return
				}
				resettingSig.Set(false)
				if err != nil {
					errNoteSig.Set("恢复默认失败：" + formatAdminAPIError(err))
					return
				}
				tpl := resetDTO.Template
				if strings.TrimSpace(tpl) == "" {
					tpl = defaultTemplateText()
				}
				wasApplyNow := req.ApplyImmediately
				lastSyncedTemplate = tpl
				draftSig.Set(tpl)
				savedTemplateSig.Set(tpl)
				userEditedDraft = false
				applyNowSig.Set(false)
				resetModalOpen.Set(false)
				conflictMsgSig.Set("")
				serverBlockersSig.Set(nil)
				errNoteSig.Set("")
				if wasApplyNow {
					savedNoteSig.Set(fmt.Sprintf("已恢复默认（v%d），所有活跃会话将在下一轮生效", resetDTO.Version))
				} else {
					savedNoteSig.Set(fmt.Sprintf("已恢复默认（v%d）", resetDTO.Version))
				}
			})
		}()
	}

	loadLatestPreserveDraft := func() {
		if loadingLatestSig.Peek() || sh == nil || sh.App == nil || sh.App.Client == nil {
			return
		}
		loadGen++
		gen := loadGen
		startUID := currentAccountID()
		sessCtx := sh.App.SessionContext()
		loadingLatestSig.Set(true)
		go func() {
			latest, err := sh.App.LoadAdminSystemPrompt(sessCtx)
			sh.App.RunOnUI(func() {
				if !sectionAlive.Load() || loadGen != gen || currentAccountID() != startUID {
					return
				}
				loadingLatestSig.Set(false)
				if err != nil {
					errNoteSig.Set("加载最新版本失败：" + formatAdminAPIError(err))
					return
				}
				// Preserve the user's current draft while updating the optimistic lock base version.
				userEditedDraft = true
				savedTemplateSig.Set(latest.Template)
				conflictMsgSig.Set("")
				errNoteSig.Set("")
				savedNoteSig.Set(fmt.Sprintf("已同步最新版本 v%d（当前编辑草稿已保留）", latest.Version))
			})
		}()
	}

	// Persistent monospace TextArea element (created ONCE outside ui.Dynamic to preserve caret & scroll).
	var promptEditorEl *ui.TextAreaElement

	ui.Column().Style(s.Width(s.Fill)).Children(func() {
		sectionHeader("系统提示词", func() {
			ui.Dynamic(func() {
				var dto *protocol.AdminSystemPromptDTO
				if sh != nil && sh.App != nil && sh.App.AdminSystemPrompt != nil {
					dto = sh.App.AdminSystemPrompt.Get()
				}
				if dto != nil && !dto.IsDefault {
					statusPill("已自定义", activeNeutralBadgeTextColor(), activeNeutralBadgeBgColor())
					return
				}
				statusPill("默认模板", mutedBadgeTextColor(), mutedBadgeBgColor())
			})
		})

		insetGroup(func() {
			// Section A: Meta info + dirty dot + Preview / Reset buttons
			ui.Row().Style(
				s.Width(s.Fill),
				s.Padding(12, 16),
				s.Align(s.Center),
				s.Justify(s.SpaceBetween),
				s.Wrap(true),
				s.Gap(10),
			).Children(func() {
				ui.Row().Style(s.Align(s.Center), s.Wrap(true), s.Gap(8), s.Grow(1), s.MinWidth(0)).Children(func() {
					ui.Dynamic(func() {
						var dto *protocol.AdminSystemPromptDTO
						if sh != nil && sh.App != nil && sh.App.AdminSystemPrompt != nil {
							dto = sh.App.AdminSystemPrompt.Get()
						}
						ui.Text(formatPromptMetaSummary(dto)).Style(
							s.FontSize(12),
							s.TextColor(s.Palette.TextMuted),
							tnumAttr(),
						)
					})
					ui.Show(isDirtyMemo.Get, func() {
						ui.Row().Style(s.Align(s.Center), s.Gap(5), s.NoShrink(true)).Children(func() {
							ui.Box().Style(
								s.Size(6),
								s.Radius(999),
								s.Background(s.Palette.Warning),
								s.NoShrink(true),
							)
							ui.Text("未保存更改").Style(
								s.FontSize(11.5),
								s.FontWeight(s.Medium),
								s.TextColor(s.Palette.Warning),
							)
						})
					})
				})

				ui.Row().Style(s.Align(s.Center), s.Gap(8), s.NoShrink(true)).Children(func() {
					ghostActionBtn(sh, "预览渲染效果", func() {
						previewCopiedSig.Set(false)
						previewModalOpen.Set(true)
						refreshPreview()
					})
					resetBtn := ui.ButtonBase().
						Label("恢复默认").
						Style(
							s.Padding(6, 13),
							s.Radius(sh.PillRadius()),
							s.Background(elevatedSurfaceColor()),
							s.BorderWidth(1),
							s.BorderColor(btnBorderColor()),
							s.Hover(s.Background(hoverSurfaceColor())),
							s.Pressed(s.Scale(0.96)),
							s.Disabled(s.Opacity(0.35)),
							ui.Animate(&ui.Transition{Colors: true, Opacity: true, Pose: true, Animation: animPress120}),
						).
						OnClick(func() {
							if resetDisabledMemo.Peek() {
								return
							}
							resetModalOpen.Set(true)
						}).
						Children(func() {
							ui.Text("恢复默认").Style(s.FontSize(12.5), s.FontWeight(s.Medium), s.TextColor(s.Palette.Text))
						})
					resetBtn.Disabled(resetDisabledMemo)
				})
			})

			insetGroupDivider()

			// Section B: 6 Cache-Safe Placeholder Chips + 1-line hover description micro-row
			specs := prompttmpl.SupportedPlaceholders()
			specMap := make(map[string]prompttmpl.PlaceholderSpec, len(specs))
			for _, sp := range specs {
				specMap[sp.Key] = sp
			}

			ui.Column().Style(s.Width(s.Fill), s.Padding(10, 16), s.Gap(7)).Children(func() {
				ui.Row().Style(s.Width(s.Fill), s.Align(s.Center), s.Justify(s.SpaceBetween), s.Gap(8)).Children(func() {
					ui.Text("可用占位符").Style(s.FontSize(11.5), s.FontWeight(s.Medium), s.TextColor(s.Palette.TextMuted))
					ui.Text("点击插入到编辑器光标位置").Style(s.FontSize(11), s.TextColor(textTertiaryColor()))
				})

				ui.Row().Style(s.Width(s.Fill), s.Wrap(true), s.Gap(6)).Children(func() {
					for _, sp := range specs {
						sp := sp
						ui.ButtonBase().
							Label("插入占位符 " + sp.Token).
							Style(
								s.Padding(4, 9),
								s.Radius(6),
								s.Background(promptChipBgColor()),
								s.BorderWidth(1),
								s.BorderColor(promptChipBorderColor()),
								s.Hover(s.Background(promptChipHoverBgColor())),
								s.Pressed(s.Scale(0.97)),
								ui.Animate(&ui.Transition{Colors: true, Pose: true, Animation: animPress120}),
							).
							OnHover(func(in bool) {
								if in {
									hoveredPlaceholderKey.Set(sp.Key)
								} else if hoveredPlaceholderKey.Peek() == sp.Key {
									hoveredPlaceholderKey.Set("")
								}
							}).
							OnClick(func() {
								if promptEditorEl != nil {
									start, end := promptEditorEl.TextSelection()
									promptEditorEl.ReplaceText(start, end, sp.Token)
									promptEditorEl.Focus()
									return
								}
								draftSig.Set(draftSig.Peek() + sp.Token)
							}).
							Children(func() {
								ui.Text(sp.Token).Style(
									s.Font("monospace"),
									s.FontSize(11.5),
									s.TextColor(s.Palette.Text),
								)
							})
					}
				})

				ui.Box().Style(s.Width(s.Fill), s.MinHeight(17)).Children(func() {
					ui.Dynamic(func() {
						if key := hoveredPlaceholderKey.Get(); key != "" {
							if sp, ok := specMap[key]; ok {
								ui.Text(fmt.Sprintf("%s · %s：%s", sp.Token, sp.Label, sp.Description)).Style(
									s.FontSize(11.5),
									s.TextColor(s.Palette.TextMuted),
									s.LineHeight(1.4),
								)
								return
							}
						}
						ui.Text("仅允许以上 6 个低频或 Epoch 锚定占位符，以保护全站 Prompt KV Cache 命中率。").Style(
							s.FontSize(11.5),
							s.TextColor(textTertiaryColor()),
							s.LineHeight(1.4),
						)
					})
				})
			})

			insetGroupDivider()

			// Section C: Monospace Full-Width Editor (NO MaxLength — preserves >32,000 paste with danger validation)
			ui.Column().Style(s.Width(s.Fill), s.Padding(12, 16), s.Gap(8)).Children(func() {
				promptEditorEl = ui.TextArea(draftSig).
					Placeholder("输入全局系统提示词模板…").
					TextRanges(highlightRangesMemo)
				promptEditorEl.Label("全局系统提示词模板")
				promptEditorEl.Style(
					s.Width(s.Fill),
					s.Height(320),
					s.Font("monospace"),
					s.FontSize(12.5),
					s.LineHeight(1.55),
					s.Background(promptEditorBgColor()),
					s.BorderWidth(1),
					s.Radius(8),
					s.Padding(10, 12),
					s.Dynamic(func() s.Attr {
						if len(validationMemo.Get().Blockers) > 0 || len(serverBlockersSig.Get()) > 0 {
							return s.Of(
								s.BorderColor(s.Palette.Danger),
								s.Focused(s.BorderColor(s.Palette.Danger)),
							)
						}
						return s.Of(
							s.BorderColor(promptEditorBorderColor()),
							s.Focused(s.BorderColor(promptEditorFocusBorderColor())),
						)
					}),
				)

				ui.Row().Style(
					s.Width(s.Fill),
					s.Align(s.Center),
					s.Justify(s.SpaceBetween),
					s.Gap(12),
				).Children(func() {
					ui.Dynamic(func() {
						val := validationMemo.Get()
						if len(val.Blockers) > 0 {
							ui.Textf("发现 %d 项校验错误，修复后可保存", len(val.Blockers)).Style(
								s.FontSize(11.5),
								s.FontWeight(s.Medium),
								s.TextColor(s.Palette.Danger),
								tnumAttr(),
							)
							return
						}
						if len(val.Warnings) > 0 {
							ui.Textf("语法校验通过 · %d 项协议建议提示", len(val.Warnings)).Style(
								s.FontSize(11.5),
								s.TextColor(s.Palette.Warning),
								tnumAttr(),
							)
							return
						}
						ui.Textf("语法校验通过 · 已使用 %d 个占位符", len(val.UsedPlaceholders)).Style(
							s.FontSize(11.5),
							s.TextColor(textTertiaryColor()),
							tnumAttr(),
						)
					})

					ui.Dynamic(func() {
						cnt := validationMemo.Get().RuneCount
						col := textTertiaryColor()
						weight := s.Regular
						if cnt > prompttmpl.MaxTemplateRunes {
							col = s.Palette.Danger
							weight = s.Semibold
						} else if cnt > (prompttmpl.MaxTemplateRunes*9)/10 {
							col = s.Palette.Warning
							weight = s.Medium
						}
						ui.Textf("%s / %s", formatPromptCommaInt(cnt), formatPromptCommaInt(prompttmpl.MaxTemplateRunes)).Style(
							s.FontSize(11.5),
							s.FontWeight(weight),
							s.TextColor(col),
							tnumAttr(),
						)
					})
				})
			})

			insetGroupDivider()

			// Section D: Rollout Strategy Switch (strictly fairySwitch, ZERO ui.Switch)
			insetRow(
				"保存后立即对所有活跃会话生效",
				"默认仅对新话题或下一次受控重锚定生效，避免击穿全站活跃会话的 Prompt KV Cache",
				false,
				func() {
					fairySwitch(applyNowSig, "").Label("保存后立即对所有活跃会话生效")
				},
			)
			ui.Show(applyNowSig.Get, func() {
				ui.Box().Style(s.Width(s.Fill), s.Padding(0, 16, 12, 16)).Children(func() {
					flatInlineNotice(
						reauthBadgeTextColor(),
						warnSoftColor(),
						"开启后，所有活跃会话将在下一轮强制重锚定系统提示词并重建 Prompt Cache，适合实时调试或紧急修复。",
					)
				})
			})
		})

		// External 409 Conflict Banner
		ui.Show(func() bool { return conflictMsgSig.Get() != "" }, func() {
			ui.Box().Style(s.Width(s.Fill), s.PaddingTop(10)).Children(func() {
				ui.Row().Style(
					s.Width(s.Fill),
					s.Background(warnSoftColor()),
					s.BorderWidth(1),
					s.BorderColor(reauthBadgeBgColor()),
					s.Radius(10),
					s.Padding(10, 14),
					s.Align(s.Center),
					s.Justify(s.SpaceBetween),
					s.Wrap(true),
					s.Gap(10),
				).Children(func() {
					ui.Text(conflictMsgSig).Style(
						s.FontSize(12),
						s.FontWeight(s.Medium),
						s.TextColor(reauthBadgeTextColor()),
						s.LineHeight(1.45),
						s.Grow(1),
						s.MinWidth(0),
					)
					ghostActionBtn(sh, "加载最新版本", loadLatestPreserveDraft)
				})
			})
		})

		// External Blocker / Soft-Warning Validation Banner
		ui.Dynamic(func() {
			val := validationMemo.Get()
			blockers := val.Blockers
			if len(blockers) == 0 {
				blockers = serverBlockersSig.Get()
			}
			if len(blockers) > 0 {
				ui.Box().Style(s.Width(s.Fill), s.PaddingTop(10)).Children(func() {
					ui.Column().Style(
						s.Width(s.Fill),
						s.Background(dangerSoftColor()),
						s.Radius(10),
						s.Padding(10, 14),
						s.Gap(4),
					).Children(func() {
						for _, issue := range blockers {
							ui.Text("• " + issue.Message).Style(
								s.FontSize(12),
								s.TextColor(s.Palette.Danger),
								s.LineHeight(1.45),
							)
						}
					})
				})
				return
			}
			if len(val.Warnings) > 0 {
				ui.Box().Style(s.Width(s.Fill), s.PaddingTop(10)).Children(func() {
					ui.Column().Style(
						s.Width(s.Fill),
						s.Background(warnSoftColor()),
						s.Radius(10),
						s.Padding(10, 14),
						s.Gap(4),
					).Children(func() {
						for _, issue := range val.Warnings {
							ui.Text("• " + issue.Message).Style(
								s.FontSize(12),
								s.TextColor(reauthBadgeTextColor()),
								s.LineHeight(1.45),
							)
						}
						ui.Text("以上为协议建议提醒，不会阻断保存；点击保存前将进行二次确认。").Style(
							s.FontSize(11.5),
							s.TextColor(s.Palette.TextMuted),
							s.MarginTop(2),
						)
					})
				})
				return
			}
			ui.Box()
		})

		// Bottom Action Row
		ui.Row().Style(
			s.Width(s.Fill),
			s.Align(s.Center),
			s.Justify(s.SpaceBetween),
			s.PaddingTop(10),
			s.Gap(12),
		).Children(func() {
			ui.Box().Style(s.Grow(1), s.MinWidth(0)).Children(func() {
				ui.Dynamic(func() {
					if en := errNoteSig.Get(); en != "" {
						ui.Text(en).Style(s.FontSize(12), s.TextColor(s.Palette.Danger))
						return
					}
					if sn := savedNoteSig.Get(); sn != "" {
						ui.Text(sn).Style(s.FontSize(12), s.TextColor(s.Palette.Success), tnumAttr())
						return
					}
					ui.Box()
				})
			})

			saveBtn := ui.ButtonBase().
				Label("保存系统提示词").
				Style(
					s.Padding(6.5, 15),
					s.Radius(sh.PillRadius()),
					s.Background(s.Palette.Accent),
					s.Hover(s.Background(s.Palette.AccentHover)),
					s.Pressed(s.Background(s.Palette.AccentPressed), s.Scale(0.96)),
					s.Disabled(s.Opacity(0.35)),
					ui.Animate(&ui.Transition{Colors: true, Opacity: true, Pose: true, Animation: animPress120}),
				).
				OnClick(func() {
					if saveDisabledMemo.Peek() {
						return
					}
					val := prompttmpl.ValidateTemplate(draftSig.Peek())
					if len(val.Blockers) > 0 {
						return
					}
					if len(val.Warnings) > 0 {
						warningConfirmOpen.Set(true)
						return
					}
					executeSave()
				}).
				Children(func() {
					ui.Text(func() string {
						if savingSig.Get() {
							return "保存中…"
						}
						return "保存系统提示词"
					}).Style(
						s.FontSize(12.5),
						s.FontWeight(s.Medium),
						s.TextColor(s.Palette.AccentText),
					)
				})
			saveBtn.Disabled(saveDisabledMemo)
		})
	})

	// Modal 1: Live Render Preview (640x620)
	ui.Dialog(previewModalOpen, func(panel ui.Element) {
		panel.Style(modalPanelStyle(640, 620))
		ui.Column().Style(s.Width(s.Fill), s.Grow(1), s.MinHeight(0), s.Gap(12)).Children(func() {
			ui.Row().Style(s.Width(s.Fill), s.Align(s.Center), s.Justify(s.SpaceBetween), s.Gap(12)).Children(func() {
				ui.Text("实时渲染预览").Style(s.FontSize(16), s.FontWeight(s.Semibold), s.TextColor(s.Palette.Text))
				ui.Dynamic(func() {
					rc := previewRuneCountSig.Get()
					tk := previewEstTokensSig.Get()
					suffix := ""
					if previewLoadingSig.Get() {
						suffix = " · 同步中…"
					}
					ui.Textf("%s 字符 · 约 %s Tokens%s", formatPromptCommaInt(rc), formatPromptCommaInt(tk), suffix).Style(
						s.FontSize(12),
						s.TextColor(s.Palette.TextMuted),
						tnumAttr(),
					)
				})
			})

			ui.Text(func() string {
				return fmt.Sprintf(
					"示例上下文：助手「%s」 · 时区 %s · 日期 %s",
					sampleBotName(),
					sampleTimezone(),
					time.Now().Format("2006-01-02"),
				)
			}).Style(
				s.FontSize(11.5),
				s.TextColor(textTertiaryColor()),
				tnumAttr(),
			)

			ui.Row().Style(s.Width(s.Fill), s.Align(s.Center), s.Justify(s.SpaceBetween), s.Gap(10)).Children(func() {
				ui.Checkbox(previewEmptyProcSig, "模拟无长期偏好")
				ui.Text("使用示例变量替换全部 6 个白名单占位符").Style(s.FontSize(11.5), s.TextColor(textTertiaryColor()))
			})

			previewTextArea := ui.TextArea(previewRenderedSig).ReadOnly(true)
			previewTextArea.Label("渲染预览正文")
			previewTextArea.Style(
				s.Width(s.Fill),
				s.Grow(1),
				s.MinHeight(260),
				s.MaxHeight(370),
				s.Font("monospace"),
				s.FontSize(12),
				s.LineHeight(1.55),
				s.TextColor(s.Palette.Text),
				s.Background(promptEditorBgColor()),
				s.BorderWidth(1),
				s.BorderColor(promptEditorBorderColor()),
				s.Radius(8),
				s.Padding(12, 14),
			)

			ui.Row().Style(s.Width(s.Fill), s.Align(s.Center), s.Justify(s.SpaceBetween), s.Gap(10)).Children(func() {
				ui.ButtonBase().
					Label("复制预览文本").
					Style(
						s.Padding(6, 13),
						s.Radius(sh.PillRadius()),
						s.Background(elevatedSurfaceColor()),
						s.BorderWidth(1),
						s.BorderColor(btnBorderColor()),
						s.Hover(s.Background(hoverSurfaceColor())),
						s.Pressed(s.Scale(0.96)),
						ui.Animate(&ui.Transition{Colors: true, Pose: true, Animation: animPress120}),
					).
					OnClick(func() {
						txt := previewRenderedSig.Peek()
						if sh != nil && sh.WriteClipboard != nil {
							sh.WriteClipboard(txt)
						}
						previewCopiedSig.Set(true)
						copyGen++
						gen := copyGen
						startUID := currentAccountID()
						time.AfterFunc(1200*time.Millisecond, func() {
							if sh == nil || sh.App == nil {
								return
							}
							sh.App.RunOnUI(func() {
								if !sectionAlive.Load() || copyGen != gen || currentAccountID() != startUID {
									return
								}
								previewCopiedSig.Set(false)
							})
						})
					}).
					Children(func() {
						ui.Dynamic(func() {
							if previewCopiedSig.Get() {
								ui.Text("✓ 已复制").Style(s.FontSize(12.5), s.FontWeight(s.Medium), s.TextColor(s.Palette.Success))
								return
							}
							ui.Text("复制预览文本").Style(s.FontSize(12.5), s.FontWeight(s.Medium), s.TextColor(s.Palette.Text))
						})
					})

				primaryActionBtn(sh, "关闭", false, func() {
					previewModalOpen.Set(false)
				})
			})
		})
	})

	// Modal 2: Soft-Warning Confirmation AlertDialog
	warningMsgMemo := ui.NewMemo(func() string {
		ws := validationMemo.Get().Warnings
		lines := make([]string, 0, len(ws)+1)
		for _, issue := range ws {
			lines = append(lines, "• "+issue.Message)
		}
		lines = append(lines, "以上为非阻塞协议提醒，确认仍然保存当前系统提示词吗？")
		return strings.Join(lines, "\n")
	})
	platformAlertDialog(
		sh,
		warningConfirmOpen,
		"缺少关键协议标记，确认继续保存吗？",
		warningMsgMemo,
		ui.AlertButton{
			Label: "返回修改",
			OnClick: func() {
				warningConfirmOpen.Set(false)
			},
		},
		ui.AlertButton{
			Label: "仍然保存",
			OnClick: func() {
				warningConfirmOpen.Set(false)
				executeSave()
			},
		},
	)

	// Modal 3: Reset Default Dialog (440px, dual action: fill draft vs reset & save immediately)
	ui.Dialog(resetModalOpen, func(panel ui.Element) {
		panel.Style(modalPanelStyle(440, 400))
		ui.Column().Style(s.Width(s.Fill), s.Gap(12)).Children(func() {
			ui.Text("恢复默认系统提示词").Style(s.FontSize(15.5), s.FontWeight(s.Semibold), s.TextColor(s.Palette.Text))
			ui.Text("将使用 Fairy V2.11 内置默认模板（包含 send_message 多气泡规范、<fairy_status> 进度引导与防注入护栏）。你可以先填入编辑区预览修改，或直接恢复并立即保存（版本号将递增）。").Style(
				s.FontSize(12.5),
				s.TextColor(s.Palette.TextMuted),
				s.LineHeight(1.5),
			)
			ui.Show(applyNowSig.Get, func() {
				flatInlineNotice(
					reauthBadgeTextColor(),
					warnSoftColor(),
					"当前已开启「立即对所有活跃会话生效」：恢复并立即保存后，所有活跃会话将在下一轮强制重锚定默认系统提示词并重建 Prompt Cache。",
				)
			})
			ui.Row().Style(
				s.Width(s.Fill),
				s.Align(s.Center),
				s.Justify(s.End),
				s.Wrap(true),
				s.Gap(8),
				s.MarginTop(4),
			).Children(func() {
				ghostActionBtn(sh, "取消", func() {
					resetModalOpen.Set(false)
				})
				ghostActionBtn(sh, "填入编辑区预览", func() {
					draftSig.Set(defaultTemplateText())
					conflictMsgSig.Set("")
					serverBlockersSig.Set(nil)
					errNoteSig.Set("")
					savedNoteSig.Set("")
					resetModalOpen.Set(false)
				})
				primaryActionBtn(sh, "恢复并立即保存", resettingSig, func() {
					executeReset()
				})
			})
		})
	})
}
