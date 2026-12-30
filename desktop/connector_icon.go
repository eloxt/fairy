package main

import (
	"errors"
	"io"
	"os"
	"strings"
	"unicode"
	"unicode/utf8"

	"github.com/egoist/mygo"
	s "github.com/egoist/mygo/style"
	"github.com/egoist/mygo/ui"

	"github.com/eloxt/fairy/desktop/model"
	"github.com/eloxt/fairy/shared/protocol"
)

func defaultPickConnectorIconFile() (string, error) {
	paths, err := mygo.Dialog.Open(mygo.OpenDialogOptions{
		Title:       tUI("conn_icon.pick_title"),
		ButtonLabel: tUI("avatar.pick_btn"),
		Filters: []mygo.FileFilter{
			{
				Name:       tUI("avatar.filter_images"),
				Extensions: []string{"png", "jpg", "jpeg", "webp"},
				MIMETypes:  []string{"image/png", "image/jpeg", "image/webp"},
			},
		},
	})
	if err != nil {
		return "", err
	}
	if len(paths) == 0 {
		return "", nil
	}
	return strings.TrimSpace(paths[0]), nil
}

// readAndValidateConnectorIconFile safely checks file size before reading and validates
// PNG/JPEG/WebP magic bytes and pixel limits (rejecting SVG and malformed files).
func readAndValidateConnectorIconFile(path string) ([]byte, string, error) {
	path = strings.TrimSpace(path)
	if path == "" {
		return nil, "", nil
	}
	info, err := os.Stat(path)
	if err != nil {
		return nil, "", errors.New(tUI("conn_icon.err_read_file"))
	}
	if info.IsDir() {
		return nil, "", errors.New(tUI("conn_icon.err_invalid_file"))
	}
	if info.Size() > int64(protocol.MaxConnectorIconBytes) {
		return nil, "", errors.New(model.T("conn_icon.err_too_large"))
	}
	f, err := os.Open(path)
	if err != nil {
		return nil, "", errors.New(tUI("conn_icon.err_open_file"))
	}
	defer f.Close()

	data, err := io.ReadAll(io.LimitReader(f, int64(protocol.MaxConnectorIconBytes)+1))
	if err != nil {
		return nil, "", errors.New(tUI("conn_icon.err_read_failed"))
	}
	ct, err := model.ValidateConnectorIconBytes(data)
	if err != nil {
		return nil, "", err
	}
	return data, ct, nil
}

func (sh *ShellUI) clearConnectorIconBitmaps() {
	if sh == nil {
		return
	}
	sh.connIconBmpMu.Lock()
	sh.connIconBmpUserID = ""
	sh.connIconBitmaps = make(map[string]*ui.Bitmap)
	sh.connIconBmpMu.Unlock()
}

func (sh *ShellUI) decodedConnectorIconBitmap(appID, iconURL string) *ui.Bitmap {
	appID = strings.TrimSpace(appID)
	iconURL = strings.TrimSpace(iconURL)
	if sh == nil || sh.App == nil || appID == "" || iconURL == "" {
		return nil
	}
	uid := ""
	if u := sh.App.CurrentUser.Peek(); u != nil {
		uid = u.ID
	}
	cacheKey := appID + "|" + iconURL

	sh.connIconBmpMu.Lock()
	if sh.connIconBmpUserID != uid {
		sh.connIconBmpUserID = uid
		sh.connIconBitmaps = make(map[string]*ui.Bitmap)
	}
	if bmp, ok := sh.connIconBitmaps[cacheKey]; ok {
		sh.connIconBmpMu.Unlock()
		return bmp
	}
	sh.connIconBmpMu.Unlock()

	raw, ok := sh.App.CachedConnectorIconBytes(appID, iconURL)
	if !ok || len(raw) == 0 {
		sh.App.EnsureConnectorIconLoaded(appID, iconURL)
		return nil
	}
	bmp, err := ui.DecodeBitmapScaled(raw, 192)
	if err != nil {
		return nil
	}
	sh.connIconBmpMu.Lock()
	if sh.connIconBmpUserID != uid {
		sh.connIconBmpUserID = uid
		sh.connIconBitmaps = make(map[string]*ui.Bitmap)
	}
	sh.connIconBitmaps[cacheKey] = bmp
	sh.connIconBmpMu.Unlock()
	return bmp
}

// connectorIconInitial returns the uppercase first visible rune of appName (or "" when empty).
func connectorIconInitial(appName string) string {
	trimmed := strings.TrimSpace(appName)
	for len(trimmed) > 0 {
		r, sz := utf8.DecodeRuneInString(trimmed)
		trimmed = trimmed[sz:]
		if r == utf8.RuneError && sz == 1 {
			continue
		}
		if unicode.IsSpace(r) || unicode.IsControl(r) {
			continue
		}
		return strings.ToUpper(string(r))
	}
	return ""
}

func connectorIconFallbackBgColor() s.Color {
	return s.LightDark(s.Hex("#EFEFF2"), s.Hex("#2A2A2E"))
}

func connectorIconInitialMetrics(size float32) (fontSize float32, svgSize float32) {
	switch {
	case size >= 44:
		return 20, 20
	case size >= 34:
		return 15, 16
	case size >= 28:
		return 13.5, 15
	default:
		return 10.5, 11
	}
}

func renderConnectorIconBoxWithBitmap(bmp *ui.Bitmap, appName string, size, radius float32, fallbackBg s.Color) {
	if bmp != nil {
		ui.Box().Style(
			s.Size(size),
			s.Radius(radius),
			s.Overflow(s.Clip),
			s.BorderWidth(0.5),
			s.BorderColor(hairlineSubtleColor()),
			s.Align(s.Center),
			s.Justify(s.Center),
			s.NoShrink(true),
		).Children(func() {
			ui.Image(bmp).
				Fit(ui.Cover).
				Style(s.Size(size), s.Radius(radius))
		})
		return
	}

	fontSz, svgSz := connectorIconInitialMetrics(size)
	initial := connectorIconInitial(appName)
	ui.Box().Style(
		s.Size(size),
		s.Radius(radius),
		s.Background(fallbackBg),
		s.BorderWidth(0.5),
		s.BorderColor(hairlineSubtleColor()),
		s.Align(s.Center),
		s.Justify(s.Center),
		s.NoShrink(true),
	).Children(func() {
		if initial != "" {
			ui.Text(initial).Style(
				s.FontSize(fontSz),
				s.FontWeight(s.Semibold),
				s.TextColor(s.Palette.Text),
			)
			return
		}
		ui.Icon(svgLink).Style(
			s.Size(svgSz),
			s.TextColor(s.Palette.TextMuted),
		)
	})
}

// renderConnectorAppIcon renders an OAuth connector app icon across all 4 V6.2 locations:
//   - Admin form preview: 48x48 r11
//   - Independent Connections modal: 36x36 r9
//   - Admin OAuth list row: 32x32 r8
//   - Chat approval card: 18x18 r5
//
// Displays the uploaded raster icon with 0.5dip protective hairline border, or falls back to
// neutral surface (#EFEFF2 / #2A2A2E) + uppercase first visible rune (or svgLink if name is empty).
func renderConnectorAppIcon(sh *ShellUI, appID, appName, iconURL string, size, radius float32) {
	ui.Dynamic(func() {
		if sh != nil && sh.App != nil && sh.App.ConnectorIconVersion != nil {
			_ = sh.App.ConnectorIconVersion.Get()
		}
		bmp := sh.decodedConnectorIconBitmap(appID, iconURL)
		renderConnectorIconBoxWithBitmap(bmp, appName, size, radius, connectorIconFallbackBgColor())
	})
}

// renderConnectorAppIconPreview renders the live 48x48 r11 icon preview inside Admin OAuth form,
// preferring local staged bytes before remote cached icons and reacting live to appName changes.
func renderConnectorAppIconPreview(
	sh *ShellUI,
	appID string,
	appName string,
	iconURL string,
	pendingBmp *ui.Bitmap,
	pendingRemove bool,
	size, radius float32,
) {
	if pendingBmp != nil && !pendingRemove {
		renderConnectorIconBoxWithBitmap(pendingBmp, appName, size, radius, modalWellBgColor())
		return
	}
	if !pendingRemove && strings.TrimSpace(iconURL) != "" {
		if sh != nil && sh.App != nil && sh.App.ConnectorIconVersion != nil {
			_ = sh.App.ConnectorIconVersion.Get()
		}
		if bmp := sh.decodedConnectorIconBitmap(appID, iconURL); bmp != nil {
			renderConnectorIconBoxWithBitmap(bmp, appName, size, radius, modalWellBgColor())
			return
		}
	}
	renderConnectorIconBoxWithBitmap(nil, appName, size, radius, modalWellBgColor())
}
