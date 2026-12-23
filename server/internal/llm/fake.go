package llm

import (
	"context"
	"hash/fnv"
	"math"
	"strings"
	"sync"
	"time"
	"unicode"

	"github.com/eloxt/fairy/server/internal/store"
)

// FakeStreamStep defines one scripted response for FakeProvider.
type FakeStreamStep struct {
	Chunks       []string
	ChunkDelay   time.Duration
	ToolCalls    []ToolCall
	Usage        TokenUsage
	StopReason   string
	Err          error
	WaitOnCancel bool // blocks until ctx.Done() before emitting anything (tests 0-char stop & single-flight)
}

// FakeProvider is a deterministic, concurrency-safe LLM provider for unit & integration tests.
type FakeProvider struct {
	mu       sync.Mutex
	Requests []StreamRequest
	Steps    []FakeStreamStep
	Handler  func(ctx context.Context, req StreamRequest, callIndex int) FakeStreamStep
	callIdx  int
}

func NewFakeProvider(steps ...FakeStreamStep) *FakeProvider {
	return &FakeProvider{Steps: steps}
}

func (f *FakeProvider) CapturedRequests() []StreamRequest {
	f.mu.Lock()
	defer f.mu.Unlock()
	cp := make([]StreamRequest, len(f.Requests))
	copy(cp, f.Requests)
	return cp
}

func (f *FakeProvider) Stream(ctx context.Context, req StreamRequest) (<-chan StreamChunk, error) {
	f.mu.Lock()
	idx := f.callIdx
	f.callIdx++
	f.Requests = append(f.Requests, req)
	var step FakeStreamStep
	if f.Handler != nil {
		handler := f.Handler
		f.mu.Unlock()
		step = handler(ctx, req, idx)
	} else {
		if idx < len(f.Steps) {
			step = f.Steps[idx]
		} else if len(f.Steps) > 0 {
			step = f.Steps[len(f.Steps)-1]
		} else {
			step = FakeStreamStep{
				Chunks: []string{"Hello from FakeProvider"},
				Usage:  TokenUsage{InputTokens: 100, OutputTokens: 20},
			}
		}
		f.mu.Unlock()
	}

	out := make(chan StreamChunk, 32)
	go func() {
		defer close(out)
		if step.WaitOnCancel {
			<-ctx.Done()
			return
		}
		if step.Err != nil {
			select {
			case out <- StreamChunk{Err: step.Err}:
			case <-ctx.Done():
			}
			return
		}
		for _, ch := range step.Chunks {
			if step.ChunkDelay > 0 {
				timer := time.NewTimer(step.ChunkDelay)
				select {
				case <-ctx.Done():
					timer.Stop()
					return
				case <-timer.C:
				}
			}
			select {
			case <-ctx.Done():
				return
			case out <- StreamChunk{Delta: ch}:
			}
		}
		for _, tc := range step.ToolCalls {
			cp := tc
			select {
			case <-ctx.Done():
				return
			case out <- StreamChunk{ToolCall: &cp}:
			}
		}
		u := step.Usage
		if u.IsZero() {
			u = TokenUsage{InputTokens: 50, OutputTokens: 10}
		}
		select {
		case <-ctx.Done():
			return
		case out <- StreamChunk{Usage: &u, StopReason: step.StopReason, Done: true}:
		}
	}()
	return out, nil
}

// FakeEmbedder produces deterministic normalized vectors and supports explicit overrides for exact cosine testing.
type FakeEmbedder struct {
	mu        sync.RWMutex
	Dim       int
	Overrides map[string][]float32
}

func NewFakeEmbedder(dim int) *FakeEmbedder {
	if dim <= 0 {
		dim = 16
	}
	return &FakeEmbedder{
		Dim:       dim,
		Overrides: make(map[string][]float32),
	}
}

func (e *FakeEmbedder) SetOverride(substr string, vec []float32) {
	e.mu.Lock()
	defer e.mu.Unlock()
	e.Overrides[strings.ToLower(strings.TrimSpace(substr))] = vec
}

func (e *FakeEmbedder) Embed(_ context.Context, req EmbedRequest) (EmbedResponse, error) {
	e.mu.RLock()
	defer e.mu.RUnlock()

	dim := e.Dim
	if dim <= 0 {
		dim = 16
	}
	vecs := make([][]float32, len(req.Texts))
	var totalTokens int64
	for i, text := range req.Texts {
		totalTokens += int64(store.EstimateTokens(text))
		lower := strings.ToLower(strings.TrimSpace(text))
		var matched []float32
		for sub, ov := range e.Overrides {
			if sub != "" && strings.Contains(lower, sub) {
				matched = append([]float32(nil), ov...)
				break
			}
		}
		if matched != nil {
			vecs[i] = normalizeVec(matched)
		} else {
			vecs[i] = deterministicHashVec(lower, dim)
		}
	}
	return EmbedResponse{
		Vectors:     vecs,
		InputTokens: totalTokens,
		Provider:    "fake_embedding",
		ModelName:   "fake-embed-v1",
	}, nil
}

func deterministicHashVec(text string, dim int) []float32 {
	vec := make([]float32, dim)
	tokens := splitEmbedTokens(text)
	if len(tokens) == 0 {
		vec[0] = 1
		return vec
	}
	for _, tok := range tokens {
		h := fnv.New32a()
		_, _ = h.Write([]byte(tok))
		sum := h.Sum32()
		idx := int(sum % uint32(dim))
		sign := float32(1.0)
		if (sum>>8)&1 == 1 {
			sign = -1.0
		}
		vec[idx] += sign
	}
	return normalizeVec(vec)
}

func splitEmbedTokens(s string) []string {
	var out []string
	var cur []rune
	flush := func() {
		if len(cur) > 0 {
			out = append(out, string(cur))
			cur = cur[:0]
		}
	}
	for _, r := range s {
		if r >= 0x4E00 && r <= 0x9FFF {
			flush()
			out = append(out, string(r))
			continue
		}
		if unicode.IsLetter(r) || unicode.IsDigit(r) {
			cur = append(cur, r)
		} else {
			flush()
		}
	}
	flush()
	return out
}

func normalizeVec(v []float32) []float32 {
	var sum float64
	for _, x := range v {
		sum += float64(x) * float64(x)
	}
	if sum == 0 {
		out := make([]float32, len(v))
		if len(out) > 0 {
			out[0] = 1
		}
		return out
	}
	norm := float32(math.Sqrt(sum))
	out := make([]float32, len(v))
	for i, x := range v {
		out[i] = x / norm
	}
	return out
}
