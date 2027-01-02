package store

import (
	"encoding/json"
	"time"

	"github.com/eloxt/fairy/shared/protocol"
)

// SkillFile represents one UTF-8 companion text file stored inside skills.files_json.
type SkillFile struct {
	FilePath  string `json:"file_path"`
	Content   string `json:"content"`
	SizeBytes int    `json:"size_bytes,omitempty"`
}

// Skill represents one row in the skills table (scope = 'global' or 'bot').
type Skill struct {
	ID              string
	Scope           protocol.SkillScope
	OwnerUserID     *string
	BotID           *string
	Slug            string
	Name            string
	Description     string
	Content         string
	FrontmatterMeta protocol.SkillFrontmatterMeta
	Files           []SkillFile
	IsEnabled       bool
	SortOrder       int
	Version         int
	CreatedBy       protocol.SkillCreatedBy
	CreatedAt       time.Time
	UpdatedAt       time.Time
}

// SkillAsset represents one binary template asset row in skill_assets.
type SkillAsset struct {
	ID        string
	SkillID   string
	Path      string
	Filename  string
	MIMEType  string
	SizeBytes int
	SHA256    string
	Data      []byte
	CreatedAt time.Time
}

func (a SkillAsset) ToDTO() protocol.SkillAssetDTO {
	return protocol.SkillAssetDTO{
		ID:        a.ID,
		Path:      a.Path,
		Filename:  a.Filename,
		MIMEType:  a.MIMEType,
		SizeBytes: a.SizeBytes,
		SHA256:    a.SHA256,
	}
}

func (sk Skill) ToSummaryDTO(assetCount int) protocol.SkillSummaryDTO {
	var botPtr *string
	if sk.BotID != nil {
		cp := *sk.BotID
		botPtr = &cp
	}
	var hints []string
	if len(sk.FrontmatterMeta.AdaptationHints) > 0 {
		hints = append([]string(nil), sk.FrontmatterMeta.AdaptationHints...)
	}
	return protocol.SkillSummaryDTO{
		ID:              sk.ID,
		Scope:           sk.Scope,
		BotID:           botPtr,
		Slug:            sk.Slug,
		Name:            sk.Name,
		Description:     sk.Description,
		FileCount:       len(sk.Files),
		AssetCount:      assetCount,
		IsEnabled:       sk.IsEnabled,
		SortOrder:       sk.SortOrder,
		Version:         sk.Version,
		AdaptationHints: hints,
		CreatedBy:       sk.CreatedBy,
		CreatedAt:       sk.CreatedAt,
		UpdatedAt:       sk.UpdatedAt,
	}
}

func (sk Skill) ToDetailDTO(assets []SkillAsset) protocol.SkillDetailDTO {
	files := make([]protocol.SkillFileDTO, 0, len(sk.Files))
	for _, f := range sk.Files {
		sz := f.SizeBytes
		if sz == 0 {
			sz = len(f.Content)
		}
		files = append(files, protocol.SkillFileDTO{
			FilePath:  f.FilePath,
			Content:   f.Content,
			SizeBytes: sz,
		})
	}
	assetDTOs := make([]protocol.SkillAssetDTO, 0, len(assets))
	for _, a := range assets {
		assetDTOs = append(assetDTOs, a.ToDTO())
	}
	meta := cloneSkillFrontmatterMeta(sk.FrontmatterMeta)
	return protocol.SkillDetailDTO{
		SkillSummaryDTO: sk.ToSummaryDTO(len(assetDTOs)),
		Content:         sk.Content,
		FrontmatterMeta: meta,
		Files:           files,
		Assets:          assetDTOs,
	}
}

func cloneSkillFrontmatterMeta(in protocol.SkillFrontmatterMeta) protocol.SkillFrontmatterMeta {
	out := protocol.SkillFrontmatterMeta{
		DisableModelInvocation: in.DisableModelInvocation,
		License:                in.License,
	}
	if len(in.AllowedTools) > 0 {
		out.AllowedTools = append([]string(nil), in.AllowedTools...)
	}
	if len(in.AdaptationHints) > 0 {
		out.AdaptationHints = append([]string(nil), in.AdaptationHints...)
	}
	if len(in.Metadata) > 0 {
		raw, err := json.Marshal(in.Metadata)
		if err == nil {
			var cloned map[string]any
			if json.Unmarshal(raw, &cloned) == nil {
				out.Metadata = cloned
			}
		}
	}
	return out
}

func cloneSkill(in Skill) Skill {
	out := in
	if in.OwnerUserID != nil {
		cp := *in.OwnerUserID
		out.OwnerUserID = &cp
	}
	if in.BotID != nil {
		cp := *in.BotID
		out.BotID = &cp
	}
	out.FrontmatterMeta = cloneSkillFrontmatterMeta(in.FrontmatterMeta)
	if len(in.Files) > 0 {
		out.Files = make([]SkillFile, len(in.Files))
		copy(out.Files, in.Files)
	} else {
		out.Files = nil
	}
	return out
}

func cloneSkillAsset(in SkillAsset, includeData bool) SkillAsset {
	out := in
	if includeData && len(in.Data) > 0 {
		out.Data = append([]byte(nil), in.Data...)
	} else {
		out.Data = nil
	}
	return out
}
