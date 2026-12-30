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
	// MacOSScreenPermissionRestartHint is the exact soft restart hint mandated by V5.1 / OPS-6.
	MacOSScreenPermissionRestartHint = "开启后如状态未刷新，重启 Fairy 即可生效"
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
			ErrorMessage: "尚未开启截屏权限，请在「设置 → 权限 → 屏幕与剪贴板」中开启「允许截屏查看当前画面」。",
		}
	}

	plat := e.platform()
	if plat == "darwin" || plat == "macos" {
		granted, supported, _ := e.deps.Permission.CheckScreenRecording()
		if supported && !granted && !e.deps.Screen.HasAccess() {
			return protocol.WSToolResultPayload{
				CallID:       req.CallID,
				ToolName:     "screen_capture",
				OK:           false,
				ErrorCode:    "permission_required",
				ErrorMessage: "尚未开启系统「屏幕录制」权限，请前往系统设置 -> 隐私与安全性 -> 录屏与系统录音中勾选 Fairy。" + MacOSScreenPermissionRestartHint + "。",
				Summary:      "需要开启屏幕录制权限",
				UIMeta: map[string]any{
					"permission_required": "screen_recording",
					"restart_hint":        MacOSScreenPermissionRestartHint,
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
			ErrorMessage: fmt.Sprintf("不支持的截屏区域：%s", args.Region),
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
			fallbackNote = "当前 Linux 桌面环境不支持单窗口精确截屏，已自动平滑降级为全屏截图（已唤起系统截图选择器）。"
			img, err = e.deps.Screen.CaptureFull(ctx)
		} else {
			wins, wErr := e.deps.Screen.ListWindows(ctx)
			if wErr != nil {
				if errors.Is(wErr, errors.ErrUnsupported) {
					regionActual = "full"
					fallbackNote = "当前桌面环境不支持按窗口枚举截屏，已自动平滑降级为全屏截图。"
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
					fallbackNote = "未检测到可截取的前台其他窗口，已自动截取全屏画面。"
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
			return protocol.WSToolResultPayload{
				CallID:       req.CallID,
				ToolName:     "screen_capture",
				OK:           false,
				ErrorCode:    "permission_required",
				ErrorMessage: "截屏权限被拒绝或系统弹窗已取消。请前往系统设置授予屏幕录制权限；" + MacOSScreenPermissionRestartHint + "。",
				Summary:      "需要开启屏幕录制权限",
				UIMeta: map[string]any{
					"permission_required": "screen_recording",
					"restart_hint":        MacOSScreenPermissionRestartHint,
				},
			}
		}
		return protocol.WSToolResultPayload{
			CallID:       req.CallID,
			ToolName:     "screen_capture",
			OK:           false,
			ErrorCode:    "capture_failed",
			ErrorMessage: fmt.Sprintf("截屏失败：%v", err),
		}
	}

	jpegBytes, encErr := ResizeImageToJPEG(img, MaxCapturedImageWidth, DefaultJPEGQuality)
	if encErr != nil {
		return protocol.WSToolResultPayload{
			CallID:       req.CallID,
			ToolName:     "screen_capture",
			OK:           false,
			ErrorCode:    "encode_failed",
			ErrorMessage: fmt.Sprintf("截图压缩失败：%v", encErr),
		}
	}

	summary := "已截取当前屏幕"
	if region == "window" && regionActual == "full" {
		summary = "已截取全屏（窗口截屏已降级为全屏）"
	} else if regionActual == "window" {
		summary = "已截取当前窗口"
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
