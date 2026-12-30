package main

import (
	"encoding/csv"
	"os"
	"strings"
	"sync/atomic"
	"time"

	"github.com/egoist/mygo"
	s "github.com/egoist/mygo/style"
	"github.com/egoist/mygo/ui"
	"github.com/egoist/mygo/ui/markdown"
	"github.com/egoist/mygo/ui/markdown/parser"
)

// svgTableDownload is a crisp 16x16 download icon for the Markdown table CSV export button.
var svgTableDownload = mustParseInlineSVG(`<svg xmlns="http://www.w3.org/2000/svg" width="16" height="16" viewBox="0 0 24 24" fill="none" stroke="currentColor" stroke-width="1.6" stroke-linecap="round" stroke-linejoin="round"><path d="M21 15v4a2 2 0 0 1-2 2H5a2 2 0 0 1-2-2v-4"/><polyline points="7 10 12 15 17 10"/><line x1="12" x2="12" y1="15" y2="3"/></svg>`)

func mustParseInlineSVG(raw string) *ui.SVG {
	svg, err := ui.ParseSVG([]byte(raw))
	if err != nil {
		panic(err)
	}
	return svg
}

func defaultSaveCSVFile(defaultName string) (string, error) {
	if strings.TrimSpace(defaultName) == "" {
		defaultName = "table.csv"
	}
	return mygo.Dialog.Save(mygo.SaveDialogOptions{
		Title:       tUI("table.export_csv_title"),
		DefaultPath: defaultName,
		Filters: []mygo.FileFilter{
			{Name: "CSV", Extensions: []string{"csv"}},
		},
	})
}

// extractMarkdownTableCSV serializes a parsed Markdown table block into standard RFC 4180 CSV
// prefixed with a UTF-8 BOM (\xEF\xBB\xBF) so spreadsheet apps open CJK headers/cells cleanly.
func extractMarkdownTableCSV(d *parser.Document, tableIdx int) string {
	if d == nil || tableIdx <= 0 || tableIdx >= d.Len() {
		return ""
	}
	tbl := d.Block(tableIdx)
	if tbl.Kind != parser.Table {
		return ""
	}
	src := d.Source()
	var sb strings.Builder
	sb.WriteString("\xEF\xBB\xBF")
	w := csv.NewWriter(&sb)
	w.UseCRLF = true
	for r := tableIdx + 1; r < tbl.Next; r = d.Block(r).Next {
		rb := d.Block(r)
		if rb.Kind != parser.TableRow {
			continue
		}
		var rec []string
		for cell := r + 1; cell < rb.Next; cell = d.Block(cell).Next {
			cb := d.Block(cell)
			if cb.Kind != parser.TableCell {
				continue
			}
			text := strings.TrimSpace(src[cb.Start:cb.End])
			text = strings.ReplaceAll(text, "\r\n", "\n")
			text = strings.ReplaceAll(text, `\|`, "|")
			rec = append(rec, text)
		}
		if len(rec) > 0 {
			_ = w.Write(rec)
		}
	}
	w.Flush()
	return sb.String()
}

// renderMarkdownTableOverlayBlock intercepts settled Markdown tables via markdown.Options.Block
// and wraps them with a top-right hover floating toolbar for Copy Markdown (with 1.2s checkmark
// reset + ui.OnCleanup guard) and Export CSV (RFC 4180 + UTF-8 BOM via native Save dialog).
func renderMarkdownTableOverlayBlock(sh *ShellUI, d *parser.Document, i int, baseOpts *markdown.Options) bool {
	if d == nil || i <= 0 || i >= d.Len() {
		return false
	}
	b := d.Block(i)
	if b.Kind != parser.Table || (d.Streaming() && b.Open) {
		return false
	}
	src := d.Source()
	if b.Start < 0 || b.End <= b.Start || b.End > len(src) {
		return false
	}

	end := b.End
	if end > b.Start && end < len(src) && src[end-1] != '\n' {
		if nl := strings.IndexByte(src[end:], '\n'); nl >= 0 {
			end += nl
		} else {
			end = len(src)
		}
	}
	rawTableMD := strings.TrimRight(src[b.Start:end], "\r\n")
	csvData := extractMarkdownTableCSV(d, i)

	innerOpts := &markdown.Options{
		ShareSelection: true,
	}
	if baseOpts != nil {
		innerOpts.Theme = baseOpts.Theme
		innerOpts.PreserveLineBreaks = baseOpts.PreserveLineBreaks
		innerOpts.OnLink = baseOpts.OnLink
		innerOpts.LinkColor = baseOpts.LinkColor
		innerOpts.Menu = baseOpts.Menu
		innerOpts.Code = baseOpts.Code
	}

	ctx := ui.Current()
	copied := ui.NewSignal(false)
	var alive atomic.Bool
	alive.Store(true)
	var resetTimer *time.Timer
	ui.OnCleanup(func() {
		alive.Store(false)
		if resetTimer != nil {
			resetTimer.Stop()
		}
	})

	writeClip := func(txt string) {
		if sh != nil && sh.WriteClipboard != nil {
			sh.WriteClipboard(txt)
			return
		}
		mygo.Clipboard.WriteText(txt)
	}

	saveCSV := func() {
		saver := defaultSaveCSVFile
		if sh != nil && sh.SaveCSVFile != nil {
			saver = sh.SaveCSVFile
		}
		go func(payload string) {
			path, err := saver("table.csv")
			if err != nil {
				if sh != nil && sh.App != nil && sh.App.OnToast != nil {
					sh.App.RunOnUI(func() {
						sh.App.OnToast(trPeek(sh, "table.export_csv_failed"), err.Error(), "warning")
					})
				}
				return
			}
			if strings.TrimSpace(path) == "" {
				return
			}
			if wErr := os.WriteFile(path, []byte(payload), 0o644); wErr != nil {
				if sh != nil && sh.App != nil && sh.App.OnToast != nil {
					sh.App.RunOnUI(func() {
						sh.App.OnToast(trPeek(sh, "table.export_csv_failed"), wErr.Error(), "warning")
					})
				}
				return
			}
			if sh != nil && sh.App != nil && sh.App.OnToast != nil {
				sh.App.RunOnUI(func() {
					sh.App.OnToast(trPeek(sh, "table.export_csv_ok"), trPeek(sh, "table.export_csv_ok_desc"), "success")
				})
			}
		}(csvData)
	}

	ui.Box().
		Group().
		Label(trFn(sh, "table.container_a11y")).
		Style(
			s.Width(s.Fill),
			s.Position(s.Relative),
		).
		Children(func() {
			markdown.View(rawTableMD, innerOpts)

			ui.Row().
				Label(trFn(sh, "table.toolbar_a11y")).
				Style(
					s.Position(s.Absolute),
					s.Top(5),
					s.Right(5),
					s.ZIndex(6),
					s.Gap(2),
					s.Padding(2),
					s.Radius(8),
					s.Background(elevatedSurfaceColor()),
					s.BorderWidth(0.5),
					s.BorderColor(elevatedBorderColor()),
					floatingPillShadow(),
					s.Opacity(0),
					s.GroupHover(s.Opacity(1)),
					s.Dynamic(func() s.Attr {
						if copied.Get() {
							return s.Opacity(1)
						}
						return s.Of()
					}),
					ui.Animate(&ui.Transition{Opacity: true, Animation: animHover150}),
				).
				Children(func() {
					ui.ButtonBase().
						Label(trFn(sh, "table.copy_markdown")).
						Tooltip(trFn(sh, "table.copy_markdown")).
						Style(
							s.Size(24),
							s.Radius(6),
							s.Align(s.Center),
							s.Justify(s.Center),
							s.Hover(s.Background(insetRowHoverColor())),
							s.Pressed(s.Scale(0.94)),
						).
						OnClick(func() {
							writeClip(rawTableMD)
							copied.Set(true)
							if resetTimer != nil {
								resetTimer.Stop()
							}
							resetTimer = time.AfterFunc(1200*time.Millisecond, func() {
								if !alive.Load() {
									return
								}
								if ctx != nil {
									ctx.Post(func() {
										if alive.Load() {
											copied.Set(false)
										}
									})
								}
							})
						}).
						Children(func() {
							ui.Dynamic(func() {
								if copied.Get() {
									ui.Icon(svgCheck).Style(s.Size(13), s.TextColor(emeraldBadgeTextColor()))
									return
								}
								ui.Icon(svgCopy).Style(s.Size(13), s.TextColor(s.Palette.TextMuted))
							})
						})

					ui.ButtonBase().
						Label(trFn(sh, "table.export_csv")).
						Tooltip(trFn(sh, "table.export_csv")).
						Style(
							s.Size(24),
							s.Radius(6),
							s.Align(s.Center),
							s.Justify(s.Center),
							s.Hover(s.Background(insetRowHoverColor())),
							s.Pressed(s.Scale(0.94)),
						).
						OnClick(saveCSV).
						Children(func() {
							ui.Icon(svgTableDownload).Style(s.Size(13), s.TextColor(s.Palette.TextMuted))
						})
				})
		})
	return true
}
