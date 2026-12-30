package clienttools

import (
	"context"
	"encoding/base64"
	"encoding/json"
	"fmt"
	_ "image/jpeg"
	_ "image/png"
	"strings"
	"unicode/utf8"

	"github.com/egoist/mygo"

	"github.com/eloxt/fairy/shared/protocol"
)

const (
	MaxClipboardReadRunes  = 30000
	MaxClipboardWriteRunes = 200000
)

type nativeClipboardProvider struct{}

func (nativeClipboardProvider) ReadText() string {
	return mygo.Clipboard.ReadText()
}

func (nativeClipboardProvider) WriteText(text string) {
	mygo.Clipboard.WriteText(text)
}

func (nativeClipboardProvider) ReadImage() []byte {
	return mygo.Clipboard.ReadImage()
}

func truncateClipboardText3070(s string, maxRunes int) string {
	if maxRunes <= 0 {
		return s
	}
	r := []rune(s)
	if len(r) <= maxRunes {
		return s
	}
	head := int(float64(maxRunes) * 0.3)
	tail := maxRunes - head
	omitted := len(r) - head - tail
	return string(r[:head]) + fmt.Sprintf("\n\n...[已省略 %d 字符]...\n\n", omitted) + string(r[len(r)-tail:])
}

func (e *Executor) execClipboardRead(ctx context.Context, cfg ConfigSnapshot, req protocol.WSToolInvokePayload) protocol.WSToolResultPayload {
	if ctx.Err() != nil {
		return protocol.WSToolResultPayload{
			CallID:       req.CallID,
			ToolName:     "clipboard_read",
			OK:           false,
			ErrorCode:    "canceled",
			ErrorMessage: "读取剪贴板已取消。",
		}
	}
	if !cfg.AllowClipboard {
		return protocol.WSToolResultPayload{
			CallID:       req.CallID,
			ToolName:     "clipboard_read",
			OK:           false,
			ErrorCode:    "disabled",
			ErrorMessage: "尚未开启剪贴板权限，请在「设置 → 权限 → 屏幕与剪贴板」中开启「允许读写剪贴板」。",
		}
	}

	if text := e.deps.Clipboard.ReadText(); text != "" {
		return protocol.WSToolResultPayload{
			CallID:   req.CallID,
			ToolName: "clipboard_read",
			OK:       true,
			Summary:  "已读取剪贴板文本",
			Content:  truncateClipboardText3070(text, MaxClipboardReadRunes),
		}
	}

	if rawImg := e.deps.Clipboard.ReadImage(); len(rawImg) > 0 {
		img, _, err := DecodeImageUpright(rawImg)
		if err != nil {
			return protocol.WSToolResultPayload{
				CallID:       req.CallID,
				ToolName:     "clipboard_read",
				OK:           false,
				ErrorCode:    "invalid_image",
				ErrorMessage: fmt.Sprintf("剪贴板图片解码失败：%v", err),
			}
		}
		jpegBytes, encErr := EncodeLocalImageJPEG(img, MaxCapturedImageWidth, MaxLocalImageBytes)
		if encErr != nil {
			return protocol.WSToolResultPayload{
				CallID:       req.CallID,
				ToolName:     "clipboard_read",
				OK:           false,
				ErrorCode:    "encode_failed",
				ErrorMessage: fmt.Sprintf("剪贴板图片压缩失败：%v", encErr),
			}
		}
		return protocol.WSToolResultPayload{
			CallID:      req.CallID,
			ToolName:    "clipboard_read",
			OK:          true,
			Summary:     "已读取剪贴板图片",
			MediaType:   "image/jpeg",
			ImageBase64: base64.StdEncoding.EncodeToString(jpegBytes),
		}
	}

	return protocol.WSToolResultPayload{
		CallID:   req.CallID,
		ToolName: "clipboard_read",
		OK:       true,
		Summary:  "剪贴板当前为空",
		Content:  "",
	}
}

func (e *Executor) execClipboardWrite(ctx context.Context, cfg ConfigSnapshot, req protocol.WSToolInvokePayload) protocol.WSToolResultPayload {
	if ctx.Err() != nil {
		return protocol.WSToolResultPayload{
			CallID:       req.CallID,
			ApprovalID:   req.ApprovalID,
			ToolName:     "clipboard_write",
			OK:           false,
			ErrorCode:    "canceled",
			ErrorMessage: "写入剪贴板已取消。",
		}
	}
	if !cfg.AllowClipboard {
		return protocol.WSToolResultPayload{
			CallID:       req.CallID,
			ApprovalID:   req.ApprovalID,
			ToolName:     "clipboard_write",
			OK:           false,
			ErrorCode:    "disabled",
			ErrorMessage: "尚未开启剪贴板权限，请在「设置 → 权限 → 屏幕与剪贴板」中开启「允许读写剪贴板」。",
		}
	}
	// Defense-in-depth (P1-1): in local tiered mode, unconditionally require a non-empty approval_id.
	// Never trust remote WS frame permission_mode to bypass local tiered authorization.
	if cfg.PermissionMode.Normalize() == protocol.ClientPermissionTiered && strings.TrimSpace(req.ApprovalID) == "" {
		return protocol.WSToolResultPayload{
			CallID:       req.CallID,
			ToolName:     "clipboard_write",
			OK:           false,
			ErrorCode:    "approval_required",
			ErrorMessage: "当前处于分级授权模式，写入剪贴板前需要先确认。",
		}
	}

	var args struct {
		Text string `json:"text"`
	}
	if err := json.Unmarshal(req.Arguments, &args); err != nil || args.Text == "" {
		return protocol.WSToolResultPayload{
			CallID:       req.CallID,
			ApprovalID:   req.ApprovalID,
			ToolName:     "clipboard_write",
			OK:           false,
			ErrorCode:    "invalid_arguments",
			ErrorMessage: "写入剪贴板的文本内容不能为空。",
		}
	}
	if utf8.RuneCountInString(args.Text) > MaxClipboardWriteRunes {
		return protocol.WSToolResultPayload{
			CallID:       req.CallID,
			ApprovalID:   req.ApprovalID,
			ToolName:     "clipboard_write",
			OK:           false,
			ErrorCode:    "too_large",
			ErrorMessage: fmt.Sprintf("写入剪贴板的文本超过上限（%d 字）。", MaxClipboardWriteRunes),
		}
	}

	e.deps.Clipboard.WriteText(args.Text)
	return protocol.WSToolResultPayload{
		CallID:     req.CallID,
		ApprovalID: req.ApprovalID,
		ToolName:   "clipboard_write",
		OK:         true,
		Summary:    "已复制到剪贴板",
	}
}
