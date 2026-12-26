package llm

import (
	"bytes"
	"strings"
)

const (
	runawayWindowBytes   = 16 * 1024 // 16 KiB sliding window (aligned with Alma RUNAWAY_WINDOW)
	runawayCheckInterval = 1024      // check every 1 KiB of new tool args once window is full
	runawayMinPeriod     = 1
	runawayMaxPeriod     = 512       // period <= 512 across 16 KiB window => >= 32 exact repetitions
	runawayMinCoverBytes = 16 * 1024 // full 16 KiB strict periodic cover prevents false positives on tables/JSON
)

// RunawayGuard detects streaming tool-call argument repetition loops inside a 16 KiB sliding window.
type RunawayGuard struct {
	buf            []byte
	sinceCheck     int
	checkedOnce    bool
	detected       bool
	detectedP      int
	repeatedSample string
	totalWritten   int
	checkCount     int
}

func NewRunawayGuard() *RunawayGuard {
	return &RunawayGuard{
		buf: make([]byte, 0, 2048),
	}
}

func (g *RunawayGuard) Reset() {
	g.buf = g.buf[:0]
	g.sinceCheck = 0
	g.checkedOnce = false
	g.detected = false
	g.detectedP = 0
	g.repeatedSample = ""
	g.totalWritten = 0
	g.checkCount = 0
}

// Write appends delta bytes to the 16 KiB sliding window and returns true if a runaway loop is detected.
func (g *RunawayGuard) Write(delta string) bool {
	if g == nil || delta == "" {
		return false
	}
	if g.detected {
		return true
	}
	g.totalWritten += len(delta)
	g.sinceCheck += len(delta)

	if len(delta) >= runawayWindowBytes {
		g.buf = append(g.buf[:0], delta[len(delta)-runawayWindowBytes:]...)
	} else {
		if len(g.buf)+len(delta) > runawayWindowBytes {
			drop := len(g.buf) + len(delta) - runawayWindowBytes
			copy(g.buf, g.buf[drop:])
			g.buf = g.buf[:len(g.buf)-drop]
		}
		g.buf = append(g.buf, delta...)
	}

	if len(g.buf) < runawayMinCoverBytes {
		return false
	}
	if g.checkedOnce && g.sinceCheck < runawayCheckInterval {
		return false
	}
	g.checkedOnce = true
	g.sinceCheck = 0
	g.checkCount++

	if p := detectTrailingPeriod(g.buf); p > 0 {
		g.detected = true
		g.detectedP = p
		g.repeatedSample = readableUnit(g.buf[len(g.buf)-p:])
		return true
	}
	return false
}

func (g *RunawayGuard) DetectedPeriod() int {
	if g == nil {
		return 0
	}
	return g.detectedP
}

// RepeatedSample returns a concise human-readable excerpt of the detected repeating unit.
func (g *RunawayGuard) RepeatedSample() string {
	if g == nil {
		return ""
	}
	return g.repeatedSample
}

// detectTrailingPeriod checks periods p in [1, 512] across the full 16 KiB window.
// A period p triggers ONLY when 100% of the trailing 16 KiB window satisfies buf[i] == buf[i-p],
// corresponding to at least 32 exact consecutive repetitions and eliminating false positives on
// structured Markdown tables or repetitive-looking normal JSON payloads.
func detectTrailingPeriod(buf []byte) int {
	n := len(buf)
	if n < runawayMinCoverBytes {
		return 0
	}
	tail := buf[n-runawayMinCoverBytes:]
	m := len(tail)
	last := m - 1

	for p := runawayMinPeriod; p <= runawayMaxPeriod; p++ {
		if m <= p {
			continue
		}
		// Fast O(1) probe before SIMD bytes.Equal full-window verification.
		if tail[last] != tail[last-p] || tail[m/2] != tail[m/2-p] || tail[p] != tail[0] {
			continue
		}
		if bytes.Equal(tail[p:], tail[:m-p]) {
			return p
		}
	}
	return 0
}

// readableUnit formats a detected repeating byte unit into a compact single-line snippet for model recovery prompts.
func readableUnit(unit []byte) string {
	if len(unit) == 0 {
		return ""
	}
	s := string(unit)
	s = strings.ReplaceAll(s, "\r", `\r`)
	s = strings.ReplaceAll(s, "\n", `\n`)
	s = strings.ReplaceAll(s, "\t", `\t`)
	runes := []rune(s)
	const maxRunes = 48
	if len(runes) > maxRunes {
		return string(runes[:maxRunes]) + "…"
	}
	return s
}
