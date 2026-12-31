package email

import (
	"context"
	"encoding/json"
	"errors"
	"fmt"
	"log/slog"
	"net/http"
	"strings"
	"unicode/utf8"

	"github.com/google/uuid"

	"github.com/eloxt/fairy/server/internal/httpx"
	"github.com/eloxt/fairy/server/internal/realtime"
	"github.com/eloxt/fairy/server/internal/store"
	"github.com/eloxt/fairy/shared/protocol"
)

const (
	maxAutomationTitleRunes           = 120
	maxAutomationConditionPromptRunes = 1000
	maxAutomationInstructionRunes     = 4000
	maxAutomationFilterItems          = 20
	maxAutomationFilterItemRunes      = 160
)

func normalizeStringFilters(items []string) ([]string, error) {
	if len(items) > maxAutomationFilterItems {
		return nil, fmt.Errorf("at most %d filter entries are allowed", maxAutomationFilterItems)
	}
	seen := make(map[string]struct{}, len(items))
	out := make([]string, 0, len(items))
	for _, raw := range items {
		trimmed := strings.TrimSpace(raw)
		if trimmed == "" {
			continue
		}
		if utf8.RuneCountInString(trimmed) > maxAutomationFilterItemRunes {
			return nil, fmt.Errorf("filter entry exceeds %d characters", maxAutomationFilterItemRunes)
		}
		key := strings.ToLower(trimmed)
		if _, dup := seen[key]; dup {
			continue
		}
		seen[key] = struct{}{}
		out = append(out, trimmed)
	}
	return out, nil
}

func (s *Service) ListAutomations(ctx context.Context, userID, botID string, includePaused bool) (protocol.ListEmailAutomationsResponse, error) {
	var botPtr *string
	if trimmed := strings.TrimSpace(botID); trimmed != "" {
		botPtr = &trimmed
	}
	rows, err := s.store.ListEmailAutomations(ctx, store.EmailAutomationFilter{
		UserID:        userID,
		BotID:         botPtr,
		IncludePaused: includePaused,
	})
	if err != nil {
		return protocol.ListEmailAutomationsResponse{}, err
	}
	resp := protocol.ListEmailAutomationsResponse{
		Active: make([]protocol.EmailAutomationDTO, 0),
		Paused: make([]protocol.EmailAutomationDTO, 0),
	}
	for _, r := range rows {
		dto := r.ToDTO()
		if r.Status == protocol.EmailAutomationStatusPaused {
			resp.Paused = append(resp.Paused, dto)
		} else {
			resp.Active = append(resp.Active, dto)
		}
	}
	return resp, nil
}

func emailAccountNotConnectedError(ctx context.Context) error {
	return httpx.NewError(
		http.StatusConflict,
		protocol.ErrConflict,
		httpx.LocaleText(
			ctx,
			"关联邮箱当前未连接或需要重新授权，请先在「外部连接」修复后再启用邮件触发 (email_account_not_connected)",
			"Linked email account is not connected or needs re-authentication. Fix it in Connections before enabling this email trigger (email_account_not_connected).",
		),
	)
}

func (s *Service) resolveConnectedAccountForAutomation(ctx context.Context, userID, accountID string) (store.UserEmailAccount, error) {
	if id := strings.TrimSpace(accountID); id != "" {
		acct, err := s.store.GetEmailAccountByID(ctx, userID, id)
		if err != nil {
			if errors.Is(err, store.ErrNotFound) {
				return store.UserEmailAccount{}, httpx.NewError(
					http.StatusBadRequest,
					protocol.ErrValidation,
					httpx.LocaleText(ctx, "请先在「外部连接」中添加并启用至少一个邮箱账号", "Please connect and enable an email account in Connections first"),
				)
			}
			return store.UserEmailAccount{}, err
		}
		if acct.Status != protocol.EmailAccountStatusConnected {
			return store.UserEmailAccount{}, emailAccountNotConnectedError(ctx)
		}
		return acct, nil
	}
	all, err := s.store.ListEmailAccounts(ctx, userID)
	if err != nil {
		return store.UserEmailAccount{}, err
	}
	if len(all) == 0 {
		return store.UserEmailAccount{}, httpx.NewError(
			http.StatusBadRequest,
			protocol.ErrValidation,
			httpx.LocaleText(ctx, "请先在「外部连接」中添加并启用至少一个邮箱账号", "Please connect and enable an email account in Connections first"),
		)
	}
	for _, a := range all {
		if a.Status == protocol.EmailAccountStatusConnected && a.IsDefault {
			return a, nil
		}
	}
	for _, a := range all {
		if a.Status == protocol.EmailAccountStatusConnected {
			return a, nil
		}
	}
	return store.UserEmailAccount{}, emailAccountNotConnectedError(ctx)
}

func (s *Service) CreateAutomation(ctx context.Context, userID string, req protocol.CreateEmailAutomationRequest) (protocol.EmailAutomationDTO, error) {
	botID := strings.TrimSpace(req.BotID)
	if botID == "" {
		return protocol.EmailAutomationDTO{}, httpx.NewError(http.StatusBadRequest, protocol.ErrValidation, "bot_id is required")
	}
	if _, err := s.store.GetBotByID(ctx, userID, botID); err != nil {
		if errors.Is(err, store.ErrNotFound) {
			return protocol.EmailAutomationDTO{}, httpx.NewError(http.StatusNotFound, protocol.ErrNotFound, "bot not found")
		}
		return protocol.EmailAutomationDTO{}, err
	}

	acct, err := s.resolveConnectedAccountForAutomation(ctx, userID, req.AccountID)
	if err != nil {
		return protocol.EmailAutomationDTO{}, err
	}

	title := strings.TrimSpace(req.Title)
	if title == "" {
		return protocol.EmailAutomationDTO{}, httpx.NewError(http.StatusBadRequest, protocol.ErrValidation, "title is required")
	}
	if utf8.RuneCountInString(title) > maxAutomationTitleRunes {
		title = truncateRunes(title, maxAutomationTitleRunes)
	}

	instruction := strings.TrimSpace(req.Instruction)
	if instruction == "" {
		return protocol.EmailAutomationDTO{}, httpx.NewError(http.StatusBadRequest, protocol.ErrValidation, "instruction is required")
	}
	if utf8.RuneCountInString(instruction) > maxAutomationInstructionRunes {
		return protocol.EmailAutomationDTO{}, httpx.NewError(http.StatusBadRequest, protocol.ErrValidation, "instruction is too long")
	}

	conditionPrompt := strings.TrimSpace(req.ConditionPrompt)
	if utf8.RuneCountInString(conditionPrompt) > maxAutomationConditionPromptRunes {
		return protocol.EmailAutomationDTO{}, httpx.NewError(http.StatusBadRequest, protocol.ErrValidation, "condition_prompt is too long")
	}

	fromFilters, err := normalizeStringFilters(req.FromFilters)
	if err != nil {
		return protocol.EmailAutomationDTO{}, httpx.NewError(http.StatusBadRequest, protocol.ErrValidation, err.Error())
	}
	subjectContains, err := normalizeStringFilters(req.SubjectContains)
	if err != nil {
		return protocol.EmailAutomationDTO{}, httpx.NewError(http.StatusBadRequest, protocol.ErrValidation, err.Error())
	}

	folder := strings.TrimSpace(req.Folder)
	if folder == "" {
		folder = "INBOX"
	}
	if err := ValidateHeaderValue("folder", folder); err != nil {
		return protocol.EmailAutomationDTO{}, httpx.NewError(http.StatusBadRequest, protocol.ErrValidation, "invalid folder name")
	}

	pol := s.getPolicy(ctx)
	createdBy := "chat"
	if strings.EqualFold(strings.TrimSpace(req.CreatedBy), "ui") {
		createdBy = "ui"
	}

	now := s.now()
	var created store.EmailAutomation
	err = s.store.InTx(ctx, func(txCtx context.Context, tx store.Store) error {
		txAcct, aLookupErr := tx.GetEmailAccountByID(txCtx, userID, acct.ID)
		if aLookupErr != nil || txAcct.Status != protocol.EmailAccountStatusConnected {
			return emailAccountNotConnectedError(ctx)
		}
		activeCount, countErr := tx.CountActiveEmailAutomationsByUser(txCtx, userID)
		if countErr != nil {
			return countErr
		}
		if activeCount >= pol.MaxActiveAutomationsPerUser {
			return httpx.NewError(
				http.StatusConflict,
				protocol.ErrConflict,
				fmt.Sprintf(
					httpx.LocaleText(ctx, "最多可同时启用 %d 条邮件触发规则", "You can have up to %d active email triggers"),
					pol.MaxActiveAutomationsPerUser,
				),
			)
		}
		existingActive, listErr := tx.ListActiveEmailAutomationsByAccountFolder(txCtx, acct.ID, folder)
		if listErr != nil {
			return listErr
		}
		if len(existingActive) == 0 {
			if _, cErr := tx.ResetEmailFolderCursor(txCtx, acct.ID, folder, now, pol.PollNormalSeconds); cErr != nil {
				return cErr
			}
		} else {
			if _, cErr := tx.EnsureEmailFolderCursor(txCtx, acct.ID, folder, now, pol.PollNormalSeconds); cErr != nil {
				return cErr
			}
		}
		var aErr error
		created, aErr = tx.CreateEmailAutomation(txCtx, store.EmailAutomation{
			ID:               uuid.NewString(),
			UserID:           userID,
			BotID:            botID,
			AccountID:        acct.ID,
			Title:            title,
			Folder:           folder,
			FromFilters:      fromFilters,
			SubjectContains:  subjectContains,
			ConditionPrompt:  conditionPrompt,
			Instruction:      instruction,
			SilentIfNoChange: req.SilentIfNoChange,
			Status:           protocol.EmailAutomationStatusActive,
			PauseReason:      protocol.EmailAutomationPauseNone,
			CreatedBy:        createdBy,
			CreatedAt:        now,
			UpdatedAt:        now,
		})
		return aErr
	})
	if err != nil {
		return protocol.EmailAutomationDTO{}, err
	}

	dto := created.ToDTO()
	s.broadcastEmailAutomationUpdated(ctx, userID, created.BotID, created.ID, false, &dto)
	s.postEmailAutomationSystemEvent(ctx, userID, created.BotID, protocol.ScheduleEventCreated, created.ID, created.Title, "")
	return dto, nil
}

func (s *Service) UpdateAutomation(ctx context.Context, userID, automationID string, req protocol.UpdateEmailAutomationRequest) (protocol.EmailAutomationDTO, error) {
	id := strings.TrimSpace(automationID)
	cur, err := s.store.GetEmailAutomation(ctx, userID, id)
	if err != nil {
		if errors.Is(err, store.ErrNotFound) {
			return protocol.EmailAutomationDTO{}, httpx.NewError(http.StatusNotFound, protocol.ErrNotFound, "email automation not found")
		}
		return protocol.EmailAutomationDTO{}, err
	}

	next := cur
	if req.Title != nil {
		t := strings.TrimSpace(*req.Title)
		if t == "" {
			return protocol.EmailAutomationDTO{}, httpx.NewError(http.StatusBadRequest, protocol.ErrValidation, "title cannot be empty")
		}
		if utf8.RuneCountInString(t) > maxAutomationTitleRunes {
			t = truncateRunes(t, maxAutomationTitleRunes)
		}
		next.Title = t
	}
	if req.Folder != nil {
		f := strings.TrimSpace(*req.Folder)
		if f == "" {
			f = "INBOX"
		}
		if err := ValidateHeaderValue("folder", f); err != nil {
			return protocol.EmailAutomationDTO{}, httpx.NewError(http.StatusBadRequest, protocol.ErrValidation, "invalid folder name")
		}
		next.Folder = f
	}
	if req.FromFilters != nil {
		ff, fErr := normalizeStringFilters(*req.FromFilters)
		if fErr != nil {
			return protocol.EmailAutomationDTO{}, httpx.NewError(http.StatusBadRequest, protocol.ErrValidation, fErr.Error())
		}
		next.FromFilters = ff
	}
	if req.SubjectContains != nil {
		sf, sErr := normalizeStringFilters(*req.SubjectContains)
		if sErr != nil {
			return protocol.EmailAutomationDTO{}, httpx.NewError(http.StatusBadRequest, protocol.ErrValidation, sErr.Error())
		}
		next.SubjectContains = sf
	}
	if req.ConditionPrompt != nil {
		cp := strings.TrimSpace(*req.ConditionPrompt)
		if utf8.RuneCountInString(cp) > maxAutomationConditionPromptRunes {
			return protocol.EmailAutomationDTO{}, httpx.NewError(http.StatusBadRequest, protocol.ErrValidation, "condition_prompt is too long")
		}
		next.ConditionPrompt = cp
	}
	if req.Instruction != nil {
		ins := strings.TrimSpace(*req.Instruction)
		if ins == "" {
			return protocol.EmailAutomationDTO{}, httpx.NewError(http.StatusBadRequest, protocol.ErrValidation, "instruction cannot be empty")
		}
		if utf8.RuneCountInString(ins) > maxAutomationInstructionRunes {
			return protocol.EmailAutomationDTO{}, httpx.NewError(http.StatusBadRequest, protocol.ErrValidation, "instruction is too long")
		}
		next.Instruction = ins
	}
	if req.SilentIfNoChange != nil {
		next.SilentIfNoChange = *req.SilentIfNoChange
	}

	action := protocol.ScheduleEventUpdated
	eventReason := ""
	resuming := false
	if req.Status != nil {
		switch *req.Status {
		case protocol.EmailAutomationStatusActive:
			if cur.Status != protocol.EmailAutomationStatusActive {
				// Resuming paused -> active clears spend guard streak, failures, and pause reason.
				next.Status = protocol.EmailAutomationStatusActive
				next.PauseReason = protocol.EmailAutomationPauseNone
				next.UnreadStreak = 0
				next.ConsecutiveFailures = 0
				action = protocol.ScheduleEventResumed
				resuming = true
			}
		case protocol.EmailAutomationStatusPaused:
			if cur.Status != protocol.EmailAutomationStatusPaused {
				next.Status = protocol.EmailAutomationStatusPaused
				next.PauseReason = protocol.EmailAutomationPauseUserPaused
				action = protocol.ScheduleEventPaused
			}
		default:
			return protocol.EmailAutomationDTO{}, httpx.NewError(http.StatusBadRequest, protocol.ErrValidation, "status must be active or paused")
		}
	}

	pol := s.getPolicy(ctx)
	now := s.now()
	folderChanged := cur.Folder != next.Folder
	var updated store.EmailAutomation
	err = s.store.InTx(ctx, func(txCtx context.Context, tx store.Store) error {
		if resuming {
			acct, aErr := tx.GetEmailAccountByID(txCtx, userID, next.AccountID)
			if aErr != nil || acct.Status != protocol.EmailAccountStatusConnected {
				return emailAccountNotConnectedError(ctx)
			}
			activeCount, cErr := tx.CountActiveEmailAutomationsByUser(txCtx, userID)
			if cErr != nil {
				return cErr
			}
			if activeCount >= pol.MaxActiveAutomationsPerUser {
				return httpx.NewError(
					http.StatusConflict,
					protocol.ErrConflict,
					fmt.Sprintf(
						httpx.LocaleText(ctx, "最多可同时启用 %d 条邮件触发规则", "You can have up to %d active email triggers"),
						pol.MaxActiveAutomationsPerUser,
					),
				)
			}
		}
		if next.Status == protocol.EmailAutomationStatusActive {
			if resuming || folderChanged {
				existingActive, lErr := tx.ListActiveEmailAutomationsByAccountFolder(txCtx, next.AccountID, next.Folder)
				if lErr != nil {
					return lErr
				}
				if len(existingActive) == 0 {
					if _, cErr := tx.ResetEmailFolderCursor(txCtx, next.AccountID, next.Folder, now, pol.PollNormalSeconds); cErr != nil {
						return cErr
					}
				} else {
					if _, cErr := tx.EnsureEmailFolderCursor(txCtx, next.AccountID, next.Folder, now, pol.PollNormalSeconds); cErr != nil {
						return cErr
					}
				}
			} else {
				if _, cErr := tx.EnsureEmailFolderCursor(txCtx, next.AccountID, next.Folder, now, pol.PollNormalSeconds); cErr != nil {
					return cErr
				}
			}
		}
		var uErr error
		updated, uErr = tx.UpdateEmailAutomation(txCtx, next)
		return uErr
	})
	if err != nil {
		if errors.Is(err, store.ErrNotFound) {
			return protocol.EmailAutomationDTO{}, httpx.NewError(http.StatusNotFound, protocol.ErrNotFound, "email automation not found")
		}
		return protocol.EmailAutomationDTO{}, err
	}

	dto := updated.ToDTO()
	s.broadcastEmailAutomationUpdated(ctx, userID, updated.BotID, updated.ID, false, &dto)
	s.postEmailAutomationSystemEvent(ctx, userID, updated.BotID, action, updated.ID, updated.Title, eventReason)
	return dto, nil
}

func (s *Service) DeleteAutomation(ctx context.Context, userID, automationID string) error {
	id := strings.TrimSpace(automationID)
	deleted, err := s.store.DeleteEmailAutomation(ctx, userID, id)
	if err != nil {
		if errors.Is(err, store.ErrNotFound) {
			return httpx.NewError(http.StatusNotFound, protocol.ErrNotFound, "email automation not found")
		}
		return err
	}

	s.broadcastEmailAutomationUpdated(ctx, userID, deleted.BotID, deleted.ID, true, nil)
	s.postEmailAutomationSystemEvent(ctx, userID, deleted.BotID, protocol.ScheduleEventDeleted, deleted.ID, deleted.Title, "")
	return nil
}

func (s *Service) broadcastEmailAutomationUpdated(ctx context.Context, userID, botID, automationID string, deleted bool, dto *protocol.EmailAutomationDTO) {
	op := protocol.SyncOpUpsert
	if deleted {
		op = protocol.SyncOpDelete
	}
	data := protocol.EmailAutomationUpdatedEventData{
		AutomationID: automationID,
		BotID:        botID,
		Deleted:      deleted,
		Automation:   dto,
	}
	raw, _ := json.Marshal(data)
	seq, _ := s.store.AppendSyncEvent(ctx, store.SyncEvent{
		UserID:     userID,
		EntityType: protocol.SyncEntityEmailAutomation,
		EntityID:   automationID,
		Op:         op,
		Payload:    raw,
	})
	if s.bus != nil {
		_ = realtime.PublishUserEvent(ctx, s.bus, protocol.UserEventEnvelope{
			Event:     protocol.UserEventEmailAutomationUpdated,
			UserID:    userID,
			ChangeSeq: seq,
			Data:      data,
		})
	}
}

func (s *Service) postEmailAutomationSystemEvent(ctx context.Context, userID, botID string, action protocol.ScheduleEventAction, automationID, title, reason string) {
	if s.sysEventPoster == nil {
		return
	}
	evt := protocol.SystemEventDTO{
		Type:         protocol.SystemEventEmailAutomationChanged,
		Action:       action,
		AutomationID: automationID,
		Title:        strings.TrimSpace(title),
		Reason:       strings.TrimSpace(reason),
	}
	if _, err := s.sysEventPoster.PostScheduleSystemEvent(ctx, userID, botID, evt); err != nil {
		slog.Warn("post_email_automation_system_event_failed", "user_id", userID, "bot_id", botID, "automation_id", automationID, "action", action, "error", err)
	}
}
