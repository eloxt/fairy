package skills

import (
	"archive/zip"
	"bytes"
	"fmt"
	"sort"
	"strings"
	"time"

	"github.com/eloxt/fairy/server/internal/store"
)

// ExportZip serializes a skill (SKILL.md + companion files + binary template assets) into a
// deterministic standard Agent Skills .zip archive rooted at `<slug>/`.
func ExportZip(sk store.Skill, assets []store.SkillAsset) ([]byte, error) {
	root := NormalizeSlug(sk.Slug)
	if root == "" {
		root = "skill"
	}

	var buf bytes.Buffer
	zw := zip.NewWriter(&buf)

	modTime := sk.UpdatedAt.UTC()
	if modTime.IsZero() {
		modTime = time.Unix(0, 0).UTC()
	}

	writeEntry := func(relPath string, data []byte) error {
		hdr := &zip.FileHeader{
			Name:     root + "/" + strings.TrimLeft(relPath, "/"),
			Method:   zip.Deflate,
			Modified: modTime,
		}
		w, err := zw.CreateHeader(hdr)
		if err != nil {
			return err
		}
		_, err = w.Write(data)
		return err
	}

	// 1. Entrypoint SKILL.md
	skillMD := FormatSkillMarkdown(sk)
	if err := writeEntry("SKILL.md", []byte(skillMD)); err != nil {
		_ = zw.Close()
		return nil, fmt.Errorf("write SKILL.md: %w", err)
	}

	// 2. Companion UTF-8 files (sorted deterministically)
	files := append([]store.SkillFile(nil), sk.Files...)
	sort.Slice(files, func(i, j int) bool { return files[i].FilePath < files[j].FilePath })
	for _, f := range files {
		if err := writeEntry(f.FilePath, []byte(f.Content)); err != nil {
			_ = zw.Close()
			return nil, fmt.Errorf("write companion file %s: %w", f.FilePath, err)
		}
	}

	// 3. Binary template assets (sorted deterministically)
	sortedAssets := append([]store.SkillAsset(nil), assets...)
	sort.Slice(sortedAssets, func(i, j int) bool { return sortedAssets[i].Path < sortedAssets[j].Path })
	for _, a := range sortedAssets {
		if err := writeEntry(a.Path, a.Data); err != nil {
			_ = zw.Close()
			return nil, fmt.Errorf("write asset %s: %w", a.Path, err)
		}
	}

	if err := zw.Close(); err != nil {
		return nil, fmt.Errorf("finalize zip: %w", err)
	}
	return buf.Bytes(), nil
}
