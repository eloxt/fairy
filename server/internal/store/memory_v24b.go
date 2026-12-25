package store

import (
	"context"
	"encoding/json"
	"sort"
	"strings"
	"time"

	"github.com/google/uuid"

	"github.com/eloxt/fairy/shared/protocol"
)

func cloneUIBlocks(blocks []protocol.UIBlockDTO) []protocol.UIBlockDTO {
	if len(blocks) == 0 {
		return nil
	}
	raw, err := json.Marshal(blocks)
	if err != nil {
		return append([]protocol.UIBlockDTO(nil), blocks...)
	}
	var out []protocol.UIBlockDTO
	if err := json.Unmarshal(raw, &out); err != nil {
		return append([]protocol.UIBlockDTO(nil), blocks...)
	}
	return out
}

func cloneToolQuestion(q ToolQuestion) ToolQuestion {
	if q.RunID != nil {
		v := *q.RunID
		q.RunID = &v
	}
	if q.AnsweredByMessageID != nil {
		v := *q.AnsweredByMessageID
		q.AnsweredByMessageID = &v
	}
	if q.AnsweredAt != nil {
		t := *q.AnsweredAt
		q.AnsweredAt = &t
	}
	if len(q.Questions) > 0 {
		qs := make([]protocol.ToolQuestionItemDTO, len(q.Questions))
		for i, item := range q.Questions {
			cp := item
			if len(item.Options) > 0 {
				cp.Options = append([]protocol.ToolQuestionOptionDTO(nil), item.Options...)
			}
			qs[i] = cp
		}
		q.Questions = qs
	}
	if len(q.Answers) > 0 {
		ans := make([]protocol.ToolQuestionAnswerDTO, len(q.Answers))
		for i, item := range q.Answers {
			cp := item
			if len(item.SelectedOptionIDs) > 0 {
				cp.SelectedOptionIDs = append([]string(nil), item.SelectedOptionIDs...)
			}
			ans[i] = cp
		}
		q.Answers = ans
	}
	return q
}

func (m *MemoryStore) AppendMessageUIBlocks(_ context.Context, userID, botID, msgID string, blocks []protocol.UIBlockDTO) (Message, error) {
	unlock := m.lock()
	defer unlock()
	msg, ok := m.state.messages[msgID]
	if !ok || msg.UserID != userID || msg.BotID != botID {
		return Message{}, ErrNotFound
	}
	msg.UIBlocks = cloneUIBlocks(mergeUIBlocks(msg.UIBlocks, blocks))
	msg.UpdatedAt = time.Now().UTC()
	m.state.messages[msgID] = msg
	return msg, nil
}

func (m *MemoryStore) SetMessageTodoItems(_ context.Context, userID, botID, msgID string, items []protocol.TodoItemDTO) (Message, error) {
	unlock := m.lock()
	defer unlock()
	msg, ok := m.state.messages[msgID]
	if !ok || msg.UserID != userID || msg.BotID != botID {
		return Message{}, ErrNotFound
	}
	if len(items) > 0 {
		msg.TodoItems = append([]protocol.TodoItemDTO(nil), items...)
	} else {
		msg.TodoItems = nil
	}
	msg.UpdatedAt = time.Now().UTC()
	m.state.messages[msgID] = msg
	return msg, nil
}

func (m *MemoryStore) StopExecutingToolApproval(_ context.Context, userID, approvalID, resultSummary, errMsg string, now time.Time) (ToolApproval, bool, error) {
	unlock := m.lock()
	defer unlock()
	if now.IsZero() {
		now = time.Now().UTC()
	} else {
		now = now.UTC()
	}
	id := strings.TrimSpace(approvalID)
	a, ok := m.state.toolApprovals[id]
	if !ok || a.UserID != userID {
		return ToolApproval{}, false, ErrNotFound
	}
	if a.Status != protocol.ToolApprovalExecuting {
		return cloneToolApproval(a), false, nil
	}
	a.Status = protocol.ToolApprovalStopped
	if resultSummary != "" {
		a.ResultSummary = resultSummary
	}
	if errMsg != "" {
		a.ErrorMessage = errMsg
	}
	a.CancelReason = "user_stopped"
	a.UpdatedAt = now
	m.state.toolApprovals[id] = a
	return cloneToolApproval(a), true, nil
}

func (m *MemoryStore) UpdateToolApprovalExecutionMeta(_ context.Context, userID, approvalID, diffPreview, revealPath string, uiMeta map[string]any, now time.Time) (ToolApproval, error) {
	unlock := m.lock()
	defer unlock()
	if now.IsZero() {
		now = time.Now().UTC()
	} else {
		now = now.UTC()
	}
	id := strings.TrimSpace(approvalID)
	a, ok := m.state.toolApprovals[id]
	if !ok || a.UserID != userID {
		return ToolApproval{}, ErrNotFound
	}
	if diffPreview != "" {
		a.DiffPreview = diffPreview
	}
	if revealPath != "" {
		a.RevealPath = revealPath
	}
	if len(uiMeta) > 0 {
		a.UIMeta = cloneAnyMap(uiMeta)
	}
	a.UpdatedAt = now
	m.state.toolApprovals[id] = a
	return cloneToolApproval(a), nil
}

func (m *MemoryStore) CreateToolQuestion(_ context.Context, q ToolQuestion) (ToolQuestion, error) {
	unlock := m.lock()
	defer unlock()
	now := time.Now().UTC()
	if q.ID == "" {
		q.ID = uuid.NewString()
	}
	if q.Status == "" {
		q.Status = protocol.ToolQuestionPending
	}
	if q.CreatedAt.IsZero() {
		q.CreatedAt = now
	}
	if q.UpdatedAt.IsZero() {
		q.UpdatedAt = now
	}
	saved := cloneToolQuestion(q)
	m.state.toolQuestions[saved.ID] = saved
	return cloneToolQuestion(saved), nil
}

func (m *MemoryStore) GetToolQuestionByID(_ context.Context, userID, questionID string) (ToolQuestion, error) {
	unlock := m.lock()
	defer unlock()
	q, ok := m.state.toolQuestions[strings.TrimSpace(questionID)]
	if !ok || q.UserID != userID {
		return ToolQuestion{}, ErrNotFound
	}
	return cloneToolQuestion(q), nil
}

func (m *MemoryStore) ListToolQuestionsByMessageIDs(_ context.Context, userID string, messageIDs []string) (map[string][]ToolQuestion, error) {
	unlock := m.lock()
	defer unlock()
	res := make(map[string][]ToolQuestion)
	if len(messageIDs) == 0 {
		return res, nil
	}
	targets := make(map[string]struct{}, len(messageIDs))
	for _, id := range messageIDs {
		if trimmed := strings.TrimSpace(id); trimmed != "" {
			targets[trimmed] = struct{}{}
		}
	}
	for _, q := range m.state.toolQuestions {
		if q.UserID != userID {
			continue
		}
		if _, ok := targets[q.MessageID]; !ok {
			continue
		}
		res[q.MessageID] = append(res[q.MessageID], cloneToolQuestion(q))
	}
	for msgID := range res {
		list := res[msgID]
		sort.Slice(list, func(i, j int) bool {
			if !list[i].CreatedAt.Equal(list[j].CreatedAt) {
				return list[i].CreatedAt.Before(list[j].CreatedAt)
			}
			return list[i].ID < list[j].ID
		})
		res[msgID] = list
	}
	return res, nil
}

func (m *MemoryStore) ListPendingToolQuestionsByBot(_ context.Context, userID, botID string) ([]ToolQuestion, error) {
	unlock := m.lock()
	defer unlock()
	out := make([]ToolQuestion, 0)
	for _, q := range m.state.toolQuestions {
		if q.UserID == userID && q.BotID == botID && q.Status == protocol.ToolQuestionPending {
			out = append(out, cloneToolQuestion(q))
		}
	}
	sort.Slice(out, func(i, j int) bool {
		if !out[i].CreatedAt.Equal(out[j].CreatedAt) {
			return out[i].CreatedAt.After(out[j].CreatedAt)
		}
		return out[i].ID > out[j].ID
	})
	return out, nil
}

func (m *MemoryStore) AnswerToolQuestion(_ context.Context, userID, questionID string, answers []protocol.ToolQuestionAnswerDTO, now time.Time) (ToolQuestion, bool, error) {
	unlock := m.lock()
	defer unlock()
	if now.IsZero() {
		now = time.Now().UTC()
	} else {
		now = now.UTC()
	}
	id := strings.TrimSpace(questionID)
	q, ok := m.state.toolQuestions[id]
	if !ok || q.UserID != userID {
		return ToolQuestion{}, false, ErrNotFound
	}
	if q.Status != protocol.ToolQuestionPending {
		return cloneToolQuestion(q), false, nil
	}
	if !q.ExpiresAt.After(now) {
		q.Status = protocol.ToolQuestionExpired
		q.UpdatedAt = now
		m.state.toolQuestions[id] = q
		return cloneToolQuestion(q), false, nil
	}
	q.Status = protocol.ToolQuestionAnswered
	q.Answers = cloneToolQuestion(ToolQuestion{Answers: answers}).Answers
	t := now
	q.AnsweredAt = &t
	q.UpdatedAt = now
	m.state.toolQuestions[id] = q
	return cloneToolQuestion(q), true, nil
}

func (m *MemoryStore) CancelToolQuestion(_ context.Context, userID, questionID string, now time.Time) (ToolQuestion, bool, error) {
	unlock := m.lock()
	defer unlock()
	if now.IsZero() {
		now = time.Now().UTC()
	} else {
		now = now.UTC()
	}
	id := strings.TrimSpace(questionID)
	q, ok := m.state.toolQuestions[id]
	if !ok || q.UserID != userID {
		return ToolQuestion{}, false, ErrNotFound
	}
	if q.Status != protocol.ToolQuestionPending {
		return cloneToolQuestion(q), false, nil
	}
	if !q.ExpiresAt.After(now) {
		q.Status = protocol.ToolQuestionExpired
		q.UpdatedAt = now
		m.state.toolQuestions[id] = q
		return cloneToolQuestion(q), false, nil
	}
	q.Status = protocol.ToolQuestionCanceled
	q.UpdatedAt = now
	m.state.toolQuestions[id] = q
	return cloneToolQuestion(q), true, nil
}

func (m *MemoryStore) MarkPendingToolQuestionsAnsweredByMessage(_ context.Context, userID, botID, userMessageID string, now time.Time) ([]ToolQuestion, error) {
	unlock := m.lock()
	defer unlock()
	if now.IsZero() {
		now = time.Now().UTC()
	} else {
		now = now.UTC()
	}
	due := make([]ToolQuestion, 0)
	for _, q := range m.state.toolQuestions {
		if q.UserID == userID && q.BotID == botID && q.Status == protocol.ToolQuestionPending {
			due = append(due, q)
		}
	}
	sort.Slice(due, func(i, j int) bool {
		if !due[i].CreatedAt.Equal(due[j].CreatedAt) {
			return due[i].CreatedAt.Before(due[j].CreatedAt)
		}
		return due[i].ID < due[j].ID
	})
	var msgPtr *string
	if trimmed := strings.TrimSpace(userMessageID); trimmed != "" {
		msgPtr = &trimmed
	}
	out := make([]ToolQuestion, 0, len(due))
	for _, q := range due {
		q.Status = protocol.ToolQuestionAnsweredByMessage
		if msgPtr != nil {
			v := *msgPtr
			q.AnsweredByMessageID = &v
		}
		t := now
		q.AnsweredAt = &t
		q.UpdatedAt = now
		m.state.toolQuestions[q.ID] = q
		out = append(out, cloneToolQuestion(q))
	}
	return out, nil
}

func (m *MemoryStore) ExpirePendingToolQuestions(_ context.Context, now time.Time, limit int) ([]ToolQuestion, error) {
	unlock := m.lock()
	defer unlock()
	if now.IsZero() {
		now = time.Now().UTC()
	} else {
		now = now.UTC()
	}
	if limit <= 0 {
		limit = 100
	}
	due := make([]ToolQuestion, 0)
	for _, q := range m.state.toolQuestions {
		if q.Status == protocol.ToolQuestionPending && !q.ExpiresAt.After(now) {
			due = append(due, q)
		}
	}
	sort.Slice(due, func(i, j int) bool { return due[i].ID < due[j].ID })
	if len(due) > limit {
		due = due[:limit]
	}
	out := make([]ToolQuestion, 0, len(due))
	for _, q := range due {
		q.Status = protocol.ToolQuestionExpired
		q.UpdatedAt = now
		m.state.toolQuestions[q.ID] = q
		out = append(out, cloneToolQuestion(q))
	}
	return out, nil
}
