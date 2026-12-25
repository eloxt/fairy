package store

import (
	"time"

	"github.com/eloxt/fairy/shared/protocol"
)

// ToolQuestion persists a structured clarification questionnaire emitted by ask_user_question (V2.4-B).
type ToolQuestion struct {
	ID                   string
	UserID               string
	BotID                string
	MessageID            string
	RunID                *string
	ToolCallID           string
	Questions            []protocol.ToolQuestionItemDTO
	Answers              []protocol.ToolQuestionAnswerDTO
	ContinuationStateEnc string
	Status               protocol.ToolQuestionStatus
	AnsweredByMessageID  *string
	AnsweredAt           *time.Time
	ExpiresAt            time.Time
	CreatedAt            time.Time
	UpdatedAt            time.Time
}

func (q ToolQuestion) ToDTO() protocol.ToolQuestionDTO {
	var runID *string
	if q.RunID != nil && *q.RunID != "" {
		v := *q.RunID
		runID = &v
	}
	var answeredByMsgID *string
	if q.AnsweredByMessageID != nil && *q.AnsweredByMessageID != "" {
		v := *q.AnsweredByMessageID
		answeredByMsgID = &v
	}
	var answeredAt *time.Time
	if q.AnsweredAt != nil {
		t := q.AnsweredAt.UTC()
		answeredAt = &t
	}
	questions := make([]protocol.ToolQuestionItemDTO, len(q.Questions))
	for i, item := range q.Questions {
		cp := item
		if len(item.Options) > 0 {
			cp.Options = append([]protocol.ToolQuestionOptionDTO(nil), item.Options...)
		}
		questions[i] = cp
	}
	var answers []protocol.ToolQuestionAnswerDTO
	if len(q.Answers) > 0 {
		answers = make([]protocol.ToolQuestionAnswerDTO, len(q.Answers))
		for i, ans := range q.Answers {
			cp := ans
			if len(ans.SelectedOptionIDs) > 0 {
				cp.SelectedOptionIDs = append([]string(nil), ans.SelectedOptionIDs...)
			}
			answers[i] = cp
		}
	}
	return protocol.ToolQuestionDTO{
		ID:                  q.ID,
		BotID:               q.BotID,
		MessageID:           q.MessageID,
		RunID:               runID,
		ToolCallID:          q.ToolCallID,
		Questions:           questions,
		Answers:             answers,
		Status:              q.Status,
		AnsweredByMessageID: answeredByMsgID,
		AnsweredAt:          answeredAt,
		ExpiresAt:           q.ExpiresAt,
		CreatedAt:           q.CreatedAt,
		UpdatedAt:           q.UpdatedAt,
	}
}
