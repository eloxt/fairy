package shellrisk

import (
	"encoding/json"
	"os"
	"path/filepath"
	"testing"
)

type shellRiskGoldenSuite struct {
	Version     int                   `json:"version"`
	Description string                `json:"description"`
	Cases       []shellRiskGoldenCase `json:"cases"`
}

type shellRiskGoldenCase struct {
	Name     string   `json:"name"`
	Command  string   `json:"command"`
	WantTier RiskTier `json:"want_tier"`
}

func TestShellRiskGoldenVectors(t *testing.T) {
	goldenPath := filepath.Join("..", "testdata", "golden", "shellrisk_golden.json")
	raw, err := os.ReadFile(goldenPath)
	if err != nil {
		t.Fatalf("read golden file %s: %v", goldenPath, err)
	}

	var suite shellRiskGoldenSuite
	if err := json.Unmarshal(raw, &suite); err != nil {
		t.Fatalf("unmarshal golden file %s: %v", goldenPath, err)
	}

	if len(suite.Cases) < 60 {
		t.Fatalf("expected >= 60 golden vectors in shellrisk_golden.json, got %d", len(suite.Cases))
	}

	for _, tc := range suite.Cases {
		t.Run(tc.Name, func(t *testing.T) {
			got := Analyze(tc.Command)
			if got.Tier != tc.WantTier {
				t.Fatalf("Analyze(%q) = tier %q (reasons=%v), want %q", tc.Command, got.Tier, got.Reasons, tc.WantTier)
			}
			if got.Label != TierLabel(tc.WantTier) {
				t.Fatalf("Analyze(%q) label = %q, want %q", tc.Command, got.Label, TierLabel(tc.WantTier))
			}
			if IsHighRisk(tc.Command) != (tc.WantTier == TierHighRisk) {
				t.Fatalf("IsHighRisk(%q) = %v, want %v", tc.Command, IsHighRisk(tc.Command), tc.WantTier == TierHighRisk)
			}
		})
	}
}
