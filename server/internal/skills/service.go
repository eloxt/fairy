package skills

import (
	"context"
	"encoding/json"
	"errors"
	"fmt"
	"net/http"
	"sort"
	"strings"

	"github.com/google/uuid"

	"github.com/eloxt/fairy/server/internal/httpx"
	"github.com/eloxt/fairy/server/internal/realtime"
	"github.com/eloxt/fairy/server/internal/store"
	"github.com/eloxt/fairy/shared/protocol"
)

// AttachmentReader is the minimal subset of attachment.Service needed by skill tools & services.
type AttachmentReader interface {
	ReadAttachmentBytes(ctx context.Context, userID, attachmentID string) (store.Attachment, []byte, error)
	SaveSkillAssetAttachment(ctx context.Context, userID, botID, filename, mimeType string, data []byte) (store.Attachment, error)
}

// EffectiveSkill represents a resolved active skill available to a Bot in a chat turn.
type EffectiveSkill struct {
	Skill      store.Skill
	AssetCount int
}

// Service implements V4.5 Global & Bot-scoped Skills management, package import/export,
// effective skill resolution, and L1 prompt rendering.
type Service struct {
	store  store.Store
	bus    realtime.RealtimeBus
	attSvc AttachmentReader
}

func NewService(st store.Store, bus realtime.RealtimeBus) *Service {
	return &Service{
		store: st,
		bus:   bus,
	}
}

func (s *Service) SetAttachmentReader(r AttachmentReader) {
	s.attSvc = r
}

// ---- Admin Global Skills API ----

func (s *Service) ListGlobalSkills(ctx context.Context) (protocol.SkillListResponse, error) {
	skills, assetCounts, err := s.store.ListGlobalSkills(ctx, false)
	if err != nil {
		return protocol.SkillListResponse{}, err
	}
	out := make([]protocol.SkillSummaryDTO, 0, len(skills))
	for _, sk := range skills {
		out = append(out, sk.ToSummaryDTO(assetCounts[sk.ID]))
	}
	return protocol.SkillListResponse{Skills: out}, nil
}

func (s *Service) GetGlobalSkill(ctx context.Context, skillID string) (protocol.SkillDetailDTO, error) {
	sk, assets, err := s.store.GetSkillByID(ctx, skillID)
	if err != nil {
		if errors.Is(err, store.ErrNotFound) {
			return protocol.SkillDetailDTO{}, httpx.NewError(http.StatusNotFound, protocol.ErrNotFound, "global skill not found")
		}
		return protocol.SkillDetailDTO{}, err
	}
	if sk.Scope != protocol.SkillScopeGlobal {
		return protocol.SkillDetailDTO{}, httpx.NewError(http.StatusNotFound, protocol.ErrNotFound, "global skill not found")
	}
	return sk.ToDetailDTO(assets), nil
}

func (s *Service) CreateGlobalSkill(ctx context.Context, req protocol.CreateSkillRequest) (protocol.SkillDetailDTO, error) {
	return s.createSkill(ctx, protocol.SkillScopeGlobal, "", "", protocol.SkillCreatedByAdmin, req)
}

func (s *Service) ImportGlobalSkill(ctx context.Context, filename string, raw []byte, overwrite bool, isEnabled *bool) (protocol.SkillDetailDTO, bool, error) {
	return s.importSkill(ctx, protocol.SkillScopeGlobal, "", "", protocol.SkillCreatedByImport, filename, raw, overwrite, isEnabled, nil)
}

func (s *Service) UpdateGlobalSkill(ctx context.Context, skillID string, req protocol.UpdateSkillRequest) (protocol.SkillDetailDTO, error) {
	if req.ExpectedVersion == nil {
		return protocol.SkillDetailDTO{}, httpx.NewError(http.StatusBadRequest, protocol.ErrBadRequest, "expected_version is required when updating a global skill")
	}
	sk, assets, err := s.store.GetSkillByID(ctx, skillID)
	if err != nil {
		if errors.Is(err, store.ErrNotFound) {
			return protocol.SkillDetailDTO{}, httpx.NewError(http.StatusNotFound, protocol.ErrNotFound, "global skill not found")
		}
		return protocol.SkillDetailDTO{}, err
	}
	if sk.Scope != protocol.SkillScopeGlobal {
		return protocol.SkillDetailDTO{}, httpx.NewError(http.StatusNotFound, protocol.ErrNotFound, "global skill not found")
	}
	return s.applySkillUpdate(ctx, sk, assets, req)
}

func (s *Service) DeleteGlobalSkill(ctx context.Context, skillID string) error {
	sk, _, err := s.store.GetSkillByID(ctx, skillID)
	if err != nil {
		if errors.Is(err, store.ErrNotFound) {
			return httpx.NewError(http.StatusNotFound, protocol.ErrNotFound, "global skill not found")
		}
		return err
	}
	if sk.Scope != protocol.SkillScopeGlobal {
		return httpx.NewError(http.StatusNotFound, protocol.ErrNotFound, "global skill not found")
	}
	if _, err := s.store.DeleteSkill(ctx, sk.ID, nil); err != nil {
		if errors.Is(err, store.ErrNotFound) {
			return httpx.NewError(http.StatusNotFound, protocol.ErrNotFound, "global skill not found")
		}
		return err
	}
	return nil
}

func (s *Service) ExportGlobalSkill(ctx context.Context, skillID string) (string, []byte, error) {
	sk, _, err := s.store.GetSkillByID(ctx, skillID)
	if err != nil {
		if errors.Is(err, store.ErrNotFound) {
			return "", nil, httpx.NewError(http.StatusNotFound, protocol.ErrNotFound, "global skill not found")
		}
		return "", nil, err
	}
	if sk.Scope != protocol.SkillScopeGlobal {
		return "", nil, httpx.NewError(http.StatusNotFound, protocol.ErrNotFound, "global skill not found")
	}
	assetsWithData, err := s.store.ListSkillAssets(ctx, sk.ID, true)
	if err != nil {
		return "", nil, err
	}
	zipBytes, err := ExportZip(sk, assetsWithData)
	if err != nil {
		return "", nil, err
	}
	return sk.Slug + ".zip", zipBytes, nil
}

// ---- User Bot-Scoped Skills API ----

func (s *Service) ensureBotOwned(ctx context.Context, userID, botID string) error {
	if _, err := s.store.GetBotByID(ctx, userID, botID); err != nil {
		if errors.Is(err, store.ErrNotFound) {
			return httpx.NewError(http.StatusNotFound, protocol.ErrNotFound, "assistant not found")
		}
		return err
	}
	return nil
}

// ListBotSkills returns strictly scope='bot' skills owned by (userID, botID).
// Global skills are never returned in Bot settings APIs (Owner red line).
func (s *Service) ListBotSkills(ctx context.Context, userID, botID string) (protocol.SkillListResponse, error) {
	if err := s.ensureBotOwned(ctx, userID, botID); err != nil {
		return protocol.SkillListResponse{}, err
	}
	skills, assetCounts, err := s.store.ListBotSkills(ctx, userID, botID, false)
	if err != nil {
		return protocol.SkillListResponse{}, err
	}
	out := make([]protocol.SkillSummaryDTO, 0, len(skills))
	for _, sk := range skills {
		out = append(out, sk.ToSummaryDTO(assetCounts[sk.ID]))
	}
	return protocol.SkillListResponse{Skills: out}, nil
}

func (s *Service) GetBotSkill(ctx context.Context, userID, botID, skillID string) (protocol.SkillDetailDTO, error) {
	if err := s.ensureBotOwned(ctx, userID, botID); err != nil {
		return protocol.SkillDetailDTO{}, err
	}
	sk, assets, err := s.store.GetSkillByID(ctx, skillID)
	if err != nil {
		if errors.Is(err, store.ErrNotFound) {
			return protocol.SkillDetailDTO{}, httpx.NewError(http.StatusNotFound, protocol.ErrNotFound, "skill not found")
		}
		return protocol.SkillDetailDTO{}, err
	}
	if sk.Scope != protocol.SkillScopeBot || sk.OwnerUserID == nil || sk.BotID == nil || *sk.OwnerUserID != userID || *sk.BotID != botID {
		return protocol.SkillDetailDTO{}, httpx.NewError(http.StatusNotFound, protocol.ErrNotFound, "skill not found")
	}
	return sk.ToDetailDTO(assets), nil
}

func (s *Service) CreateBotSkill(ctx context.Context, userID, botID string, createdBy protocol.SkillCreatedBy, req protocol.CreateSkillRequest) (protocol.SkillDetailDTO, error) {
	if err := s.ensureBotOwned(ctx, userID, botID); err != nil {
		return protocol.SkillDetailDTO{}, err
	}
	dto, err := s.createSkill(ctx, protocol.SkillScopeBot, userID, botID, createdBy, req)
	if err != nil {
		return protocol.SkillDetailDTO{}, err
	}
	s.publishBotSkillChange(ctx, userID, botID, dto.ID, protocol.SyncOpUpsert, &dto.SkillSummaryDTO)
	return dto, nil
}

type skillImportOverrides struct {
	Name        string
	Description string
	Slug        string
}

func (s *Service) ImportBotSkill(ctx context.Context, userID, botID string, filename string, raw []byte, overwrite bool, isEnabled *bool) (protocol.SkillDetailDTO, bool, error) {
	return s.importBotSkillWithOverrides(ctx, userID, botID, filename, raw, overwrite, isEnabled, nil)
}

func (s *Service) importBotSkillWithOverrides(ctx context.Context, userID, botID string, filename string, raw []byte, overwrite bool, isEnabled *bool, overrides *skillImportOverrides) (protocol.SkillDetailDTO, bool, error) {
	if err := s.ensureBotOwned(ctx, userID, botID); err != nil {
		return protocol.SkillDetailDTO{}, false, err
	}
	dto, created, err := s.importSkill(ctx, protocol.SkillScopeBot, userID, botID, protocol.SkillCreatedByImport, filename, raw, overwrite, isEnabled, overrides)
	if err != nil {
		return protocol.SkillDetailDTO{}, false, err
	}
	s.publishBotSkillChange(ctx, userID, botID, dto.ID, protocol.SyncOpUpsert, &dto.SkillSummaryDTO)
	return dto, created, nil
}

func (s *Service) UpdateBotSkill(ctx context.Context, userID, botID, skillID string, req protocol.UpdateSkillRequest) (protocol.SkillDetailDTO, error) {
	if err := s.ensureBotOwned(ctx, userID, botID); err != nil {
		return protocol.SkillDetailDTO{}, err
	}
	sk, assets, err := s.store.GetSkillByID(ctx, skillID)
	if err != nil {
		if errors.Is(err, store.ErrNotFound) {
			return protocol.SkillDetailDTO{}, httpx.NewError(http.StatusNotFound, protocol.ErrNotFound, "skill not found")
		}
		return protocol.SkillDetailDTO{}, err
	}
	if sk.Scope == protocol.SkillScopeGlobal {
		return protocol.SkillDetailDTO{}, httpx.NewError(http.StatusForbidden, protocol.ErrGlobalSkillReadOnly, "global skills are read-only for assistants and can only be modified by admins")
	}
	if sk.OwnerUserID == nil || sk.BotID == nil || *sk.OwnerUserID != userID || *sk.BotID != botID {
		return protocol.SkillDetailDTO{}, httpx.NewError(http.StatusNotFound, protocol.ErrNotFound, "skill not found")
	}
	dto, err := s.applySkillUpdate(ctx, sk, assets, req)
	if err != nil {
		return protocol.SkillDetailDTO{}, err
	}
	s.publishBotSkillChange(ctx, userID, botID, dto.ID, protocol.SyncOpUpsert, &dto.SkillSummaryDTO)
	return dto, nil
}

func (s *Service) DeleteBotSkill(ctx context.Context, userID, botID, skillID string) error {
	if err := s.ensureBotOwned(ctx, userID, botID); err != nil {
		return err
	}
	sk, _, err := s.store.GetSkillByID(ctx, skillID)
	if err != nil {
		if errors.Is(err, store.ErrNotFound) {
			return httpx.NewError(http.StatusNotFound, protocol.ErrNotFound, "skill not found")
		}
		return err
	}
	if sk.Scope == protocol.SkillScopeGlobal {
		return httpx.NewError(http.StatusForbidden, protocol.ErrGlobalSkillReadOnly, "global skills are read-only for assistants and can only be deleted by admins")
	}
	if sk.OwnerUserID == nil || sk.BotID == nil || *sk.OwnerUserID != userID || *sk.BotID != botID {
		return httpx.NewError(http.StatusNotFound, protocol.ErrNotFound, "skill not found")
	}
	if _, err := s.store.DeleteSkill(ctx, sk.ID, nil); err != nil {
		if errors.Is(err, store.ErrNotFound) {
			return httpx.NewError(http.StatusNotFound, protocol.ErrNotFound, "skill not found")
		}
		return err
	}
	s.publishBotSkillChange(ctx, userID, botID, sk.ID, protocol.SyncOpDelete, nil)
	return nil
}

func (s *Service) ExportBotSkill(ctx context.Context, userID, botID, skillID string) (string, []byte, error) {
	if err := s.ensureBotOwned(ctx, userID, botID); err != nil {
		return "", nil, err
	}
	sk, _, err := s.store.GetSkillByID(ctx, skillID)
	if err != nil {
		if errors.Is(err, store.ErrNotFound) {
			return "", nil, httpx.NewError(http.StatusNotFound, protocol.ErrNotFound, "skill not found")
		}
		return "", nil, err
	}
	if sk.Scope != protocol.SkillScopeBot || sk.OwnerUserID == nil || sk.BotID == nil || *sk.OwnerUserID != userID || *sk.BotID != botID {
		return "", nil, httpx.NewError(http.StatusNotFound, protocol.ErrNotFound, "skill not found")
	}
	assetsWithData, err := s.store.ListSkillAssets(ctx, sk.ID, true)
	if err != nil {
		return "", nil, err
	}
	zipBytes, err := ExportZip(sk, assetsWithData)
	if err != nil {
		return "", nil, err
	}
	return sk.Slug + ".zip", zipBytes, nil
}

// ---- Shared Create / Import / Update Helpers ----

func (s *Service) createSkill(
	ctx context.Context,
	scope protocol.SkillScope,
	ownerUserID, botID string,
	createdBy protocol.SkillCreatedBy,
	req protocol.CreateSkillRequest,
) (protocol.SkillDetailDTO, error) {
	name := strings.TrimSpace(req.Name)
	desc := strings.TrimSpace(req.Description)
	content := strings.TrimSpace(NormalizeTextNewlines(req.Content))

	var slug string
	var err error
	if strings.TrimSpace(req.Slug) != "" {
		slug, err = ValidateExplicitSlug(req.Slug)
		if err != nil {
			return protocol.SkillDetailDTO{}, err
		}
	} else {
		slug = NormalizeSlug(name)
	}

	files, err := normalizeInputFiles(req.Files)
	if err != nil {
		return protocol.SkillDetailDTO{}, err
	}

	var meta protocol.SkillFrontmatterMeta
	if req.FrontmatterMeta != nil {
		meta = *req.FrontmatterMeta
	}
	meta.AdaptationHints = DetectAdaptationHints(content, files)

	if err := ValidateSkillDraft(name, slug, desc, content, meta, files, nil); err != nil {
		return protocol.SkillDetailDTO{}, err
	}

	// Check slug conflict proactively to return rich conflict details for UI.
	if existing, _, findErr := s.store.GetSkillBySlug(ctx, scope, ownerUserID, botID, slug); findErr == nil {
		return protocol.SkillDetailDTO{}, slugConflictError(existing)
	}

	isEnabled := true
	if req.IsEnabled != nil {
		isEnabled = *req.IsEnabled
	}
	sortOrder := 0
	if req.SortOrder != nil {
		sortOrder = *req.SortOrder
	}

	sk := store.Skill{
		ID:              uuid.NewString(),
		Scope:           scope,
		Slug:            slug,
		Name:            name,
		Description:     desc,
		Content:         content,
		FrontmatterMeta: meta,
		Files:           files,
		IsEnabled:       isEnabled,
		SortOrder:       sortOrder,
		Version:         1,
		CreatedBy:       createdBy,
	}
	if scope == protocol.SkillScopeBot {
		uid, bid := ownerUserID, botID
		sk.OwnerUserID = &uid
		sk.BotID = &bid
	}

	created, assets, err := s.store.CreateSkill(ctx, sk, nil)
	if err != nil {
		if errors.Is(err, store.ErrConflict) {
			if existing, _, findErr := s.store.GetSkillBySlug(ctx, scope, ownerUserID, botID, slug); findErr == nil {
				return protocol.SkillDetailDTO{}, slugConflictError(existing)
			}
			return protocol.SkillDetailDTO{}, httpx.NewError(http.StatusConflict, protocol.ErrSkillSlugConflict, "skill slug already exists")
		}
		return protocol.SkillDetailDTO{}, err
	}
	return created.ToDetailDTO(assets), nil
}

func (s *Service) importSkill(
	ctx context.Context,
	scope protocol.SkillScope,
	ownerUserID, botID string,
	createdBy protocol.SkillCreatedBy,
	filename string,
	raw []byte,
	overwrite bool,
	isEnabled *bool,
	overrides *skillImportOverrides,
) (protocol.SkillDetailDTO, bool, error) {
	pkg, err := ParsePackage(filename, raw)
	if err != nil {
		return protocol.SkillDetailDTO{}, false, err
	}
	if overrides != nil {
		changed := false
		if n := strings.TrimSpace(overrides.Name); n != "" {
			pkg.Name = n
			changed = true
		}
		if d := strings.TrimSpace(overrides.Description); d != "" {
			pkg.Description = d
			changed = true
		}
		if sl := strings.TrimSpace(overrides.Slug); sl != "" {
			validatedSlug, sErr := ValidateExplicitSlug(sl)
			if sErr != nil {
				return protocol.SkillDetailDTO{}, false, sErr
			}
			pkg.Slug = validatedSlug
			changed = true
		}
		if changed {
			if vErr := ValidateSkillDraft(pkg.Name, pkg.Slug, pkg.Description, pkg.Content, pkg.Meta, pkg.Files, pkg.Assets); vErr != nil {
				return protocol.SkillDetailDTO{}, false, vErr
			}
		}
	}

	existing, _, findErr := s.store.GetSkillBySlug(ctx, scope, ownerUserID, botID, pkg.Slug)
	if findErr == nil {
		if !overwrite {
			return protocol.SkillDetailDTO{}, false, slugConflictError(existing)
		}
		updated := existing
		updated.Name = pkg.Name
		updated.Description = pkg.Description
		updated.Content = pkg.Content
		updated.FrontmatterMeta = pkg.Meta
		updated.Files = pkg.Files
		if isEnabled != nil {
			updated.IsEnabled = *isEnabled
		}
		saved, assets, err := s.store.UpdateSkill(ctx, updated, nil, true, pkg.Assets, nil)
		if err != nil {
			return protocol.SkillDetailDTO{}, false, err
		}
		return saved.ToDetailDTO(assets), false, nil
	} else if !errors.Is(findErr, store.ErrNotFound) {
		return protocol.SkillDetailDTO{}, false, findErr
	}

	enabled := true
	if isEnabled != nil {
		enabled = *isEnabled
	}
	sk := store.Skill{
		ID:              uuid.NewString(),
		Scope:           scope,
		Slug:            pkg.Slug,
		Name:            pkg.Name,
		Description:     pkg.Description,
		Content:         pkg.Content,
		FrontmatterMeta: pkg.Meta,
		Files:           pkg.Files,
		IsEnabled:       enabled,
		SortOrder:       0,
		Version:         1,
		CreatedBy:       createdBy,
	}
	if scope == protocol.SkillScopeBot {
		uid, bid := ownerUserID, botID
		sk.OwnerUserID = &uid
		sk.BotID = &bid
	}

	created, assets, err := s.store.CreateSkill(ctx, sk, pkg.Assets)
	if err != nil {
		if errors.Is(err, store.ErrConflict) {
			if ex, _, e2 := s.store.GetSkillBySlug(ctx, scope, ownerUserID, botID, pkg.Slug); e2 == nil {
				return protocol.SkillDetailDTO{}, false, slugConflictError(ex)
			}
			return protocol.SkillDetailDTO{}, false, httpx.NewError(http.StatusConflict, protocol.ErrSkillSlugConflict, "skill slug already exists")
		}
		return protocol.SkillDetailDTO{}, false, err
	}
	return created.ToDetailDTO(assets), true, nil
}

func (s *Service) applySkillUpdate(
	ctx context.Context,
	existing store.Skill,
	existingAssets []store.SkillAsset,
	req protocol.UpdateSkillRequest,
) (protocol.SkillDetailDTO, error) {
	if req.ExpectedVersion != nil && *req.ExpectedVersion != existing.Version {
		cur := existing.ToDetailDTO(existingAssets)
		return protocol.SkillDetailDTO{}, httpx.NewErrorWithDetails(
			http.StatusConflict,
			protocol.ErrConflict,
			fmt.Sprintf("skill version conflict: expected v%d, current is v%d", *req.ExpectedVersion, existing.Version),
			protocol.SkillConflictDetails{
				CurrentVersion: existing.Version,
				Current:        &cur,
			},
		)
	}

	updated := existing
	if req.Name != nil {
		updated.Name = strings.TrimSpace(*req.Name)
	}
	if req.Slug != nil {
		cleanSlug, err := ValidateExplicitSlug(*req.Slug)
		if err != nil {
			return protocol.SkillDetailDTO{}, err
		}
		updated.Slug = cleanSlug
	}
	if req.Description != nil {
		updated.Description = strings.TrimSpace(*req.Description)
	}
	if req.Content != nil {
		updated.Content = strings.TrimSpace(NormalizeTextNewlines(*req.Content))
	}
	if req.FrontmatterMeta != nil {
		updated.FrontmatterMeta = *req.FrontmatterMeta
	}
	if req.IsEnabled != nil {
		updated.IsEnabled = *req.IsEnabled
	}
	if req.SortOrder != nil {
		updated.SortOrder = *req.SortOrder
	}

	// Merge / replace companion files with optional exclude_file_paths.
	if req.Files != nil {
		normFiles, err := normalizeInputFiles(req.Files)
		if err != nil {
			return protocol.SkillDetailDTO{}, err
		}
		updated.Files = normFiles
	}
	if len(req.ExcludeFilePaths) > 0 {
		excl := make(map[string]struct{}, len(req.ExcludeFilePaths))
		for _, p := range req.ExcludeFilePaths {
			excl[strings.ToLower(strings.TrimSpace(p))] = struct{}{}
		}
		kept := make([]store.SkillFile, 0, len(updated.Files))
		for _, f := range updated.Files {
			if _, drop := excl[strings.ToLower(f.FilePath)]; !drop {
				kept = append(kept, f)
			}
		}
		updated.Files = kept
	}

	// Compute remaining assets after delete_asset_paths for validation.
	delAssets := make(map[string]struct{}, len(req.DeleteAssetPaths))
	for _, p := range req.DeleteAssetPaths {
		delAssets[strings.TrimSpace(p)] = struct{}{}
	}
	remainingAssets := make([]store.SkillAsset, 0, len(existingAssets))
	for _, a := range existingAssets {
		if _, drop := delAssets[a.Path]; !drop {
			remainingAssets = append(remainingAssets, a)
		}
	}

	updated.FrontmatterMeta.AdaptationHints = DetectAdaptationHints(updated.Content, updated.Files)

	if err := ValidateSkillDraft(
		updated.Name,
		updated.Slug,
		updated.Description,
		updated.Content,
		updated.FrontmatterMeta,
		updated.Files,
		remainingAssets,
	); err != nil {
		return protocol.SkillDetailDTO{}, err
	}

	// Check slug conflict if slug changed.
	if updated.Slug != existing.Slug {
		var ownerID, botID string
		if existing.OwnerUserID != nil {
			ownerID = *existing.OwnerUserID
		}
		if existing.BotID != nil {
			botID = *existing.BotID
		}
		if other, _, findErr := s.store.GetSkillBySlug(ctx, existing.Scope, ownerID, botID, updated.Slug); findErr == nil && other.ID != existing.ID {
			return protocol.SkillDetailDTO{}, slugConflictError(other)
		}
	}

	saved, assets, err := s.store.UpdateSkill(ctx, updated, req.ExpectedVersion, false, nil, req.DeleteAssetPaths)
	if err != nil {
		if errors.Is(err, store.ErrConflict) {
			if curSkill, curAssets, getErr := s.store.GetSkillByID(ctx, existing.ID); getErr == nil {
				if req.ExpectedVersion != nil && curSkill.Version != *req.ExpectedVersion {
					curDTO := curSkill.ToDetailDTO(curAssets)
					return protocol.SkillDetailDTO{}, httpx.NewErrorWithDetails(
						http.StatusConflict,
						protocol.ErrConflict,
						fmt.Sprintf("skill version conflict: expected v%d, current is v%d", *req.ExpectedVersion, curSkill.Version),
						protocol.SkillConflictDetails{
							CurrentVersion: curSkill.Version,
							Current:        &curDTO,
						},
					)
				}
			}
			return protocol.SkillDetailDTO{}, httpx.NewError(http.StatusConflict, protocol.ErrSkillSlugConflict, "skill slug already exists")
		}
		return protocol.SkillDetailDTO{}, err
	}
	return saved.ToDetailDTO(assets), nil
}

func normalizeInputFiles(inputs []protocol.CreateSkillFileInput) ([]store.SkillFile, error) {
	if len(inputs) == 0 {
		return nil, nil
	}
	out := make([]store.SkillFile, 0, len(inputs))
	for _, in := range inputs {
		cleanPath, err := ValidateRelativePath(in.FilePath, protocol.ErrSkillCompanionFileInvalid)
		if err != nil {
			return nil, err
		}
		normContent := NormalizeTextNewlines(in.Content)
		out = append(out, store.SkillFile{
			FilePath:  cleanPath,
			Content:   normContent,
			SizeBytes: len(normContent),
		})
	}
	sort.Slice(out, func(i, j int) bool { return out[i].FilePath < out[j].FilePath })
	return out, nil
}

func slugConflictError(existing store.Skill) error {
	return httpx.NewErrorWithDetails(
		http.StatusConflict,
		protocol.ErrSkillSlugConflict,
		fmt.Sprintf("skill with slug %q already exists", existing.Slug),
		map[string]any{
			"slug":          existing.Slug,
			"existing_id":   existing.ID,
			"existing_name": existing.Name,
		},
	)
}

func (s *Service) publishBotSkillChange(
	ctx context.Context,
	userID, botID, skillID string,
	op protocol.SyncOp,
	summary *protocol.SkillSummaryDTO,
) {
	evtData := protocol.BotSkillsUpdatedEventData{
		BotID:   botID,
		SkillID: skillID,
		Op:      op,
		Skill:   summary,
	}
	payload, _ := json.Marshal(evtData)
	changeSeq, _ := s.store.AppendSyncEvent(ctx, store.SyncEvent{
		UserID:     userID,
		EntityType: protocol.SyncEntitySkill,
		EntityID:   skillID,
		Op:         op,
		Payload:    payload,
	})
	if s.bus != nil {
		_ = realtime.PublishUserEvent(ctx, s.bus, protocol.UserEventEnvelope{
			Event:     protocol.UserEventBotSkillsUpdated,
			UserID:    userID,
			ChangeSeq: changeSeq,
			Data:      evtData,
		})
	}
}

// ---- Runtime Effective Skills Resolution & L1 Prompt Rendering ----

// ResolveEffectiveSkillsForBot resolves all enabled skills for (userID, botID):
// - Enabled global skills apply to every Bot automatically.
// - Enabled private Bot skills override any enabled global skill with the same slug.
// - Skills with disable_model_invocation=true are filtered out unless the user explicitly
//   mentions `/<slug>` or the skill's name in currentUserMessage (case-insensitively).
// - Deterministic canonical order: (scope_rank ['bot'=0, 'global'=1], sort_order ASC, slug ASC).
func (s *Service) ResolveEffectiveSkillsForBot(
	ctx context.Context,
	userID, botID string,
	currentUserMessage string,
) ([]EffectiveSkill, error) {
	botSkills, botAssetCounts, err := s.store.ListBotSkills(ctx, userID, botID, true)
	if err != nil {
		return nil, err
	}
	globalSkills, globalAssetCounts, err := s.store.ListGlobalSkills(ctx, true)
	if err != nil {
		return nil, err
	}

	botSlugs := make(map[string]struct{}, len(botSkills))
	merged := make([]EffectiveSkill, 0, len(botSkills)+len(globalSkills))
	lowerMsg := strings.ToLower(currentUserMessage)

	for _, sk := range botSkills {
		botSlugs[sk.Slug] = struct{}{}
		if sk.FrontmatterMeta.DisableModelInvocation && !isExplicitlyMentioned(lowerMsg, sk) {
			continue
		}
		merged = append(merged, EffectiveSkill{
			Skill:      sk,
			AssetCount: botAssetCounts[sk.ID],
		})
	}
	for _, sk := range globalSkills {
		if _, overridden := botSlugs[sk.Slug]; overridden {
			continue
		}
		if sk.FrontmatterMeta.DisableModelInvocation && !isExplicitlyMentioned(lowerMsg, sk) {
			continue
		}
		merged = append(merged, EffectiveSkill{
			Skill:      sk,
			AssetCount: globalAssetCounts[sk.ID],
		})
	}

	sort.Slice(merged, func(i, j int) bool {
		ri := skillScopeRank(merged[i].Skill.Scope)
		rj := skillScopeRank(merged[j].Skill.Scope)
		if ri != rj {
			return ri < rj
		}
		if merged[i].Skill.SortOrder != merged[j].Skill.SortOrder {
			return merged[i].Skill.SortOrder < merged[j].Skill.SortOrder
		}
		return merged[i].Skill.Slug < merged[j].Skill.Slug
	})
	return merged, nil
}

// ResolveSkillsBlockForTurn resolves effective active skills for a chat turn and returns the
// rendered L1 <available_skills> block along with the active skill count.
func (s *Service) ResolveSkillsBlockForTurn(ctx context.Context, userID, botID, currentUserMessage string) (string, int, error) {
	effective, err := s.ResolveEffectiveSkillsForBot(ctx, userID, botID, currentUserMessage)
	if err != nil {
		return "", 0, err
	}
	if len(effective) == 0 {
		return "", 0, nil
	}
	return RenderAvailableSkillsBlock(effective), len(effective), nil
}

func skillScopeRank(scope protocol.SkillScope) int {
	if scope == protocol.SkillScopeBot {
		return 0
	}
	return 1
}

func isExplicitlyMentioned(lowerMsg string, sk store.Skill) bool {
	if lowerMsg == "" {
		return false
	}
	if sk.Slug != "" && hasExplicitSlashSlugMention(lowerMsg, strings.ToLower(sk.Slug)) {
		return true
	}
	if name := strings.ToLower(strings.TrimSpace(sk.Name)); name != "" && strings.Contains(lowerMsg, name) {
		return true
	}
	return false
}

func hasExplicitSlashSlugMention(lowerMsg, lowerSlug string) bool {
	needle := "/" + lowerSlug
	start := 0
	for start < len(lowerMsg) {
		idx := strings.Index(lowerMsg[start:], needle)
		if idx < 0 {
			return false
		}
		pos := start + idx
		end := pos + len(needle)
		beforeOK := true
		if pos > 0 {
			b := lowerMsg[pos-1]
			if (b >= 'a' && b <= 'z') || (b >= '0' && b <= '9') || b == ':' || b == '/' || b == '.' || b == '_' || b == '-' || b == '~' {
				beforeOK = false
			}
		}
		afterOK := true
		if end < len(lowerMsg) {
			a := lowerMsg[end]
			if (a >= 'a' && a <= 'z') || (a >= '0' && a <= '9') || a == '_' || a == '-' || a == '/' || a == '.' {
				afterOK = false
			}
		}
		if beforeOK && afterOK {
			return true
		}
		start = pos + 1
	}
	return false
}

// ClearingAvailableSkillsBlock is emitted when skills were previously injected into the session
// history and have now all been disabled/deleted, so the model stops assuming old skills exist.
const ClearingAvailableSkillsBlock = "<available_skills>\nNo active skills are enabled for this assistant.\n</available_skills>"

// RenderAvailableSkillsBlock renders the deterministic pure-English L1 <available_skills> block
// aligned with V4.5 PRD §4.1 (capped at 40 entries, 120-rune single-line descriptions).
func RenderAvailableSkillsBlock(effective []EffectiveSkill) string {
	if len(effective) == 0 {
		return ""
	}
	var b strings.Builder
	b.WriteString("<available_skills>\n")
	b.WriteString("Active skills for this assistant. When the user's request matches a skill below (or names /<slug>), call skill_read(skill=\"<slug>\") BEFORE answering or acting so you follow its exact workflow; never guess a skill's instructions.\n")

	limit := len(effective)
	if limit > protocol.SkillL1IndexMaxItems {
		limit = protocol.SkillL1IndexMaxItems
	}
	for i := 0; i < limit; i++ {
		es := effective[i]
		name := collapseSingleLine(es.Skill.Name, protocol.SkillMaxNameRunes)
		desc := collapseSingleLine(es.Skill.Description, protocol.SkillL1DescriptionMaxRunes)
		b.WriteString("- ")
		b.WriteString(es.Skill.Slug)
		b.WriteString(" (")
		b.WriteString(fmt.Sprintf("%q", name))
		b.WriteString(")")
		totalCompanion := len(es.Skill.Files) + es.AssetCount
		if totalCompanion > 0 {
			b.WriteString(fmt.Sprintf(" [%d files]", totalCompanion))
		}
		b.WriteString(": ")
		b.WriteString(desc)
		b.WriteByte('\n')
	}
	if len(effective) > protocol.SkillL1IndexMaxItems {
		overflow := len(effective) - protocol.SkillL1IndexMaxItems
		b.WriteString(fmt.Sprintf("(+ %d more active skills omitted from preview; call skill_read(query=\"<keywords>\") to search all active skills.)\n", overflow))
	}
	b.WriteString("</available_skills>")
	return b.String()
}

func collapseSingleLine(s string, maxRunes int) string {
	fields := strings.Fields(s)
	collapsed := strings.Join(fields, " ")
	runes := []rune(collapsed)
	if len(runes) <= maxRunes {
		return collapsed
	}
	if maxRunes <= 1 {
		return string(runes[:maxRunes])
	}
	return string(runes[:maxRunes-1]) + "…"
}
