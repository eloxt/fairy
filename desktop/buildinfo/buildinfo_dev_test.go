//go:build fairy_dev_update

package buildinfo

import "testing"

func TestDevBuildTagAllowsEnvOverride(t *testing.T) {
	t.Setenv("FAIRY_DEV_UPDATE_BASE_URL", "http://127.0.0.1:18080/")
	t.Setenv("FAIRY_DEV_UPDATE_CHANNEL", "beta")
	t.Setenv("FAIRY_DEV_UPDATE_PUBKEY", "AAAAAAAAAAAAAAAAAAAAAAAAAAAAAAAAAAAAAAAAAAA=")

	base, ch, pub, configured := UpdateConfig()
	if !configured {
		t.Fatal("expected fairy_dev_update build to allow env override")
	}
	if base != "http://127.0.0.1:18080" || ch != "beta" || pub == "" {
		t.Fatalf("unexpected dev override config: base=%q ch=%q pub=%q", base, ch, pub)
	}
	if !AllowInsecureDevUpdateURL() {
		t.Fatal("expected AllowInsecureDevUpdateURL() == true under fairy_dev_update tag")
	}
}
