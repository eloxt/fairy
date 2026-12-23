package protocol

import "time"

type BotDTO struct {
	ID                 string     `json:"id"`
	UserID             string     `json:"user_id"`
	Name               string     `json:"name"`
	Avatar             string     `json:"avatar"`
	Bio                string     `json:"bio"`
	SystemPrompt       string     `json:"system_prompt"`
	ModelID            *string    `json:"model_id,omitempty"`
	AutoMemoryEnabled  bool       `json:"auto_memory_enabled"`
	IsPinned           bool       `json:"is_pinned"`
	IsDefault          bool       `json:"is_default"`
	LastMessageSeq     int64      `json:"last_message_seq"`
	LastMessageAt      *time.Time `json:"last_message_at,omitempty"`
	LastMessagePreview string     `json:"last_message_preview"`
	LastReadSeq        int64      `json:"last_read_seq"`
	UnreadCount        int64      `json:"unread_count"`
	ActiveRunID        *string    `json:"active_run_id,omitempty"`
	CreatedAt          time.Time  `json:"created_at"`
	UpdatedAt          time.Time  `json:"updated_at"`
}

type CreateBotRequest struct {
	Name              string  `json:"name"`
	Avatar            string  `json:"avatar,omitempty"`
	Bio               string  `json:"bio,omitempty"`
	SystemPrompt      string  `json:"system_prompt,omitempty"`
	ModelID           *string `json:"model_id,omitempty"`
	AutoMemoryEnabled *bool   `json:"auto_memory_enabled,omitempty"`
	IsPinned          bool    `json:"is_pinned,omitempty"`
}

type UpdateBotRequest struct {
	Name              *string `json:"name,omitempty"`
	Avatar            *string `json:"avatar,omitempty"`
	Bio               *string `json:"bio,omitempty"`
	SystemPrompt      *string `json:"system_prompt,omitempty"`
	ModelID           *string `json:"model_id,omitempty"`
	ClearModelID      bool    `json:"clear_model_id,omitempty"`
	AutoMemoryEnabled *bool   `json:"auto_memory_enabled,omitempty"`
	IsPinned          *bool   `json:"is_pinned,omitempty"`
}

type ListBotsResponse struct {
	Bots []BotDTO `json:"bots"`
}

type MarkBotReadRequest struct {
	LastReadSeq int64 `json:"last_read_seq"`
}
