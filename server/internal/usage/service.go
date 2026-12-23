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
	store          store.Store
	defaultCNYRate float64
	nowFn          func() time.Time
}

func NewService(st store.Store, defaultCNYRate float64) *Service {
	if defaultCNYRate <= 0 {
		defaultCNYRate = 7.2
	}
	return &Service{
		store:          st,
		defaultCNYRate: defaultCNYRate,
		nowFn:          time.Now,
	}
}

func (s *Service) now() time.Time {
	if s.nowFn != nil {
		return s.nowFn().UTC()
	}
	return time.Now().UTC()
}

// RecordUsage calculates immutable integer micro-USD cost using the model's pricing snapshot
// at invocation time and writes one row into usage_ledger.
func (s *Service) RecordUsage(ctx context.Context, in RecordInput) (store.UsageEntry, error) {
	if strings.TrimSpace(in.UserID) == "" {
		return store.UsageEntry{}, httpx.NewError(http.StatusBadRequest, protocol.ErrValidation, "user_id is required")
	}
	if !in.CallType.IsValid() {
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

func (s *Service) USDToCNYRate(ctx context.Context) float64 {
	rec, ok, err := s.store.GetSetting(ctx, "usd_to_cny_rate")
	if err != nil || !ok {
		return s.defaultCNYRate
	}
	var rate float64
	if err := json.Unmarshal(rec.ValueJSON, &rate); err == nil && rate > 0 {
		return rate
	}
	return s.defaultCNYRate
}

// GetUserUsage returns today / this_month / all_time usage summaries for the authenticated user.
func (s *Service) GetUserUsage(ctx context.Context, userID string) (protocol.UserUsageResponse, error) {
	rate := s.USDToCNYRate(ctx)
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
		USDToCNYRate: rate,
		Today:        aggregateUserPeriod(todayEntries, rate, resolveBotName),
		ThisMonth:    aggregateUserPeriod(monthEntries, rate, resolveBotName),
		AllTime:      aggregateUserPeriod(entries, rate, resolveBotName),
	}, nil
}

// GetAdminUsage returns global usage statistics split by 3 call groups, 4 raw call types, user, and model.
func (s *Service) GetAdminUsage(ctx context.Context, q AdminQuery) (protocol.AdminUsageResponse, error) {
	rate := s.USDToCNYRate(ctx)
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
			filter.CallTypes = []protocol.UsageCallType{protocol.CallTypeMemoryExtract, protocol.CallTypeContextCompact}
		case string(protocol.CallGroupEmbedding):
			filter.CallTypes = []protocol.UsageCallType{protocol.CallTypeMemoryEmbedding}
		default:
			parsed := protocol.UsageCallType(ct)
			if !parsed.IsValid() {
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
	}
	typeAccs := map[protocol.UsageCallType]*summaryAcc{
		protocol.CallTypeChatMain:        newSummaryAcc(),
		protocol.CallTypeMemoryExtract:   newSummaryAcc(),
		protocol.CallTypeContextCompact:  newSummaryAcc(),
		protocol.CallTypeMemoryEmbedding: newSummaryAcc(),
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
		grp := protocol.CallTypeToGroup(e.CallType)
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
		{Group: protocol.CallGroupChat, Summary: groupAccs[protocol.CallGroupChat].build(rate)},
		{Group: protocol.CallGroupBackgroundMemory, Summary: groupAccs[protocol.CallGroupBackgroundMemory].build(rate)},
		{Group: protocol.CallGroupEmbedding, Summary: groupAccs[protocol.CallGroupEmbedding].build(rate)},
	}

	byType := []protocol.AdminCallTypeUsageRow{
		{CallType: protocol.CallTypeChatMain, Group: protocol.CallGroupChat, Summary: typeAccs[protocol.CallTypeChatMain].build(rate)},
		{CallType: protocol.CallTypeMemoryExtract, Group: protocol.CallGroupBackgroundMemory, Summary: typeAccs[protocol.CallTypeMemoryExtract].build(rate)},
		{CallType: protocol.CallTypeContextCompact, Group: protocol.CallGroupBackgroundMemory, Summary: typeAccs[protocol.CallTypeContextCompact].build(rate)},
		{CallType: protocol.CallTypeMemoryEmbedding, Group: protocol.CallGroupEmbedding, Summary: typeAccs[protocol.CallTypeMemoryEmbedding].build(rate)},
	}

	byUser := make([]protocol.AdminUserUsageRow, 0, len(userAccs))
	for uid, acc := range userAccs {
		u := userMap[uid]
		byUser = append(byUser, protocol.AdminUserUsageRow{
			UserID:   uid,
			Email:    u.Email,
			Nickname: u.Nickname,
			Summary:  acc.build(rate),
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
			Summary:   acc.build(rate),
		})
	}
	sort.Slice(byModel, func(i, j int) bool {
		if byModel[i].Summary.CostUSDMicros != byModel[j].Summary.CostUSDMicros {
			return byModel[i].Summary.CostUSDMicros > byModel[j].Summary.CostUSDMicros
		}
		return byModel[i].ModelName < byModel[j].ModelName
	})

	return protocol.AdminUsageResponse{
		From:         q.From,
		To:           q.To,
		USDToCNYRate: rate,
		Total:        totalAcc.build(rate),
		ByCallGroup:  byGroup,
		ByCallType:   byType,
		ByUser:       byUser,
		ByModel:      byModel,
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

func (a *summaryAcc) build(rate float64) protocol.TokenUsageSummary {
	return protocol.TokenUsageSummary{
		RequestCount:     a.requestCount,
		InputTokens:      a.inputTokens,
		CacheWriteTokens: a.cacheWriteTokens,
		CacheReadTokens:  a.cacheReadTokens,
		OutputTokens:     a.outputTokens,
		CacheHitRate:     protocol.CalculateCacheHitRate(a.inputTokens, a.cacheWriteTokens, a.cacheReadTokens),
		CostUSDMicros:    a.costUSDMicros,
		CostCNYMicros:    protocol.ConvertUSDMicrosToCNYMicros(a.costUSDMicros, rate),
	}
}

func aggregateUserPeriod(entries []store.UsageEntry, rate float64, resolveBotName func(*string) string) protocol.UsagePeriodSummary {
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
			Summary: acc.build(rate),
		})
	}
	sort.Slice(byBot, func(i, j int) bool {
		if byBot[i].Summary.CostUSDMicros != byBot[j].Summary.CostUSDMicros {
			return byBot[i].Summary.CostUSDMicros > byBot[j].Summary.CostUSDMicros
		}
		return byBot[i].BotName < byBot[j].BotName
	})

	return protocol.UsagePeriodSummary{
		Total:      total.build(rate),
		ChatMain:   chatMain.build(rate),
		Background: background.build(rate),
		ByBot:      byBot,
	}
}
