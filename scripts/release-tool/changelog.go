package main

import (
	"encoding/json"
	"errors"
	"fmt"
	"os"
	"path/filepath"
	"regexp"
	"strings"
)

var semverPattern = regexp.MustCompile(`^[0-9]+\.[0-9]+\.[0-9]+(?:-[0-9A-Za-z.-]+)?(?:\+[0-9A-Za-z.-]+)?$`)

// ValidateSemVer checks that v is a clean semver string without a leading "v".
func ValidateSemVer(v string) error {
	v = strings.TrimSpace(v)
	if !semverPattern.MatchString(v) {
		return fmt.Errorf("invalid semver %q (expected e.g. 2.5.0)", v)
	}
	return nil
}

// ReadVersionFile reads the single-source VERSION file from repoRoot.
func ReadVersionFile(repoRoot string) (string, error) {
	raw, err := os.ReadFile(filepath.Join(repoRoot, "VERSION"))
	if err != nil {
		return "", fmt.Errorf("read VERSION: %w", err)
	}
	v := strings.TrimSpace(string(raw))
	if err := ValidateSemVer(v); err != nil {
		return "", fmt.Errorf("VERSION file: %w", err)
	}
	return v, nil
}

// ValidateMyGoJSONVersion verifies desktop/mygo.json matches the release version.
func ValidateMyGoJSONVersion(repoRoot, expectedVersion string) error {
	raw, err := os.ReadFile(filepath.Join(repoRoot, "desktop", "mygo.json"))
	if err != nil {
		return fmt.Errorf("read desktop/mygo.json: %w", err)
	}
	var doc struct {
		Version string `json:"version"`
	}
	if err := json.Unmarshal(raw, &doc); err != nil {
		return fmt.Errorf("parse desktop/mygo.json: %w", err)
	}
	got := strings.TrimSpace(doc.Version)
	if got != strings.TrimSpace(expectedVersion) {
		return fmt.Errorf("desktop/mygo.json version %q does not match release version %q", got, expectedVersion)
	}
	return nil
}

// ExtractedChangelog holds both the bullet list for latest.json release_notes
// and the Markdown notes string for update-<target>.json from a single CHANGELOG.md source.
type ExtractedChangelog struct {
	Version      string
	ReleaseDate  string
	ReleaseNotes []string
	Markdown     string
}

// ParseChangelogSection extracts the exact `## [<version>]` section from CHANGELOG.md content.
func ParseChangelogSection(content, targetVersion string) (ExtractedChangelog, error) {
	targetVersion = strings.TrimPrefix(strings.TrimSpace(targetVersion), "v")
	if targetVersion == "" {
		return ExtractedChangelog{}, errors.New("empty version for changelog extraction")
	}

	headerPrefix := "## [" + targetVersion + "]"
	lines := strings.Split(strings.ReplaceAll(content, "\r\n", "\n"), "\n")

	inSection := false
	releaseDate := ""
	var sectionLines []string
	var bullets []string

	for _, rawLine := range lines {
		trimmed := strings.TrimSpace(rawLine)
		if strings.HasPrefix(trimmed, "## [") {
			if inSection {
				break
			}
			if strings.HasPrefix(trimmed, headerPrefix) {
				inSection = true
				rest := strings.TrimSpace(strings.TrimPrefix(trimmed, headerPrefix))
				if strings.HasPrefix(rest, "-") {
					releaseDate = strings.TrimSpace(strings.TrimPrefix(rest, "-"))
				}
				continue
			}
		}
		if !inSection {
			continue
		}
		sectionLines = append(sectionLines, rawLine)
		if strings.HasPrefix(trimmed, "- ") || strings.HasPrefix(trimmed, "* ") {
			note := strings.TrimSpace(trimmed[2:])
			if note != "" {
				bullets = append(bullets, note)
			}
		}
	}

	if !inSection {
		return ExtractedChangelog{}, fmt.Errorf("CHANGELOG.md missing section %q", headerPrefix)
	}
	md := strings.TrimSpace(strings.Join(sectionLines, "\n"))
	if md == "" || len(bullets) == 0 {
		return ExtractedChangelog{}, fmt.Errorf("CHANGELOG.md section %q has no release notes bullets", headerPrefix)
	}

	return ExtractedChangelog{
		Version:      targetVersion,
		ReleaseDate:  releaseDate,
		ReleaseNotes: bullets,
		Markdown:     md,
	}, nil
}

// ExtractChangelogFromRepo reads CHANGELOG.md at repoRoot and extracts targetVersion.
func ExtractChangelogFromRepo(repoRoot, targetVersion string) (ExtractedChangelog, error) {
	raw, err := os.ReadFile(filepath.Join(repoRoot, "CHANGELOG.md"))
	if err != nil {
		return ExtractedChangelog{}, fmt.Errorf("read CHANGELOG.md: %w", err)
	}
	return ParseChangelogSection(string(raw), targetVersion)
}
