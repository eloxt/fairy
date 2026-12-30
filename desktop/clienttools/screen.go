package clienttools

import (
	"bytes"
	"context"
	"encoding/base64"
	"encoding/json"
	"errors"
	"fmt"
	"image"
	"image/jpeg"
	_ "image/png"
	"math"
	"runtime"
	"strings"

	"github.com/egoist/mygo/plugins/permissionflow"
	"github.com/egoist/mygo/plugins/screencapture"
	"golang.org/x/image/draw"

	"github.com/eloxt/fairy/shared/protocol"
)

const (
	MaxCapturedImageWidth = 1024
	DefaultJPEGQuality    = 78
)

// ScreenRecordingStatus summarizes system screen capture permission for Settings UI.
type ScreenRecordingStatus struct {
	Supported bool
	Granted   bool
}

// CheckScreenRecordingPermission checks macOS Screen Recording TCC permission via mygo/plugins/permissionflow.
// On Windows/Linux it reports Supported=false, Granted=true (no upfront app-level permission gate).
func CheckScreenRecordingPermission(platform string) ScreenRecordingStatus {
	p := strings.ToLower(strings.TrimSpace(platform))
	if p == "" {
		p = runtime.GOOS
	}
	if p != "darwin" && p != "macos" {
		return ScreenRecordingStatus{Supported: false, Granted: true}
	}
	granted, supported, _ := (nativePermissionChecker{}).CheckScreenRecording()
	return ScreenRecordingStatus{
		Supported: supported,
		Granted:   granted,
	}
}

// OpenScreenRecordingSettings opens macOS Privacy & Security -> Screen Recording via mygo/plugins/permissionflow.
func OpenScreenRecordingSettings() error {
	return (nativePermissionChecker{}).OpenScreenRecordingSettings()
}

type nativePermissionChecker struct{}

func (nativePermissionChecker) CheckScreenRecording() (granted bool, supported bool, err error) {
	if runtime.GOOS != "darwin" {
		return true, false, nil
	}
	st, err := permissionflow.Check(permissionflow.ScreenRecording)
	if err != nil {
		if errors.Is(err, errors.ErrUnsupported) {
			return true, false, nil
		}
		return screencapture.Access(), true, err
	}
	if st == permissionflow.Granted || screencapture.Access() {
		return true, true, nil
	}
	return false, true, nil
}

func (nativePermissionChecker) OpenScreenRecordingSettings() error {
	if runtime.GOOS != "darwin" {
		return nil
	}
	return permissionflow.OpenSettings(permissionflow.ScreenRecording)
}

type nativeScreenCapturer struct{}

func (nativeScreenCapturer) HasAccess() bool {
	return screencapture.Access()
}

func (nativeScreenCapturer) ListWindows(ctx context.Context) ([]ScreenWindowInfo, error) {
	wins, err := screencapture.Windows(ctx)
	if err != nil {
		return nil, err
	}
	out := make([]ScreenWindowInfo, 0, len(wins))
	for _, w := range wins {
		out = append(out, ScreenWindowInfo{
			ID:    w.ID,
			Title: w.Title,
			App:   w.App,
		})
	}
	return out, nil
}

func (nativeScreenCapturer) CaptureFull(ctx context.Context) (*image.RGBA, error) {
	return screencapture.Capture(ctx, screencapture.DisplaySource(0), screencapture.Options{})
}

func (nativeScreenCapturer) CaptureWindow(ctx context.Context, windowID uint64) (*image.RGBA, error) {
	return screencapture.Capture(ctx, screencapture.WindowSource(windowID), screencapture.Options{})
}

// MaxCapturedImageBytes caps encoded JPEG screenshots safely below the server's 3 MiB
// limit and 4 MiB WebSocket frame limit.
const MaxCapturedImageBytes = 2 << 20

// ResizeImageToJPEG scales img proportionally so width <= maxWidth (default 1024px)
// and encodes JPEG completely in memory (zero temp files, zero CGO), enforcing
// MaxCapturedImageBytes by stepping down quality/dimensions when needed.
func ResizeImageToJPEG(img image.Image, maxWidth, quality int) ([]byte, error) {
	if img == nil {
		return nil, errors.New("nil image")
	}
	if maxWidth <= 0 {
		maxWidth = MaxCapturedImageWidth
	}
	if quality <= 0 || quality > 100 {
		quality = DefaultJPEGQuality
	}
	bounds := img.Bounds()
	w := bounds.Dx()
	h := bounds.Dy()
	if w <= 0 || h <= 0 {
		return nil, errors.New("empty image dimensions")
	}

	scaleToWidth := func(src image.Image, targetW int) image.Image {
		sb := src.Bounds()
		sw, sh := sb.Dx(), sb.Dy()
		if targetW <= 0 || sw <= targetW {
			return src
		}
		scale := float64(targetW) / float64(sw)
		dstW := targetW
		dstH := int(math.Round(float64(sh) * scale))
		if dstH < 1 {
			dstH = 1
		}
		dst := image.NewRGBA(image.Rect(0, 0, dstW, dstH))
		draw.CatmullRom.Scale(dst, dst.Bounds(), src, sb, draw.Over, nil)
		return dst
	}

	target := scaleToWidth(img, maxWidth)

	encodeAt := func(src image.Image, q int) ([]byte, error) {
		var buf bytes.Buffer
		if err := jpeg.Encode(&buf, src, &jpeg.Options{Quality: q}); err != nil {
			return nil, fmt.Errorf("encode jpeg: %w", err)
		}
		return buf.Bytes(), nil
	}

	data, err := encodeAt(target, quality)
	if err != nil {
		return nil, err
	}
	if len(data) <= MaxCapturedImageBytes {
		return data, nil
	}

	for _, q := range []int{60, 45, 30} {
		if q >= quality {
			continue
		}
		if data, err = encodeAt(target, q); err != nil {
			return nil, err
		}
		if len(data) <= MaxCapturedImageBytes {
			return data, nil
		}
	}

	cur := target
	for i := 0; i < 4 && len(data) > MaxCapturedImageBytes; i++ {
		nextW := int(math.Round(float64(cur.Bounds().Dx()) * 0.75))
		if nextW < 64 {
			break
		}
		cur = scaleToWidth(cur, nextW)
		if data, err = encodeAt(cur, 45); err != nil {
			return nil, err
		}
	}
	if len(data) > MaxCapturedImageBytes {
		return nil, fmt.Errorf("encoded screenshot exceeds maximum allowed size (%d bytes)", MaxCapturedImageBytes)
	}
	return data, nil
}

func (e *Executor) execScreenCapture(ctx context.Context, cfg ConfigSnapshot, req protocol.WSToolInvokePayload) protocol.WSToolResultPayload {
	if !cfg.AllowScreenCapture {
		return protocol.WSToolResultPayload{
			CallID:       req.CallID,
			ToolName:     "screen_capture",
			OK:           false,
			ErrorCode:    "disabled",
			ErrorMessage: ctT("ct.screen.disabled"),
		}
	}

	plat := e.platform()
	if plat == "darwin" || plat == "macos" {
		granted, supported, _ := e.deps.Permission.CheckScreenRecording()
		if supported && !granted && !e.deps.Screen.HasAccess() {
			restartHint := MacOSScreenPermissionRestartHintText()
			return protocol.WSToolResultPayload{
				CallID:       req.CallID,
				ToolName:     "screen_capture",
				OK:           false,
				ErrorCode:    "permission_required",
				ErrorMessage: ctTf("ct.screen.macos_no_perm", restartHint),
				Summary:      ctT("ct.screen.need_perm_summary"),
				UIMeta: map[string]any{
					"permission_required": "screen_recording",
					"restart_hint":        restartHint,
				},
			}
		}
	}

	var args struct {
		Region string `json:"region"`
	}
	if len(req.Arguments) > 0 {
		_ = json.Unmarshal(req.Arguments, &args)
	}
	region := strings.ToLower(strings.TrimSpace(args.Region))
	if region == "" {
		region = "full"
	}
	if region != "full" && region != "window" {
		return protocol.WSToolResultPayload{
			CallID:       req.CallID,
			ToolName:     "screen_capture",
			OK:           false,
			ErrorCode:    "invalid_arguments",
			ErrorMessage: ctTf("ct.screen.unsupported_region", args.Region),
		}
	}

	regionActual := region
	fallbackNote := ""
	var (
		img *image.RGBA
		err error
	)

	if region == "window" {
		if plat == "linux" {
			regionActual = "full"
			fallbackNote = ctT("ct.screen.linux_fallback")
			img, err = e.deps.Screen.CaptureFull(ctx)
		} else {
			wins, wErr := e.deps.Screen.ListWindows(ctx)
			if wErr != nil {
				if errors.Is(wErr, errors.ErrUnsupported) {
					regionActual = "full"
					fallbackNote = ctT("ct.screen.no_win_enum_fallback")
					img, err = e.deps.Screen.CaptureFull(ctx)
				} else {
					err = wErr
				}
			} else {
				var targetID uint64
				for _, w := range wins {
					if strings.EqualFold(strings.TrimSpace(w.App), "Fairy") {
						continue
					}
					targetID = w.ID
					break
				}
				if targetID == 0 {
					regionActual = "full"
					fallbackNote = ctT("ct.screen.no_other_win_fallback")
					img, err = e.deps.Screen.CaptureFull(ctx)
				} else {
					img, err = e.deps.Screen.CaptureWindow(ctx, targetID)
				}
			}
		}
	} else {
		img, err = e.deps.Screen.CaptureFull(ctx)
	}

	if err != nil {
		if errors.Is(err, screencapture.ErrDenied) {
			restartHint := MacOSScreenPermissionRestartHintText()
			return protocol.WSToolResultPayload{
				CallID:       req.CallID,
				ToolName:     "screen_capture",
				OK:           false,
				ErrorCode:    "permission_required",
				ErrorMessage: ctTf("ct.screen.denied", restartHint),
				Summary:      ctT("ct.screen.need_perm_summary"),
				UIMeta: map[string]any{
					"permission_required": "screen_recording",
					"restart_hint":        restartHint,
				},
			}
		}
		return protocol.WSToolResultPayload{
			CallID:       req.CallID,
			ToolName:     "screen_capture",
			OK:           false,
			ErrorCode:    "capture_failed",
			ErrorMessage: ctTf("ct.screen.capture_fail", err),
		}
	}

	jpegBytes, encErr := ResizeImageToJPEG(img, MaxCapturedImageWidth, DefaultJPEGQuality)
	if encErr != nil {
		return protocol.WSToolResultPayload{
			CallID:       req.CallID,
			ToolName:     "screen_capture",
			OK:           false,
			ErrorCode:    "encode_failed",
			ErrorMessage: ctTf("ct.screen.encode_fail", encErr),
		}
	}

	summary := ctT("ct.screen.summary_full")
	if region == "window" && regionActual == "full" {
		summary = ctT("ct.screen.summary_fallback")
	} else if regionActual == "window" {
		summary = ctT("ct.screen.summary_window")
	}

	return protocol.WSToolResultPayload{
		CallID:       req.CallID,
		ToolName:     "screen_capture",
		OK:           true,
		Summary:      summary,
		MediaType:    "image/jpeg",
		ImageBase64:  base64.StdEncoding.EncodeToString(jpegBytes),
		RegionActual: regionActual,
		FallbackNote: fallbackNote,
	}
}
