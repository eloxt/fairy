package main

import (
	"errors"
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

func localizedPromptPlaceholder(sh *ShellUI, sp prompttmpl.PlaceholderSpec) (string, string) {
	switch sp.Key {
	case prompttmpl.PlaceholderBotName:
		return tr(sh, "admin_prompt.ph.bot_name.label"), tr(sh, "admin_prompt.ph.bot_name.desc")
	case prompttmpl.PlaceholderLocalDate:
		return tr(sh, "admin_prompt.ph.local_date.label"), tr(sh, "admin_prompt.ph.local_date.desc")
	case prompttmpl.PlaceholderDate:
		return tr(sh, "admin_prompt.ph.date.label"), tr(sh, "admin_prompt.ph.date.desc")
	case prompttmpl.PlaceholderWeekday:
		return tr(sh, "admin_prompt.ph.weekday.label"), tr(sh, "admin_prompt.ph.weekday.desc")
	case prompttmpl.PlaceholderTimezone:
		return tr(sh, "admin_prompt.ph.timezone.label"), tr(sh, "admin_prompt.ph.timezone.desc")
	case prompttmpl.PlaceholderProceduralPreferences:
		return tr(sh, "admin_prompt.ph.procedural.label"), tr(sh, "admin_prompt.ph.procedural.desc")
	default:
		return sp.Label, sp.Description
	}
}

func localizedPromptIssueMessage(sh *ShellUI, issue prompttmpl.ValidationIssue) string {
	switch issue.Code {
	case prompttmpl.CodeEmptyTemplate:
		return tr(sh, "admin_prompt.issue.empty")
	case prompttmpl.CodeTooLong:
		return tr(sh, "admin_prompt.issue.too_long")
	case prompttmpl.CodeFullwidthBrace:
		return tr(sh, "admin_prompt.issue.fullwidth")
	case prompttmpl.CodeUnclosedBrace:
		return tr(sh, "admin_prompt.issue.unclosed")
	case prompttmpl.CodeUnknownPlaceholder:
		return trf(sh, "admin_prompt.issue.unknown_ph", issue.Placeholder)
	case prompttmpl.CodeMissingSendMessage:
		return tr(sh, "admin_prompt.issue.missing_send")
	case prompttmpl.CodeMissingFairyStatus:
		return tr(sh, "admin_prompt.issue.missing_status")
	case prompttmpl.CodeMissingRetrievedContext:
		return tr(sh, "admin_prompt.issue.missing_ctx")
	case prompttmpl.CodeMissingProceduralPlaceholder:
		return tr(sh, "admin_prompt.issue.missing_proc")
	default:
		return issue.Message
	}
}

func formatPromptMetaSummary(sh *ShellUI, dto *protocol.AdminSystemPromptDTO) string {
	if dto == nil {
		return tr(sh, "admin_prompt.meta_default_full")
	}
	parts := make([]string, 0, 3)
	if dto.Version > 0 {
		if dto.IsDefault {
			parts = append(parts, trf(sh, "admin_prompt.meta_ver_default", dto.Version))
		} else {
			parts = append(parts, "v"+strconv.FormatInt(dto.Version, 10))
		}
	} else {
		parts = append(parts, tr(sh, "admin_prompt.meta_ver_none"))
	}
	if dto.UpdatedAt != nil && !dto.UpdatedAt.IsZero() {
		parts = append(parts, trf(sh, "admin_prompt.meta_updated_at", dto.UpdatedAt.Local().Format("2006-01-02 15:04")))
	}
	if name := strings.TrimSpace(dto.UpdatedByName); name != "" {
		parts = append(parts, trf(sh, "admin_prompt.meta_updated_by", name))
	}
	if len(parts) == 0 {
		return tr(sh, "admin_prompt.meta_default_short")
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

	ui.OnCleanup(func() {
		sectionAlive.Store(false)
		loadGen++
		saveGen++
		resetGen++
		previewGen++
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
	conflictVerSig := ui.NewSignal(int64(0))
	serverBlockersSig := ui.NewSignalFunc([]prompttmpl.ValidationIssue(nil), nil)

	// 3 Blocking Modals (auto BindBlockingModal via fairyModal/fairyAlert)
	previewModalOpen := ui.NewSignal(false)
	warningConfirmOpen := ui.NewSignal(false)
	resetModalOpen := ui.NewSignal(false)

	// Preview modal signals
	previewEmptyProcSig := ui.NewSignal(false)
	previewRenderedSig := ui.NewSignal("")
	previewRuneCountSig := ui.NewSignal(0)
	previewEstTokensSig := ui.NewSignal(0)
	previewLoadingSig := ui.NewSignal(false)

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
						conflictVerSig.Set(conflictErr.CurrentVersion)
						if conflictErr.CurrentVersion > 0 {
							conflictMsgSig.Set(trf(sh, "admin_prompt.conflict_ver", conflictErr.CurrentVersion))
						} else {
							conflictMsgSig.Set(tr(sh, "admin_prompt.conflict_generic"))
						}
						return
					}
					var valErr *model.AdminSystemPromptValidationError
					if errors.As(err, &valErr) && valErr != nil && len(valErr.Blockers) > 0 {
						serverBlockersSig.Set(valErr.Blockers)
						errNoteSig.Set(valErr.Error())
						return
					}
					errNoteSig.Set(trf(sh, "admin_prompt.save_failed", formatAdminAPIError(err)))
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
					savedNoteSig.Set(trf(sh, "admin_prompt.saved_apply_now", updated.Version))
				} else {
					savedNoteSig.Set(trf(sh, "admin_prompt.saved_new_topic", updated.Version))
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
					errNoteSig.Set(trf(sh, "admin_prompt.reset_failed", formatAdminAPIError(err)))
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
					savedNoteSig.Set(trf(sh, "admin_prompt.reset_apply_now", resetDTO.Version))
				} else {
					savedNoteSig.Set(trf(sh, "admin_prompt.reset_done", resetDTO.Version))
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
					errNoteSig.Set(trf(sh, "admin_prompt.load_latest_failed", formatAdminAPIError(err)))
					return
				}
				// Preserve the user's current draft while updating the optimistic lock base version.
				userEditedDraft = true
				savedTemplateSig.Set(latest.Template)
				conflictMsgSig.Set("")
				errNoteSig.Set("")
				savedNoteSig.Set(trf(sh, "admin_prompt.synced_latest", latest.Version))
			})
		}()
	}

	// Persistent monospace TextArea element (created ONCE outside ui.Dynamic to preserve caret & scroll).
	var promptEditorEl *ui.TextAreaElement

	ui.Column().Style(s.Width(s.Fill)).Children(func() {
		sectionHeader(trFn(sh, "admin_prompt.section_title"), nil)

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
						_ = activeUILang(sh)
						var dto *protocol.AdminSystemPromptDTO
						if sh != nil && sh.App != nil && sh.App.AdminSystemPrompt != nil {
							dto = sh.App.AdminSystemPrompt.Get()
						}
						ui.Text(formatPromptMetaSummary(sh, dto)).Style(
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
							ui.Text(func() string { return trLive(sh, "admin_prompt.unsaved_changes") }).Style(
								s.FontSize(11.5),
								s.FontWeight(s.Medium),
								s.TextColor(s.Palette.Warning),
							)
						})
					})
				})

				ui.Row().Style(s.Align(s.Center), s.Gap(8), s.NoShrink(true)).Children(func() {
					ghostActionBtn(sh, trFn(sh, "admin_prompt.preview_btn"), func() {
						previewModalOpen.Set(true)
						refreshPreview()
					})
					resetBtn := ui.ButtonBase().
						Label(trFn(sh, "admin_prompt.reset_default_btn")).
						Style(
							s.MinHeight(28),
							s.Padding(5, 12),
							s.Radius(7),
							s.Align(s.Center),
							s.Justify(s.Center),
							s.Background(elevatedSurfaceColor()),
							s.BorderWidth(0.5),
							s.BorderColor(btnBorderColor()),
							elevation1Shadow(),
							s.Hover(s.Background(hoverSurfaceColor())),
							pressScaleAttr(),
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
							ui.Text(func() string { return trLive(sh, "admin_prompt.reset_default_btn") }).Style(s.FontSize(12.5), s.FontWeight(s.Medium), s.TextColor(s.Palette.Text))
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
					ui.Text(func() string { return trLive(sh, "admin_prompt.available_ph") }).Style(s.FontSize(11.5), s.FontWeight(s.Medium), s.TextColor(s.Palette.TextMuted))
				})

				ui.Row().Style(s.Width(s.Fill), s.Wrap(true), s.Gap(6)).Children(func() {
					for _, sp := range specs {
						sp := sp
						ui.ButtonBase().
							Label(trfFn(sh, "admin_prompt.insert_ph_a11y", sp.Token)).
							Style(
								s.Padding(4, 9),
								s.Radius(6),
								s.Background(promptChipBgColor()),
								s.BorderWidth(1),
								s.BorderColor(promptChipBorderColor()),
								s.Hover(s.Background(promptChipHoverBgColor())),
								pressScaleAttr(),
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

				ui.Dynamic(func() {
					_ = activeUILang(sh)
					if key := hoveredPlaceholderKey.Get(); key != "" {
						if sp, ok := specMap[key]; ok {
							lbl, desc := localizedPromptPlaceholder(sh, sp)
							ui.Text(trf(sh, "admin_prompt.ph_hover_fmt", sp.Token, lbl, desc)).Style(
								s.FontSize(11.5),
								s.TextColor(s.Palette.TextMuted),
								s.LineHeight(1.4),
							)
							return
						}
					}
				})
			})

			insetGroupDivider()

			// Section C: Monospace Full-Width Editor (NO MaxLength — preserves >32,000 paste with danger validation)
			ui.Column().Style(s.Width(s.Fill), s.Padding(12, 16), s.Gap(8)).Children(func() {
				promptEditorEl = ui.TextArea(draftSig).
					Placeholder(trFn(sh, "admin_prompt.editor_ph")).
					TextRanges(highlightRangesMemo)
				promptEditorEl.Label(trFn(sh, "admin_prompt.editor_a11y"))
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
							return fairyInputErrorFocusAttr(false)
						}
						return s.Of(
							s.BorderColor(promptEditorBorderColor()),
							fairyInputFocusAttr(),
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
						_ = activeUILang(sh)
						val := validationMemo.Get()
						if len(val.Blockers) > 0 {
							ui.Text(trf(sh, "admin_prompt.status_blockers", len(val.Blockers))).Style(
								s.FontSize(11.5),
								s.FontWeight(s.Medium),
								s.TextColor(s.Palette.Danger),
								tnumAttr(),
							)
							return
						}
						if len(val.Warnings) > 0 {
							ui.Text(trf(sh, "admin_prompt.status_warnings", len(val.Warnings))).Style(
								s.FontSize(11.5),
								s.TextColor(s.Palette.Warning),
								tnumAttr(),
							)
							return
						}
						ui.Text(trf(sh, "admin_prompt.status_ok", len(val.UsedPlaceholders))).Style(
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
				trFn(sh, "admin_prompt.apply_now_label"),
				"",
				false,
				func() {
					fairySwitch(applyNowSig, "").Label(trFn(sh, "admin_prompt.apply_now_label"))
				},
			)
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
					ui.Text(func() string {
						if conflictMsgSig.Get() == "" {
							return ""
						}
						if v := conflictVerSig.Get(); v > 0 {
							return trfLive(sh, "admin_prompt.conflict_ver", v)
						}
						return trLive(sh, "admin_prompt.conflict_generic")
					}).Style(
						s.FontSize(12),
						s.FontWeight(s.Medium),
						s.TextColor(reauthBadgeTextColor()),
						s.LineHeight(1.45),
						s.Grow(1),
						s.MinWidth(0),
					)
					ghostActionBtn(sh, trFn(sh, "admin_prompt.load_latest_btn"), loadLatestPreserveDraft)
				})
			})
		})

		// External Blocker / Soft-Warning Validation Banner
		ui.Dynamic(func() {
			_ = activeUILang(sh)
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
							ui.Text("• "+localizedPromptIssueMessage(sh, issue)).Style(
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
							ui.Text("• "+localizedPromptIssueMessage(sh, issue)).Style(
								s.FontSize(12),
								s.TextColor(reauthBadgeTextColor()),
								s.LineHeight(1.45),
							)
						}
						ui.Text(tr(sh, "admin_prompt.warnings_hint")).Style(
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
				Label(trFn(sh, "admin_prompt.save_btn")).
				Style(
					s.MinHeight(28),
					s.Padding(5, 13),
					s.Radius(7),
					s.Align(s.Center),
					s.Justify(s.Center),
					s.Background(s.Palette.Accent),
					elevation1Shadow(),
					s.Hover(s.Background(s.Palette.AccentHover)),
					s.Pressed(s.Background(s.Palette.AccentPressed)),
					pressScaleAttr(),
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
							return trLive(sh, "common.saving")
						}
						return trLive(sh, "admin_prompt.save_btn")
					}).Style(
						s.FontSize(12.5),
						s.FontWeight(s.Medium),
						s.TextColor(s.Palette.AccentText),
					)
				})
			saveBtn.Disabled(saveDisabledMemo)
		})
	})

	// Modal 1: Live Render Preview (C-14: V6.1 XL 680px)
	fairyModal(sh, ModalSpec{
		Open:  previewModalOpen,
		Size:  ModalSizeXL,
		Title: func() string { return trLive(sh, "admin_prompt.preview_title") },
		Subtitle: func() string {
			return trfLive(sh, "admin_prompt.preview_sub",
				sampleBotName(),
				sampleTimezone(),
				time.Now().Format("2006-01-02"),
			)
		},
		HeaderTrailing: func() {
			ui.Dynamic(func() {
				_ = activeUILang(sh)
				rc := previewRuneCountSig.Get()
				tk := previewEstTokensSig.Get()
				suffix := ""
				if previewLoadingSig.Get() {
					suffix = tr(sh, "admin_prompt.preview_syncing")
				}
				ui.Text(trf(sh, "admin_prompt.preview_stats", formatPromptCommaInt(rc), formatPromptCommaInt(tk), suffix)).Style(
					s.FontSize(12),
					s.TextColor(s.Palette.TextMuted),
					tnumAttr(),
				)
			})
		},
		Body: func(_ ui.Element) {
			ui.Dynamic(func() {
				_ = activeUILang(sh)
				ui.Row().Style(s.Width(s.Fill), s.Align(s.Center), s.Justify(s.SpaceBetween), s.Gap(10)).Children(func() {
					ui.Checkbox(previewEmptyProcSig, tr(sh, "admin_prompt.preview_empty_proc"))
					ui.Text(tr(sh, "admin_prompt.preview_sample_hint")).Style(s.FontSize(11.5), s.TextColor(textTertiaryColor()))
				})

				previewTextArea := ui.TextArea(previewRenderedSig).ReadOnly(true)
				previewTextArea.Label(tr(sh, "admin_prompt.preview_body_a11y"))
				previewTextArea.Style(
					s.Width(s.Fill),
					s.Grow(1),
					s.MinHeight(260),
					s.MaxHeight(390),
					s.Font("monospace"),
					s.FontSize(12),
					s.LineHeight(1.55),
					s.TextColor(s.Palette.Text),
					s.Background(modalWellBgColor()),
					s.BorderWidth(0.5),
					s.BorderColor(modalWellBorderColor()),
					s.Radius(10),
					s.Padding(12, 14),
					fairyHairlineInputFocusAttr(),
				)
			})
		},
		FooterLeft: func() {
			ui.Dynamic(func() {
				_ = activeUILang(sh)
				modalCopyButton(sh, tr(sh, "admin_prompt.preview_copy_btn"), func() string {
					return previewRenderedSig.Peek()
				}, false)
			})
		},
		FooterPrimary: func() {
			ghostActionBtnDisabled(sh, trFn(sh, "common.close"), func() string { return trLive(sh, "common.close") }, false, func() {
				previewModalOpen.Set(false)
			})
		},
	})

	// Modal 2: Soft-Warning Confirmation Alert (C-15: V6.1 AlertWarning)
	warningMsgMemo := ui.NewMemo(func() string {
		_ = activeUILang(sh)
		ws := validationMemo.Get().Warnings
		lines := make([]string, 0, len(ws)+1)
		for _, issue := range ws {
			lines = append(lines, "• "+localizedPromptIssueMessage(sh, issue))
		}
		lines = append(lines, trLive(sh, "admin_prompt.warn_confirm_tail"))
		return strings.Join(lines, "\n")
	})
	fairyAlert(sh, AlertSpec{
		Open:           warningConfirmOpen,
		Severity:       AlertWarning,
		Title:          func() string { return trLive(sh, "admin_prompt.warn_confirm_title") },
		Message:        warningMsgMemo,
		CancelLabelFn:  func() string { return trLive(sh, "admin_prompt.warn_confirm_cancel") },
		PrimaryLabelFn: func() string { return trLive(sh, "admin_prompt.warn_confirm_primary") },
		OnPrimary: func() {
			executeSave()
		},
	})

	// Modal 3: Reset Default Modal (C-16: V6.1 SM 400px, dual action: fill draft vs reset & save immediately)
	fairyModal(sh, ModalSpec{
		Open:   resetModalOpen,
		Size:   ModalSizeSM,
		Title:  func() string { return trLive(sh, "admin_prompt.reset_modal_title") },
		Saving: resettingSig,
		Body: func(_ ui.Element) {
			ui.Text(func() string { return trLive(sh, "admin_prompt.reset_modal_desc") }).Style(
				s.FontSize(12.5),
				s.TextColor(s.Palette.TextMuted),
				s.LineHeight(1.5),
			)
			ui.Show(applyNowSig.Get, func() {
				ui.Dynamic(func() {
					_ = activeUILang(sh)
					flatInlineNotice(
						reauthBadgeTextColor(),
						warnSoftColor(),
						tr(sh, "admin_prompt.reset_apply_now_warn"),
					)
				})
			})
		},
		FooterLeft: func() {
			ghostActionBtnDisabled(sh, trFn(sh, "admin_prompt.reset_fill_draft"), func() string {
				return trLive(sh, "admin_prompt.reset_fill_draft")
			}, resettingSig, func() {
				draftSig.Set(defaultTemplateText())
				conflictMsgSig.Set("")
				serverBlockersSig.Set(nil)
				errNoteSig.Set("")
				savedNoteSig.Set("")
				resetModalOpen.Set(false)
			})
		},
		FooterSecondary: func() {
			cancelBtn := ghostActionBtnDisabled(sh, trFn(sh, "common.cancel"), func() string {
				return trLive(sh, "common.cancel")
			}, resettingSig, func() {
				resetModalOpen.Set(false)
			})
			cancelBtn.Focus()
		},
		FooterPrimary: func() {
			primaryActionBtnDyn(sh, trFn(sh, "admin_prompt.reset_and_save"), func() string {
				if resettingSig.Get() {
					return trLive(sh, "admin_prompt.resetting")
				}
				return trLive(sh, "admin_prompt.reset_and_save")
			}, resettingSig, func() {
				executeReset()
			})
		},
	})
}
