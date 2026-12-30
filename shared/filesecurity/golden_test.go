package filesecurity

import (
	"encoding/json"
	"errors"
	"os"
	"path/filepath"
	"testing"
)

type fileSecurityGoldenSuite struct {
	Version                 int                          `json:"version"`
	Description             string                       `json:"description"`
	CheckSensitivePath      []goldenSensitiveCase        `json:"check_sensitive_path"`
	IsUnsafeRawPath         []goldenUnsafeRawCase        `json:"is_unsafe_raw_path"`
	HasRelativeParentEscape []goldenParentEscapeCase     `json:"has_relative_parent_escape"`
	IsWithinRoot            []goldenWithinRootCase       `json:"is_within_root"`
	ValidateAuthorizedPath  []goldenValidateAuthPathCase `json:"validate_authorized_path"`
}

type goldenSensitiveCase struct {
	Name    string `json:"name"`
	Path    string `json:"path"`
	Blocked bool   `json:"blocked"`
}

type goldenUnsafeRawCase struct {
	Name   string `json:"name"`
	Path   string `json:"path"`
	Unsafe bool   `json:"unsafe"`
}

type goldenParentEscapeCase struct {
	Name    string `json:"name"`
	Path    string `json:"path"`
	Escapes bool   `json:"escapes"`
}

type goldenWithinRootCase struct {
	Name   string `json:"name"`
	Root   string `json:"root"`
	Target string `json:"target"`
	OK     bool   `json:"ok"`
	Rel    string `json:"rel"`
}

type goldenValidateAuthPathCase struct {
	Name      string   `json:"name"`
	Roots     []string `json:"roots"`
	Target    string   `json:"target"`
	WantError string   `json:"want_error"`
	WantRel   string   `json:"want_rel"`
}

func TestFileSecurityGoldenVectors(t *testing.T) {
	goldenPath := filepath.Join("..", "testdata", "golden", "filesecurity_golden.json")
	raw, err := os.ReadFile(goldenPath)
	if err != nil {
		t.Fatalf("read golden file %s: %v", goldenPath, err)
	}

	var suite fileSecurityGoldenSuite
	if err := json.Unmarshal(raw, &suite); err != nil {
		t.Fatalf("unmarshal golden file %s: %v", goldenPath, err)
	}

	total := len(suite.CheckSensitivePath) +
		len(suite.IsUnsafeRawPath) +
		len(suite.HasRelativeParentEscape) +
		len(suite.IsWithinRoot) +
		len(suite.ValidateAuthorizedPath)
	if total < 60 {
		t.Fatalf("expected >= 60 golden vectors in filesecurity_golden.json, got %d", total)
	}

	for _, tc := range suite.CheckSensitivePath {
		t.Run("sensitive/"+tc.Name, func(t *testing.T) {
			got, reason := CheckSensitivePath(tc.Path)
			if got != tc.Blocked {
				t.Fatalf("CheckSensitivePath(%q) = (%v, %q), want blocked=%v", tc.Path, got, reason, tc.Blocked)
			}
		})
	}

	for _, tc := range suite.IsUnsafeRawPath {
		t.Run("unsafe_raw/"+tc.Name, func(t *testing.T) {
			got, reason := IsUnsafeRawPath(tc.Path)
			if got != tc.Unsafe {
				t.Fatalf("IsUnsafeRawPath(%q) = (%v, %q), want unsafe=%v", tc.Path, got, reason, tc.Unsafe)
			}
		})
	}

	for _, tc := range suite.HasRelativeParentEscape {
		t.Run("parent_escape/"+tc.Name, func(t *testing.T) {
			got := HasRelativeParentEscape(tc.Path)
			if got != tc.Escapes {
				t.Fatalf("HasRelativeParentEscape(%q) = %v, want %v", tc.Path, got, tc.Escapes)
			}
		})
	}

	for _, tc := range suite.IsWithinRoot {
		t.Run("within_root/"+tc.Name, func(t *testing.T) {
			rel, ok := IsWithinRoot(tc.Root, tc.Target)
			if ok != tc.OK {
				t.Fatalf("IsWithinRoot(%q, %q) ok=%v, want %v (rel=%q)", tc.Root, tc.Target, ok, tc.OK, rel)
			}
			if ok && rel != tc.Rel {
				t.Fatalf("IsWithinRoot(%q, %q) rel=%q, want %q", tc.Root, tc.Target, rel, tc.Rel)
			}
		})
	}

	for _, tc := range suite.ValidateAuthorizedPath {
		t.Run("validate_authorized/"+tc.Name, func(t *testing.T) {
			_, rel, err := ValidateAuthorizedPath(tc.Roots, tc.Target)
			gotCode := classifyGoldenFileSecurityErr(err)
			if gotCode != tc.WantError {
				t.Fatalf("ValidateAuthorizedPath(%v, %q) err=%v (code=%q), want %q", tc.Roots, tc.Target, err, gotCode, tc.WantError)
			}
			if tc.WantError == "" && rel != tc.WantRel {
				t.Fatalf("ValidateAuthorizedPath(%v, %q) rel=%q, want %q", tc.Roots, tc.Target, rel, tc.WantRel)
			}
		})
	}
}

func classifyGoldenFileSecurityErr(err error) string {
	switch {
	case err == nil:
		return ""
	case errors.Is(err, ErrNoAuthorizedDirs):
		return "no_authorized_dirs"
	case errors.Is(err, ErrInvalidPath):
		return "invalid_path"
	case errors.Is(err, ErrSensitiveFileBlocked):
		return "sensitive_file_blocked"
	case errors.Is(err, ErrPathOutsideAuthorizedDirs):
		return "path_outside_authorized_dirs"
	case errors.Is(err, ErrDirectoryRequired):
		return "directory_required"
	default:
		return err.Error()
	}
}
