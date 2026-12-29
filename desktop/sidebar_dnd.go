package main

import (
	"context"
	"math"
	"strings"
	"sync"
	"time"

	s "github.com/egoist/mygo/style"
	"github.com/egoist/mygo/ui"

	"github.com/eloxt/fairy/shared/protocol"
)

const (
	sidebarDragDeadzonePx       float32 = 5
	sidebarDragAutoScrollZonePx float32 = 32
	sidebarDragAutoScrollTick           = 16 * time.Millisecond
	sidebarDragAutoScrollMaxPx  float32 = 12
	sectionHoverExpandDelay             = 450 * time.Millisecond
	pinnedGridThreeColMinW      float32 = 248
	pinnedGridHorizontalPadPx   float32 = 12
	pinnedGridBorderPx          float32 = 1
	pinnedGridGapPx             float32 = 8
	pinnedGridTwoColMaxTileW    float32 = 114
	pinnedGridThreeColMaxTileW  float32 = 92
	pinnedGridMinTileW          float32 = 48
)

// pinnedGridLayout computes the V5.9 adaptive pinned grid column count (2 or 3)
// and avatar container box size (52px in 2-col, 48px in 3-col when sidebar >= 248px).
func pinnedGridLayout(sidebarWidth float32, pinnedCount int) (cols int, boxSize float32) {
	if sidebarWidth < pinnedGridThreeColMinW || pinnedCount <= 2 {
		return 2, 52
	}
	return 3, 48
}

// pinnedGridTileWidth computes the fixed uniform slot width for each pinned Bot tile
// so single-bot rows and partial trailing rows stay horizontally centered without stretching.
// Formula: floor((sidebarInnerWidth - (cols - 1) * gap) / cols), capped at 114px (2-col) / 92px (3-col).
func pinnedGridTileWidth(sidebarWidth float32, cols int) float32 {
	if cols < 2 {
		cols = 2
	}
	innerW := sidebarWidth - 2*pinnedGridHorizontalPadPx - 2*pinnedGridBorderPx
	if innerW < 0 {
		innerW = 0
	}
	avail := innerW - float32(cols-1)*pinnedGridGapPx
	w := float32(math.Floor(float64(avail / float32(cols))))
	maxW := pinnedGridTwoColMaxTileW
	if cols >= 3 {
		maxW = pinnedGridThreeColMaxTileW
	}
	if w > maxW {
		w = maxW
	}
	if w < pinnedGridMinTileW {
		w = pinnedGridMinTileW
	}
	return w
}

type sidebarSectionBucket struct {
	Section protocol.BotSectionDTO
	BotIDs  []string
}

type sidebarLayoutData struct {
	Searching      bool
	PinnedIDs      []string
	Sections       []sidebarSectionBucket
	UngroupedIDs   []string
	SearchMatchIDs []string
	BotByID        map[string]protocol.BotDTO
	SectionNameByID map[string]string
}

// buildSidebarLayout partitions bots into pinned grid, ordered custom sections, and ungrouped list.
// When query is non-empty, search results are flattened across all zones (ignoring collapse state).
func buildSidebarLayout(bots []protocol.BotDTO, sections []protocol.BotSectionDTO, query string) sidebarLayoutData {
	q := strings.ToLower(strings.TrimSpace(query))
	data := sidebarLayoutData{
		Searching:       q != "",
		BotByID:         make(map[string]protocol.BotDTO, len(bots)),
		SectionNameByID: make(map[string]string, len(sections)),
	}
	secIndex := make(map[string]int, len(sections))
	for i, sec := range sections {
		data.SectionNameByID[sec.ID] = sec.Name
		secIndex[sec.ID] = i
		data.Sections = append(data.Sections, sidebarSectionBucket{Section: sec})
	}

	for _, b := range bots {
		data.BotByID[b.ID] = b
		if q != "" {
			hay := strings.ToLower(b.Name + " " + b.LastMessagePreview)
			if strings.Contains(hay, q) {
				data.SearchMatchIDs = append(data.SearchMatchIDs, b.ID)
			}
			continue
		}
		if b.IsPinned {
			data.PinnedIDs = append(data.PinnedIDs, b.ID)
			continue
		}
		if b.SectionID != nil {
			if idx, ok := secIndex[*b.SectionID]; ok {
				data.Sections[idx].BotIDs = append(data.Sections[idx].BotIDs, b.ID)
				continue
			}
		}
		data.UngroupedIDs = append(data.UngroupedIDs, b.ID)
	}
	return data
}

type compactRailEntry struct {
	Key          string
	BotID        string
	SectionName  string
	IsDivider    bool
	DividerWidth float32 // 36px after pinned, 30px between sections/ungrouped
}

// buildCompactRailEntries builds the 88px icon-only rail order:
// Pinned bots -> 36px hairline -> non-empty sections (30px hairlines) -> ungrouped bots.
// Empty sections never emit redundant hairlines.
func buildCompactRailEntries(bots []protocol.BotDTO, sections []protocol.BotSectionDTO) []compactRailEntry {
	layout := buildSidebarLayout(bots, sections, "")
	var out []compactRailEntry

	if len(layout.PinnedIDs) > 0 {
		for _, id := range layout.PinnedIDs {
			secName := ""
			if b, ok := layout.BotByID[id]; ok && b.SectionID != nil {
				secName = layout.SectionNameByID[*b.SectionID]
			}
			out = append(out, compactRailEntry{
				Key:         "bot:" + id,
				BotID:       id,
				SectionName: secName,
			})
		}
	}

	type nonEmptyGroup struct {
		key         string
		sectionName string
		botIDs      []string
	}
	var lowerGroups []nonEmptyGroup
	for _, bucket := range layout.Sections {
		if len(bucket.BotIDs) == 0 {
			continue
		}
		lowerGroups = append(lowerGroups, nonEmptyGroup{
			key:         "sec:" + bucket.Section.ID,
			sectionName: bucket.Section.Name,
			botIDs:      bucket.BotIDs,
		})
	}
	if len(layout.UngroupedIDs) > 0 {
		lowerGroups = append(lowerGroups, nonEmptyGroup{
			key:    "ungrouped",
			botIDs: layout.UngroupedIDs,
		})
	}

	if len(layout.PinnedIDs) > 0 && len(lowerGroups) > 0 {
		out = append(out, compactRailEntry{
			Key:          "div:pinned",
			IsDivider:    true,
			DividerWidth: 36,
		})
	}

	for idx, grp := range lowerGroups {
		if idx > 0 {
			out = append(out, compactRailEntry{
				Key:          "div:" + grp.key,
				IsDivider:    true,
				DividerWidth: 30,
			})
		}
		for _, id := range grp.botIDs {
			out = append(out, compactRailEntry{
				Key:         "bot:" + id,
				BotID:       id,
				SectionName: grp.sectionName,
			})
		}
	}
	return out
}

type sidebarDropZoneKind uint8

const (
	dropZoneNone sidebarDropZoneKind = iota
	dropZoneEmptyPin
	dropZonePinned
	dropZoneSection
	dropZoneUngrouped
)

type sidebarDropTarget struct {
	Kind        sidebarDropZoneKind
	SectionID   string // for dropZoneSection
	TargetIndex int    // insertion index inside target zone
	AnchorBotID string // bot whose edge displays insertion hairline (if any)
	InsertAfter bool   // true = right/bottom edge of AnchorBotID, false = left/top edge
}

type sidebarDragState struct {
	Active    bool
	BotID     string
	BotName   string
	BotIcon   string
	BotColor  string
	WasPinned bool
	PointerX  float32
	PointerY  float32
	Target    sidebarDropTarget
}

type sidebarDragTracker struct {
	mu           sync.Mutex
	sidebarEl    ui.Element
	scrollEl     ui.Element
	scrollState  *ui.ScrollState
	emptyPinEl   ui.Element
	ungroupedEl  ui.Element
	pinnedEls    map[string]ui.Element // botID -> tile element
	rowEls       map[string]ui.Element // botID -> list row element
	sectionHdrEl map[string]ui.Element // sectionID -> header element
	sectionBoxEl map[string]ui.Element // sectionID -> section container element

	cancelGen        uint64
	hoverSecID       string
	hoverCancel      func()
	autoScrollDir    float32
	autoScrollCancel func()

	// SuppressClickBotID prevents the mouseup click from selecting a bot when a drag just completed.
	SuppressClickBotID string
	SuppressClickUntil time.Time

	State *ui.Signal[sidebarDragState]
}

func newSidebarDragTracker() *sidebarDragTracker {
	return &sidebarDragTracker{
		pinnedEls:    make(map[string]ui.Element),
		rowEls:       make(map[string]ui.Element),
		sectionHdrEl: make(map[string]ui.Element),
		sectionBoxEl: make(map[string]ui.Element),
		State:        ui.NewSignal(sidebarDragState{}),
	}
}

func (d *sidebarDragTracker) setSidebarEl(el ui.Element) {
	d.mu.Lock()
	d.sidebarEl = el
	d.mu.Unlock()
}

func (d *sidebarDragTracker) setScrollContainer(el ui.Element, st *ui.ScrollState) {
	d.mu.Lock()
	d.scrollEl = el
	d.scrollState = st
	d.mu.Unlock()
}

func (d *sidebarDragTracker) currentCancelGen() uint64 {
	d.mu.Lock()
	g := d.cancelGen
	d.mu.Unlock()
	return g
}

func (d *sidebarDragTracker) stopAutoScroll() {
	d.mu.Lock()
	cancel := d.autoScrollCancel
	d.autoScrollCancel = nil
	d.autoScrollDir = 0
	d.mu.Unlock()
	if cancel != nil {
		cancel()
	}
}

func (d *sidebarDragTracker) updateAutoScroll(ctx *ui.Context, py float32) {
	d.mu.Lock()
	el := d.scrollEl
	st := d.scrollState
	d.mu.Unlock()
	if !el.Valid() || st == nil || ctx == nil {
		d.stopAutoScroll()
		return
	}
	r := el.Bounds()
	if r.H <= 0 {
		d.stopAutoScroll()
		return
	}
	var step float32
	if py < r.Y+sidebarDragAutoScrollZonePx && py >= r.Y-24 {
		ratio := (r.Y + sidebarDragAutoScrollZonePx - py) / sidebarDragAutoScrollZonePx
		if ratio < 0.25 {
			ratio = 0.25
		}
		if ratio > 1 {
			ratio = 1
		}
		step = -ratio * sidebarDragAutoScrollMaxPx
	} else if py > r.Y+r.H-sidebarDragAutoScrollZonePx && py <= r.Y+r.H+24 {
		ratio := (py - (r.Y + r.H - sidebarDragAutoScrollZonePx)) / sidebarDragAutoScrollZonePx
		if ratio < 0.25 {
			ratio = 0.25
		}
		if ratio > 1 {
			ratio = 1
		}
		step = ratio * sidebarDragAutoScrollMaxPx
	}
	if step == 0 {
		d.stopAutoScroll()
		return
	}

	d.mu.Lock()
	d.autoScrollDir = step
	needStart := d.autoScrollCancel == nil
	d.mu.Unlock()
	if !needStart {
		return
	}

	var schedule func()
	schedule = func() {
		cancel := ctx.After(sidebarDragAutoScrollTick, func() {
			if !d.State.Peek().Active {
				d.stopAutoScroll()
				return
			}
			d.mu.Lock()
			dir := d.autoScrollDir
			scrollSt := d.scrollState
			d.autoScrollCancel = nil
			d.mu.Unlock()
			if dir == 0 || scrollSt == nil {
				return
			}
			curY := scrollSt.Y()
			maxY := scrollSt.MaxY()
			nextY := curY + dir
			if nextY < 0 {
				nextY = 0
			}
			if nextY > maxY {
				nextY = maxY
			}
			if nextY != curY {
				scrollSt.ScrollTo(0, nextY)
			}
			d.mu.Lock()
			stillRunning := d.autoScrollDir != 0 && d.State.Peek().Active
			d.mu.Unlock()
			if stillRunning {
				schedule()
			}
		})
		d.mu.Lock()
		if d.autoScrollDir != 0 && d.State.Peek().Active {
			d.autoScrollCancel = cancel
		} else if cancel != nil {
			cancel()
		}
		d.mu.Unlock()
	}
	schedule()
}

func (d *sidebarDragTracker) setEmptyPinEl(el ui.Element) {
	d.mu.Lock()
	d.emptyPinEl = el
	d.mu.Unlock()
}

func (d *sidebarDragTracker) setUngroupedEl(el ui.Element) {
	d.mu.Lock()
	d.ungroupedEl = el
	d.mu.Unlock()
}

func (d *sidebarDragTracker) registerPinnedEl(botID string, el ui.Element) {
	d.mu.Lock()
	d.pinnedEls[botID] = el
	d.mu.Unlock()
}

func (d *sidebarDragTracker) unregisterPinnedEl(botID string) {
	d.mu.Lock()
	delete(d.pinnedEls, botID)
	d.mu.Unlock()
}

func (d *sidebarDragTracker) registerRowEl(botID string, el ui.Element) {
	d.mu.Lock()
	d.rowEls[botID] = el
	d.mu.Unlock()
}

func (d *sidebarDragTracker) unregisterRowEl(botID string) {
	d.mu.Lock()
	delete(d.rowEls, botID)
	d.mu.Unlock()
}

func (d *sidebarDragTracker) registerSectionHeaderEl(secID string, el ui.Element) {
	d.mu.Lock()
	d.sectionHdrEl[secID] = el
	d.mu.Unlock()
}

func (d *sidebarDragTracker) unregisterSectionHeaderEl(secID string) {
	d.mu.Lock()
	delete(d.sectionHdrEl, secID)
	d.mu.Unlock()
}

func (d *sidebarDragTracker) registerSectionBoxEl(secID string, el ui.Element) {
	d.mu.Lock()
	d.sectionBoxEl[secID] = el
	d.mu.Unlock()
}

func (d *sidebarDragTracker) unregisterSectionBoxEl(secID string) {
	d.mu.Lock()
	delete(d.sectionBoxEl, secID)
	d.mu.Unlock()
}

func (d *sidebarDragTracker) cancelHoverExpand() {
	d.mu.Lock()
	cancel := d.hoverCancel
	d.hoverCancel = nil
	d.hoverSecID = ""
	d.mu.Unlock()
	if cancel != nil {
		cancel()
	}
}

func (d *sidebarDragTracker) cancelDrag() {
	d.mu.Lock()
	d.cancelGen++
	d.mu.Unlock()
	d.stopAutoScroll()
	d.cancelHoverExpand()
	if d.State.Peek().Active {
		d.State.Set(sidebarDragState{})
	}
}

func (d *sidebarDragTracker) markJustDragged(botID string) {
	d.mu.Lock()
	d.SuppressClickBotID = botID
	d.SuppressClickUntil = time.Now().Add(250 * time.Millisecond)
	d.mu.Unlock()
}

func (d *sidebarDragTracker) consumeSuppressedClick(botID string) bool {
	d.mu.Lock()
	defer d.mu.Unlock()
	if d.SuppressClickBotID == botID && time.Now().Before(d.SuppressClickUntil) {
		d.SuppressClickBotID = ""
		return true
	}
	return false
}

func pointInRect(x, y float32, r ui.Rect) bool {
	return r.W > 0 && r.H > 0 && x >= r.X && x <= r.X+r.W && y >= r.Y && y <= r.Y+r.H
}

func (d *sidebarDragTracker) scheduleCollapsedSectionHover(ctx *ui.Context, sh *ShellUI, secID string) {
	if secID == "" || !sh.App.IsSectionCollapsed(secID) {
		d.cancelHoverExpand()
		return
	}
	d.mu.Lock()
	if d.hoverSecID == secID {
		d.mu.Unlock()
		return
	}
	prevCancel := d.hoverCancel
	d.hoverSecID = secID
	d.hoverCancel = nil
	d.mu.Unlock()
	if prevCancel != nil {
		prevCancel()
	}
	if ctx == nil {
		return
	}
	cancel := ctx.After(sectionHoverExpandDelay, func() {
		if !d.State.Peek().Active {
			return
		}
		_ = sh.App.SetSectionCollapsed(secID, false)
	})
	d.mu.Lock()
	if d.hoverSecID == secID {
		d.hoverCancel = cancel
	} else if cancel != nil {
		cancel()
	}
	d.mu.Unlock()
}

// hitTest computes the drop target for window coordinates (px, py) given current sidebar layout.
func (d *sidebarDragTracker) hitTest(ctx *ui.Context, sh *ShellUI, px, py float32, draggedID string, compact bool) sidebarDropTarget {
	d.mu.Lock()
	sbEl := d.sidebarEl
	emptyEl := d.emptyPinEl
	ungroupEl := d.ungroupedEl
	pinnedCopy := make(map[string]ui.Element, len(d.pinnedEls))
	for k, v := range d.pinnedEls {
		pinnedCopy[k] = v
	}
	rowCopy := make(map[string]ui.Element, len(d.rowEls))
	for k, v := range d.rowEls {
		rowCopy[k] = v
	}
	hdrCopy := make(map[string]ui.Element, len(d.sectionHdrEl))
	for k, v := range d.sectionHdrEl {
		hdrCopy[k] = v
	}
	boxCopy := make(map[string]ui.Element, len(d.sectionBoxEl))
	for k, v := range d.sectionBoxEl {
		boxCopy[k] = v
	}
	d.mu.Unlock()

	// Outside sidebar bounds -> cancel/no drop target.
	if sbEl.Valid() {
		if sbRect := sbEl.Bounds(); sbRect.W > 0 && !pointInRect(px, py, sbRect) {
			d.cancelHoverExpand()
			return sidebarDropTarget{Kind: dropZoneNone}
		}
	}

	bots := sh.App.Bots.Peek()
	sections := sh.App.BotSections.Peek()
	layout := buildSidebarLayout(bots, sections, "")

	// 1. Empty Pin Dropzone (when 0 pinned bots exist)
	if len(layout.PinnedIDs) == 0 && emptyEl.Valid() {
		if r := emptyEl.Bounds(); pointInRect(px, py, r) {
			d.cancelHoverExpand()
			return sidebarDropTarget{Kind: dropZoneEmptyPin, TargetIndex: 0}
		}
	}

	// 2. Pinned zone hit-testing (grid tiles in expanded mode, or top rows in compact rail)
	if len(layout.PinnedIDs) > 0 {
		var minY, maxY float32
		hasPinnedRect := false
		tiles := make([]pinnedTileHitBox, 0, len(layout.PinnedIDs))
		for i, id := range layout.PinnedIDs {
			el := pinnedCopy[id]
			if compact {
				el = rowCopy[id]
			}
			if !el.Valid() {
				continue
			}
			r := el.Bounds()
			if r.W <= 0 || r.H <= 0 {
				continue
			}
			tiles = append(tiles, pinnedTileHitBox{
				Index: i,
				BotID: id,
				Rect:  r,
			})
			if !hasPinnedRect {
				minY, maxY = r.Y, r.Y+r.H
				hasPinnedRect = true
			} else {
				if r.Y < minY {
					minY = r.Y
				}
				if r.Y+r.H > maxY {
					maxY = r.Y + r.H
				}
			}
		}
		if hasPinnedRect && py >= minY-6 && py <= maxY+6 {
			d.cancelHoverExpand()
			bestIdx := len(layout.PinnedIDs)
			bestAnchor := ""
			bestAfter := false
			if compact {
				bestDist := float32(math.MaxFloat32)
				for _, t := range tiles {
					cy := t.Rect.Y + t.Rect.H/2
					dist := float32(math.Abs(float64(py - cy)))
					if dist < bestDist {
						bestDist = dist
						bestAnchor = t.BotID
						bestAfter = py >= cy
						if bestAfter {
							bestIdx = t.Index + 1
						} else {
							bestIdx = t.Index
						}
					}
				}
			} else if anchor, after, rawIdx, ok := hitTestPinnedGridTiles(px, py, tiles); ok {
				bestAnchor = anchor
				bestAfter = after
				bestIdx = rawIdx
			}
			// Adjust index if dragging within pinned zone from an earlier slot
			adjIdx := adjustIndexForSameZone(layout.PinnedIDs, draggedID, bestIdx)
			return sidebarDropTarget{
				Kind:        dropZonePinned,
				TargetIndex: adjIdx,
				AnchorBotID: bestAnchor,
				InsertAfter: bestAfter,
			}
		}
	}

	// 3. Custom Section hit-testing (expanded mode headers & containers; compact mode rows)
	for _, bucket := range layout.Sections {
		secID := bucket.Section.ID
		if !compact {
			if hdr, ok := hdrCopy[secID]; ok && hdr.Valid() {
				if pointInRect(px, py, hdr.Bounds()) {
					d.scheduleCollapsedSectionHover(ctx, sh, secID)
					return sidebarDropTarget{
						Kind:        dropZoneSection,
						SectionID:   secID,
						TargetIndex: 0,
					}
				}
			}
			if box, ok := boxCopy[secID]; ok && box.Valid() {
				if pointInRect(px, py, box.Bounds()) {
					d.cancelHoverExpand()
					idx, anchor, after := hitTestVerticalRows(bucket.BotIDs, rowCopy, py)
					return sidebarDropTarget{
						Kind:        dropZoneSection,
						SectionID:   secID,
						TargetIndex: adjustIndexForSameZone(bucket.BotIDs, draggedID, idx),
						AnchorBotID: anchor,
						InsertAfter: after,
					}
				}
			}
		} else {
			for i, id := range bucket.BotIDs {
				if el, ok := rowCopy[id]; ok && el.Valid() {
					r := el.Bounds()
					if py >= r.Y-4 && py <= r.Y+r.H+4 {
						d.cancelHoverExpand()
						after := py >= r.Y+r.H/2
						idx := i
						if after {
							idx = i + 1
						}
						return sidebarDropTarget{
							Kind:        dropZoneSection,
							SectionID:   secID,
							TargetIndex: adjustIndexForSameZone(bucket.BotIDs, draggedID, idx),
							AnchorBotID: id,
							InsertAfter: after,
						}
					}
				}
			}
		}
	}

	d.cancelHoverExpand()

	// 4. Ungrouped zone hit-testing
	if !compact && ungroupEl.Valid() {
		r := ungroupEl.Bounds()
		if pointInRect(px, py, r) || py >= r.Y {
			idx, anchor, after := hitTestVerticalRows(layout.UngroupedIDs, rowCopy, py)
			return sidebarDropTarget{
				Kind:        dropZoneUngrouped,
				TargetIndex: adjustIndexForSameZone(layout.UngroupedIDs, draggedID, idx),
				AnchorBotID: anchor,
				InsertAfter: after,
			}
		}
	}
	for i, id := range layout.UngroupedIDs {
		if el, ok := rowCopy[id]; ok && el.Valid() {
			r := el.Bounds()
			if py >= r.Y-4 && py <= r.Y+r.H+4 {
				after := py >= r.Y+r.H/2
				idx := i
				if after {
					idx = i + 1
				}
				return sidebarDropTarget{
					Kind:        dropZoneUngrouped,
					TargetIndex: adjustIndexForSameZone(layout.UngroupedIDs, draggedID, idx),
					AnchorBotID: id,
					InsertAfter: after,
				}
			}
		}
	}

	// Fallback inside sidebar below all items -> append to ungrouped
	if len(layout.UngroupedIDs) > 0 || len(layout.Sections) == 0 {
		return sidebarDropTarget{
			Kind:        dropZoneUngrouped,
			TargetIndex: len(layout.UngroupedIDs),
		}
	}
	return sidebarDropTarget{Kind: dropZoneUngrouped, TargetIndex: 0}
}

type pinnedTileHitBox struct {
	Index int
	BotID string
	Rect  ui.Rect
}

type pinnedGridHitRow struct {
	top     float32
	bottom  float32
	centerY float32
	tiles   []pinnedTileHitBox
}

// hitTestPinnedGridTiles resolves a drop slot in the non-compact centered pinned grid
// by locking the target horizontal row strictly from py first (preferring a row band
// [top-gap/2, bottom+gap/2], falling back to nearest |py - rowCenterY|), and then
// choosing the nearest tile horizontally within that row only. This guarantees that
// dragging over the left/right whitespace of a centered partial trailing row never
// jumps back to an adjacent row's corner tiles.
func hitTestPinnedGridTiles(px, py float32, tiles []pinnedTileHitBox) (anchorID string, insertAfter bool, rawIdx int, ok bool) {
	if len(tiles) == 0 {
		return "", false, 0, false
	}
	rows := make([]pinnedGridHitRow, 0, 4)
	for _, t := range tiles {
		if t.Rect.W <= 0 || t.Rect.H <= 0 {
			continue
		}
		placed := false
		for i := range rows {
			if float32(math.Abs(float64(t.Rect.Y-rows[i].top))) <= t.Rect.H/2 {
				rows[i].tiles = append(rows[i].tiles, t)
				if t.Rect.Y < rows[i].top {
					rows[i].top = t.Rect.Y
				}
				if b := t.Rect.Y + t.Rect.H; b > rows[i].bottom {
					rows[i].bottom = b
				}
				rows[i].centerY = (rows[i].top + rows[i].bottom) / 2
				placed = true
				break
			}
		}
		if !placed {
			top := t.Rect.Y
			bottom := t.Rect.Y + t.Rect.H
			rows = append(rows, pinnedGridHitRow{
				top:     top,
				bottom:  bottom,
				centerY: (top + bottom) / 2,
				tiles:   []pinnedTileHitBox{t},
			})
		}
	}
	if len(rows) == 0 {
		return "", false, 0, false
	}

	halfGap := pinnedGridGapPx / 2
	targetRowIdx := -1
	bestBandDist := float32(math.MaxFloat32)
	for i, row := range rows {
		if py >= row.top-halfGap && py <= row.bottom+halfGap {
			d := float32(math.Abs(float64(py - row.centerY)))
			if targetRowIdx == -1 || d < bestBandDist {
				targetRowIdx = i
				bestBandDist = d
			}
		}
	}
	if targetRowIdx == -1 {
		bestRowDist := float32(math.MaxFloat32)
		for i, row := range rows {
			d := float32(math.Abs(float64(py - row.centerY)))
			if d < bestRowDist {
				bestRowDist = d
				targetRowIdx = i
			}
		}
	}

	bestDistX := float32(math.MaxFloat32)
	for _, t := range rows[targetRowIdx].tiles {
		cx := t.Rect.X + t.Rect.W/2
		distX := float32(math.Abs(float64(px - cx)))
		if distX < bestDistX {
			bestDistX = distX
			anchorID = t.BotID
			insertAfter = px >= cx
			if insertAfter {
				rawIdx = t.Index + 1
			} else {
				rawIdx = t.Index
			}
			ok = true
		}
	}
	return anchorID, insertAfter, rawIdx, ok
}

func hitTestVerticalRows(botIDs []string, rowEls map[string]ui.Element, py float32) (idx int, anchorID string, insertAfter bool) {
	if len(botIDs) == 0 {
		return 0, "", false
	}
	for i, id := range botIDs {
		el, ok := rowEls[id]
		if !ok || !el.Valid() {
			continue
		}
		r := el.Bounds()
		if r.H <= 0 {
			continue
		}
		midY := r.Y + r.H/2
		if py < midY {
			return i, id, false
		}
		anchorID = id
		insertAfter = true
		idx = i + 1
	}
	return idx, anchorID, insertAfter
}

func adjustIndexForSameZone(zoneIDs []string, draggedID string, rawIdx int) int {
	curIdx := -1
	for i, id := range zoneIDs {
		if id == draggedID {
			curIdx = i
			break
		}
	}
	if curIdx >= 0 && curIdx < rawIdx {
		rawIdx--
	}
	if rawIdx < 0 {
		rawIdx = 0
	}
	return rawIdx
}

func isSamePositionDrop(zoneIDs []string, botID string, targetIdx int) bool {
	if len(zoneIDs) == 0 {
		return false
	}
	curIdx := -1
	for i, id := range zoneIDs {
		if id == botID {
			curIdx = i
			break
		}
	}
	if curIdx < 0 {
		return false
	}
	clamped := targetIdx
	if clamped < 0 {
		clamped = 0
	}
	if clamped >= len(zoneIDs) {
		clamped = len(zoneIDs) - 1
	}
	return clamped == curIdx
}

// resolveSidebarDropRequest translates a drop target into an atomic OrganizeBotRequest.
// Returns (_, false) if the drop is a no-op (dropping back into the exact same zone & position)
// or canceled so zero redundant HTTP organize calls or SSE broadcasts are emitted.
func resolveSidebarDropRequest(dragged protocol.BotDTO, target sidebarDropTarget, layout sidebarLayoutData) (protocol.OrganizeBotRequest, bool) {
	idx := target.TargetIndex
	if idx < 0 {
		idx = 0
	}
	switch target.Kind {
	case dropZoneEmptyPin, dropZonePinned:
		if dragged.IsPinned && isSamePositionDrop(layout.PinnedIDs, dragged.ID, idx) {
			return protocol.OrganizeBotRequest{}, false
		}
		pinTrue := true
		// Pinning strictly preserves SectionID (do not pass SectionID / ClearSection).
		return protocol.OrganizeBotRequest{
			IsPinned:    &pinTrue,
			TargetIndex: &idx,
		}, true
	case dropZoneSection:
		if target.SectionID == "" {
			return protocol.OrganizeBotRequest{}, false
		}
		if !dragged.IsPinned && dragged.SectionID != nil && *dragged.SectionID == target.SectionID {
			for _, bucket := range layout.Sections {
				if bucket.Section.ID == target.SectionID {
					if isSamePositionDrop(bucket.BotIDs, dragged.ID, idx) {
						return protocol.OrganizeBotRequest{}, false
					}
					break
				}
			}
		}
		pinFalse := false
		secID := target.SectionID
		return protocol.OrganizeBotRequest{
			IsPinned:    &pinFalse,
			SectionID:   &secID,
			TargetIndex: &idx,
		}, true
	case dropZoneUngrouped:
		if !dragged.IsPinned && dragged.SectionID == nil && isSamePositionDrop(layout.UngroupedIDs, dragged.ID, idx) {
			return protocol.OrganizeBotRequest{}, false
		}
		pinFalse := false
		clearSec := true
		return protocol.OrganizeBotRequest{
			IsPinned:     &pinFalse,
			ClearSection: &clearSec,
			TargetIndex:  &idx,
		}, true
	default:
		return protocol.OrganizeBotRequest{}, false
	}
}

func attachSidebarDragPointer(
	el ui.Element,
	sh *ShellUI,
	dnd *sidebarDragTracker,
	botID string,
	getMeta func() sidebarBotRowMeta,
	compactMemo *ui.Memo[bool],
	gaze *botAvatarGazeHandle,
) {
	ctx := ui.Current()
	var pressed bool
	var dragging bool
	var startGen uint64
	var startX, startY float32

	ui.OnCleanup(func() {
		if dragging {
			dragging = false
			if ctx != nil {
				ctx.Post(func() { dnd.cancelDrag() })
			} else {
				dnd.cancelDrag()
			}
		}
	})

	el.OnPointer(func(ev ui.PointerEvent) {
		// Disable drag while search filter is active or offline (and cleanly cancel any in-progress drag).
		if strings.TrimSpace(sh.App.BotSearchQuery.Peek()) != "" || sh.App.OfflineMode.Peek() {
			if pressed || dragging {
				pressed = false
				dragging = false
				dnd.cancelDrag()
			}
			return
		}
		switch ev.Kind {
		case ui.PointerPress:
			if ev.Button != 0 {
				return
			}
			pressed = true
			dragging = false
			startGen = dnd.currentCancelGen()
			startX = ev.Window.X
			startY = ev.Window.Y
		case ui.PointerMove:
			if !pressed {
				return
			}
			// P1-1: If drag was canceled (e.g. via Escape), permanently invalidate this gesture until next Press.
			if dnd.currentCancelGen() != startGen {
				pressed = false
				dragging = false
				return
			}
			dx := ev.Window.X - startX
			dy := ev.Window.Y - startY
			if !dragging {
				if dx*dx+dy*dy < sidebarDragDeadzonePx*sidebarDragDeadzonePx {
					return
				}
				dragging = true
				if gaze != nil {
					gaze.Reset()
				}
			}
			meta := getMeta()
			target := dnd.hitTest(ctx, sh, ev.Window.X, ev.Window.Y, botID, compactMemo.Peek())
			dnd.State.Set(sidebarDragState{
				Active:    true,
				BotID:     botID,
				BotName:   meta.Name,
				BotIcon:   meta.AvatarIcon,
				BotColor:  meta.AvatarColor,
				WasPinned: meta.IsPinned,
				PointerX:  ev.Window.X,
				PointerY:  ev.Window.Y,
				Target:    target,
			})
			dnd.updateAutoScroll(ctx, ev.Window.Y)
		case ui.PointerRelease:
			wasPressed := pressed
			wasDragging := dragging
			pressed = false
			dragging = false
			if !wasPressed || !wasDragging || dnd.currentCancelGen() != startGen {
				return
			}
			st := dnd.State.Peek()
			dnd.cancelDrag()
			dnd.markJustDragged(botID)
			if !st.Active || st.BotID != botID {
				return
			}
			bot := sh.App.BotByID(botID)
			if bot == nil {
				return
			}
			layout := buildSidebarLayout(sh.App.Bots.Peek(), sh.App.BotSections.Peek(), "")
			req, ok := resolveSidebarDropRequest(*bot, st.Target, layout)
			if !ok {
				return
			}
			_, _ = sh.App.EnqueueOrganizeBot(context.Background(), botID, req, nil)
		case ui.PointerCancel:
			pressed = false
			if dragging {
				dragging = false
				dnd.cancelDrag()
			}
		}
	})
}

// renderSidebarDragGhost renders the subtle floating preview following the pointer while dragging.
// Strictly NO black badges or opaque dark pills (V4.5 anti-noise rule).
func renderSidebarDragGhost(dnd *sidebarDragTracker) {
	ctx := ui.Current()
	ui.Show(func() bool { return dnd.State.Get().Active }, func() {
		ui.Box().Style(
			s.Position(s.Absolute),
			s.ZIndex(60),
			s.Opacity(0.92),
			s.Dynamic(func() s.Attr {
				if ctx != nil && ctx.Preferences().ReduceMotion {
					return s.Scale(1.0)
				}
				return s.Scale(0.97)
			}),
			s.Radius(12),
			s.Padding(6, 12, 6, 8),
			s.Background(elevatedSurfaceColor()),
			s.BorderWidth(1),
			s.BorderColor(elevatedBorderColor()),
			s.Shadow(s.BoxShadow{
				Y:     8,
				Blur:  22,
				Color: s.LightDark(s.RGBA(0, 0, 0, 0.12), s.RGBA(0, 0, 0, 0.42)),
			}),
			s.Dynamic(func() s.Attr {
				st := dnd.State.Get()
				left := st.PointerX + 10
				top := st.PointerY - 18
				if left < 6 {
					left = 6
				}
				if top < 6 {
					top = 6
				}
				return s.Of(s.Left(left), s.Top(top))
			}),
		).PassThrough(true).Children(func() {
			ui.Row().Style(s.Align(s.Center), s.Gap(8)).Children(func() {
				renderBotAvatarView(BotAvatarProps{
					Scene:         AvatarSceneDragGhost,
					ReactiveIcon:  func() string { return dnd.State.Get().BotIcon },
					ReactiveColor: func() string { return dnd.State.Get().BotColor },
					BoxSize:       24,
					IconSize:      24,
				})
				ui.Text(func() string { return dnd.State.Get().BotName }).Style(
					s.FontSize(12.5),
					s.FontWeight(s.Medium),
					s.TextColor(s.Palette.Text),
					s.SingleLine(true),
					s.MaxWidth(150),
				)
			})
		})
	})
}

// renderHorizontalDropLine draws the V4.5 2px horizontal blue insertion hairline with a 5px left dot.
func renderHorizontalDropLine(topEdge bool) {
	edgeAttr := s.Bottom(-1)
	if topEdge {
		edgeAttr = s.Top(-1)
	}
	ui.Row().Style(
		s.Position(s.Absolute),
		edgeAttr,
		s.Left(12),
		s.Right(12),
		s.Height(5),
		s.Align(s.Center),
		s.ZIndex(30),
	).PassThrough(true).Children(func() {
		ui.Box().Style(
			s.Size(5),
			s.Radius(999),
			s.Background(dragAccentBlueColor()),
			s.NoShrink(true),
		)
		ui.Box().Style(
			s.Grow(1),
			s.Height(2),
			s.Radius(99),
			s.Background(dragAccentBlueColor()),
		)
	})
}

// renderVerticalDropLine draws the V4.5 2px vertical rounded blue insertion hairline on a pinned grid tile edge.
func renderVerticalDropLine(rightEdge bool) {
	edgeAttr := s.Left(-3)
	if rightEdge {
		edgeAttr = s.Right(-3)
	}
	ui.Box().Style(
		s.Position(s.Absolute),
		edgeAttr,
		s.Top(4),
		s.Bottom(4),
		s.Width(2),
		s.Radius(99),
		s.Background(dragAccentBlueColor()),
		s.ZIndex(30),
	).PassThrough(true)
}
