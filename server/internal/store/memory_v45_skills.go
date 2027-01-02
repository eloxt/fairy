package store

import (
	"context"
	"sort"
	"strings"
	"time"

	"github.com/google/uuid"

	"github.com/eloxt/fairy/shared/protocol"
)

func (m *MemoryStore) CreateSkill(_ context.Context, sk Skill, assets []SkillAsset) (Skill, []SkillAsset, error) {
	unlock := m.lock()
	defer unlock()

	if !sk.Scope.IsValid() {
		return Skill{}, nil, ErrConflict
	}
	if sk.Scope == protocol.SkillScopeGlobal {
		sk.OwnerUserID = nil
		sk.BotID = nil
	} else if sk.OwnerUserID == nil || sk.BotID == nil || strings.TrimSpace(*sk.OwnerUserID) == "" || strings.TrimSpace(*sk.BotID) == "" {
		return Skill{}, nil, ErrNotFound
	}
	if strings.TrimSpace(sk.ID) == "" {
		sk.ID = uuid.NewString()
	}
	if sk.Version < 1 {
		sk.Version = 1
	}
	if !sk.CreatedBy.IsValid() {
		sk.CreatedBy = protocol.SkillCreatedByUI
	}
	now := time.Now().UTC()
	if sk.CreatedAt.IsZero() {
		sk.CreatedAt = now
	}
	if sk.UpdatedAt.IsZero() {
		sk.UpdatedAt = now
	}

	// Unique slug check per scope/bot.
	for _, existing := range m.state.skills {
		if existing.Scope != sk.Scope || existing.Slug != sk.Slug {
			continue
		}
		if sk.Scope == protocol.SkillScopeGlobal {
			return Skill{}, nil, ErrConflict
		}
		if existing.BotID != nil && sk.BotID != nil && *existing.BotID == *sk.BotID {
			return Skill{}, nil, ErrConflict
		}
	}

	storedSkill := cloneSkill(sk)
	m.state.skills[storedSkill.ID] = storedSkill

	seenAssetPaths := make(map[string]struct{}, len(assets))
	storedAssets := make([]SkillAsset, 0, len(assets))
	for _, a := range assets {
		if _, dup := seenAssetPaths[a.Path]; dup {
			continue
		}
		seenAssetPaths[a.Path] = struct{}{}
		if strings.TrimSpace(a.ID) == "" {
			a.ID = uuid.NewString()
		}
		a.SkillID = storedSkill.ID
		if a.CreatedAt.IsZero() {
			a.CreatedAt = now
		}
		if a.SizeBytes <= 0 {
			a.SizeBytes = len(a.Data)
		}
		cp := cloneSkillAsset(a, true)
		m.state.skillAssets[cp.ID] = cp
		storedAssets = append(storedAssets, cloneSkillAsset(cp, false))
	}
	sort.Slice(storedAssets, func(i, j int) bool {
		return storedAssets[i].Path < storedAssets[j].Path
	})

	return cloneSkill(storedSkill), storedAssets, nil
}

func (m *MemoryStore) GetSkillByID(_ context.Context, id string) (Skill, []SkillAsset, error) {
	unlock := m.lock()
	defer unlock()

	sk, ok := m.state.skills[strings.TrimSpace(id)]
	if !ok {
		return Skill{}, nil, ErrNotFound
	}
	assets := m.listSkillAssetsLocked(sk.ID, false)
	return cloneSkill(sk), assets, nil
}

func (m *MemoryStore) GetSkillBySlug(_ context.Context, scope protocol.SkillScope, ownerUserID, botID, slug string) (Skill, []SkillAsset, error) {
	unlock := m.lock()
	defer unlock()

	slug = strings.TrimSpace(slug)
	ownerUserID = strings.TrimSpace(ownerUserID)
	botID = strings.TrimSpace(botID)

	for _, sk := range m.state.skills {
		if sk.Scope != scope || sk.Slug != slug {
			continue
		}
		if scope == protocol.SkillScopeGlobal {
			return cloneSkill(sk), m.listSkillAssetsLocked(sk.ID, false), nil
		}
		if sk.OwnerUserID != nil && sk.BotID != nil && *sk.OwnerUserID == ownerUserID && *sk.BotID == botID {
			return cloneSkill(sk), m.listSkillAssetsLocked(sk.ID, false), nil
		}
	}
	return Skill{}, nil, ErrNotFound
}

func (m *MemoryStore) ListGlobalSkills(_ context.Context, enabledOnly bool) ([]Skill, map[string]int, error) {
	unlock := m.lock()
	defer unlock()

	out := make([]Skill, 0)
	assetCounts := make(map[string]int)
	for _, sk := range m.state.skills {
		if sk.Scope != protocol.SkillScopeGlobal {
			continue
		}
		if enabledOnly && !sk.IsEnabled {
			continue
		}
		out = append(out, cloneSkill(sk))
		assetCounts[sk.ID] = m.countSkillAssetsLocked(sk.ID)
	}
	sortSkillsCanonical(out)
	return out, assetCounts, nil
}

func (m *MemoryStore) ListBotSkills(_ context.Context, ownerUserID, botID string, enabledOnly bool) ([]Skill, map[string]int, error) {
	unlock := m.lock()
	defer unlock()

	ownerUserID = strings.TrimSpace(ownerUserID)
	botID = strings.TrimSpace(botID)
	out := make([]Skill, 0)
	assetCounts := make(map[string]int)
	for _, sk := range m.state.skills {
		if sk.Scope != protocol.SkillScopeBot {
			continue
		}
		if sk.OwnerUserID == nil || sk.BotID == nil || *sk.OwnerUserID != ownerUserID || *sk.BotID != botID {
			continue
		}
		if enabledOnly && !sk.IsEnabled {
			continue
		}
		out = append(out, cloneSkill(sk))
		assetCounts[sk.ID] = m.countSkillAssetsLocked(sk.ID)
	}
	sortSkillsCanonical(out)
	return out, assetCounts, nil
}

func (m *MemoryStore) UpdateSkill(
	_ context.Context,
	sk Skill,
	expectedVersion *int,
	replaceAssets bool,
	newAssets []SkillAsset,
	deleteAssetPaths []string,
) (Skill, []SkillAsset, error) {
	unlock := m.lock()
	defer unlock()

	existing, ok := m.state.skills[strings.TrimSpace(sk.ID)]
	if !ok {
		return Skill{}, nil, ErrNotFound
	}
	if expectedVersion != nil && existing.Version != *expectedVersion {
		return Skill{}, nil, ErrConflict
	}

	// Check unique slug collision against other rows in same scope/bot.
	for id, other := range m.state.skills {
		if id == existing.ID || other.Scope != existing.Scope || other.Slug != sk.Slug {
			continue
		}
		if existing.Scope == protocol.SkillScopeGlobal {
			return Skill{}, nil, ErrConflict
		}
		if existing.BotID != nil && other.BotID != nil && *existing.BotID == *other.BotID {
			return Skill{}, nil, ErrConflict
		}
	}

	now := time.Now().UTC()
	updated := cloneSkill(existing)
	updated.Slug = sk.Slug
	updated.Name = sk.Name
	updated.Description = sk.Description
	updated.Content = sk.Content
	updated.FrontmatterMeta = cloneSkillFrontmatterMeta(sk.FrontmatterMeta)
	if len(sk.Files) > 0 {
		updated.Files = make([]SkillFile, len(sk.Files))
		copy(updated.Files, sk.Files)
	} else {
		updated.Files = nil
	}
	updated.IsEnabled = sk.IsEnabled
	updated.SortOrder = sk.SortOrder
	updated.Version = existing.Version + 1
	updated.UpdatedAt = now

	m.state.skills[updated.ID] = updated

	if replaceAssets {
		for aid, a := range m.state.skillAssets {
			if a.SkillID == updated.ID {
				delete(m.state.skillAssets, aid)
			}
		}
	} else if len(deleteAssetPaths) > 0 {
		delSet := make(map[string]struct{}, len(deleteAssetPaths))
		for _, p := range deleteAssetPaths {
			delSet[strings.TrimSpace(p)] = struct{}{}
		}
		for aid, a := range m.state.skillAssets {
			if a.SkillID == updated.ID {
				if _, ok := delSet[a.Path]; ok {
					delete(m.state.skillAssets, aid)
				}
			}
		}
	}

	for _, a := range newAssets {
		// Upsert by (skill_id, path)
		for aid, existingAsset := range m.state.skillAssets {
			if existingAsset.SkillID == updated.ID && existingAsset.Path == a.Path {
				delete(m.state.skillAssets, aid)
			}
		}
		if strings.TrimSpace(a.ID) == "" {
			a.ID = uuid.NewString()
		}
		a.SkillID = updated.ID
		if a.CreatedAt.IsZero() {
			a.CreatedAt = now
		}
		if a.SizeBytes <= 0 {
			a.SizeBytes = len(a.Data)
		}
		m.state.skillAssets[a.ID] = cloneSkillAsset(a, true)
	}

	return cloneSkill(updated), m.listSkillAssetsLocked(updated.ID, false), nil
}

func (m *MemoryStore) DeleteSkill(_ context.Context, id string, expectedVersion *int) (Skill, error) {
	unlock := m.lock()
	defer unlock()

	id = strings.TrimSpace(id)
	existing, ok := m.state.skills[id]
	if !ok {
		return Skill{}, ErrNotFound
	}
	if expectedVersion != nil && existing.Version != *expectedVersion {
		return Skill{}, ErrConflict
	}
	delete(m.state.skills, id)
	for aid, a := range m.state.skillAssets {
		if a.SkillID == id {
			delete(m.state.skillAssets, aid)
		}
	}
	return cloneSkill(existing), nil
}

func (m *MemoryStore) GetSkillAssetByPath(_ context.Context, skillID, assetPath string) (SkillAsset, error) {
	unlock := m.lock()
	defer unlock()

	skillID = strings.TrimSpace(skillID)
	assetPath = strings.TrimSpace(assetPath)
	for _, a := range m.state.skillAssets {
		if a.SkillID == skillID && a.Path == assetPath {
			return cloneSkillAsset(a, true), nil
		}
	}
	return SkillAsset{}, ErrNotFound
}

func (m *MemoryStore) ListSkillAssets(_ context.Context, skillID string, includeData bool) ([]SkillAsset, error) {
	unlock := m.lock()
	defer unlock()
	return m.listSkillAssetsLocked(strings.TrimSpace(skillID), includeData), nil
}

func (m *MemoryStore) FindAttachedByBotSHA256(_ context.Context, userID, botID, sha256Hex string) (Attachment, error) {
	unlock := m.lock()
	defer unlock()

	userID = strings.TrimSpace(userID)
	botID = strings.TrimSpace(botID)
	sha256Hex = strings.ToLower(strings.TrimSpace(sha256Hex))
	var best *Attachment
	for _, att := range m.state.attachments {
		if att.UserID != userID || att.BotID != botID || att.Status != protocol.AttachmentStatusAttached {
			continue
		}
		if strings.ToLower(att.SHA256) != sha256Hex {
			continue
		}
		if best == nil || att.CreatedAt.After(best.CreatedAt) {
			cp := att
			best = &cp
		}
	}
	if best == nil {
		return Attachment{}, ErrNotFound
	}
	return *best, nil
}

func (m *MemoryStore) listSkillAssetsLocked(skillID string, includeData bool) []SkillAsset {
	out := make([]SkillAsset, 0)
	for _, a := range m.state.skillAssets {
		if a.SkillID == skillID {
			out = append(out, cloneSkillAsset(a, includeData))
		}
	}
	sort.Slice(out, func(i, j int) bool {
		return out[i].Path < out[j].Path
	})
	return out
}

func (m *MemoryStore) countSkillAssetsLocked(skillID string) int {
	n := 0
	for _, a := range m.state.skillAssets {
		if a.SkillID == skillID {
			n++
		}
	}
	return n
}

func sortSkillsCanonical(skills []Skill) {
	sort.Slice(skills, func(i, j int) bool {
		if skills[i].SortOrder != skills[j].SortOrder {
			return skills[i].SortOrder < skills[j].SortOrder
		}
		return skills[i].Slug < skills[j].Slug
	})
}
