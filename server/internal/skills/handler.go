package skills

import (
	"bytes"
	"fmt"
	"io"
	"net/http"
	"strconv"
	"strings"

	"github.com/eloxt/fairy/server/internal/auth"
	"github.com/eloxt/fairy/server/internal/httpx"
	"github.com/eloxt/fairy/shared/protocol"
)

// Handler exposes V4.5 Admin Global Skills and User Bot-Scoped Skills REST endpoints.
type Handler struct {
	svc     *Service
	authSvc *auth.Service
}

func NewHandler(svc *Service, authSvc *auth.Service) *Handler {
	return &Handler{svc: svc, authSvc: authSvc}
}

func (h *Handler) RegisterRoutes(mux *http.ServeMux) {
	adminOnly := func(fn http.HandlerFunc) http.Handler {
		return h.authSvc.Authenticate(false, auth.RequireAdmin(fn))
	}
	active := func(fn http.HandlerFunc) http.Handler {
		return h.authSvc.Authenticate(false, fn)
	}

	// Admin Global Skills
	mux.Handle("GET /v1/admin/skills", adminOnly(h.handleListGlobalSkills))
	mux.Handle("GET /v1/admin/skills/{id}", adminOnly(h.handleGetGlobalSkill))
	mux.Handle("POST /v1/admin/skills", adminOnly(h.handleCreateGlobalSkill))
	mux.Handle("POST /v1/admin/skills/import", adminOnly(h.handleImportGlobalSkill))
	mux.Handle("PATCH /v1/admin/skills/{id}", adminOnly(h.handleUpdateGlobalSkill))
	mux.Handle("GET /v1/admin/skills/{id}/export", adminOnly(h.handleExportGlobalSkill))
	mux.Handle("DELETE /v1/admin/skills/{id}", adminOnly(h.handleDeleteGlobalSkill))

	// User Bot-Scoped Skills
	mux.Handle("GET /v1/bots/{id}/skills", active(h.handleListBotSkills))
	mux.Handle("GET /v1/bots/{id}/skills/{skill_id}", active(h.handleGetBotSkill))
	mux.Handle("POST /v1/bots/{id}/skills", active(h.handleCreateBotSkill))
	mux.Handle("POST /v1/bots/{id}/skills/import", active(h.handleImportBotSkill))
	mux.Handle("PATCH /v1/bots/{id}/skills/{skill_id}", active(h.handleUpdateBotSkill))
	mux.Handle("GET /v1/bots/{id}/skills/{skill_id}/export", active(h.handleExportBotSkill))
	mux.Handle("DELETE /v1/bots/{id}/skills/{skill_id}", active(h.handleDeleteBotSkill))
}

// ---- Admin Global Skills ----

func (h *Handler) handleListGlobalSkills(w http.ResponseWriter, r *http.Request) {
	resp, err := h.svc.ListGlobalSkills(r.Context())
	if err != nil {
		httpx.WriteError(w, err)
		return
	}
	httpx.WriteOK(w, http.StatusOK, resp)
}

func (h *Handler) handleGetGlobalSkill(w http.ResponseWriter, r *http.Request) {
	dto, err := h.svc.GetGlobalSkill(r.Context(), r.PathValue("id"))
	if err != nil {
		httpx.WriteError(w, err)
		return
	}
	httpx.WriteOK(w, http.StatusOK, dto)
}

func (h *Handler) handleCreateGlobalSkill(w http.ResponseWriter, r *http.Request) {
	var req protocol.CreateSkillRequest
	if err := httpx.DecodeJSON(r, &req); err != nil {
		httpx.WriteError(w, err)
		return
	}
	dto, err := h.svc.CreateGlobalSkill(r.Context(), req)
	if err != nil {
		httpx.WriteError(w, err)
		return
	}
	httpx.WriteOK(w, http.StatusCreated, dto)
}

func (h *Handler) handleImportGlobalSkill(w http.ResponseWriter, r *http.Request) {
	filename, raw, overwrite, isEnabled, err := readSkillImportUpload(w, r)
	if err != nil {
		httpx.WriteError(w, err)
		return
	}
	dto, created, err := h.svc.ImportGlobalSkill(r.Context(), filename, raw, overwrite, isEnabled)
	if err != nil {
		httpx.WriteError(w, err)
		return
	}
	status := http.StatusOK
	if created {
		status = http.StatusCreated
	}
	httpx.WriteOK(w, status, dto)
}

func (h *Handler) handleUpdateGlobalSkill(w http.ResponseWriter, r *http.Request) {
	var req protocol.UpdateSkillRequest
	if err := httpx.DecodeJSON(r, &req); err != nil {
		httpx.WriteError(w, err)
		return
	}
	dto, err := h.svc.UpdateGlobalSkill(r.Context(), r.PathValue("id"), req)
	if err != nil {
		httpx.WriteError(w, err)
		return
	}
	httpx.WriteOK(w, http.StatusOK, dto)
}

func (h *Handler) handleExportGlobalSkill(w http.ResponseWriter, r *http.Request) {
	filename, zipBytes, err := h.svc.ExportGlobalSkill(r.Context(), r.PathValue("id"))
	if err != nil {
		httpx.WriteError(w, err)
		return
	}
	writeSkillZipExport(w, filename, zipBytes)
}

func (h *Handler) handleDeleteGlobalSkill(w http.ResponseWriter, r *http.Request) {
	if err := h.svc.DeleteGlobalSkill(r.Context(), r.PathValue("id")); err != nil {
		httpx.WriteError(w, err)
		return
	}
	httpx.WriteOK(w, http.StatusOK, map[string]any{"deleted": true})
}

// ---- User Bot-Scoped Skills ----

func (h *Handler) handleListBotSkills(w http.ResponseWriter, r *http.Request) {
	p, _ := auth.PrincipalFromContext(r.Context())
	resp, err := h.svc.ListBotSkills(r.Context(), p.UserID, r.PathValue("id"))
	if err != nil {
		httpx.WriteError(w, err)
		return
	}
	httpx.WriteOK(w, http.StatusOK, resp)
}

func (h *Handler) handleGetBotSkill(w http.ResponseWriter, r *http.Request) {
	p, _ := auth.PrincipalFromContext(r.Context())
	dto, err := h.svc.GetBotSkill(r.Context(), p.UserID, r.PathValue("id"), r.PathValue("skill_id"))
	if err != nil {
		httpx.WriteError(w, err)
		return
	}
	httpx.WriteOK(w, http.StatusOK, dto)
}

func (h *Handler) handleCreateBotSkill(w http.ResponseWriter, r *http.Request) {
	p, _ := auth.PrincipalFromContext(r.Context())
	var req protocol.CreateSkillRequest
	if err := httpx.DecodeJSON(r, &req); err != nil {
		httpx.WriteError(w, err)
		return
	}
	dto, err := h.svc.CreateBotSkill(r.Context(), p.UserID, r.PathValue("id"), protocol.SkillCreatedByUI, req)
	if err != nil {
		httpx.WriteError(w, err)
		return
	}
	httpx.WriteOK(w, http.StatusCreated, dto)
}

func (h *Handler) handleImportBotSkill(w http.ResponseWriter, r *http.Request) {
	p, _ := auth.PrincipalFromContext(r.Context())
	filename, raw, overwrite, isEnabled, err := readSkillImportUpload(w, r)
	if err != nil {
		httpx.WriteError(w, err)
		return
	}
	dto, created, err := h.svc.ImportBotSkill(r.Context(), p.UserID, r.PathValue("id"), filename, raw, overwrite, isEnabled)
	if err != nil {
		httpx.WriteError(w, err)
		return
	}
	status := http.StatusOK
	if created {
		status = http.StatusCreated
	}
	httpx.WriteOK(w, status, dto)
}

func (h *Handler) handleUpdateBotSkill(w http.ResponseWriter, r *http.Request) {
	p, _ := auth.PrincipalFromContext(r.Context())
	var req protocol.UpdateSkillRequest
	if err := httpx.DecodeJSON(r, &req); err != nil {
		httpx.WriteError(w, err)
		return
	}
	dto, err := h.svc.UpdateBotSkill(r.Context(), p.UserID, r.PathValue("id"), r.PathValue("skill_id"), req)
	if err != nil {
		httpx.WriteError(w, err)
		return
	}
	httpx.WriteOK(w, http.StatusOK, dto)
}

func (h *Handler) handleExportBotSkill(w http.ResponseWriter, r *http.Request) {
	p, _ := auth.PrincipalFromContext(r.Context())
	filename, zipBytes, err := h.svc.ExportBotSkill(r.Context(), p.UserID, r.PathValue("id"), r.PathValue("skill_id"))
	if err != nil {
		httpx.WriteError(w, err)
		return
	}
	writeSkillZipExport(w, filename, zipBytes)
}

func (h *Handler) handleDeleteBotSkill(w http.ResponseWriter, r *http.Request) {
	p, _ := auth.PrincipalFromContext(r.Context())
	if err := h.svc.DeleteBotSkill(r.Context(), p.UserID, r.PathValue("id"), r.PathValue("skill_id")); err != nil {
		httpx.WriteError(w, err)
		return
	}
	httpx.WriteOK(w, http.StatusOK, map[string]any{"deleted": true})
}

// ---- Upload / Export Helpers ----

func readSkillImportUpload(w http.ResponseWriter, r *http.Request) (filename string, raw []byte, overwrite bool, isEnabled *bool, err error) {
	q := r.URL.Query()
	if v := strings.TrimSpace(q.Get("overwrite")); v != "" {
		if b, pErr := strconv.ParseBool(v); pErr == nil {
			overwrite = b
		}
	}
	if v := strings.TrimSpace(q.Get("is_enabled")); v != "" {
		if b, pErr := strconv.ParseBool(v); pErr == nil {
			isEnabled = &b
		}
	}

	// Cap body read slightly above 20 MiB to accommodate multipart boundaries.
	r.Body = http.MaxBytesReader(w, r.Body, protocol.SkillMaxPackageBytes+1<<20)
	defer r.Body.Close()

	ct := strings.ToLower(strings.TrimSpace(r.Header.Get("Content-Type")))
	if strings.HasPrefix(ct, "multipart/form-data") {
		if err := r.ParseMultipartForm(4 << 20); err != nil {
			if strings.Contains(strings.ToLower(err.Error()), "too large") {
				return "", nil, false, nil, httpx.NewError(http.StatusRequestEntityTooLarge, protocol.ErrSkillPackageTooLarge, "skill package exceeds 20 MB limit")
			}
			return "", nil, false, nil, httpx.NewError(http.StatusBadRequest, protocol.ErrBadRequest, "invalid multipart upload: "+err.Error())
		}
		if r.MultipartForm != nil {
			defer r.MultipartForm.RemoveAll()
		}
		if !overwrite {
			if v := strings.TrimSpace(r.FormValue("overwrite")); v != "" {
				if b, pErr := strconv.ParseBool(v); pErr == nil {
					overwrite = b
				}
			}
		}
		if isEnabled == nil {
			if v := strings.TrimSpace(r.FormValue("is_enabled")); v != "" {
				if b, pErr := strconv.ParseBool(v); pErr == nil {
					isEnabled = &b
				}
			}
		}

		file, hdr, fErr := r.FormFile("file")
		if fErr != nil {
			return "", nil, false, nil, httpx.NewError(http.StatusBadRequest, protocol.ErrBadRequest, "multipart field 'file' is required")
		}
		defer file.Close()

		data, rErr := io.ReadAll(io.LimitReader(file, protocol.SkillMaxPackageBytes+1))
		if rErr != nil {
			return "", nil, false, nil, httpx.NewError(http.StatusBadRequest, protocol.ErrBadRequest, "failed to read uploaded file")
		}
		if len(data) == 0 {
			return "", nil, false, nil, httpx.NewError(http.StatusBadRequest, protocol.ErrSkillMissingEntrypoint, "uploaded skill package is empty")
		}
		if len(data) > protocol.SkillMaxPackageBytes {
			return "", nil, false, nil, httpx.NewError(http.StatusRequestEntityTooLarge, protocol.ErrSkillPackageTooLarge, "skill package exceeds 20 MB limit")
		}
		name := strings.TrimSpace(hdr.Filename)
		if name == "" {
			name = strings.TrimSpace(r.Header.Get("X-Filename"))
		}
		return name, data, overwrite, isEnabled, nil
	}

	// Raw body upload (.md / .zip / .skill).
	data, rErr := io.ReadAll(io.LimitReader(r.Body, protocol.SkillMaxPackageBytes+1))
	if rErr != nil {
		if strings.Contains(strings.ToLower(rErr.Error()), "too large") {
			return "", nil, false, nil, httpx.NewError(http.StatusRequestEntityTooLarge, protocol.ErrSkillPackageTooLarge, "skill package exceeds 20 MB limit")
		}
		return "", nil, false, nil, httpx.NewError(http.StatusBadRequest, protocol.ErrBadRequest, "failed to read request body")
	}
	if len(data) == 0 {
		return "", nil, false, nil, httpx.NewError(http.StatusBadRequest, protocol.ErrSkillMissingEntrypoint, "uploaded skill package is empty")
	}
	if len(data) > protocol.SkillMaxPackageBytes {
		return "", nil, false, nil, httpx.NewError(http.StatusRequestEntityTooLarge, protocol.ErrSkillPackageTooLarge, "skill package exceeds 20 MB limit")
	}

	name := strings.TrimSpace(r.Header.Get("X-Filename"))
	if name == "" {
		if bytes.HasPrefix(data, []byte{'P', 'K', 0x03, 0x04}) {
			name = "skill.zip"
		} else {
			name = "SKILL.md"
		}
	}
	return name, data, overwrite, isEnabled, nil
}

func writeSkillZipExport(w http.ResponseWriter, filename string, zipBytes []byte) {
	safeName := strings.ReplaceAll(strings.TrimSpace(filename), `"`, "")
	if safeName == "" {
		safeName = "skill.zip"
	}
	w.Header().Set("Content-Type", "application/zip")
	w.Header().Set("Content-Disposition", fmt.Sprintf("attachment; filename=%q", safeName))
	w.Header().Set("Cache-Control", "no-store")
	w.WriteHeader(http.StatusOK)
	_, _ = w.Write(zipBytes)
}
