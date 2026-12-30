package main

import (
	"fmt"
	"math"
	"strings"
	"unicode/utf8"

	s "github.com/egoist/mygo/style"
	"github.com/egoist/mygo/ui"
	"github.com/egoist/mygo/ui/chart"

	"github.com/eloxt/fairy/shared/protocol"
)

const (
	chartMaxXAxisLabelRunes   = 10
	chartMaxBottomTicks       = 12
	chartTooltipMaxWidth      = 260
	chartTooltipMaxTitleRunes = 28
	chartTooltipMaxLabelRunes = 20
)

func isFiniteChartValue(v float64) bool {
	return !math.IsNaN(v) && !math.IsInf(v, 0)
}

func truncateChartAxisLabel(label string, maxRunes int) string {
	if maxRunes <= 0 {
		maxRunes = chartMaxXAxisLabelRunes
	}
	if utf8.RuneCountInString(label) <= maxRunes {
		return label
	}
	r := []rune(label)
	return string(r[:maxRunes]) + "…"
}

func thinBottomTicks(ticks []chart.Tick, maxVisible int) []chart.Tick {
	if maxVisible <= 0 {
		maxVisible = chartMaxBottomTicks
	}
	if len(ticks) <= maxVisible {
		return ticks
	}
	step := (len(ticks) + maxVisible - 1) / maxVisible
	if step < 2 {
		step = 2
	}
	out := make([]chart.Tick, 0, maxVisible+1)
	for i := 0; i < len(ticks); i += step {
		out = append(out, ticks[i])
	}
	last := ticks[len(ticks)-1]
	if out[len(out)-1].At != last.At {
		out = append(out, last)
	}
	return out
}

func chartHasValidData(spec *protocol.UIChartSpec) bool {
	if spec == nil || len(spec.Labels) == 0 || len(spec.Series) == 0 {
		return false
	}
	if spec.ChartType == protocol.UIChartTypePie {
		ser := spec.Series[0]
		n := len(spec.Labels)
		if len(ser.Values) < n {
			n = len(ser.Values)
		}
		total := 0.0
		for i := 0; i < n; i++ {
			v := ser.Values[i]
			if isFiniteChartValue(v) && v > 0 {
				total += v
			}
		}
		return total > 0
	}
	n := len(spec.Labels)
	for _, ser := range spec.Series {
		lim := len(ser.Values)
		if lim > n {
			lim = n
		}
		for i := 0; i < lim; i++ {
			if isFiniteChartValue(ser.Values[i]) {
				return true
			}
		}
	}
	return false
}

func renderChartEmptyState(sh *ShellUI) {
	ui.Box().
		Label(trFn(sh, "chart.empty_a11y")).
		Style(
			s.Width(s.Fill),
			s.Height(140),
			s.Radius(10),
			s.Background(canvasSurfaceColor()),
			s.BorderWidth(1),
			s.BorderColor(insetGroupBorderColor()),
			s.Align(s.Center),
			s.Justify(s.Center),
			s.Padding(16),
		).
		Children(func() {
			ui.Text(trFn(sh, "chart.empty_text")).Style(
				s.FontSize(12.5),
				s.TextColor(s.Palette.TextMuted),
			)
		})
}

type chartSemanticPaletteEntry struct {
	Tone     string
	Color    s.Color
	AreaFill s.Color
}

var chartSemanticPalette = []chartSemanticPaletteEntry{
	{
		Tone:     "emerald",
		Color:    s.LightDark(s.Hex("#169A56"), s.Hex("#34D399")),
		AreaFill: s.LightDark(s.RGBA(22, 154, 86, 0.11), s.RGBA(52, 211, 153, 0.12)),
	},
	{
		Tone:     "cobalt",
		Color:    s.LightDark(s.Hex("#2563EB"), s.Hex("#60A5FA")),
		AreaFill: s.LightDark(s.RGBA(37, 99, 235, 0.11), s.RGBA(96, 165, 250, 0.12)),
	},
	{
		Tone:     "amber",
		Color:    s.LightDark(s.Hex("#D97706"), s.Hex("#FBBF24")),
		AreaFill: s.LightDark(s.RGBA(217, 119, 6, 0.11), s.RGBA(251, 191, 36, 0.12)),
	},
	{
		Tone:     "violet",
		Color:    s.LightDark(s.Hex("#7C3AED"), s.Hex("#A78BFA")),
		AreaFill: s.LightDark(s.RGBA(124, 58, 237, 0.11), s.RGBA(167, 139, 250, 0.12)),
	},
	{
		Tone:     "cyan",
		Color:    s.LightDark(s.Hex("#0891B2"), s.Hex("#22D3EE")),
		AreaFill: s.LightDark(s.RGBA(8, 145, 178, 0.11), s.RGBA(34, 211, 238, 0.12)),
	},
	{
		Tone:     "rose",
		Color:    s.LightDark(s.Hex("#E11D48"), s.Hex("#FB7185")),
		AreaFill: s.LightDark(s.RGBA(225, 29, 72, 0.11), s.RGBA(251, 113, 133, 0.12)),
	},
}

func chartToneColor(tone string, idx int) s.Color {
	norm := strings.ToLower(strings.TrimSpace(tone))
	for _, entry := range chartSemanticPalette {
		if entry.Tone == norm {
			return entry.Color
		}
	}
	return chartSemanticPalette[idx%len(chartSemanticPalette)].Color
}

func chartToneAreaFill(tone string, idx int) s.Color {
	norm := strings.ToLower(strings.TrimSpace(tone))
	for _, entry := range chartSemanticPalette {
		if entry.Tone == norm {
			return entry.AreaFill
		}
	}
	return chartSemanticPalette[idx%len(chartSemanticPalette)].AreaFill
}

func chartGridlineColor() s.Color {
	return s.LightDark(s.RGBA(0, 0, 0, 0.06), s.RGBA(255, 255, 255, 0.08))
}

func formatChartNumber(v float64) string {
	if math.IsNaN(v) || math.IsInf(v, 0) {
		return "0"
	}
	if math.Abs(v-math.Round(v)) < 1e-6 {
		return fmt.Sprintf("%.0f", math.Round(v))
	}
	if math.Abs(v) >= 100 {
		return fmt.Sprintf("%.1f", v)
	}
	return strings.TrimRight(strings.TrimRight(fmt.Sprintf("%.2f", v), "0"), ".")
}

func formatChartValueWithUnit(v float64, unit string) string {
	num := formatChartNumber(v)
	u := strings.TrimSpace(unit)
	if u == "" {
		return num
	}
	if u == "%" {
		return num + "%"
	}
	return num + " " + u
}

// renderUIBlockCard renders a server-validated native UIBlockDTO (chart or widget) with zero WebView.
func renderUIBlockCard(sh *ShellUI, bot protocol.BotDTO, msgID string, block protocol.UIBlockDTO, bindings chatViewBindings) {
	switch block.Type {
	case protocol.UIBlockTypeChart:
		if block.Chart != nil {
			renderUIChartBlock(sh, block)
		}
	case protocol.UIBlockTypeWidget:
		if block.Widget != nil {
			renderUIWidgetBlock(sh, bot, msgID, block, bindings)
		}
	}
}

func renderUIChartBlock(sh *ShellUI, block protocol.UIBlockDTO) {
	spec := block.Chart
	if spec == nil {
		return
	}

	rawTitle := strings.TrimSpace(spec.Title)
	if rawTitle == "" {
		rawTitle = strings.TrimSpace(block.Title)
	}
	unit := strings.TrimSpace(spec.Unit)
	subtitle := strings.TrimSpace(spec.Subtitle)
	hasMeta := unit != "" || subtitle != ""

	ui.Column().
		Label(trFn(sh, "chart.card_a11y")).
		Style(
			s.Width(s.Fill),
			s.MaxWidth(560),
			s.Radius(14),
			s.Background(insetGroupBgColor()),
			s.BorderWidth(1),
			s.BorderColor(insetGroupBorderColor()),
			s.Padding(16, 18),
			s.Gap(10),
		).
		Children(func() {
			// Top header
			ui.Column().Style(s.Width(s.Fill), s.Gap(2)).Children(func() {
				ui.Text(func() string {
					if rawTitle != "" {
						return rawTitle
					}
					return trLive(sh, "chart.default_title")
				}).Style(
					s.FontSize(14),
					s.FontWeight(s.Semibold),
					s.TextColor(s.Palette.Text),
				)
				if hasMeta {
					ui.Text(func() string {
						var metaParts []string
						if unit != "" {
							metaParts = append(metaParts, trfLive(sh, "chart.unit_prefix", unit))
						}
						if subtitle != "" {
							metaParts = append(metaParts, subtitle)
						}
						return strings.Join(metaParts, " · ")
					}).Style(
						s.FontSize(12),
						s.TextColor(s.Palette.TextMuted),
						tnumAttr(),
					)
				}
			})

			if !chartHasValidData(spec) {
				renderChartEmptyState(sh)
				return
			}

			switch spec.ChartType {
			case protocol.UIChartTypeLine:
				renderLineChartBody(sh, spec)
			case protocol.UIChartTypePie:
				renderPieChartBody(sh, spec)
			default:
				renderBarChartBody(sh, spec)
			}
		})
}

func chartDataBounds(spec *protocol.UIChartSpec) (float64, float64) {
	if spec.Stacked && len(spec.Series) > 1 {
		maxPos := 0.0
		minNeg := 0.0
		for i := range spec.Labels {
			posSum := 0.0
			negSum := 0.0
			for _, ser := range spec.Series {
				if i < len(ser.Values) {
					v := ser.Values[i]
					if !isFiniteChartValue(v) {
						continue
					}
					if v >= 0 {
						posSum += v
					} else {
						negSum += v
					}
				}
			}
			if posSum > maxPos {
				maxPos = posSum
			}
			if negSum < minNeg {
				minNeg = negSum
			}
		}
		if maxPos == minNeg {
			maxPos = minNeg + 10
		}
		return minNeg, maxPos
	}

	minV := 0.0
	maxV := 0.0
	hasVal := false
	for _, ser := range spec.Series {
		for _, v := range ser.Values {
			if math.IsNaN(v) || math.IsInf(v, 0) {
				continue
			}
			if !hasVal {
				minV = math.Min(0, v)
				maxV = math.Max(0, v)
				hasVal = true
			} else {
				if v < minV {
					minV = v
				}
				if v > maxV {
					maxV = v
				}
			}
		}
	}
	if !hasVal || maxV == minV {
		maxV = minV + 10
	}
	return minV, maxV
}

func renderChartTooltipCard(sh *ShellUI, title string, rows []chartTooltipRow) {
	displayTitle := truncateChartAxisLabel(title, chartTooltipMaxTitleRunes)
	ui.Column().
		Label(trFn(sh, "chart.tooltip_a11y")).
		Style(
			s.MaxWidth(chartTooltipMaxWidth),
			s.Radius(10),
			s.Background(elevatedSurfaceColor()),
			s.BorderWidth(1),
			s.BorderColor(elevatedBorderColor()),
			floatingPillShadow(),
			s.Padding(7, 10),
			s.Gap(4),
		).
		Children(func() {
			if displayTitle != "" {
				ui.Text(displayTitle).Style(
					s.FontSize(11.5),
					s.FontWeight(s.Semibold),
					s.TextColor(s.Palette.Text),
					s.SingleLine(true),
				)
			}
			for _, row := range rows {
				r := row
				displayLabel := truncateChartAxisLabel(r.Label, chartTooltipMaxLabelRunes)
				ui.Row().Style(s.Align(s.Center), s.Justify(s.SpaceBetween), s.Gap(10)).Children(func() {
					ui.Row().Style(s.MinWidth(0), s.Align(s.Center), s.Gap(6)).Children(func() {
						ui.Box().Style(s.Size(7), s.Radius(999), s.Background(r.Color), s.NoShrink(true))
						ui.Text(displayLabel).Style(
							s.FontSize(11.5),
							s.TextColor(s.Palette.TextMuted),
							s.SingleLine(true),
						)
					})
					ui.Text(r.Value).Style(
						s.FontSize(11.5),
						s.FontWeight(s.Semibold),
						s.TextColor(s.Palette.Text),
						s.NoShrink(true),
						tnumAttr(),
					)
				})
			}
		})
}

type chartTooltipRow struct {
	Label string
	Value string
	Color s.Color
}

func renderBarChartBody(sh *ShellUI, spec *protocol.UIChartSpec) {
	nLabels := len(spec.Labels)
	if nLabels == 0 {
		return
	}
	lo, hi := chartDataBounds(spec)
	xScale := chart.NewBand(spec.Labels...).Padding(0.24, 0.12)
	yScale := chart.NewLinear(lo, hi).Nice(4)
	yTicks := yScale.Ticks(4)
	xs := make([]float32, nLabels)
	for i := 0; i < nLabels; i++ {
		xs[i] = xScale.At(i)
	}
	selIdx := ui.NewSignal(-1)

	axes := chart.Axes{
		Left:   yTicks,
		Bottom: thinBottomTicks(xScale.Ticks(), chartMaxBottomTicks),
		Gap:    6,
		Label: func(side chart.Side, t chart.Tick) {
			txt := t.Label
			if side == chart.Left {
				txt = formatChartNumber(t.Value)
			} else if side == chart.Bottom {
				txt = truncateChartAxisLabel(txt, chartMaxXAxisLabelRunes)
			}
			ui.Text(txt).Style(
				s.FontSize(11),
				s.TextColor(s.Palette.TextMuted),
				s.SingleLine(true),
				tnumAttr(),
			)
		},
	}

	ui.Box().Style(s.Width(s.Fill), s.Position(s.Relative)).Children(func() {
		chart.Plot(axes, func(area ui.Element) {
			area.Label(trFn(sh, "chart.bar_area_a11y"))
			area.Draw(func(p *ui.Painter, r ui.Rect) {
				gridCol := chartGridlineColor()
				for _, tk := range yTicks {
					yPos := chart.Y(r, tk.At)
					p.Line(r.X, yPos, r.X+r.W, yPos, 1, gridCol)
				}
			})

			seriesCount := len(spec.Series)
			if spec.Stacked && seriesCount > 1 {
				for li := 0; li < nLabels; li++ {
					band := xScale.Band(li)
					posAcc := 0.0
					negAcc := 0.0
					for si, ser := range spec.Series {
						if li >= len(ser.Values) {
							continue
						}
						v := ser.Values[li]
						if !isFiniteChartValue(v) {
							continue
						}
						col := chartToneColor(ser.SemanticTone, si)
						var ySpan chart.Span
						if v >= 0 {
							ySpan = yScale.Span(posAcc, posAcc+v)
							posAcc += v
						} else {
							ySpan = yScale.Span(negAcc+v, negAcc)
							negAcc += v
						}
						radiusAttr := s.Radius(0)
						if si == seriesCount-1 {
							radiusAttr = s.Radius(4, 4, 0, 0)
						}
						chart.Rect(band, ySpan).Style(s.Background(col), radiusAttr)
					}
				}
			} else {
				for li := 0; li < nLabels; li++ {
					band := xScale.Band(li)
					bandW := band.Hi - band.Lo
					// Keep crisp ~4px-equivalent inter-series breathing gap inside each category band
					gapFrac := float32(0)
					if seriesCount > 1 {
						gapFrac = bandW * 0.08
						if gapFrac > 0.015 {
							gapFrac = 0.015
						}
					}
					totalGap := gapFrac * float32(seriesCount-1)
					barW := (bandW - totalGap) / float32(seriesCount)
					if barW < 0.004 {
						barW = bandW / float32(seriesCount)
						gapFrac = 0
					}
					for si, ser := range spec.Series {
						if li >= len(ser.Values) {
							continue
						}
						v := ser.Values[li]
						if !isFiniteChartValue(v) {
							continue
						}
						col := chartToneColor(ser.SemanticTone, si)
						xStart := band.Lo + float32(si)*(barW+gapFrac)
						xSpan := chart.Span{Lo: xStart, Hi: xStart + barW}
						ySpan := yScale.Span(0, v)
						chart.Rect(xSpan, ySpan).Style(
							s.Background(col),
							s.Radius(4, 4, 0, 0),
						)
					}
				}
			}

			chart.Select(area, chart.Selection{
				Index: selIdx,
				Xs:    func() []float32 { return xs },
				Describe: func(i int) string {
					if i < 0 || i >= nLabels {
						return ""
					}
					var parts []string
					for _, ser := range spec.Series {
						if i < len(ser.Values) && isFiniteChartValue(ser.Values[i]) {
							parts = append(parts, fmt.Sprintf("%s %s", ser.Name, formatChartValueWithUnit(ser.Values[i], spec.Unit)))
						}
					}
					return spec.Labels[i] + ": " + strings.Join(parts, ", ")
				},
			})

			ui.Dynamic(func() {
				i := selIdx.Get()
				if i < 0 || i >= nLabels {
					return
				}
				chart.RuleX(xs[i], 1).Style(s.Background(s.Palette.Border))
			})
		}).Style(s.Width(s.Fill), s.Height(220))

		// P1-2: Absolute-positioned overlay tooltip (0px card height jitter on hover)
		ui.Dynamic(func() {
			i := selIdx.Get()
			if i < 0 || i >= nLabels {
				return
			}
			rows := make([]chartTooltipRow, 0, len(spec.Series))
			for si, ser := range spec.Series {
				if i < len(ser.Values) && isFiniteChartValue(ser.Values[i]) {
					rows = append(rows, chartTooltipRow{
						Label: ser.Name,
						Value: formatChartValueWithUnit(ser.Values[i], spec.Unit),
						Color: chartToneColor(ser.SemanticTone, si),
					})
				}
			}
			if len(rows) == 0 {
				return
			}
			ui.Box().Style(
				s.Position(s.Absolute),
				s.Top(8),
				s.Right(8),
				s.ZIndex(6),
			).PassThrough(true).Children(func() {
				renderChartTooltipCard(sh, spec.Labels[i], rows)
			})
		})
	})

	// Series legend (shown when multiple series or named series)
	if len(spec.Series) > 1 || (len(spec.Series) == 1 && strings.TrimSpace(spec.Series[0].Name) != "") {
		renderChartLegendRow(sh, spec.Series, nil, "")
	}
}

func renderLineChartBody(sh *ShellUI, spec *protocol.UIChartSpec) {
	nLabels := len(spec.Labels)
	if nLabels == 0 {
		return
	}
	lo, hi := chartDataBounds(spec)
	xScale := chart.NewBand(spec.Labels...).Padding(0.15, 0.08)
	yScale := chart.NewLinear(lo, hi).Nice(4)
	yTicks := yScale.Ticks(4)
	xs := make([]float32, nLabels)
	for i := 0; i < nLabels; i++ {
		xs[i] = xScale.At(i)
	}
	selIdx := ui.NewSignal(-1)

	seriesYs := make([][]float32, len(spec.Series))
	for si, ser := range spec.Series {
		ys := make([]float32, nLabels)
		for i := 0; i < nLabels; i++ {
			if i < len(ser.Values) && isFiniteChartValue(ser.Values[i]) {
				ys[i] = yScale.At(ser.Values[i])
			} else {
				ys[i] = float32(math.NaN())
			}
		}
		seriesYs[si] = ys
	}

	axes := chart.Axes{
		Left:   yTicks,
		Bottom: thinBottomTicks(xScale.Ticks(), chartMaxBottomTicks),
		Gap:    6,
		Label: func(side chart.Side, t chart.Tick) {
			txt := t.Label
			if side == chart.Left {
				txt = formatChartNumber(t.Value)
			} else if side == chart.Bottom {
				txt = truncateChartAxisLabel(txt, chartMaxXAxisLabelRunes)
			}
			ui.Text(txt).Style(
				s.FontSize(11),
				s.TextColor(s.Palette.TextMuted),
				s.SingleLine(true),
				tnumAttr(),
			)
		},
	}

	ui.Box().Style(s.Width(s.Fill), s.Position(s.Relative)).Children(func() {
		chart.Plot(axes, func(area ui.Element) {
			area.Label(trFn(sh, "chart.line_area_a11y"))
			area.Draw(func(p *ui.Painter, r ui.Rect) {
				gridCol := chartGridlineColor()
				for _, tk := range yTicks {
					yPos := chart.Y(r, tk.At)
					p.Line(r.X, yPos, r.X+r.W, yPos, 1, gridCol)
				}
				for si, ser := range spec.Series {
					ys := seriesYs[si]
					if len(ys) == 0 {
						continue
					}
					if spec.ShowArea {
						fillCol := chartToneAreaFill(ser.SemanticTone, si)
						p.FillPath(chart.Area(r, xs, nil, ys, chart.CurveMonotone), fillCol)
					}
					strokeCol := chartToneColor(ser.SemanticTone, si)
					p.StrokePath(chart.Line(r, xs, ys, chart.CurveMonotone), 2, strokeCol)
				}
			})

			// 3.5px-radius (7x7) crisp data points
			for si, ser := range spec.Series {
				col := chartToneColor(ser.SemanticTone, si)
				ys := seriesYs[si]
				for i := 0; i < nLabels && i < len(ys); i++ {
					if math.IsNaN(float64(ys[i])) || math.IsInf(float64(ys[i]), 0) {
						continue
					}
					chart.Point(xs[i], ys[i], 7, 7).Style(
						s.Radius(999),
						s.Background(col),
						s.BorderWidth(1.5),
						s.BorderColor(insetGroupBgColor()),
					)
				}
			}

			chart.Select(area, chart.Selection{
				Index: selIdx,
				Xs:    func() []float32 { return xs },
				Describe: func(i int) string {
					if i < 0 || i >= nLabels {
						return ""
					}
					var parts []string
					for _, ser := range spec.Series {
						if i < len(ser.Values) && isFiniteChartValue(ser.Values[i]) {
							parts = append(parts, fmt.Sprintf("%s %s", ser.Name, formatChartValueWithUnit(ser.Values[i], spec.Unit)))
						}
					}
					return spec.Labels[i] + ": " + strings.Join(parts, ", ")
				},
			})

			ui.Dynamic(func() {
				i := selIdx.Get()
				if i < 0 || i >= nLabels {
					return
				}
				chart.RuleX(xs[i], 1).Style(s.Background(s.Palette.Border))
			})
		}).Style(s.Width(s.Fill), s.Height(220))

		// P1-2: Absolute-positioned overlay tooltip (0px card height jitter on hover)
		ui.Dynamic(func() {
			i := selIdx.Get()
			if i < 0 || i >= nLabels {
				return
			}
			rows := make([]chartTooltipRow, 0, len(spec.Series))
			for si, ser := range spec.Series {
				if i < len(ser.Values) && isFiniteChartValue(ser.Values[i]) {
					rows = append(rows, chartTooltipRow{
						Label: ser.Name,
						Value: formatChartValueWithUnit(ser.Values[i], spec.Unit),
						Color: chartToneColor(ser.SemanticTone, si),
					})
				}
			}
			if len(rows) == 0 {
				return
			}
			ui.Box().Style(
				s.Position(s.Absolute),
				s.Top(8),
				s.Right(8),
				s.ZIndex(6),
			).PassThrough(true).Children(func() {
				renderChartTooltipCard(sh, spec.Labels[i], rows)
			})
		})
	})

	if len(spec.Series) > 1 || (len(spec.Series) == 1 && strings.TrimSpace(spec.Series[0].Name) != "") {
		renderChartLegendRow(sh, spec.Series, nil, "")
	}
}

func renderPieChartBody(sh *ShellUI, spec *protocol.UIChartSpec) {
	ser := spec.Series[0]
	n := len(spec.Labels)
	if len(ser.Values) < n {
		n = len(ser.Values)
	}
	if n == 0 {
		return
	}

	values := make([]float64, n)
	total := 0.0
	for i := 0; i < n; i++ {
		v := ser.Values[i]
		if v < 0 || math.IsNaN(v) || math.IsInf(v, 0) {
			v = 0
		}
		values[i] = v
		total += v
	}
	slices := chart.Pie(values, 0.025)
	isDonut := spec.Donut == nil || *spec.Donut
	hoveredSlice := ui.NewSignal(-1)

	ui.Box().Style(s.Width(s.Fill), s.Position(s.Relative)).Children(func() {
		var lastRect ui.Rect
		ring := ui.Box().
			Label(trFn(sh, "chart.pie_area_a11y")).
			Style(
				s.Width(s.Fill),
				s.Height(216),
				s.Align(s.Center),
				s.Justify(s.Center),
			)

		ring.Draw(func(p *ui.Painter, r ui.Rect) {
			lastRect = r
			cx := r.X + r.W/2
			cy := r.Y + r.H/2
			outer := min(r.W, r.H)/2 - 10
			if outer < 24 {
				outer = 24
			}
			inner := float32(0)
			if isDonut {
				inner = outer * 0.52
			}
			hi := hoveredSlice.Peek()
			for i, sl := range slices {
				o := outer
				if i == hi {
					o += 4
				}
				col := chartToneColor("", i)
				p.FillPath(chart.Sector(cx, cy, inner, o, sl), col)
			}
		})

		ring.OnPointerMove(func(px, py float32) {
			if lastRect.W <= 0 || lastRect.H <= 0 {
				return
			}
			outer := min(lastRect.W, lastRect.H)/2 - 10
			if outer < 24 {
				outer = 24
			}
			inner := float32(0)
			if isDonut {
				inner = outer * 0.52
			}
			dx := px - lastRect.W/2
			dy := py - lastRect.H/2
			if idx, ok := chart.SliceAt(slices, dx, dy, inner, outer+4); ok {
				if hoveredSlice.Peek() != idx {
					hoveredSlice.Set(idx)
				}
				return
			}
			if hoveredSlice.Peek() != -1 {
				hoveredSlice.Set(-1)
			}
		})
		ring.OnHover(func(in bool) {
			if !in && hoveredSlice.Peek() != -1 {
				hoveredSlice.Set(-1)
			}
		})
		ui.Effect(func() {
			_ = hoveredSlice.Get()
			ring.Repaint()
		})

		centerLabel := strings.TrimSpace(spec.CenterLabel)
		centerValue := strings.TrimSpace(spec.CenterValue)
		defaultTotalCenter := isDonut && centerLabel == "" && centerValue == "" && total > 0
		if defaultTotalCenter {
			centerValue = formatChartValueWithUnit(total, spec.Unit)
		}
		if isDonut && (centerLabel != "" || centerValue != "" || defaultTotalCenter) {
			ring.Children(func() {
				ui.Column().Style(
					s.Align(s.Center),
					s.Justify(s.Center),
					s.Gap(1),
				).PassThrough(true).Children(func() {
					if centerValue != "" {
						ui.Text(centerValue).Style(
							s.FontSize(16),
							s.FontWeight(s.Semibold),
							s.TextColor(s.Palette.Text),
							tnumAttr(),
						)
					}
					if centerLabel != "" || defaultTotalCenter {
						ui.Text(func() string {
							if centerLabel != "" {
								return centerLabel
							}
							return trLive(sh, "chart.total")
						}).Style(
							s.FontSize(11),
							s.TextColor(s.Palette.TextMuted),
						)
					}
				})
			})
		}

		// P1-2: Absolute-positioned overlay tooltip for pie slice (0px card height jitter)
		ui.Dynamic(func() {
			i := hoveredSlice.Get()
			if i < 0 || i >= n {
				return
			}
			pct := 0.0
			if total > 0 {
				pct = values[i] / total * 100
			}
			valStr := fmt.Sprintf("%s (%.1f%%)", formatChartValueWithUnit(values[i], spec.Unit), pct)
			ui.Box().Style(
				s.Position(s.Absolute),
				s.Top(8),
				s.Right(8),
				s.ZIndex(6),
			).PassThrough(true).Children(func() {
				renderChartTooltipCard(sh, "", []chartTooltipRow{
					{
						Label: spec.Labels[i],
						Value: valStr,
						Color: chartToneColor("", i),
					},
				})
			})
		})
	})

	// Wrapping legend with percentage tnum
	pieItems := make([]protocol.UIChartSeries, 0, n)
	pcts := make([]string, 0, n)
	for i := 0; i < n; i++ {
		pieItems = append(pieItems, protocol.UIChartSeries{Name: spec.Labels[i]})
		pct := 0.0
		if total > 0 {
			pct = values[i] / total * 100
		}
		pcts = append(pcts, fmt.Sprintf("%.1f%%", pct))
	}
	renderChartLegendRow(sh, pieItems, pcts, "")
}

func renderChartLegendRow(sh *ShellUI, items []protocol.UIChartSeries, suffixes []string, _ string) {
	ui.Row().
		Label(trFn(sh, "chart.legend_a11y")).
		Style(
			s.Width(s.Fill),
			s.Wrap(true),
			s.Align(s.Center),
			s.Gap(12),
			s.PaddingTop(2),
		).
		Children(func() {
			for i, item := range items {
				col := chartToneColor(item.SemanticTone, i)
				label := item.Name
				if i < len(suffixes) && suffixes[i] != "" {
					label = fmt.Sprintf("%s %s", item.Name, suffixes[i])
				}
				ui.Row().Style(s.Align(s.Center), s.Gap(5)).Children(func() {
					ui.Box().Style(s.Size(8), s.Radius(999), s.Background(col), s.NoShrink(true))
					ui.Text(label).Style(
						s.FontSize(11.5),
						s.TextColor(s.Palette.TextMuted),
						tnumAttr(),
					)
				})
			}
		})
}
