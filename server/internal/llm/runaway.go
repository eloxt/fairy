package llm

const (
	runawayWindowBytes    = 16 * 1024 // 16 KiB sliding window
	runawayCheckInterval  = 1024      // check every 1 KiB of new tool args
	runawayMinPeriod      = 1
	runawayMaxPeriod      = 256
	runawayMinCoverBytes  = 512
	runawayTailCheckBytes = 4096
)

// RunawayGuard detects streaming tool-call argument repetition loops inside a 16 KiB sliding window.
type RunawayGuard struct {
	buf          []byte
	sinceCheck   int
	checkedOnce  bool
	detected     bool
	detectedP    int
	totalWritten int
	checkCount   int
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
	if g.checkedOnce {
		if g.sinceCheck < runawayCheckInterval {
			return false
		}
	} else if g.sinceCheck < runawayCheckInterval && len(g.buf) < runawayMinCoverBytes*2 {
		return false
	}
	g.checkedOnce = true
	g.sinceCheck = 0
	g.checkCount++

	if p := detectTrailingPeriod(g.buf); p > 0 {
		g.detected = true
		g.detectedP = p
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

// detectTrailingPeriod checks periods p in [1, 256] on the tail of buf.
// A period p triggers if over max(512, 8*p) trailing bytes (capped at available tail up to 4096 bytes),
// at least 95% of positions satisfy buf[i] == buf[i-p].
func detectTrailingPeriod(buf []byte) int {
	n := len(buf)
	if n < runawayMinCoverBytes {
		return 0
	}
	tail := buf
	if n > runawayTailCheckBytes {
		tail = buf[n-runawayTailCheckBytes:]
	}
	m := len(tail)
	last := m - 1

	for p := runawayMinPeriod; p <= runawayMaxPeriod; p++ {
		req := runawayMinCoverBytes
		if 8*p > req {
			req = 8 * p
		}
		if m < req+p {
			continue
		}
		// Fast O(1) pre-filter on 3 tail probe positions before full scan.
		if tail[last] != tail[last-p] && tail[last-1] != tail[last-1-p] {
			continue
		}
		mid := last - req/2
		if tail[mid] != tail[mid-p] && tail[mid-1] != tail[mid-1-p] {
			continue
		}
		matches := 0
		start := m - req
		for i := start; i < m; i++ {
			if tail[i] == tail[i-p] {
				matches++
			}
		}
		// Require >= 95% periodicity match over req bytes.
		if matches*100 >= req*95 {
			return p
		}
	}
	return 0
}
