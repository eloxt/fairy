package store

import "time"

// ConversationMessageExclusion specifies current-turn and carrier messages that must NEVER
// appear in search hits, before/after previews, or expanded windows.
type ConversationMessageExclusion struct {
	ExcludeMessageIDs          []string // e.g. current UserMessageID and AssistantMessageID
	ExcludeParentUserMessageID string   // excludes all V2.11 multi-bubbles emitted in current turn
	ExcludeRunID               string   // excludes V2.11 scheduled-turn bubbles where UserMessageID == ""
}

// ConversationMessageSearchFilter scopes active conversation message search for a single user.
type ConversationMessageSearchFilter struct {
	UserID  string                       // Required; ALWAYS bound as $1::uuid in SQL
	BotID   *string                      // Optional; nil searches all non-deleted bots of UserID
	Query   string                       // Required non-empty query
	From    *time.Time                   // Optional inclusive UTC lower bound: m.created_at >= From
	To      *time.Time                   // Optional exclusive UTC upper bound: m.created_at < To
	Exclude ConversationMessageExclusion // Excludes current in-flight turn
	Limit   int                          // Caller passes limit+1 to detect has_more accurately
}

// ConversationSegmentSearchFilter scopes closed topic segment hybrid search for a single user.
type ConversationSegmentSearchFilter struct {
	UserID   string     // Required; ALWAYS bound as $1::uuid in SQL
	BotID    *string    // Optional; nil searches all non-deleted bots of UserID
	Query    string     // Lexical query (used with search_tsv GIN + MinCoverageGuard)
	QueryVec []float32  // Optional embedding vector (skipped cleanly when nil/empty)
	From     *time.Time // Optional inclusive UTC lower bound: overlap COALESCE(ended_at, updated_at) >= From
	To       *time.Time // Optional exclusive UTC upper bound: overlap created_at < To
	TopK     int        // Caller passes limit+1 to detect has_more accurately
}

// ConversationTopicSegmentHit carries a scored archived topic segment along with its owning BotName.
type ConversationTopicSegmentHit struct {
	Segment TopicSegment
	BotName string
	Score   float64
}

// AdjacentConversationMessagesRequest fetches valid neighboring messages around AnchorSeq within one bot.
type AdjacentConversationMessagesRequest struct {
	UserID      string
	BotID       string
	AnchorSeq   int64
	BeforeCount int // 1 for search mode preview; 3 for expand mode window
	AfterCount  int // 1 for search mode preview; 3 for expand mode window
	Exclude     ConversationMessageExclusion
}
