package attachment

import (
	"errors"
	"fmt"
	"io"
	"mime"
	"mime/multipart"
	"net/http"
	"net/url"
	"strconv"
	"strings"

	"github.com/eloxt/fairy/server/internal/auth"
	"github.com/eloxt/fairy/server/internal/httpx"
	"github.com/eloxt/fairy/shared/protocol"
)

const multipartOverheadAllowance = 256 * 1024 // 256 KiB framing headroom (total <= 20.25 MiB < 25 MiB proxy limit)

type Handler struct {
	svc     *Service
	authSvc *auth.Service
}

func NewHandler(svc *Service, authSvc *auth.Service) *Handler {
	return &Handler{svc: svc, authSvc: authSvc}
}

func (h *Handler) RegisterRoutes(mux *http.ServeMux) {
	// Strictly require active accounts (allowPending=false -> pending users receive 403 ERR_ACCOUNT_PENDING).
	mux.Handle("POST /v1/bots/{id}/attachments", h.authSvc.Authenticate(false, http.HandlerFunc(h.handleUpload)))
	mux.Handle("DELETE /v1/attachments/{id}", h.authSvc.Authenticate(false, http.HandlerFunc(h.handleDelete)))
	mux.Handle("GET /v1/attachments/{id}", h.authSvc.Authenticate(false, http.HandlerFunc(h.handleGetContent)))
	mux.Handle("GET /v1/attachments/{id}/content", h.authSvc.Authenticate(false, http.HandlerFunc(h.handleGetContent)))
	mux.Handle("GET /v1/attachments/{id}/thumbnail", h.authSvc.Authenticate(false, http.HandlerFunc(h.handleGetThumbnail)))
}

func (h *Handler) handleUpload(w http.ResponseWriter, r *http.Request) {
	p, _ := auth.PrincipalFromContext(r.Context())
	botID := strings.TrimSpace(r.PathValue("id"))

	filename, declaredCT, data, err := readAttachmentUploadBody(w, r)
	if err != nil {
		httpx.WriteError(w, err)
		return
	}

	dto, err := h.svc.Upload(r.Context(), p.UserID, botID, filename, declaredCT, data)
	if err != nil {
		httpx.WriteError(w, err)
		return
	}
	httpx.WriteOK(w, http.StatusCreated, dto)
}

func (h *Handler) handleDelete(w http.ResponseWriter, r *http.Request) {
	p, _ := auth.PrincipalFromContext(r.Context())
	attID := strings.TrimSpace(r.PathValue("id"))
	if err := h.svc.DeletePending(r.Context(), p.UserID, attID); err != nil {
		httpx.WriteError(w, err)
		return
	}
	httpx.WriteOK(w, http.StatusOK, map[string]bool{"ok": true})
}

func (h *Handler) handleGetContent(w http.ResponseWriter, r *http.Request) {
	p, _ := auth.PrincipalFromContext(r.Context())
	attID := strings.TrimSpace(r.PathValue("id"))

	// Check metadata first so ETag 304 avoids opening the physical blob on disk.
	att, err := h.svc.GetMetadata(r.Context(), p.UserID, attID)
	if err != nil {
		httpx.WriteError(w, err)
		return
	}

	setAttachmentSecurityHeaders(w, att.SHA256)
	etag := formatETag(att.SHA256)
	if etag != "" && MatchETag(r.Header.Get("If-None-Match"), etag) {
		w.WriteHeader(http.StatusNotModified)
		return
	}

	rc, err := h.svc.OpenContentForAttachment(r.Context(), att)
	if err != nil {
		httpx.WriteError(w, err)
		return
	}
	defer rc.Close()

	dispositionType := "attachment"
	contentType := att.MIMEType
	lowerCT := strings.ToLower(strings.TrimSpace(contentType))
	lowerName := strings.ToLower(strings.TrimSpace(att.Filename))
	isHTMLOrSVG := strings.Contains(lowerCT, "html") || strings.Contains(lowerCT, "svg") ||
		strings.HasSuffix(lowerName, ".html") || strings.HasSuffix(lowerName, ".htm") ||
		strings.HasSuffix(lowerName, ".svg")

	if isHTMLOrSVG {
		// Defense-in-depth: HTML/SVG (even if stored as image or document) is NEVER served inline or as active markup.
		dispositionType = "attachment"
		contentType = "text/plain; charset=utf-8"
	} else if att.Kind == protocol.AttachmentKindImage {
		dispositionType = "inline"
	}
	w.Header().Set("Content-Type", contentType)
	w.Header().Set("Content-Disposition", formatContentDisposition(dispositionType, att.Filename))
	if att.SizeBytes > 0 {
		w.Header().Set("Content-Length", strconv.FormatInt(att.SizeBytes, 10))
	}
	maxSize := int64(protocol.MaxDocumentAttachmentBytes)
	if att.Kind == protocol.AttachmentKindImage {
		maxSize = int64(protocol.MaxImageAttachmentBytes)
	}
	w.WriteHeader(http.StatusOK)
	_, _ = io.Copy(w, io.LimitReader(rc, maxSize+1))
}

func (h *Handler) handleGetThumbnail(w http.ResponseWriter, r *http.Request) {
	p, _ := auth.PrincipalFromContext(r.Context())
	attID := strings.TrimSpace(r.PathValue("id"))

	att, err := h.svc.GetThumbnail(r.Context(), p.UserID, attID)
	if err != nil {
		httpx.WriteError(w, err)
		return
	}

	setAttachmentSecurityHeaders(w, att.SHA256)
	etag := formatETag(att.SHA256)
	if etag != "" && MatchETag(r.Header.Get("If-None-Match"), etag) {
		w.WriteHeader(http.StatusNotModified)
		return
	}

	thumbMIME := "image/jpeg"
	if att.ThumbMIMEType != nil && *att.ThumbMIMEType != "" {
		thumbMIME = *att.ThumbMIMEType
	}
	w.Header().Set("Content-Type", thumbMIME)
	w.Header().Set("Content-Disposition", formatContentDisposition("inline", att.Filename))
	w.Header().Set("Content-Length", strconv.Itoa(len(att.ThumbData)))
	w.WriteHeader(http.StatusOK)
	_, _ = w.Write(att.ThumbData)
}

func setAttachmentSecurityHeaders(w http.ResponseWriter, sha256Hex string) {
	w.Header().Set("X-Content-Type-Options", "nosniff")
	w.Header().Set("Content-Security-Policy", "default-src 'none'; sandbox")
	w.Header().Set("Cache-Control", "private, max-age=3600")
	if etag := formatETag(sha256Hex); etag != "" {
		w.Header().Set("ETag", etag)
	}
}

func formatETag(sha256Hex string) string {
	if strings.TrimSpace(sha256Hex) == "" {
		return ""
	}
	return fmt.Sprintf(`"%s"`, strings.TrimSpace(sha256Hex))
}

func formatContentDisposition(dispType, filename string) string {
	safeName := SanitizeFilename(filename)
	var asciiFallback strings.Builder
	for _, r := range safeName {
		if (r >= 'a' && r <= 'z') || (r >= 'A' && r <= 'Z') || (r >= '0' && r <= '9') || r == '.' || r == '_' || r == '-' {
			asciiFallback.WriteRune(r)
		} else {
			asciiFallback.WriteByte('_')
		}
	}
	fallback := strings.Trim(asciiFallback.String(), "._")
	if fallback == "" {
		fallback = "attachment"
	}
	encodedUTF8 := url.PathEscape(safeName)
	return fmt.Sprintf(`%s; filename="%s"; filename*=UTF-8''%s`, dispType, fallback, encodedUTF8)
}

// readAttachmentUploadBody streams multipart/form-data strictly within bounded memory via
// http.MaxBytesReader + multipart.NewReader (never spilling temporary files to /tmp on read_only containers).
func readAttachmentUploadBody(w http.ResponseWriter, r *http.Request) (filename string, declaredCT string, data []byte, err error) {
	if r.Body == nil {
		return "", "", nil, httpx.NewError(http.StatusBadRequest, protocol.ErrValidation, "请上传有效的附件文件")
	}
	defer r.Body.Close()

	ct := strings.TrimSpace(r.Header.Get("Content-Type"))
	mediaType, params, parseErr := mime.ParseMediaType(ct)
	if parseErr != nil || mediaType != "multipart/form-data" {
		return "", "", nil, httpx.NewError(http.StatusBadRequest, protocol.ErrBadRequest, "请使用 multipart/form-data 上传附件")
	}
	boundary := strings.TrimSpace(params["boundary"])
	if boundary == "" {
		return "", "", nil, httpx.NewError(http.StatusBadRequest, protocol.ErrBadRequest, "无效的 multipart 表单请求")
	}

	maxTransportBytes := int64(protocol.MaxDocumentAttachmentBytes) + multipartOverheadAllowance
	r.Body = http.MaxBytesReader(w, r.Body, maxTransportBytes)

	mr := multipart.NewReader(r.Body, boundary)
	maxFileRead := int64(protocol.MaxDocumentAttachmentBytes) + 1
	for {
		part, nextErr := mr.NextPart()
		if errors.Is(nextErr, io.EOF) {
			break
		}
		if nextErr != nil {
			var maxBytesErr *http.MaxBytesError
			if errors.As(nextErr, &maxBytesErr) {
				return "", "", nil, httpx.NewError(http.StatusRequestEntityTooLarge, protocol.ErrValidation, "附件大小超过允许上限（图片 ≤ 10 MB，文档 ≤ 20 MB）")
			}
			return "", "", nil, httpx.NewError(http.StatusBadRequest, protocol.ErrBadRequest, "读取上传附件失败")
		}
		fieldName := part.FormName()
		if fieldName != "file" && fieldName != "attachment" {
			_, _ = io.CopyN(io.Discard, part, 64*1024)
			_ = part.Close()
			continue
		}

		filename = part.FileName()
		declaredCT = part.Header.Get("Content-Type")
		buf, readErr := io.ReadAll(io.LimitReader(part, maxFileRead))
		_ = part.Close()
		if readErr != nil {
			var maxBytesErr *http.MaxBytesError
			if errors.As(readErr, &maxBytesErr) {
				return "", "", nil, httpx.NewError(http.StatusRequestEntityTooLarge, protocol.ErrValidation, "附件大小超过允许上限（图片 ≤ 10 MB，文档 ≤ 20 MB）")
			}
			return "", "", nil, httpx.NewError(http.StatusBadRequest, protocol.ErrBadRequest, "读取上传附件失败")
		}
		if int64(len(buf)) > protocol.MaxDocumentAttachmentBytes {
			return "", "", nil, httpx.NewError(http.StatusRequestEntityTooLarge, protocol.ErrValidation, "文档附件大小不能超过 20 MB")
		}
		return filename, declaredCT, buf, nil
	}
	return "", "", nil, httpx.NewError(http.StatusBadRequest, protocol.ErrValidation, "缺少附件文件字段（请使用 file）")
}
