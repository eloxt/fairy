package mcpclient

import (
	"regexp"
	"strings"
	"testing"
)

func TestSafeToolName_RegexSanitizationAndCollisionDedup(t *testing.T) {
	re := regexp.MustCompile(`^[a-zA-Z0-9_-]{1,64}$`)

	cases := []struct {
		serverID string
		rawName  string
	}{
		{"srv-1234-5678", "github/issues.create:v2 (beta)"},
		{"srv-1234-5678", "查询/订单 详情"},
		{"srv-1234-5678", strings.Repeat("very_long_tool_name_", 10)},
		{"srv-1234-5678", "a__b///c"},
	}

	seen := make(map[string]string)
	for _, tc := range cases {
		safe := SafeToolName(tc.serverID, tc.rawName)
		if !re.MatchString(safe) {
			t.Fatalf("SafeToolName(%q, %q) = %q failed regex ^[a-zA-Z0-9_-]{1,64}$", tc.serverID, tc.rawName, safe)
		}
		if strings.Contains(safe, "__") {
			t.Fatalf("expected collapsed underscores in %q", safe)
		}
		if prev, dup := seen[safe]; dup {
			t.Fatalf("collision between %q and %q -> %q", prev, tc.rawName, safe)
		}
		seen[safe] = tc.rawName
	}

	// Distinct raw names that sanitize to the same slug must NOT collide.
	n1 := SafeToolName("srv-1", "foo/bar")
	n2 := SafeToolName("srv-1", "foo.bar")
	if n1 == n2 {
		t.Fatalf("expected distinct hashed names for foo/bar vs foo.bar, both got %q", n1)
	}
}
