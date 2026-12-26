package quickchat

import "math"

const (
	MaxPanelWidth          = 600
	MinPanelWidth          = 360
	HeightCompactBase      = 116
	HeightWithChipsBase    = 146
	HeightMaxExpanded      = 540
	HeightMinExpanded      = 320
	HeightLineStep         = 22
	MaxInputVisibleLines   = 4
	HeightPermissionBanner = 54
	HeightHoverPreview     = 140
	HeightBotMenu          = 188
	HeightErrorBanner      = 34
	BottomSafetyMargin     = 16
)

// LayoutController computes top-edge anchored explicit window bounds for QuickChat.
// After SummonBounds pins (anchorX, anchorY), subsequent state transitions only grow
// or shrink downward via explicit SetSize(width, height) without shifting the top edge.
type LayoutController struct {
	workArea    DisplayWorkArea
	anchorX     int
	anchorY     int
	width       int
	lastHeight  int
	initialized bool
}

// NewLayoutController creates a fresh top-edge anchored layout controller.
func NewLayoutController() *LayoutController {
	return &LayoutController{}
}

// SummonBounds computes initial horizontal-centered, upper-fifth placement on the active
// display and records the top-edge anchor for subsequent SetSize transitions.
func (c *LayoutController) SummonBounds(wa DisplayWorkArea, in LayoutInput) WindowRect {
	wa = normalizeWorkArea(wa)
	w := int(math.Round(float64(wa.Width) * 0.90))
	if w > MaxPanelWidth {
		w = MaxPanelWidth
	}
	if wa.Width >= MinPanelWidth && w < MinPanelWidth {
		w = MinPanelWidth
	}
	if w > wa.Width {
		w = wa.Width
	}
	if w < 1 {
		w = MaxPanelWidth
	}

	x := wa.X + (wa.Width-w)/2
	y := wa.Y + int(math.Round(float64(wa.Height)*0.20))

	c.workArea = wa
	c.anchorX = x
	c.anchorY = y
	c.width = w
	c.initialized = true

	h := c.computeHeight(in)
	c.lastHeight = h
	return WindowRect{
		X:      c.anchorX,
		Y:      c.anchorY,
		Width:  c.width,
		Height: h,
	}
}

// ComputeResize calculates the next explicit (width, height) while keeping the top-edge
// anchor (anchorX, anchorY) fixed. Returns changed=false when dimensions did not change
// (for example, during streaming token updates inside TierReplyExpanded).
func (c *LayoutController) ComputeResize(in LayoutInput) (width, height int, changed bool) {
	if !c.initialized {
		rect := c.SummonBounds(DisplayWorkArea{Width: 1440, Height: 900}, in)
		return rect.Width, rect.Height, true
	}
	h := c.computeHeight(in)
	if h == c.lastHeight {
		return c.width, h, false
	}
	c.lastHeight = h
	return c.width, h, true
}

// Anchor returns the pinned top-left coordinates and current dimensions.
func (c *LayoutController) Anchor() WindowRect {
	return WindowRect{
		X:      c.anchorX,
		Y:      c.anchorY,
		Width:  c.width,
		Height: c.lastHeight,
	}
}

// Reset clears the pinned anchor (e.g. after dismissing the window so the next summon
// re-centers on whichever display currently holds the mouse cursor).
func (c *LayoutController) Reset() {
	c.initialized = false
	c.lastHeight = 0
}

func (c *LayoutController) computeHeight(in LayoutInput) int {
	maxAvail := c.workArea.Y + c.workArea.Height - c.anchorY - BottomSafetyMargin
	if maxAvail < HeightCompactBase {
		maxAvail = HeightCompactBase
	}

	var target int
	if in.Tier == TierReplyExpanded {
		vhCap := int(math.Round(float64(c.workArea.Height) * 0.68))
		target = HeightMaxExpanded
		if vhCap > 0 && vhCap < target {
			target = vhCap
		}
		if target < HeightMinExpanded && maxAvail >= HeightMinExpanded {
			target = HeightMinExpanded
		}
		if in.BotMenuOpen && target < HeightMinExpanded {
			target = HeightMinExpanded
		}
	} else {
		base := HeightCompactBase
		if in.Tier == TierContextChips || in.HasChips {
			base = HeightWithChipsBase
		}
		lines := in.InputLines
		if lines < 1 {
			lines = 1
		}
		if lines > MaxInputVisibleLines {
			lines = MaxInputVisibleLines
		}
		target = base + (lines-1)*HeightLineStep
		if in.PermissionBanner {
			target += HeightPermissionBanner
		}
		if in.HasErrorBanner {
			target += HeightErrorBanner
		}
		if in.HoverPreviewOpen {
			target += HeightHoverPreview
		}
		if in.BotMenuOpen && target < base+HeightBotMenu {
			target = base + HeightBotMenu
		}
	}

	if target > maxAvail {
		target = maxAvail
	}
	if target < HeightCompactBase {
		target = HeightCompactBase
	}
	return target
}

func normalizeWorkArea(wa DisplayWorkArea) DisplayWorkArea {
	if wa.Width <= 0 {
		wa.Width = 1440
	}
	if wa.Height <= 0 {
		wa.Height = 900
	}
	return wa
}

// EstimateInputLines approximates visible wrapped lines for the QuickChat composer (1..4).
func EstimateInputLines(text string) int {
	if text == "" {
		return 1
	}
	lines := 0
	const approxCharsPerLine = 42
	for _, seg := range splitLines(text) {
		n := len([]rune(seg))
		if n == 0 {
			lines++
			continue
		}
		lines += (n + approxCharsPerLine - 1) / approxCharsPerLine
	}
	if lines < 1 {
		return 1
	}
	if lines > MaxInputVisibleLines {
		return MaxInputVisibleLines
	}
	return lines
}

func splitLines(s string) []string {
	var out []string
	start := 0
	for i := 0; i < len(s); i++ {
		if s[i] == '\n' {
			out = append(out, s[start:i])
			start = i + 1
		}
	}
	out = append(out, s[start:])
	return out
}
