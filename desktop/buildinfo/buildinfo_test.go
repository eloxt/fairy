//go:build !fairy_dev_update

package buildinfo

import "testing"

func TestReleaseBuildIgnoresDevUpdateEnvVars(t *testing.T) {
	t.Setenv("FAIRY_DEV_UPDATE_BASE_URL", "http://127.0.0.1:9999")
	t.Setenv("FAIRY_DEV_UPDATE_CHANNEL", "beta")
	t.Setenv("FAIRY_DEV_UPDATE_PUBKEY", "AAAAAAAAAAAAAAAAAAAAAAAAAAAAAAAAAAAAAAAAAAA=")

	base, ch, pub, configured := UpdateConfig()
	if configured {
		t.Fatalf("release build must ignore FAIRY_DEV_UPDATE_* env vars, got base=%q ch=%q pub=%q", base, ch, pub)
	}
	if base != "" || ch != "" || pub != "" {
		t.Fatalf("expected empty update config by default, got base=%q ch=%q pub=%q", base, ch, pub)
	}
	if AllowInsecureDevUpdateURL() {
		t.Fatal("release build must never allow insecure HTTP update URLs")
	}
}

func TestDisplayAndRawVersion(t *testing.T) {
	orig := Version
	defer func() { Version = orig }()

	Version = "dev"
	if got := DisplayVersion(); got != "dev" {
		t.Fatalf("DisplayVersion(dev) = %q, want dev", got)
	}
	if got := RawVersion(); got != "dev" {
		t.Fatalf("RawVersion(dev) = %q, want dev", got)
	}

	Version = "2.5.0"
	if got := DisplayVersion(); got != "v2.5.0" {
		t.Fatalf("DisplayVersion(2.5.0) = %q, want v2.5.0", got)
	}
	if got := RawVersion(); got != "2.5.0" {
		t.Fatalf("RawVersion(2.5.0) = %q, want 2.5.0", got)
	}

	Version = "v2.5.1"
	if got := DisplayVersion(); got != "v2.5.1" {
		t.Fatalf("DisplayVersion(v2.5.1) = %q, want v2.5.1", got)
	}
	if got := RawVersion(); got != "2.5.1" {
		t.Fatalf("RawVersion(v2.5.1) = %q, want 2.5.1", got)
	}
}
