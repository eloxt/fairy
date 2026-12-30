package model

import (
	"context"
	"encoding/json"
	"errors"
	"net/http"
	"net/url"
	"strings"

	"github.com/egoist/mygo/ui"

	"github.com/eloxt/fairy/shared/protocol"
)

// QuestionConflictError carries the server's authoritative ToolQuestionDTO on 409 Conflict.
type QuestionConflictError struct {
	Latest  protocol.ToolQuestionDTO
	Message string
}

func (e *QuestionConflictError) Error() string {
	if strings.TrimSpace(e.Message) != "" {
		return e.Message
	}
	return T("question.state_updated")
}

func parseQuestionConflictError(err error) error {
	var apiErr *APIError
	if !errors.As(err, &apiErr) || (apiErr.StatusCode != http.StatusConflict && apiErr.Code != protocol.ErrConflict) {
		return err
	}
	if len(apiErr.RawDetails) > 0 {
		var details struct {
			Question protocol.ToolQuestionDTO `json:"question"`
		}
		if json.Unmarshal(apiErr.RawDetails, &details) == nil && details.Question.ID != "" {
			return &QuestionConflictError{
				Latest:  details.Question,
				Message: apiErr.Message,
			}
		}
	}
	return err
}

func (c *Client) AnswerToolQuestion(ctx context.Context, questionID string, req protocol.AnswerToolQuestionRequest) (protocol.QuestionDecisionResponse, error) {
	var resp protocol.QuestionDecisionResponse
	path := "/v1/questions/" + url.PathEscape(questionID) + "/answer"
	if err := c.doJSON(ctx, http.MethodPost, path, req, true, &resp); err != nil {
		return protocol.QuestionDecisionResponse{}, parseQuestionConflictError(err)
	}
	return resp, nil
}

func (c *Client) CancelToolQuestion(ctx context.Context, questionID string) (protocol.QuestionDecisionResponse, error) {
	var resp protocol.QuestionDecisionResponse
	path := "/v1/questions/" + url.PathEscape(questionID) + "/cancel"
	if err := c.doJSON(ctx, http.MethodPost, path, nil, true, &resp); err != nil {
		return protocol.QuestionDecisionResponse{}, parseQuestionConflictError(err)
	}
	return resp, nil
}

func (c *Client) StopToolApproval(ctx context.Context, approvalID string) (protocol.ApprovalDecisionResponse, error) {
	var resp protocol.ApprovalDecisionResponse
	path := "/v1/approvals/" + url.PathEscape(approvalID) + "/stop"
	if err := c.doJSON(ctx, http.MethodPost, path, nil, true, &resp); err != nil {
		return protocol.ApprovalDecisionResponse{}, parseApprovalConflictError(err)
	}
	return resp, nil
}

func (s *AppState) claimQuestionInFlight(questionID string) (string, uint64, bool) {
	if strings.TrimSpace(questionID) == "" {
		return "", 0, false
	}
	s.mu.Lock()
	uid := s.cachedUserID
	gen := s.connCacheGen
	if s.questionInFlight == nil {
		s.questionInFlight = make(map[string]bool)
	}
	if s.questionInFlight[questionID] {
		s.mu.Unlock()
		return "", 0, false
	}
	s.questionInFlight[questionID] = true
	busyCopy := copyBoolMap(s.questionInFlight)
	s.mu.Unlock()
	s.dispatch(func() {
		if !s.isConnGenCurrent(uid, gen) {
			return
		}
		if s.QuestionBusyIDs != nil {
			s.QuestionBusyIDs.Set(busyCopy)
		}
	})
	return uid, gen, true
}

func (s *AppState) releaseQuestionInFlight(uid string, gen uint64, questionID string) {
	s.mu.Lock()
	if s.connCacheGen != gen || (uid != "" && s.cachedUserID != uid) {
		s.mu.Unlock()
		return
	}
	delete(s.questionInFlight, questionID)
	busyCopy := copyBoolMap(s.questionInFlight)
	s.mu.Unlock()
	s.dispatch(func() {
		if !s.isConnGenCurrent(uid, gen) {
			return
		}
		if s.QuestionBusyIDs != nil {
			s.QuestionBusyIDs.Set(busyCopy)
		}
	})
}

// AnswerToolQuestion submits structured answers for a pending ask_user_question card
// and attaches to the resumed run stream when returned by the server.
func (s *AppState) AnswerToolQuestion(ctx context.Context, q protocol.ToolQuestionDTO, answers []protocol.ToolQuestionAnswerDTO) (protocol.QuestionDecisionResponse, error) {
	if strings.TrimSpace(q.ID) == "" {
		return protocol.QuestionDecisionResponse{}, errors.New(T("question.missing_id"))
	}
	if q.Status != protocol.ToolQuestionPending {
		return protocol.QuestionDecisionResponse{Question: q}, nil
	}
	uid, gen, claimed := s.claimQuestionInFlight(q.ID)
	if !claimed {
		return protocol.QuestionDecisionResponse{Question: q}, nil
	}
	defer s.releaseQuestionInFlight(uid, gen, q.ID)

	resp, err := s.Client.AnswerToolQuestion(ctx, q.ID, protocol.AnswerToolQuestionRequest{
		Answers:          answers,
		ClientInstanceID: s.ClientInstanceID(),
	})
	if !s.isConnGenCurrent(uid, gen) {
		return resp, err
	}
	if err != nil {
		var conflictErr *QuestionConflictError
		if errors.As(err, &conflictErr) && conflictErr.Latest.ID != "" {
			s.UpsertQuestionLocal(conflictErr.Latest.BotID, conflictErr.Latest.MessageID, conflictErr.Latest)
		}
		return resp, err
	}
	s.UpsertQuestionLocal(resp.Question.BotID, resp.Question.MessageID, resp.Question)

	if strings.TrimSpace(resp.RunID) != "" && s.ActiveRunForBot(q.BotID) == nil {
		s.AttachRunStream(q.BotID, resp.RunID, "", resp.Question.MessageID)
	}
	return resp, nil
}

// CancelToolQuestion cancels a pending ask_user_question card.
func (s *AppState) CancelToolQuestion(ctx context.Context, q protocol.ToolQuestionDTO) (protocol.QuestionDecisionResponse, error) {
	if strings.TrimSpace(q.ID) == "" {
		return protocol.QuestionDecisionResponse{}, errors.New(T("question.missing_id"))
	}
	if q.Status != protocol.ToolQuestionPending {
		return protocol.QuestionDecisionResponse{Question: q}, nil
	}
	uid, gen, claimed := s.claimQuestionInFlight(q.ID)
	if !claimed {
		return protocol.QuestionDecisionResponse{Question: q}, nil
	}
	defer s.releaseQuestionInFlight(uid, gen, q.ID)

	resp, err := s.Client.CancelToolQuestion(ctx, q.ID)
	if !s.isConnGenCurrent(uid, gen) {
		return resp, err
	}
	if err != nil {
		var conflictErr *QuestionConflictError
		if errors.As(err, &conflictErr) && conflictErr.Latest.ID != "" {
			s.UpsertQuestionLocal(conflictErr.Latest.BotID, conflictErr.Latest.MessageID, conflictErr.Latest)
		}
		return resp, err
	}
	s.UpsertQuestionLocal(resp.Question.BotID, resp.Question.MessageID, resp.Question)
	return resp, nil
}

// UpsertQuestionLocal merges a ToolQuestionDTO into the target message across SQLite,
// in-memory caches, and reactive UI signals (main + standalone windows).
func (s *AppState) UpsertQuestionLocal(botID, messageID string, q protocol.ToolQuestionDTO) {
	if strings.TrimSpace(q.ID) == "" {
		return
	}
	if botID == "" {
		botID = q.BotID
	}
	if messageID == "" {
		messageID = q.MessageID
	}
	if botID == "" || messageID == "" {
		return
	}
	patchedCached, patchedStore, botMsgsSnap, storeMsgsSnap := s.patchMessageInBot(botID, messageID, func(m *protocol.MessageDTO) bool {
		m.Questions = upsertQuestionSlice(m.Questions, q)
		if q.Status == protocol.ToolQuestionPending && m.Status == protocol.MessageStatusStreaming {
			m.Status = protocol.MessageStatusAwaitingQuestion
		}
		return true
	})
	if q.Status == protocol.ToolQuestionPending {
		s.SetBotWaitingUser(botID, true)
		return
	}
	if patchedCached || (len(botMsgsSnap) > 0 && !patchedStore) {
		s.SyncBotWaitingUserFromMessages(botID, botMsgsSnap)
		return
	}
	if len(storeMsgsSnap) > 0 {
		s.SyncBotWaitingUserFromMessages(botID, storeMsgsSnap)
		return
	}
	s.SetBotWaitingUser(botID, false)
}

// UpsertUIBlockLocal merges a server-validated UIBlockDTO into the target message's UIBlocks.
func (s *AppState) UpsertUIBlockLocal(botID, messageID string, block protocol.UIBlockDTO) {
	if botID == "" || messageID == "" || strings.TrimSpace(block.BlockID) == "" {
		return
	}
	s.patchMessageInBot(botID, messageID, func(m *protocol.MessageDTO) bool {
		m.UIBlocks = upsertUIBlockSlice(m.UIBlocks, block)
		return true
	})
}

// UpdateTodoItemsLocal replaces the todo_write progress items on the target message.
func (s *AppState) UpdateTodoItemsLocal(botID, messageID string, items []protocol.TodoItemDTO) {
	if botID == "" || messageID == "" {
		return
	}
	cp := append([]protocol.TodoItemDTO(nil), items...)
	s.patchMessageInBot(botID, messageID, func(m *protocol.MessageDTO) bool {
		m.TodoItems = cp
		return true
	})
}

func (s *AppState) patchMessageInBot(botID, messageID string, mutate func(*protocol.MessageDTO) bool) (patchedCached bool, patchedStore bool, botMsgsSnap []protocol.MessageDTO, storeMsgsSnap []protocol.MessageDTO) {
	var updated *protocol.MessageDTO
	bs := s.peekBotState(botID)

	patchList := func(list []protocol.MessageDTO) ([]protocol.MessageDTO, bool) {
		msgs := append([]protocol.MessageDTO(nil), list...)
		for i := range msgs {
			if msgs[i].ID == messageID {
				if mutate(&msgs[i]) {
					cp := msgs[i]
					updated = &cp
					return msgs, true
				}
				return list, false
			}
		}
		return list, false
	}

	if s.ledger != nil {
		_, _ = s.ledger.PatchMessage(botID, messageID, mutate)
	}
	s.mu.Lock()
	if list, ok := s.cachedBotMessages[botID]; ok {
		if next, changed := patchList(list); changed {
			s.cachedBotMessages[botID] = next
			patchedCached = true
		}
	}
	if s.cachedMessagesBotID == botID {
		if next, changed := patchList(s.cachedMessages); changed {
			s.cachedMessages = next
		}
	}
	if list, ok := s.cachedBotMessages[botID]; ok {
		botMsgsSnap = list
	}
	s.mu.Unlock()

	if uid := s.currentUserID(); uid != "" && s.Store != nil {
		if updated != nil {
			_ = s.Store.UpsertMessages(uid, []protocol.MessageDTO{*updated})
		} else if cached, err := s.Store.ListMessages(uid, botID, 100); err == nil {
			for i := range cached {
				if cached[i].ID == messageID {
					if mutate(&cached[i]) {
						_ = s.Store.UpsertMessages(uid, []protocol.MessageDTO{cached[i]})
						patchedStore = true
					}
					break
				}
			}
			storeMsgsSnap = cached
		}
	}

	s.dispatch(func() {
		patchSig := func(sig *ui.Signal[[]protocol.MessageDTO]) {
			if sig == nil {
				return
			}
			cur := sig.Peek()
			next := append([]protocol.MessageDTO(nil), cur...)
			for i := range next {
				if next[i].ID == messageID {
					if mutate(&next[i]) {
						sig.Set(next)
					}
					return
				}
			}
		}
		if bs != nil {
			patchSig(bs.Messages)
		}
		if s.SelectedBotID.Peek() == botID {
			patchSig(s.Messages)
		}
	})
	return patchedCached, patchedStore, botMsgsSnap, storeMsgsSnap
}

func upsertQuestionSlice(list []protocol.ToolQuestionDTO, item protocol.ToolQuestionDTO) []protocol.ToolQuestionDTO {
	out := append([]protocol.ToolQuestionDTO(nil), list...)
	for i := range out {
		if out[i].ID == item.ID {
			out[i] = item
			return out
		}
	}
	return append(out, item)
}

func upsertUIBlockSlice(list []protocol.UIBlockDTO, block protocol.UIBlockDTO) []protocol.UIBlockDTO {
	out := append([]protocol.UIBlockDTO(nil), list...)
	for i := range out {
		if out[i].BlockID == block.BlockID {
			out[i] = block
			return out
		}
	}
	return append(out, block)
}
