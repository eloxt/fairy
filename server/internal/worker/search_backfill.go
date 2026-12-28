package worker

import (
	"context"
	"encoding/json"
	"fmt"
	"time"

	"github.com/google/uuid"

	"github.com/eloxt/fairy/server/internal/searchtok"
	"github.com/eloxt/fairy/server/internal/store"
)

const (
	// SearchBackfillLeaseKey coordinates single-holder search_tokens_backfill execution across replicas.
	// Strictly obeys fairy: prefix + finite TTL (Valkey noeviction safe).
	SearchBackfillLeaseKey = "fairy:search_backfill:lease"

	// SearchBackfillLeaseTTL caps each backfill batch lease so crashed replicas recover quickly.
	SearchBackfillLeaseTTL = 5 * time.Minute

	// DefaultSearchBackfillBatchDelay throttles consecutive batches to keep DB I/O low.
	DefaultSearchBackfillBatchDelay = 500 * time.Millisecond

	// DefaultSearchBackfillBatchSize is the fallback batch size when memory_v3_policy is absent.
	DefaultSearchBackfillBatchSize = 200
)

func (w *Worker) backfillDelay() time.Duration {
	if w.backfillBatchDelay > 0 {
		return w.backfillBatchDelay
	}
	return DefaultSearchBackfillBatchDelay
}

func (w *Worker) loadBackfillBatchSize(ctx context.Context) int {
	size := DefaultSearchBackfillBatchSize
	if w.store == nil {
		return size
	}
	rec, ok, err := w.store.GetSetting(ctx, "memory_v3_policy")
	if err != nil || !ok || len(rec.ValueJSON) == 0 {
		return size
	}
	var cfg store.MemoryV3PolicyConfig
	if json.Unmarshal(rec.ValueJSON, &cfg) != nil {
		return size
	}
	if cfg.BackfillBatchSize >= 10 && cfg.BackfillBatchSize <= 2000 {
		return cfg.BackfillBatchSize
	}
	return size
}

// EnqueueSearchTokensBackfill schedules the singleton idempotent search_tokens_backfill job.
func (w *Worker) EnqueueSearchTokensBackfill(ctx context.Context, runAfter time.Time) error {
	if w.store == nil {
		return nil
	}
	if runAfter.IsZero() {
		runAfter = w.now()
	}
	_, err := w.store.EnqueueJob(ctx, store.BGJob{
		Kind:      store.JobKindSearchTokensBackfill,
		DedupeKey: string(store.JobKindSearchTokensBackfill),
		Payload:   json.RawMessage(`{}`),
		RunAfter:  runAfter,
	})
	return err
}

// handleSearchTokensBackfill executes one bounded, idempotent backfill batch across
// memories -> topic_segments -> messages. It returns (true, nil) when more rows likely remain
// and the caller should re-enqueue the next batch after CompleteJob; it returns (false, nil)
// once all three tables are drained or another replica holds the distributed lease.
func (w *Worker) handleSearchTokensBackfill(ctx context.Context, _ time.Time) (bool, error) {
	if err := ctx.Err(); err != nil {
		return false, err
	}

	if w.cache != nil {
		leaseToken := uuid.NewString()
		acquired, err := w.cache.AcquireLock(ctx, SearchBackfillLeaseKey, leaseToken, SearchBackfillLeaseTTL)
		if err != nil {
			return false, fmt.Errorf("acquire search_tokens_backfill lease: %w", err)
		}
		if !acquired {
			w.logger.Info("search_tokens_backfill skipped: lease held by another instance")
			return false, nil
		}
		defer func() {
			relCtx, cancel := context.WithTimeout(context.Background(), 3*time.Second)
			defer cancel()
			_ = w.cache.ReleaseLock(relCtx, SearchBackfillLeaseKey, leaseToken)
		}()
	}

	batchSize := w.loadBackfillBatchSize(ctx)
	memTokenizer := func(s string) string {
		return searchtok.TokenizeDocument(s, searchtok.MemoryDocMaxRunes)
	}
	docTokenizer := func(s string) string {
		return searchtok.TokenizeDocument(s, searchtok.DefaultDocMaxRunes)
	}

	nMem, err := w.store.BackfillMemorySearchTokensBatch(ctx, batchSize, memTokenizer)
	if err != nil {
		return false, fmt.Errorf("backfill memories search_tokens: %w", err)
	}
	if nMem >= batchSize {
		w.logger.Info("search_tokens_backfill batch progressed", "table", "memories", "updated", nMem)
		return true, nil
	}
	if err := ctx.Err(); err != nil {
		return false, err
	}

	nSeg, err := w.store.BackfillTopicSegmentSearchTokensBatch(ctx, batchSize, docTokenizer)
	if err != nil {
		return false, fmt.Errorf("backfill topic_segments search_tokens: %w", err)
	}
	if nSeg >= batchSize {
		w.logger.Info("search_tokens_backfill batch progressed", "table", "topic_segments", "updated", nSeg)
		return true, nil
	}
	if err := ctx.Err(); err != nil {
		return false, err
	}

	nMsg, err := w.store.BackfillMessageSearchTokensBatch(ctx, batchSize, docTokenizer)
	if err != nil {
		return false, fmt.Errorf("backfill messages search_tokens: %w", err)
	}
	if nMsg >= batchSize {
		w.logger.Info("search_tokens_backfill batch progressed", "table", "messages", "updated", nMsg)
		return true, nil
	}

	w.logger.Info("search_tokens_backfill completed",
		"memories_updated", nMem,
		"topic_segments_updated", nSeg,
		"messages_updated", nMsg,
	)
	return false, nil
}
