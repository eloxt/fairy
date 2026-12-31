package usage

import (
	"context"
	"encoding/json"
	"errors"
	"net/http"
	"sort"
	"strings"
	"time"

	"github.com/eloxt/fairy/server/internal/config"
	"github.com/eloxt/fairy/server/internal/httpx"
	"github.com/eloxt/fairy/server/internal/store"
	"github.com/eloxt/fairy/shared/protocol"
)

type PriceSnapshot struct {
	InputMicros      int64
	CacheWriteMicros int64
	CacheReadMicros  int64
	OutputMicros     int64
}

type RecordInput struct {
	UserID           string
	BotID            *string
	MessageID        *string
	JobID            *string
	CallType         protocol.UsageCallType
	ModelID          *string
	Provider         string
	ModelName        string
	InputTokens      int64
	CacheWriteTokens int64
	CacheReadTokens  int64
	OutputTokens     int64
	PriceSnapshot    *PriceSnapshot
	CreatedAt        time.Time
}

type AdminQuery struct {
	From     *time.Time
	To       *time.Time
	UserID   *string
	ModelID  *string
	CallType string
}

type Service struct {
	store store.Store
	nowFn func() time.Time
}

func NewService(st store.Store) *Service {
	return &Service{
		store: st,
		nowFn: time.Now,
	}
}

func (s *Service) now() time.Time {
	if s.nowFn != nil {
		return s.nowFn().UTC()
	}
	return time.Now().UTC()
}

func isValidUsageCallType(ct protocol.UsageCallType) bool {
	return ct.IsValid() || ct == store.CallTypeMemorySleep || ct == store.CallTypeMemoryRewrite || ct == store.CallTypeTopicRouting
}

func usageCallTypeToGroup(ct protocol.UsageCallType) protocol.UsageCallGroup {
	if ct == store.CallTypeMemorySleep || ct == store.CallTypeMemoryRewrite || ct == store.CallTypeTopicRouting {
		return protocol.CallGroupBackgroundMemory
	}
	return protocol.CallTypeToGroup(ct)
}

// RecordUsage calculates immutable integer micro-USD cost using the model's pricing snapshot
// at invocation time and writes one row into usage_ledger.
func (s *Service) RecordUsage(ctx context.Context, in RecordInput) (store.UsageEntry, error) {
	if strings.TrimSpace(in.UserID) == "" {
		return store.UsageEntry{}, httpx.NewError(http.StatusBadRequest, protocol.ErrValidation, "user_id is required")
	}
	if !isValidUsageCallType(in.CallType) {
		return store.UsageEntry{}, httpx.NewError(http.StatusBadRequest, protocol.ErrValidation, "invalid usage call_type")
	}

	var prices PriceSnapshot
	provider := in.Provider
	modelName := in.ModelName

	if in.PriceSnapshot != nil {
		prices = *in.PriceSnapshot
	} else if in.ModelID != nil && *in.ModelID != "" {
		mod, err := s.store.GetModelByID(ctx, *in.ModelID)
		if err != nil {
			if errors.Is(err, store.ErrNotFound) {
				return store.UsageEntry{}, httpx.NewError(http.StatusNotFound, protocol.ErrNotFound, "model not found for usage accounting")
			}
			return store.UsageEntry{}, err
		}
		prices = PriceSnapshot{
			InputMicros:      mod.PriceInputMicros,
			CacheWriteMicros: mod.PriceCacheWriteMicros,
			CacheReadMicros:  mod.PriceCacheReadMicros,
			OutputMicros:     mod.PriceOutputMicros,
		}
		if provider == "" {
			provider = string(mod.Provider)
		}
		if modelName == "" {
			modelName = mod.DisplayName
		}
	} else if in.CallType == protocol.CallTypeMemoryEmbedding {
		if rec, ok, err := s.store.GetSetting(ctx, "embedding_config"); err == nil && ok {
			var embCfg config.StoredEmbeddingConfig
			if json.Unmarshal(rec.ValueJSON, &embCfg) == nil {
				prices.InputMicros = embCfg.PriceInputMicros
				if provider == "" {
					provider = embCfg.Provider
				}
				if modelName == "" {
					if strings.TrimSpace(embCfg.DisplayName) != "" {
						modelName = strings.TrimSpace(embCfg.DisplayName)
					} else {
						modelName = embCfg.ProviderModelID
					}
				}
			}
		} else if rec, ok, err := s.store.GetSetting(ctx, "embedding_model"); err == nil && ok {
			var embCfg protocol.EmbeddingModelConfig
			if json.Unmarshal(rec.ValueJSON, &embCfg) == nil {
				prices.InputMicros = embCfg.PriceInputMicros
				if provider == "" {
					provider = string(embCfg.Provider)
				}
				if modelName == "" {
					modelName = embCfg.ProviderModelID
				}
			}
		}
	} else if in.CallType == store.CallTypeTopicRouting {
		if rec, ok, err := s.store.GetSetting(ctx, config.SettingKeyDecisionConfig); err == nil && ok {
			var decCfg config.StoredDecisionConfig
			if json.Unmarshal(rec.ValueJSON, &decCfg) == nil {
				p := decCfg.PriceInputMicros
				if p < 0 {
					p = 0
				}
				prices.InputMicros = p
				prices.CacheReadMicros = p
				prices.OutputMicros = 0
				if provider == "" {
					provider = strings.TrimSpace(decCfg.Protocol)
				}
				if modelName == "" {
					if strings.TrimSpace(decCfg.DisplayName) != "" {
						modelName = strings.TrimSpace(decCfg.DisplayName)
					} else {
						modelName = strings.TrimSpace(decCfg.ModelID)
					}
				}
			}
		}
	}

	costUSDMicros := protocol.CalculateCostUSDMicros(
		in.InputTokens, in.CacheWriteTokens, in.CacheReadTokens, in.OutputTokens,
		prices.InputMicros, prices.CacheWriteMicros, prices.CacheReadMicros, prices.OutputMicros,
	)

	createdAt := in.CreatedAt
	if createdAt.IsZero() {
		createdAt = s.now()
	}

	return s.store.InsertUsageEntry(ctx, store.UsageEntry{
		UserID:           in.UserID,
		BotID:            in.BotID,
		MessageID:        in.MessageID,
		JobID:            in.JobID,
		CallType:         in.CallType,
		ModelID:          in.ModelID,
		Provider:         provider,
		ModelName:        modelName,
		InputTokens:      in.InputTokens,
		CacheWriteTokens: in.CacheWriteTokens,
		CacheReadTokens:  in.CacheReadTokens,
		OutputTokens:     in.OutputTokens,
		CostUSDMicros:    costUSDMicros,
		CreatedAt:        createdAt.UTC(),
	})
}

// GetUserUsage returns today / this_month / all_time USD usage summaries for the authenticated user.
func (s *Service) GetUserUsage(ctx context.Context, userID string) (protocol.UserUsageResponse, error) {
	entries, err := s.store.ListUsageEntries(ctx, store.UsageQueryFilter{UserID: &userID})
	if err != nil {
		return protocol.UserUsageResponse{}, err
	}

	botNames := make(map[string]string)
	resolveBotName := func(botID *string) string {
		if botID == nil || *botID == "" {
			return "Global / System"
		}
		if name, ok := botNames[*botID]; ok {
			return name
		}
		if b, err := s.store.GetBotByIDAnyStatus(ctx, userID, *botID); err == nil {
			botNames[*botID] = b.Name
			return b.Name
		}
		botNames[*botID] = "Deleted Bot"
		return "Deleted Bot"
	}

	now := s.now()
	todayStart := time.Date(now.Year(), now.Month(), now.Day(), 0, 0, 0, 0, time.UTC)
	monthStart := time.Date(now.Year(), now.Month(), 1, 0, 0, 0, 0, time.UTC)

	var todayEntries, monthEntries []store.UsageEntry
	for _, e := range entries {
		t := e.CreatedAt.UTC()
		if !t.Before(todayStart) {
			todayEntries = append(todayEntries, e)
		}
		if !t.Before(monthStart) {
			monthEntries = append(monthEntries, e)
		}
	}

	return protocol.UserUsageResponse{
		Today:     aggregateUserPeriod(todayEntries, resolveBotName),
		ThisMonth: aggregateUserPeriod(monthEntries, resolveBotName),
		AllTime:   aggregateUserPeriod(entries, resolveBotName),
	}, nil
}

// GetAdminUsage returns global USD usage statistics split by 3 call groups, 4 raw call types, user, and model.
func (s *Service) GetAdminUsage(ctx context.Context, q AdminQuery) (protocol.AdminUsageResponse, error) {
	filter := store.UsageQueryFilter{
		UserID:  q.UserID,
		ModelID: q.ModelID,
		From:    q.From,
		To:      q.To,
	}
	if ct := strings.TrimSpace(q.CallType); ct != "" {
		switch ct {
		case string(protocol.CallGroupChat):
			filter.CallTypes = []protocol.UsageCallType{protocol.CallTypeChatMain}
		case string(protocol.CallGroupBackgroundMemory):
			filter.CallTypes = []protocol.UsageCallType{protocol.CallTypeMemoryExtract, protocol.CallTypeContextCompact, store.CallTypeMemorySleep, store.CallTypeMemoryRewrite, store.CallTypeTopicRouting, protocol.CallTypeEmailGate}
		case string(protocol.CallGroupEmbedding):
			filter.CallTypes = []protocol.UsageCallType{protocol.CallTypeMemoryEmbedding}
		case string(protocol.CallGroupScheduled):
			filter.CallTypes = []protocol.UsageCallType{protocol.CallTypeScheduledRun, protocol.CallTypeEmailTrigger}
		default:
			parsed := protocol.UsageCallType(ct)
			if !isValidUsageCallType(parsed) {
				return protocol.AdminUsageResponse{}, httpx.NewError(http.StatusBadRequest, protocol.ErrValidation, "invalid call_type filter")
			}
			filter.CallTypes = []protocol.UsageCallType{parsed}
		}
	}

	entries, err := s.store.ListUsageEntries(ctx, filter)
	if err != nil {
		return protocol.AdminUsageResponse{}, err
	}

	users, err := s.store.ListUsers(ctx, "")
	if err != nil {
		return protocol.AdminUsageResponse{}, err
	}
	userMap := make(map[string]store.User, len(users))
	for _, u := range users {
		userMap[u.ID] = u
	}

	totalAcc := newSummaryAcc()
	groupAccs := map[protocol.UsageCallGroup]*summaryAcc{
		protocol.CallGroupChat:             newSummaryAcc(),
		protocol.CallGroupBackgroundMemory: newSummaryAcc(),
		protocol.CallGroupEmbedding:        newSummaryAcc(),
		protocol.CallGroupScheduled:        newSummaryAcc(),
	}
	typeAccs := map[protocol.UsageCallType]*summaryAcc{
		protocol.CallTypeChatMain:        newSummaryAcc(),
		protocol.CallTypeMemoryExtract:   newSummaryAcc(),
		protocol.CallTypeContextCompact:  newSummaryAcc(),
		store.CallTypeMemorySleep:       newSummaryAcc(),
		store.CallTypeMemoryRewrite:     newSummaryAcc(),
		store.CallTypeTopicRouting:      newSummaryAcc(),
		protocol.CallTypeMemoryEmbedding: newSummaryAcc(),
		protocol.CallTypeScheduledRun:    newSummaryAcc(),
		protocol.CallTypeEmailGate:       newSummaryAcc(),
		protocol.CallTypeEmailTrigger:    newSummaryAcc(),
	}
	userAccs := make(map[string]*summaryAcc)

	type modelKey struct {
		modelID   string
		provider  string
		modelName string
	}
	modelAccs := make(map[modelKey]*summaryAcc)

	for _, e := range entries {
		totalAcc.add(e)
		grp := usageCallTypeToGroup(e.CallType)
		if acc, ok := groupAccs[grp]; ok {
			acc.add(e)
		}
		if acc, ok := typeAccs[e.CallType]; ok {
			acc.add(e)
		}
		ua := userAccs[e.UserID]
		if ua == nil {
			ua = newSummaryAcc()
			userAccs[e.UserID] = ua
		}
		ua.add(e)

		mk := modelKey{provider: e.Provider, modelName: e.ModelName}
		if e.ModelID != nil {
			mk.modelID = *e.ModelID
		}
		ma := modelAccs[mk]
		if ma == nil {
			ma = newSummaryAcc()
			modelAccs[mk] = ma
		}
		ma.add(e)
	}

	byGroup := []protocol.AdminCallGroupUsageRow{
		{Group: protocol.CallGroupChat, Summary: groupAccs[protocol.CallGroupChat].build()},
		{Group: protocol.CallGroupBackgroundMemory, Summary: groupAccs[protocol.CallGroupBackgroundMemory].build()},
		{Group: protocol.CallGroupEmbedding, Summary: groupAccs[protocol.CallGroupEmbedding].build()},
		{Group: protocol.CallGroupScheduled, Summary: groupAccs[protocol.CallGroupScheduled].build()},
	}

	byType := []protocol.AdminCallTypeUsageRow{
		{CallType: protocol.CallTypeChatMain, Group: protocol.CallGroupChat, Summary: typeAccs[protocol.CallTypeChatMain].build()},
		{CallType: protocol.CallTypeMemoryExtract, Group: protocol.CallGroupBackgroundMemory, Summary: typeAccs[protocol.CallTypeMemoryExtract].build()},
		{CallType: protocol.CallTypeContextCompact, Group: protocol.CallGroupBackgroundMemory, Summary: typeAccs[protocol.CallTypeContextCompact].build()},
		{CallType: store.CallTypeMemorySleep, Group: protocol.CallGroupBackgroundMemory, Summary: typeAccs[store.CallTypeMemorySleep].build()},
		{CallType: store.CallTypeMemoryRewrite, Group: protocol.CallGroupBackgroundMemory, Summary: typeAccs[store.CallTypeMemoryRewrite].build()},
		{CallType: store.CallTypeTopicRouting, Group: protocol.CallGroupBackgroundMemory, Summary: typeAccs[store.CallTypeTopicRouting].build()},
		{CallType: protocol.CallTypeMemoryEmbedding, Group: protocol.CallGroupEmbedding, Summary: typeAccs[protocol.CallTypeMemoryEmbedding].build()},
		{CallType: protocol.CallTypeScheduledRun, Group: protocol.CallGroupScheduled, Summary: typeAccs[protocol.CallTypeScheduledRun].build()},
		{CallType: protocol.CallTypeEmailGate, Group: protocol.CallGroupBackgroundMemory, Summary: typeAccs[protocol.CallTypeEmailGate].build()},
		{CallType: protocol.CallTypeEmailTrigger, Group: protocol.CallGroupScheduled, Summary: typeAccs[protocol.CallTypeEmailTrigger].build()},
	}

	byUser := make([]protocol.AdminUserUsageRow, 0, len(userAccs))
	for uid, acc := range userAccs {
		u := userMap[uid]
		byUser = append(byUser, protocol.AdminUserUsageRow{
			UserID:   uid,
			Email:    u.Email,
			Nickname: u.Nickname,
			Summary:  acc.build(),
		})
	}
	sort.Slice(byUser, func(i, j int) bool {
		if byUser[i].Summary.CostUSDMicros != byUser[j].Summary.CostUSDMicros {
			return byUser[i].Summary.CostUSDMicros > byUser[j].Summary.CostUSDMicros
		}
		return byUser[i].UserID < byUser[j].UserID
	})

	byModel := make([]protocol.AdminModelUsageRow, 0, len(modelAccs))
	for mk, acc := range modelAccs {
		var mid *string
		if mk.modelID != "" {
			v := mk.modelID
			mid = &v
		}
		byModel = append(byModel, protocol.AdminModelUsageRow{
			ModelID:   mid,
			Provider:  mk.provider,
			ModelName: mk.modelName,
			Summary:   acc.build(),
		})
	}
	sort.Slice(byModel, func(i, j int) bool {
		if byModel[i].Summary.CostUSDMicros != byModel[j].Summary.CostUSDMicros {
			return byModel[i].Summary.CostUSDMicros > byModel[j].Summary.CostUSDMicros
		}
		return byModel[i].ModelName < byModel[j].ModelName
	})

	return protocol.AdminUsageResponse{
		From:        q.From,
		To:          q.To,
		Total:       totalAcc.build(),
		ByCallGroup: byGroup,
		ByCallType:  byType,
		ByUser:      byUser,
		ByModel:     byModel,
	}, nil
}

type summaryAcc struct {
	requestCount     int64
	inputTokens      int64
	cacheWriteTokens int64
	cacheReadTokens  int64
	outputTokens     int64
	costUSDMicros    int64
}

func newSummaryAcc() *summaryAcc {
	return &summaryAcc{}
}

func (a *summaryAcc) add(e store.UsageEntry) {
	a.requestCount++
	a.inputTokens += e.InputTokens
	a.cacheWriteTokens += e.CacheWriteTokens
	a.cacheReadTokens += e.CacheReadTokens
	a.outputTokens += e.OutputTokens
	a.costUSDMicros += e.CostUSDMicros
}

func (a *summaryAcc) build() protocol.TokenUsageSummary {
	return protocol.TokenUsageSummary{
		RequestCount:     a.requestCount,
		InputTokens:      a.inputTokens,
		CacheWriteTokens: a.cacheWriteTokens,
		CacheReadTokens:  a.cacheReadTokens,
		OutputTokens:     a.outputTokens,
		CacheHitRate:     protocol.CalculateCacheHitRate(a.inputTokens, a.cacheWriteTokens, a.cacheReadTokens),
		CostUSDMicros:    a.costUSDMicros,
	}
}

func aggregateUserPeriod(entries []store.UsageEntry, resolveBotName func(*string) string) protocol.UsagePeriodSummary {
	total := newSummaryAcc()
	chatMain := newSummaryAcc()
	background := newSummaryAcc()
	byBotMap := make(map[string]*summaryAcc)
	botIDPtrs := make(map[string]*string)

	for _, e := range entries {
		total.add(e)
		if e.CallType == protocol.CallTypeChatMain {
			chatMain.add(e)
		} else {
			background.add(e)
		}
		key := ""
		if e.BotID != nil {
			key = *e.BotID
		}
		acc := byBotMap[key]
		if acc == nil {
			acc = newSummaryAcc()
			byBotMap[key] = acc
			botIDPtrs[key] = e.BotID
		}
		acc.add(e)
	}

	byBot := make([]protocol.BotUsageSummary, 0, len(byBotMap))
	for key, acc := range byBotMap {
		bid := botIDPtrs[key]
		byBot = append(byBot, protocol.BotUsageSummary{
			BotID:   bid,
			BotName: resolveBotName(bid),
			Summary: acc.build(),
		})
	}
	sort.Slice(byBot, func(i, j int) bool {
		if byBot[i].Summary.CostUSDMicros != byBot[j].Summary.CostUSDMicros {
			return byBot[i].Summary.CostUSDMicros > byBot[j].Summary.CostUSDMicros
		}
		return byBot[i].BotName < byBot[j].BotName
	})

	return protocol.UsagePeriodSummary{
		Total:      total.build(),
		ChatMain:   chatMain.build(),
		Background: background.build(),
		ByBot:      byBot,
	}
}
