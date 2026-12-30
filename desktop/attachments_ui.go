package main

import (
	"context"
	"errors"
	"fmt"
	"math"
	"os"
	"path/filepath"
	"strings"
	"sync"
	"time"

	"github.com/egoist/mygo"
	s "github.com/egoist/mygo/style"
	"github.com/egoist/mygo/ui"

	"github.com/eloxt/fairy/desktop/model"
	"github.com/eloxt/fairy/shared/protocol"
)

// --- Default OS Dialog / Clipboard / Shell implementations (injectable in ShellUI for headless tests) ---

func defaultPickAttachmentFiles() ([]string, error) {
	paths, err := mygo.Dialog.Open(mygo.OpenDialogOptions{
		Title:       tUI("att.pick_title"),
		ButtonLabel: tUI("att.pick_btn"),
		Multiple:    true,
		Filters: []mygo.FileFilter{
			{
				Name:       tUI("att.filter_supported"),
				Extensions: protocol.AllowedAttachmentPickerExtensions(),
			},
			{
				Name:       tUI("att.filter_images"),
				Extensions: []string{"png", "jpg", "jpeg", "webp", "gif"},
				MIMETypes:  []string{"image/png", "image/jpeg", "image/webp", "image/gif"},
			},
			{
				Name:       tUI("att.filter_all"),
				Extensions: []string{"*"},
			},
		},
	})
	if err != nil {
		return nil, err
	}
	return paths, nil
}

func defaultSaveAttachmentFile(defaultName string) (string, error) {
	clean := model.SanitizeAttachmentFilename(defaultName)
	return mygo.Dialog.Save(mygo.SaveDialogOptions{
		Title:       tUI("att.save_title"),
		ButtonLabel: tUI("common.save"),
		DefaultPath: clean,
	})
}

func defaultOpenLocalFile(path string) error {
	return mygo.Shell.OpenPath(path)
}

func defaultRevealLocalPath(path string) error {
	if err := mygo.Shell.RevealItem(path); err == nil {
		return nil
	}
	// Never execute a regular file/binary on fallback: only open a real directory.
	if st, err := os.Stat(path); err == nil && st.IsDir() {
		return mygo.Shell.OpenPath(path)
	}
	parent := filepath.Dir(path)
	if st, err := os.Stat(parent); err == nil && st.IsDir() {
		return mygo.Shell.OpenPath(parent)
	}
	return errors.New(tUI("att.err_reveal_path"))
}

// RevealAuthorizedFile validates rawPath strictly against the user's authorized directories and
// sensitive blocklist before revealing it in Finder (macOS) or Explorer/File Manager (Windows/Linux).
// It never executes binaries/scripts; if RevealItem fails, fallback only opens a directory verified
// to remain strictly inside the user's authorized directories.
func (sh *ShellUI) RevealAuthorizedFile(rawPath string) error {
	if sh == nil || sh.App == nil {
		return errors.New(trPeek(sh, "att.err_app_uninit"))
	}
	resolved, err := sh.App.ResolveAuthorizedPathForReveal(rawPath)
	if err != nil {
		return err
	}
	if sh.RevealLocalPath != nil {
		return sh.RevealLocalPath(resolved)
	}
	if err := mygo.Shell.RevealItem(resolved); err == nil {
		return nil
	}
	if st, sErr := os.Stat(resolved); sErr == nil && st.IsDir() {
		return mygo.Shell.OpenPath(resolved)
	}
	parent := filepath.Dir(resolved)
	if verifiedParent, pErr := sh.App.ResolveAuthorizedPathForReveal(parent); pErr == nil {
		if st, sErr := os.Stat(verifiedParent); sErr == nil && st.IsDir() {
			return mygo.Shell.OpenPath(verifiedParent)
		}
	}
	return errors.New(trPeek(sh, "att.err_reveal_file"))
}

func defaultReadClipboardFiles() ([]string, error) {
	return mygo.Clipboard.ReadFiles()
}

func defaultReadClipboardImage() []byte {
	return mygo.Clipboard.ReadImage()
}

// --- Thumbnail & Draft Bitmap Cache on ShellUI (with strict userID isolation & pixel release) ---

func (sh *ShellUI) clearAttachmentBitmaps() {
	if sh == nil {
		return
	}
	sh.attBmpMu.Lock()
	oldThumbs := sh.attThumbBitmaps
	oldDrafts := sh.draftThumbBitmaps
	sh.attThumbBitmaps = make(map[string]*ui.Bitmap)
	sh.attThumbBotIDs = make(map[string]string)
	sh.draftThumbBitmaps = make(map[string]*ui.Bitmap)
	sh.draftThumbBotIDs = make(map[string]string)
	sh.attBmpUserID = ""
	sh.attBmpMu.Unlock()

	for _, bmp := range oldThumbs {
		if bmp != nil {
			bmp.ReleasePixels()
		}
	}
	for _, bmp := range oldDrafts {
		if bmp != nil {
			bmp.ReleasePixels()
		}
	}
}

func (sh *ShellUI) releaseDraftBitmap(localID string) {
	if sh == nil || localID == "" {
		return
	}
	sh.attBmpMu.Lock()
	bmp := sh.draftThumbBitmaps[localID]
	delete(sh.draftThumbBitmaps, localID)
	delete(sh.draftThumbBotIDs, localID)
	sh.attBmpMu.Unlock()
	if bmp != nil {
		bmp.ReleasePixels()
	}
}

func (sh *ShellUI) clearDraftBitmapsForBot(botID string) {
	if sh == nil || botID == "" {
		return
	}
	var release []*ui.Bitmap
	sh.attBmpMu.Lock()
	for k, bID := range sh.draftThumbBotIDs {
		if bID == botID {
			if bmp := sh.draftThumbBitmaps[k]; bmp != nil {
				release = append(release, bmp)
			}
			delete(sh.draftThumbBitmaps, k)
			delete(sh.draftThumbBotIDs, k)
		}
	}
	sh.attBmpMu.Unlock()
	for _, bmp := range release {
		bmp.ReleasePixels()
	}
}

func (sh *ShellUI) clearBotAttachmentBitmaps(botID string) {
	if sh == nil || botID == "" {
		return
	}
	var release []*ui.Bitmap
	sh.attBmpMu.Lock()
	for k, bID := range sh.attThumbBotIDs {
		if bID == botID {
			if bmp := sh.attThumbBitmaps[k]; bmp != nil {
				release = append(release, bmp)
			}
			delete(sh.attThumbBitmaps, k)
			delete(sh.attThumbBotIDs, k)
		}
	}
	for k, bID := range sh.draftThumbBotIDs {
		if bID == botID {
			if bmp := sh.draftThumbBitmaps[k]; bmp != nil {
				release = append(release, bmp)
			}
			delete(sh.draftThumbBitmaps, k)
			delete(sh.draftThumbBotIDs, k)
		}
	}
	sh.attBmpMu.Unlock()
	for _, bmp := range release {
		bmp.ReleasePixels()
	}
}

func (sh *ShellUI) decodedAttachmentThumbBitmap(att protocol.AttachmentDTO) *ui.Bitmap {
	if sh == nil || sh.App == nil || att.ID == "" || att.Kind != protocol.AttachmentKindImage {
		return nil
	}
	uid := sh.App.CurrentUserID()
	if uid == "" {
		return nil
	}

	sh.attBmpMu.Lock()
	if sh.attBmpUserID != "" && sh.attBmpUserID != uid {
		oldThumbs := sh.attThumbBitmaps
		oldDrafts := sh.draftThumbBitmaps
		sh.attThumbBitmaps = make(map[string]*ui.Bitmap)
		sh.attThumbBotIDs = make(map[string]string)
		sh.draftThumbBitmaps = make(map[string]*ui.Bitmap)
		sh.draftThumbBotIDs = make(map[string]string)
		sh.attBmpUserID = uid
		sh.attBmpMu.Unlock()
		for _, bmp := range oldThumbs {
			if bmp != nil {
				bmp.ReleasePixels()
			}
		}
		for _, bmp := range oldDrafts {
			if bmp != nil {
				bmp.ReleasePixels()
			}
		}
	} else {
		if sh.attThumbBitmaps == nil {
			sh.attThumbBitmaps = make(map[string]*ui.Bitmap)
		}
		if sh.attThumbBotIDs == nil {
			sh.attThumbBotIDs = make(map[string]string)
		}
		sh.attBmpUserID = uid
		if bmp, ok := sh.attThumbBitmaps[att.ID]; ok && bmp != nil {
			sh.attBmpMu.Unlock()
			return bmp
		}
		sh.attBmpMu.Unlock()
	}

	raw, ok := sh.App.GetCachedThumbnail(att.ID)
	if !ok || len(raw) == 0 {
		return nil
	}
	bmp, err := ui.DecodeBitmapScaled(raw, 256)
	if err != nil || bmp == nil {
		return nil
	}
	sh.attBmpMu.Lock()
	if sh.attBmpUserID != uid {
		sh.attBmpMu.Unlock()
		bmp.ReleasePixels()
		return nil
	}
	if sh.attThumbBitmaps == nil {
		sh.attThumbBitmaps = make(map[string]*ui.Bitmap)
	}
	if sh.attThumbBotIDs == nil {
		sh.attThumbBotIDs = make(map[string]string)
	}
	sh.attThumbBitmaps[att.ID] = bmp
	sh.attThumbBotIDs[att.ID] = att.BotID
	sh.attBmpMu.Unlock()
	return bmp
}

func (sh *ShellUI) decodedDraftThumbBitmap(item model.DraftAttachment) *ui.Bitmap {
	if sh == nil || sh.App == nil || item.Kind != protocol.AttachmentKindImage {
		return nil
	}
	uid := sh.App.CurrentUserID()
	if uid == "" {
		return nil
	}
	if item.DTO != nil && item.DTO.ID != "" {
		if bmp := sh.decodedAttachmentThumbBitmap(*item.DTO); bmp != nil {
			return bmp
		}
	}
	if len(item.LocalBytes) == 0 {
		return nil
	}
	key := item.LocalID
	if key == "" {
		return nil
	}
	sh.attBmpMu.Lock()
	if sh.attBmpUserID != "" && sh.attBmpUserID != uid {
		oldThumbs := sh.attThumbBitmaps
		oldDrafts := sh.draftThumbBitmaps
		sh.attThumbBitmaps = make(map[string]*ui.Bitmap)
		sh.attThumbBotIDs = make(map[string]string)
		sh.draftThumbBitmaps = make(map[string]*ui.Bitmap)
		sh.draftThumbBotIDs = make(map[string]string)
		sh.attBmpUserID = uid
		sh.attBmpMu.Unlock()
		for _, bmp := range oldThumbs {
			if bmp != nil {
				bmp.ReleasePixels()
			}
		}
		for _, bmp := range oldDrafts {
			if bmp != nil {
				bmp.ReleasePixels()
			}
		}
	} else {
		if sh.draftThumbBitmaps == nil {
			sh.draftThumbBitmaps = make(map[string]*ui.Bitmap)
		}
		if sh.draftThumbBotIDs == nil {
			sh.draftThumbBotIDs = make(map[string]string)
		}
		sh.attBmpUserID = uid
		if bmp, ok := sh.draftThumbBitmaps[key]; ok && bmp != nil {
			sh.attBmpMu.Unlock()
			return bmp
		}
		sh.attBmpMu.Unlock()
	}

	bmp, err := ui.DecodeBitmapScaled(item.LocalBytes, 160)
	if err != nil || bmp == nil {
		return nil
	}
	sh.attBmpMu.Lock()
	if sh.attBmpUserID != uid {
		sh.attBmpMu.Unlock()
		bmp.ReleasePixels()
		return nil
	}
	if sh.draftThumbBitmaps == nil {
		sh.draftThumbBitmaps = make(map[string]*ui.Bitmap)
	}
	if sh.draftThumbBotIDs == nil {
		sh.draftThumbBotIDs = make(map[string]string)
	}
	sh.draftThumbBitmaps[key] = bmp
	sh.draftThumbBotIDs[key] = item.BotID
	sh.attBmpMu.Unlock()
	return bmp
}

// --- Window-Scoped Native Image Lightbox ---

const (
	lightboxMinZoom float32 = 0.5
	lightboxMaxZoom float32 = 3.0
)

type lightboxState struct {
	open    *ui.Signal[bool]
	items   *ui.Signal[[]protocol.AttachmentDTO]
	index   *ui.Signal[int]
	zoom    *ui.Signal[float32]
	panX    *ui.Signal[float32]
	panY    *ui.Signal[float32]
	loading *ui.Signal[bool]
	errMsg  *ui.Signal[string]
	bitmap  *ui.Signal[*ui.Bitmap]

	mu  sync.Mutex
	gen uint64
}

func newLightboxState() *lightboxState {
	return &lightboxState{
		open:    ui.NewSignal(false),
		items:   ui.NewSignalFunc([]protocol.AttachmentDTO(nil), nil),
		index:   ui.NewSignal(0),
		zoom:    ui.NewSignal[float32](1.0),
		panX:    ui.NewSignal[float32](0),
		panY:    ui.NewSignal[float32](0),
		loading: ui.NewSignal(false),
		errMsg:  ui.NewSignal(""),
		bitmap:  ui.NewSignalFunc[*ui.Bitmap](nil, nil),
	}
}

func (lb *lightboxState) replaceBitmapOnUI(next *ui.Bitmap) {
	prev := lb.bitmap.Peek()
	lb.bitmap.Set(next)
	if prev != nil && prev != next {
		prev.ReleasePixels()
	}
}

func clampLightboxPan(x, y, zoom float32) (float32, float32) {
	if zoom <= 1.0 {
		return 0, 0
	}
	maxX := 340*(zoom-1.0) + 120
	maxY := 260*(zoom-1.0) + 120
	if x > maxX {
		x = maxX
	} else if x < -maxX {
		x = -maxX
	}
	if y > maxY {
		y = maxY
	} else if y < -maxY {
		y = -maxY
	}
	return x, y
}

func (lb *lightboxState) resetPan() {
	if lb == nil {
		return
	}
	lb.panX.Set(0)
	lb.panY.Set(0)
}

func (lb *lightboxState) SetPan(x, y float32) {
	if lb == nil {
		return
	}
	cx, cy := clampLightboxPan(x, y, lb.zoom.Peek())
	lb.panX.Set(cx)
	lb.panY.Set(cy)
}

func (lb *lightboxState) PanBy(dx, dy float32) {
	if lb == nil || lb.zoom.Peek() <= 1.0 {
		return
	}
	lb.SetPan(lb.panX.Peek()+dx, lb.panY.Peek()+dy)
}

func (lb *lightboxState) Open(sh *ShellUI, items []protocol.AttachmentDTO, idx int) {
	if lb == nil || len(items) == 0 {
		return
	}
	if idx < 0 || idx >= len(items) {
		idx = 0
	}
	cp := append([]protocol.AttachmentDTO(nil), items...)
	lb.items.Set(cp)
	lb.index.Set(idx)
	lb.zoom.Set(1.0)
	lb.resetPan()
	lb.errMsg.Set("")
	lb.open.Set(true)
	lb.loadCurrent(sh, cp[idx])
}

func (lb *lightboxState) Close() {
	if lb == nil {
		return
	}
	lb.mu.Lock()
	lb.gen++
	lb.mu.Unlock()
	lb.open.Set(false)
	lb.loading.Set(false)
	lb.errMsg.Set("")
	lb.zoom.Set(1.0)
	lb.resetPan()
	lb.items.Set(nil)
	lb.replaceBitmapOnUI(nil)
}

func (lb *lightboxState) CloseIfBot(botID string) {
	if lb == nil || botID == "" || !lb.open.Peek() {
		return
	}
	for _, it := range lb.items.Peek() {
		if it.BotID == botID {
			lb.Close()
			return
		}
	}
}

func (lb *lightboxState) Step(sh *ShellUI, delta int) {
	if lb == nil || !lb.open.Peek() {
		return
	}
	items := lb.items.Peek()
	if len(items) <= 1 {
		return
	}
	nextIdx := (lb.index.Peek() + delta) % len(items)
	if nextIdx < 0 {
		nextIdx += len(items)
	}
	lb.index.Set(nextIdx)
	lb.zoom.Set(1.0)
	lb.resetPan()
	lb.errMsg.Set("")
	lb.loadCurrent(sh, items[nextIdx])
}

func (lb *lightboxState) AdjustZoom(delta float32) {
	if lb == nil {
		return
	}
	next := lb.zoom.Peek() + delta
	if next < lightboxMinZoom {
		next = lightboxMinZoom
	}
	if next > lightboxMaxZoom {
		next = lightboxMaxZoom
	}
	next = float32(math.Round(float64(next)*100) / 100)
	lb.zoom.Set(next)
	if next <= 1.0 {
		lb.resetPan()
	} else {
		cx, cy := clampLightboxPan(lb.panX.Peek(), lb.panY.Peek(), next)
		lb.panX.Set(cx)
		lb.panY.Set(cy)
	}
}

func (lb *lightboxState) ResetZoom() {
	if lb == nil {
		return
	}
	lb.zoom.Set(1.0)
	lb.resetPan()
}

func (lb *lightboxState) loadCurrent(sh *ShellUI, att protocol.AttachmentDTO) {
	if lb == nil || sh == nil || sh.App == nil {
		return
	}
	lb.mu.Lock()
	lb.gen++
	myGen := lb.gen
	lb.mu.Unlock()

	startUID := sh.App.CurrentUserID()
	lb.loading.Set(true)
	lb.errMsg.Set("")
	lb.replaceBitmapOnUI(nil)

	// Fast fallback preview using cached thumbnail while full original loads.
	if rawThumb, ok := sh.App.GetCachedThumbnail(att.ID); ok && len(rawThumb) > 0 {
		if thumbBmp, err := ui.DecodeBitmapScaled(rawThumb, 1024); err == nil && thumbBmp != nil {
			lb.replaceBitmapOnUI(thumbBmp)
		}
	}

	go func(a protocol.AttachmentDTO, gen uint64, uid string) {
		data, _, err := sh.App.FetchAttachmentContent(context.Background(), a)
		if err != nil {
			sh.App.RunOnUI(func() {
				lb.mu.Lock()
				stale := lb.gen != gen || sh.App.CurrentUserID() != uid || !lb.open.Peek()
				lb.mu.Unlock()
				if stale {
					return
				}
				lb.loading.Set(false)
				if lb.bitmap.Peek() == nil {
					lb.errMsg.Set(trPeek(sh, "att.err_load_original"))
				}
			})
			return
		}
		bmp, decErr := ui.DecodeBitmapScaled(data, 2400)
		sh.App.RunOnUI(func() {
			lb.mu.Lock()
			stale := lb.gen != gen || sh.App.CurrentUserID() != uid || !lb.open.Peek()
			lb.mu.Unlock()
			if stale {
				if bmp != nil {
					bmp.ReleasePixels()
				}
				return
			}
			lb.loading.Set(false)
			if decErr != nil || bmp == nil {
				if lb.bitmap.Peek() == nil {
					lb.errMsg.Set(trPeek(sh, "att.err_decode_image"))
				}
				return
			}
			lb.replaceBitmapOnUI(bmp)
		})
	}(att, myGen, startUID)
}

// --- Attachment Save & Open Helpers ---

func saveAttachmentToUserPath(sh *ShellUI, att protocol.AttachmentDTO) {
	if sh == nil || sh.App == nil || att.ID == "" {
		return
	}
	startUID := sh.App.CurrentUserID()
	if startUID == "" {
		return
	}
	picker := sh.SaveAttachmentFile
	if picker == nil {
		picker = defaultSaveAttachmentFile
	}
	toastSaveErr := func(descKey string) {
		if sh.App.OnToast != nil {
			sh.App.RunOnUI(func() {
				if sh.App.CurrentUserID() == startUID {
					sh.App.OnToast(trPeek(sh, "att.toast_save_failed"), trPeek(sh, descKey), "error")
				}
			})
		}
	}
	go func(a protocol.AttachmentDTO, uid string) {
		targetPath, err := picker(a.Filename)
		if err != nil || strings.TrimSpace(targetPath) == "" {
			return
		}
		if sh.App.CurrentUserID() != uid {
			return
		}
		data, _, err := sh.App.FetchAttachmentContent(context.Background(), a)
		if err != nil {
			toastSaveErr("att.err_download_att")
			return
		}
		if sh.App.CurrentUserID() != uid {
			return
		}
		dir := filepath.Dir(targetPath)
		if err := os.MkdirAll(dir, 0o755); err != nil {
			toastSaveErr("att.err_create_dir")
			return
		}
		tmp, err := os.CreateTemp(dir, ".fairy-save-*")
		if err != nil {
			toastSaveErr("att.err_write_target")
			return
		}
		tmpPath := tmp.Name()
		if _, err := tmp.Write(data); err != nil {
			_ = tmp.Close()
			_ = os.Remove(tmpPath)
			toastSaveErr("att.err_write_disk")
			return
		}
		if err := tmp.Close(); err != nil {
			_ = os.Remove(tmpPath)
			toastSaveErr("att.err_write_retry")
			return
		}
		_ = os.Chmod(tmpPath, 0o600)
		if sh.App.CurrentUserID() != uid {
			_ = os.Remove(tmpPath)
			return
		}
		if err := os.Rename(tmpPath, targetPath); err != nil {
			_ = os.Remove(tmpPath)
			toastSaveErr("att.err_save_path")
			return
		}
		if sh.App.OnToast != nil {
			sh.App.RunOnUI(func() {
				if sh.App.CurrentUserID() == uid {
					sh.App.OnToast(trPeek(sh, "common.saved"), filepath.Base(targetPath), "success")
				}
			})
		}
	}(att, startUID)
}

func openAttachmentInDefaultApp(sh *ShellUI, att protocol.AttachmentDTO) {
	if sh == nil || sh.App == nil || att.ID == "" {
		return
	}
	startUID := sh.App.CurrentUserID()
	if startUID == "" {
		return
	}
	opener := sh.OpenLocalFile
	if opener == nil {
		opener = defaultOpenLocalFile
	}
	go func(a protocol.AttachmentDTO, uid string) {
		localPath, err := sh.App.DownloadAttachmentToCacheFile(context.Background(), a)
		if err != nil {
			if sh.App.OnToast != nil && sh.App.CurrentUserID() == uid {
				sh.App.RunOnUI(func() {
					if sh.App.CurrentUserID() == uid {
						sh.App.OnToast(trPeek(sh, "att.toast_open_failed"), trPeek(sh, "att.err_download_cache"), "error")
					}
				})
			}
			return
		}
		if sh.App.CurrentUserID() != uid {
			return
		}
		if err := opener(localPath); err != nil && sh.App.OnToast != nil && sh.App.CurrentUserID() == uid {
			sh.App.RunOnUI(func() {
				if sh.App.CurrentUserID() == uid {
					sh.App.OnToast(trPeek(sh, "att.toast_open_failed"), trPeek(sh, "att.err_open_default_app"), "error")
				}
			})
		}
	}(att, startUID)
}

// --- Document Badge & Helpers ---

func attachmentFileBadge(filename string) (badge string, accent s.Color) {
	return attachmentFileBadgeForSurface(filename, false)
}

// attachmentFileBadgeOnWhiteSurface returns a single static high-contrast dark foreground
// color for document extension badges rendered on the near-white RGBA(255,255,255,0.92)
// badge background inside user message bubbles (both Light and Dark themes, >= WCAG AA 4.5:1
// across all 11 calibrated user bubble colors).
func attachmentFileBadgeOnWhiteSurface(filename string) (badge string, accent s.Color) {
	return attachmentFileBadgeForSurface(filename, true)
}

func attachmentFileBadgeForSurface(filename string, onWhiteSurface bool) (badge string, accent s.Color) {
	ext := strings.ToLower(strings.TrimPrefix(filepath.Ext(filename), "."))
	switch ext {
	case "pdf":
		if onWhiteSurface {
			return "PDF", s.Hex("#B91C1C")
		}
		return "PDF", s.LightDark(s.Hex("#DC2626"), s.Hex("#F87171"))
	case "docx", "doc", "rtf":
		if onWhiteSurface {
			return strings.ToUpper(ext), s.Hex("#1D4ED8")
		}
		return strings.ToUpper(ext), s.LightDark(s.Hex("#2563EB"), s.Hex("#60A5FA"))
	case "xlsx", "xls", "csv":
		if onWhiteSurface {
			return strings.ToUpper(ext), s.Hex("#047857")
		}
		return strings.ToUpper(ext), s.LightDark(s.Hex("#059669"), s.Hex("#34D399"))
	case "pptx", "ppt":
		if onWhiteSurface {
			return strings.ToUpper(ext), s.Hex("#9A3412")
		}
		return strings.ToUpper(ext), s.LightDark(s.Hex("#EA580C"), s.Hex("#FB923C"))
	case "md", "markdown":
		if onWhiteSurface {
			return "MD", s.Hex("#6D28D9")
		}
		return "MD", s.LightDark(s.Hex("#7C3AED"), s.Hex("#A78BFA"))
	case "json", "yaml", "yml", "xml", "toml":
		if onWhiteSurface {
			return strings.ToUpper(ext), s.Hex("#92400E")
		}
		return strings.ToUpper(ext), s.LightDark(s.Hex("#D97706"), s.Hex("#FBBF24"))
	case "go", "py", "ts", "tsx", "js", "jsx", "rs", "java", "c", "cpp", "sh", "sql":
		if onWhiteSurface {
			return strings.ToUpper(ext), s.Hex("#0F766E")
		}
		return strings.ToUpper(ext), s.LightDark(s.Hex("#0F766E"), s.Hex("#2DD4BF"))
	case "txt", "log":
		if onWhiteSurface {
			return "TXT", s.Hex("#404040")
		}
		return "TXT", s.LightDark(s.Hex("#555555"), s.Hex("#9E9E9E"))
	default:
		lbl := "FILE"
		if ext != "" && len(ext) <= 4 {
			lbl = strings.ToUpper(ext)
		}
		if onWhiteSurface {
			return lbl, s.Hex("#404040")
		}
		return lbl, s.LightDark(s.Hex("#555555"), s.Hex("#9E9E9E"))
	}
}

// --- Composer Pending Attachment Queue & Pre-Send Warnings ---

func localizeAttachmentWarning(sh *ShellUI, raw string) string {
	w := strings.TrimSpace(raw)
	switch w {
	case "":
		return ""
	case protocol.ScannedPDFUnreadableWarning:
		return tr(sh, "att.scanned_pdf_unreadable")
	case protocol.DocumentTruncatedNotice:
		return tr(sh, "att.doc_truncated")
	default:
		return w
	}
}

func renderComposerAttachmentQueue(sh *ShellUI, botID string, bs *model.BotChatState) {
	if bs == nil {
		return
	}
	ui.Show(func() bool { return len(bs.DraftAttachments.Get()) > 0 }, func() {
		ui.Column().Label(trFn(sh, "att.queue_a11y")).Style(
			s.Width(s.Fill),
			s.Padding(10, 12, 4, 12),
			s.Gap(6),
		).Children(func() {
			ui.Row().Style(
				s.Width(s.Fill),
				s.Wrap(true),
				s.Gap(8),
				s.Align(s.Center),
			).Children(func() {
				ui.Dynamic(func() {
					_ = activeUILang(sh)
					items := bs.DraftAttachments.Get()
					_ = sh.App.AttachmentThumbVersion.Get()
					for _, item := range items {
						it := item
						if it.Kind == protocol.AttachmentKindImage {
							renderDraftImageTile(sh, botID, it)
						} else {
							renderDraftDocCapsule(sh, botID, it)
						}
					}
				})
			})

			// Surface real parse warnings, non-vision scanned PDF readability notices, and truncation notices cleanly
			ui.Dynamic(func() {
				_ = activeUILang(sh)
				items := bs.DraftAttachments.Get()
				visionOK := sh.App.ActiveModelSupportsVision.Get()
				var warnNotices []string
				seenWarn := make(map[string]struct{})
				addWarn := func(msg string) {
					msg = strings.TrimSpace(msg)
					if msg == "" {
						return
					}
					if _, exists := seenWarn[msg]; !exists {
						seenWarn[msg] = struct{}{}
						warnNotices = append(warnNotices, msg)
					}
				}
				var hasTruncated bool
				for _, it := range items {
					if it.DTO != nil {
						if w := localizeAttachmentWarning(sh, it.DTO.ParseWarning); w != "" {
							addWarn(w)
						} else if !visionOK && it.DTO.IsScannedPDF {
							addWarn(tr(sh, "att.scanned_pdf_unreadable"))
						}
						if it.DTO.ExtractedTruncated {
							hasTruncated = true
						}
					}
				}
				for _, w := range warnNotices {
					flatInlineNotice(memoryWarnColor(), warnSoftColor(), w)
				}
				if hasTruncated {
					flatInlineNotice(s.Palette.TextMuted, subtleFillColor(), tr(sh, "att.doc_truncated"))
				}
			})
		})
	})
}

func renderDraftImageTile(sh *ShellUI, botID string, item model.DraftAttachment) {
	bmp := sh.decodedDraftThumbBitmap(item)
	ui.Box().Label(trf(sh, "att.draft_img_a11y", item.Filename)).Style(
		s.Size(56),
		s.Radius(10),
		s.Background(hoverSurfaceColor()),
		s.BorderWidth(1),
		s.BorderColor(elevatedBorderColor()),
		s.Overflow(s.Clip),
		s.NoShrink(true),
	).Children(func() {
		if bmp != nil {
			ui.Image(bmp).Fit(ui.Cover).Style(s.Size(56), s.Radius(10))
		} else {
			ui.Box().Style(s.Size(56), s.Align(s.Center), s.Justify(s.Center)).Children(func() {
				renderIcon(sh, "photo", svgImageFile, 20, textTertiaryColor())
			})
		}

		if item.Status == model.DraftAttachmentUploading {
			ui.Box().Style(
				s.Position(s.Absolute),
				s.Top(0), s.Left(0), s.Right(0), s.Bottom(0),
				s.Background(s.RGBA(0, 0, 0, 0.44)),
				s.Align(s.Center),
				s.Justify(s.Center),
			).Children(func() {
				ui.Text(tr(sh, "att.uploading")).Style(s.FontSize(10), s.FontWeight(s.Medium), s.TextColor(s.Hex("#FFFFFF")))
			})
		} else if item.Status == model.DraftAttachmentFailed {
			ui.ButtonBase().
				Label(trf(sh, "att.retry_upload_a11y", item.Filename)).
				Tooltip(tr(sh, "att.upload_failed_tip")).
				Style(
					s.Position(s.Absolute),
					s.Top(0), s.Left(0), s.Right(0), s.Bottom(0),
					s.Background(s.RGBA(185, 28, 28, 0.78)),
					s.Align(s.Center),
					s.Justify(s.Center),
				).
				OnClick(func() {
					go func() {
						_ = sh.App.RetryDraftAttachment(context.Background(), botID, item.LocalID)
					}()
				}).
				Children(func() {
					ui.Text(tr(sh, "common.retry")).Style(s.FontSize(10.5), s.FontWeight(s.Semibold), s.TextColor(s.Hex("#FFFFFF")))
				})
		}

		ui.ButtonBase().
			Label(trf(sh, "att.remove_att_a11y", item.Filename)).
			Tooltip(tr(sh, "common.remove")).
			Style(
				s.Position(s.Absolute),
				s.Top(3), s.Right(3),
				s.Size(18),
				s.Radius(999),
				s.Background(s.RGBA(0, 0, 0, 0.62)),
				s.Align(s.Center),
				s.Justify(s.Center),
				s.Hover(s.Background(s.RGBA(0, 0, 0, 0.82))),
			).
			OnClick(func() {
				sh.releaseDraftBitmap(item.LocalID)
				sh.App.RemoveDraftAttachment(context.Background(), botID, item.LocalID)
			}).
			Children(func() {
				renderIcon(sh, "xmark", svgClose, 9.5, s.Hex("#FFFFFF"))
			})
	})
}

func renderDraftDocCapsule(sh *ShellUI, botID string, item model.DraftAttachment) {
	badge, badgeCol := attachmentFileBadge(item.Filename)
	ui.Row().Label(trf(sh, "att.draft_doc_a11y", item.Filename)).Style(
		s.Height(56),
		s.MaxWidth(220),
		s.Padding(6, 8, 6, 10),
		s.Radius(10),
		s.Background(hoverSurfaceColor()),
		s.BorderWidth(1),
		s.BorderColor(elevatedBorderColor()),
		s.Align(s.Center),
		s.Gap(8),
		s.NoShrink(true),
	).Children(func() {
		ui.Box().Style(
			s.Size(34),
			s.Radius(8),
			s.Background(elevatedSurfaceColor()),
			s.BorderWidth(1),
			s.BorderColor(elevatedBorderColor()),
			s.Align(s.Center),
			s.Justify(s.Center),
			s.NoShrink(true),
		).Children(func() {
			ui.Text(badge).Style(s.FontSize(9.5), s.FontWeight(s.Semibold), s.TextColor(badgeCol))
		})

		ui.Column().Style(s.Grow(1), s.MinWidth(0), s.Gap(2)).Children(func() {
			ui.Text(truncateText(item.Filename, 22)).Style(
				s.FontSize(12),
				s.FontWeight(s.Medium),
				s.TextColor(s.Palette.Text),
				s.SingleLine(true),
			)
			switch item.Status {
			case model.DraftAttachmentUploading:
				ui.Text(tr(sh, "att.uploading_ellipsis")).Style(s.FontSize(10.5), s.TextColor(s.Palette.TextMuted))
			case model.DraftAttachmentFailed:
				ui.Row().Style(s.Align(s.Center), s.Gap(6)).Children(func() {
					ui.Text(tr(sh, "att.upload_failed")).Style(s.FontSize(10.5), s.TextColor(s.Palette.Danger))
					textLinkBtn(tr(sh, "common.retry"), s.Palette.Accent, func() {
						go func() {
							_ = sh.App.RetryDraftAttachment(context.Background(), botID, item.LocalID)
						}()
					}).Label(trf(sh, "att.retry_upload_a11y", item.Filename))
				})
			default:
				ui.Text(model.FormatAttachmentSize(item.SizeBytes)).Style(
					s.FontSize(10.5),
					s.TextColor(textTertiaryColor()),
					tnumAttr(),
				)
			}
		})

		ui.ButtonBase().
			Label(trf(sh, "att.remove_att_a11y", item.Filename)).
			Tooltip(tr(sh, "common.remove")).
			Style(
				s.Size(20),
				s.Radius(999),
				s.Align(s.Center),
				s.Justify(s.Center),
				s.Hover(s.Background(subtleFillColor())),
				s.NoShrink(true),
			).
			OnClick(func() {
				sh.releaseDraftBitmap(item.LocalID)
				sh.App.RemoveDraftAttachment(context.Background(), botID, item.LocalID)
			}).
			Children(func() {
				renderIcon(sh, "xmark", svgClose, 10, textTertiaryColor())
			})
	})
}

// --- Timeline Message Attachments (Image Grid + Document Capsules) ---

func splitMessageAttachments(atts []protocol.AttachmentDTO) (images []protocol.AttachmentDTO, docs []protocol.AttachmentDTO) {
	for _, a := range atts {
		if a.Kind == protocol.AttachmentKindImage {
			images = append(images, a)
		} else {
			docs = append(docs, a)
		}
	}
	return images, docs
}

func renderMessageAttachments(
	sh *ShellUI,
	bot protocol.BotDTO,
	atts []protocol.AttachmentDTO,
	onAccentBubble bool,
	bindings chatViewBindings,
) {
	if len(atts) == 0 {
		return
	}
	images, docs := splitMessageAttachments(atts)

	if len(images) > 0 {
		renderTimelineImageGrid(sh, bot.ID, images, bindings)
	}
	if len(docs) > 0 {
		ui.Column().Style(s.Width(s.Fill), s.Gap(6)).Children(func() {
			for _, d := range docs {
				renderTimelineDocCapsule(sh, d, onAccentBubble)
			}
		})
	}
}

func renderTimelineImageGrid(sh *ShellUI, botID string, images []protocol.AttachmentDTO, bindings chatViewBindings) {
	n := len(images)
	var tileW, tileH, radius float32
	switch {
	case n == 1:
		tileW, tileH, radius = 240, 180, 12
	case n == 2:
		tileW, tileH, radius = 132, 132, 10
	default:
		tileW, tileH, radius = 96, 96, 10
	}

	ui.Row().Label(trFn(sh, "att.image_grid_a11y")).Style(
		s.Wrap(true),
		s.Gap(6),
		s.MaxWidth(310),
	).Children(func() {
		for idx, img := range images {
			i := idx
			a := img
			sh.App.EnsureThumbnailLoaded(botID, a)

			ui.ButtonBase().
				Label(trfFn(sh, "att.view_image_a11y", a.Filename)).
				Tooltip(trFn(sh, "att.view_image_tip")).
				Style(
					s.Width(tileW),
					s.Height(tileH),
					s.Radius(radius),
					s.Background(s.RGBA(0, 0, 0, 0.14)),
					s.Overflow(s.Clip),
					s.Hover(s.Opacity(0.92)),
					pressScaleAttr(),
					ui.Animate(&ui.Transition{Opacity: true, Pose: true, Animation: animPress120}),
				).
				OnClick(func() {
					if bindings.Lightbox != nil {
						bindings.Lightbox.Open(sh, images, i)
					}
				}).
				Children(func() {
					ui.Dynamic(func() {
						_ = activeUILang(sh)
						_ = sh.App.AttachmentThumbVersion.Get()
						if bmp := sh.decodedAttachmentThumbBitmap(a); bmp != nil {
							ui.Image(bmp).Fit(ui.Cover).Style(s.Width(tileW), s.Height(tileH), s.Radius(radius))
							return
						}
						ui.Column().Style(
							s.Width(tileW),
							s.Height(tileH),
							s.Align(s.Center),
							s.Justify(s.Center),
							s.Gap(4),
						).Children(func() {
							renderIcon(sh, "photo", svgImageFile, 22, s.RGBA(255, 255, 255, 0.78))
							ui.Text(tr(sh, "common.loading")).Style(s.FontSize(10.5), s.TextColor(s.RGBA(255, 255, 255, 0.78)))
						})
					})
				})
		}
	})
}

func renderTimelineDocCapsule(sh *ShellUI, doc protocol.AttachmentDTO, onAccentBubble bool) {
	badge, badgeCol := attachmentFileBadge(doc.Filename)
	if onAccentBubble {
		badge, badgeCol = attachmentFileBadgeOnWhiteSurface(doc.Filename)
	}

	cardBg := elevatedSurfaceColor()
	cardBorder := elevatedBorderColor()
	titleCol := s.Palette.Text
	metaCol := s.Palette.TextMuted
	actionCol := s.Palette.Accent
	badgeBg := hoverSurfaceColor()
	if onAccentBubble {
		cardBg = s.RGBA(255, 255, 255, 0.16)
		cardBorder = s.RGBA(255, 255, 255, 0.24)
		titleCol = s.Hex("#FFFFFF")
		metaCol = s.RGBA(255, 255, 255, 0.82)
		actionCol = s.Hex("#FFFFFF")
		badgeBg = s.RGBA(255, 255, 255, 0.92)
	}

	ui.Column().Label(trfFn(sh, "att.doc_att_a11y", doc.Filename)).Style(
		s.MaxWidth(340),
		s.Padding(8, 10),
		s.Radius(10),
		s.Background(cardBg),
		s.BorderWidth(1),
		s.BorderColor(cardBorder),
		s.Gap(5),
	).Children(func() {
		ui.Row().Style(s.Width(s.Fill), s.Align(s.Center), s.Gap(8)).Children(func() {
			ui.ButtonBase().
				Label(trfFn(sh, "att.open_doc_a11y", doc.Filename)).
				Tooltip(trFn(sh, "att.open_doc_tip")).
				Style(s.Grow(1), s.MinWidth(0), s.Align(s.Center), s.Gap(8)).
				OnClick(func() {
					openAttachmentInDefaultApp(sh, doc)
				}).
				Children(func() {
					ui.Row().Style(s.Width(s.Fill), s.Align(s.Center), s.Gap(8)).Children(func() {
						ui.Box().Style(
							s.Size(32),
							s.Radius(7),
							s.Background(badgeBg),
							s.Align(s.Center),
							s.Justify(s.Center),
							s.NoShrink(true),
						).Children(func() {
							ui.Text(badge).Style(s.FontSize(9.5), s.FontWeight(s.Semibold), s.TextColor(badgeCol))
						})
						ui.Column().Style(s.Grow(1), s.MinWidth(0), s.Gap(1)).Children(func() {
							ui.Text(truncateText(doc.Filename, 30)).Style(
								s.FontSize(12.5),
								s.FontWeight(s.Medium),
								s.TextColor(titleCol),
								s.SingleLine(true),
							)
							ui.Text(model.FormatAttachmentSize(doc.SizeBytes)).Style(
								s.FontSize(11),
								s.TextColor(metaCol),
								tnumAttr(),
							)
						})
					})
				})

			ui.ButtonBase().
				Label(trfFn(sh, "att.save_doc_a11y", doc.Filename)).
				Tooltip(trFn(sh, "att.save_as")).
				Style(
					s.Padding(4, 8),
					s.Radius(7),
					s.Hover(s.Background(s.RGBA(255, 255, 255, 0.16))),
					s.NoShrink(true),
				).
				OnClick(func() {
					saveAttachmentToUserPath(sh, doc)
				}).
				Children(func() {
					ui.Text(func() string { return trLive(sh, "common.save") }).Style(s.FontSize(11.5), s.FontWeight(s.Medium), s.TextColor(actionCol))
				})
		})

		if strings.TrimSpace(doc.ParseWarning) != "" {
			ui.Text(func() string {
				_ = activeUILang(sh)
				return localizeAttachmentWarning(sh, doc.ParseWarning)
			}).Style(
				s.FontSize(11),
				s.TextColor(metaCol),
				s.LineHeight(1.35),
			)
		} else if doc.IsScannedPDF {
			ui.Show(func() bool { return !sh.App.ActiveModelSupportsVision.Get() }, func() {
				ui.Text(func() string { return trLive(sh, "att.scanned_pdf_unreadable") }).Style(
					s.FontSize(11),
					s.TextColor(metaCol),
					s.LineHeight(1.35),
				)
			})
		}
		if doc.ExtractedTruncated {
			ui.Text(func() string { return trLive(sh, "att.doc_truncated") }).Style(
				s.FontSize(11),
				s.TextColor(metaCol),
				s.LineHeight(1.35),
			)
		}
	})
}

// --- Full-Window Native Image Lightbox Overlay ---

func renderLightboxOverlay(sh *ShellUI, lb *lightboxState) {
	if lb == nil {
		return
	}
	ui.Show(lb.open, func() {
		ui.Overlay(func() {
			ui.Box().
				Label(trFn(sh, "att.lightbox_a11y")).
				Modal().
				OverlayShortcut(0, ui.KeyEscape, func() { lb.Close() }).
				OverlayShortcut(0, ui.KeyLeft, func() { lb.Step(sh, -1) }).
				OverlayShortcut(0, ui.KeyRight, func() { lb.Step(sh, 1) }).
				OnScroll(func(ev ui.ScrollEvent) bool {
					if ev.DY < 0 {
						lb.AdjustZoom(0.15)
					} else if ev.DY > 0 {
						lb.AdjustZoom(-0.15)
					}
					return true
				}).
				Style(
					s.Position(s.Absolute),
					s.Top(0), s.Left(0), s.Right(0), s.Bottom(0),
					s.ZIndex(90),
					s.Background(s.RGBA(12, 12, 12, 0.86)),
					s.Align(s.Center),
					s.Justify(s.Center),
					ui.Animate(&ui.Transition{Opacity: true, Animation: animModal200}),
					s.Enter(s.Opacity(0)),
					s.Exit(s.Opacity(0)),
				).
				OnClick(func() {
					lb.Close()
				}).
				Children(func() {
					// Top dark frosted pill toolbar (sharp contrast even over bright white zoomed images)
					ui.Row().Style(
						s.Position(s.Absolute),
						s.Top(16), s.Left(20), s.Right(20),
						s.ZIndex(92),
						s.Align(s.Center),
						s.Justify(s.SpaceBetween),
						s.Padding(6, 12),
						s.Radius(12),
						s.Background(s.RGBA(24, 24, 27, 0.78)),
						s.BorderWidth(0.5),
						s.BorderColor(s.RGBA(255, 255, 255, 0.14)),
						s.Gap(12),
					).OnClick(func() {}).Children(func() {
						// Left: filename & counter
						ui.Row().Style(s.Align(s.Center), s.Gap(10), s.MinWidth(0)).Children(func() {
							ui.Text(func() string {
								items := lb.items.Get()
								idx := lb.index.Get()
								if idx >= 0 && idx < len(items) {
									return truncateText(items[idx].Filename, 40)
								}
								return ""
							}).Style(s.FontSize(13), s.FontWeight(s.Medium), s.TextColor(s.Hex("#FFFFFF")), s.SingleLine(true))
							ui.Show(func() bool { return len(lb.items.Get()) > 1 }, func() {
								ui.Text(func() string {
									return fmt.Sprintf("%d / %d", lb.index.Get()+1, len(lb.items.Get()))
								}).Style(s.FontSize(12), s.TextColor(s.RGBA(255, 255, 255, 0.72)), tnumAttr())
							})
						})

						// Right: Vector Zoom controls, Save As, Vector Close
						ui.Dynamic(func() {
							_ = activeUILang(sh)
							ui.Row().Style(s.Align(s.Center), s.Gap(6), s.NoShrink(true)).Children(func() {
								lightboxToolbarIconBtn(sh, tr(sh, "att.zoom_out"), "minus", svgMinus, func() { lb.AdjustZoom(-0.25) })
								ui.ButtonBase().
									Label(tr(sh, "att.zoom_reset")).
									Style(
										s.Height(28),
										s.Padding(0, 9),
										s.Radius(7),
										s.Align(s.Center),
										s.Justify(s.Center),
										s.Background(s.RGBA(255, 255, 255, 0.10)),
										s.Hover(s.Background(s.RGBA(255, 255, 255, 0.20))),
									).
									OnClick(func() { lb.ResetZoom() }).
									Children(func() {
										ui.Text(func() string {
											return fmt.Sprintf("%d%%", int(math.Round(float64(lb.zoom.Get())*100)))
										}).Style(s.FontSize(12), s.FontWeight(s.Medium), s.TextColor(s.Hex("#FFFFFF")), tnumAttr())
									})
								lightboxToolbarIconBtn(sh, tr(sh, "att.zoom_in"), "plus", svgPlus, func() { lb.AdjustZoom(0.25) })
								lightboxToolbarBtn(tr(sh, "att.save_as"), tr(sh, "att.save_as_ellipsis"), func() {
									items := lb.items.Peek()
									idx := lb.index.Peek()
									if idx >= 0 && idx < len(items) {
										saveAttachmentToUserPath(sh, items[idx])
									}
								})
								lightboxToolbarIconBtn(sh, tr(sh, "att.close_preview"), "xmark", svgClose, func() { lb.Close() })
							})
						})
					})

					// Center image stage (supports drag-to-pan when zoomed > 100%)
					var dragging bool
					var dragLastX, dragLastY float32
					ui.Box().
						Label(trFn(sh, "att.stage_a11y")).
						Style(
							s.Align(s.Center),
							s.Justify(s.Center),
							s.Padding(64, 72),
						).
						OnPointer(func(ev ui.PointerEvent) {
							switch ev.Kind {
							case ui.PointerPress:
								if ev.Button == 0 && lb.zoom.Peek() > 1.0 {
									dragging = true
									dragLastX = ev.Window.X
									dragLastY = ev.Window.Y
								}
							case ui.PointerMove:
								if dragging {
									dx := ev.Window.X - dragLastX
									dy := ev.Window.Y - dragLastY
									dragLastX = ev.Window.X
									dragLastY = ev.Window.Y
									lb.PanBy(dx, dy)
								}
							case ui.PointerRelease, ui.PointerCancel:
								dragging = false
							}
						}).
						OnClick(func() {}).
						Children(func() {
							ui.Dynamic(func() {
								_ = activeUILang(sh)
								bmp := lb.bitmap.Get()
								errText := lb.errMsg.Get()
								loading := lb.loading.Get()
								if bmp != nil {
									ctx := ui.Current()
									ui.Image(bmp).
										Fit(ui.Contain).
										Style(
											s.Dynamic(func() s.Attr {
												baseW, baseH := float32(680), float32(520)
												if ctx != nil {
													sz := ctx.Size().Get()
													if sz.Width > 0 {
														baseW = sz.Width * 0.84
													}
													if sz.Height > 0 {
														baseH = sz.Height * 0.80
													}
												}
												z := lb.zoom.Get()
												return s.Of(
													s.MaxWidth(baseW*z),
													s.MaxHeight(baseH*z),
												)
											}),
											s.X(lb.panX),
											s.Y(lb.panY),
											s.Radius(8),
										)
									return
								}
								if errText != "" {
									ui.Text(relocalizeCatalogString(activeUILang(sh), errText, "att.err_load_original", "att.err_decode_image")).Style(s.FontSize(13.5), s.TextColor(s.RGBA(255, 255, 255, 0.85)))
									return
								}
								if loading {
									ui.Text(tr(sh, "att.loading_original")).Style(s.FontSize(13.5), s.TextColor(s.RGBA(255, 255, 255, 0.78)))
								}
							})
						})

					// Multi-image left/right navigation buttons
					ui.Show(func() bool { return len(lb.items.Get()) > 1 }, func() {
						ui.ButtonBase().
							Label(trFn(sh, "att.prev_image")).
							Tooltip(trFn(sh, "att.prev_image_tip")).
							Style(
								s.Position(s.Absolute),
								s.Left(18),
								s.ZIndex(92),
								s.Size(40),
								s.Radius(999),
								s.Background(s.RGBA(255, 255, 255, 0.14)),
								s.Hover(s.Background(s.RGBA(255, 255, 255, 0.24))),
								s.Align(s.Center),
								s.Justify(s.Center),
							).
							OnClick(func() { lb.Step(sh, -1) }).
							Children(func() {
								renderIcon(sh, "chevron.left", svgChevronLeft, 18, s.Hex("#FFFFFF"))
							})

						ui.ButtonBase().
							Label(trFn(sh, "att.next_image")).
							Tooltip(trFn(sh, "att.next_image_tip")).
							Style(
								s.Position(s.Absolute),
								s.Right(18),
								s.ZIndex(92),
								s.Size(40),
								s.Radius(999),
								s.Background(s.RGBA(255, 255, 255, 0.14)),
								s.Hover(s.Background(s.RGBA(255, 255, 255, 0.24))),
								s.Align(s.Center),
								s.Justify(s.Center),
							).
							OnClick(func() { lb.Step(sh, 1) }).
							Children(func() {
								renderIcon(sh, "chevron.right", svgChevronRight, 18, s.Hex("#FFFFFF"))
							})
					})
				})
		})
	})
}

func lightboxToolbarBtn(label, text string, onClick func()) {
	ui.ButtonBase().
		Label(label).
		Style(
			s.Height(28),
			s.Padding(0, 10),
			s.Radius(7),
			s.Align(s.Center),
			s.Justify(s.Center),
			s.Background(s.RGBA(255, 255, 255, 0.10)),
			s.Hover(s.Background(s.RGBA(255, 255, 255, 0.20))),
			s.Pressed(s.Scale(0.95)),
		).
		OnClick(onClick).
		Children(func() {
			ui.Text(text).Style(s.FontSize(12.5), s.FontWeight(s.Medium), s.TextColor(s.Hex("#FFFFFF")))
		})
}

func lightboxToolbarIconBtn(sh *ShellUI, label, sfName string, icon *ui.SVG, onClick func()) {
	ui.ButtonBase().
		Label(label).
		Tooltip(label).
		Style(
			s.Size(28),
			s.Radius(7),
			s.Align(s.Center),
			s.Justify(s.Center),
			s.Background(s.RGBA(255, 255, 255, 0.10)),
			s.Hover(s.Background(s.RGBA(255, 255, 255, 0.20))),
			s.Pressed(s.Scale(0.95)),
		).
		OnClick(onClick).
		Children(func() {
			renderIcon(sh, sfName, icon, 14, s.Hex("#FFFFFF"))
		})
}

// --- Drag-and-Drop Overlay for Chat Canvas ---

func renderFileDropzoneOverlay(sh *ShellUI, dragOver *ui.Signal[bool]) {
	ui.Show(dragOver, func() {
		ui.Box().Label(trFn(sh, "att.dropzone_a11y")).Style(
			s.Position(s.Absolute),
			s.Top(12), s.Left(12), s.Right(12), s.Bottom(12),
			s.ZIndex(40),
			s.Radius(18),
			s.Background(s.LightDark(s.RGBA(255, 255, 255, 0.90), s.RGBA(20, 20, 20, 0.88))),
			s.BorderWidth(1.5),
			s.BorderStyle(s.Dashed),
			s.BorderColor(dragDashedBorderColor()),
			s.Align(s.Center),
			s.Justify(s.Center),
			ui.Animate(&ui.Transition{Opacity: true, Animation: animDropzone160}),
			s.Enter(s.Opacity(0)),
			s.Exit(s.Opacity(0)),
		).PassThrough(true).Children(func() {
			ui.Column().Style(s.Align(s.Center), s.Gap(8)).Children(func() {
				renderIcon(sh, "doc.badge.plus", svgFileDoc, 28, s.Palette.TextMuted)
				ui.Text(func() string { return trLive(sh, "att.dropzone_title") }).Style(
					s.FontSize(15),
					s.FontWeight(s.Semibold),
					s.TextColor(s.Palette.Text),
				)
				ui.Text(func() string { return trLive(sh, "att.dropzone_sub") }).Style(
					s.FontSize(12),
					s.TextColor(s.Palette.TextMuted),
				)
			})
		})
	})
}

// formatScreenshotFilename creates a deterministic, clean timestamped filename for pasted clipboard images.
func formatScreenshotFilename(now time.Time) string {
	return fmt.Sprintf("screenshot-%s.png", now.Format("20060102-150405"))
}
