package clienttools

import (
	"context"
	"encoding/base64"
	"encoding/json"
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
	return string(r[:head]) + ctTf("ct.clip.omitted", omitted) + string(r[len(r)-tail:])
}

func (e *Executor) execClipboardRead(ctx context.Context, cfg ConfigSnapshot, req protocol.WSToolInvokePayload) protocol.WSToolResultPayload {
	if ctx.Err() != nil {
		return protocol.WSToolResultPayload{
			CallID:       req.CallID,
			ToolName:     "clipboard_read",
			OK:           false,
			ErrorCode:    "canceled",
			ErrorMessage: ctT("ct.clip.read_canceled"),
		}
	}
	if !cfg.AllowClipboard {
		return protocol.WSToolResultPayload{
			CallID:       req.CallID,
			ToolName:     "clipboard_read",
			OK:           false,
			ErrorCode:    "disabled",
			ErrorMessage: ctT("ct.clip.perm_disabled"),
		}
	}

	if text := e.deps.Clipboard.ReadText(); text != "" {
		return protocol.WSToolResultPayload{
			CallID:   req.CallID,
			ToolName: "clipboard_read",
			OK:       true,
			Summary:  ctT("ct.clip.read_text_ok"),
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
				ErrorMessage: ctTf("ct.clip.img_decode_fail", err),
			}
		}
		jpegBytes, encErr := EncodeLocalImageJPEG(img, MaxCapturedImageWidth, MaxLocalImageBytes)
		if encErr != nil {
			return protocol.WSToolResultPayload{
				CallID:       req.CallID,
				ToolName:     "clipboard_read",
				OK:           false,
				ErrorCode:    "encode_failed",
				ErrorMessage: ctTf("ct.clip.img_encode_fail", encErr),
			}
		}
		return protocol.WSToolResultPayload{
			CallID:      req.CallID,
			ToolName:    "clipboard_read",
			OK:          true,
			Summary:     ctT("ct.clip.read_img_ok"),
			MediaType:   "image/jpeg",
			ImageBase64: base64.StdEncoding.EncodeToString(jpegBytes),
		}
	}

	return protocol.WSToolResultPayload{
		CallID:   req.CallID,
		ToolName: "clipboard_read",
		OK:       true,
		Summary:  ctT("ct.clip.empty"),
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
			ErrorMessage: ctT("ct.clip.write_canceled"),
		}
	}
	if !cfg.AllowClipboard {
		return protocol.WSToolResultPayload{
			CallID:       req.CallID,
			ApprovalID:   req.ApprovalID,
			ToolName:     "clipboard_write",
			OK:           false,
			ErrorCode:    "disabled",
			ErrorMessage: ctT("ct.clip.perm_disabled"),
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
			ErrorMessage: ctT("ct.clip.write_approval"),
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
			ErrorMessage: ctT("ct.clip.write_empty"),
		}
	}
	if utf8.RuneCountInString(args.Text) > MaxClipboardWriteRunes {
		return protocol.WSToolResultPayload{
			CallID:       req.CallID,
			ApprovalID:   req.ApprovalID,
			ToolName:     "clipboard_write",
			OK:           false,
			ErrorCode:    "too_large",
			ErrorMessage: ctTf("ct.clip.write_too_large", MaxClipboardWriteRunes),
		}
	}

	e.deps.Clipboard.WriteText(args.Text)
	return protocol.WSToolResultPayload{
		CallID:     req.CallID,
		ApprovalID: req.ApprovalID,
		ToolName:   "clipboard_write",
		OK:         true,
		Summary:    ctT("ct.clip.write_ok"),
	}
}
