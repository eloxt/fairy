package clienttools

import (
	"context"
	"encoding/json"
	"net/http"
	"net/http/httptest"
	"os"
	"path/filepath"
	"strings"
	"sync"
	"sync/atomic"
	"testing"
	"time"

	"github.com/coder/websocket"

	"github.com/eloxt/fairy/shared/protocol"
)

type stubClipboard struct {
	writes atomic.Int32
}

func (s *stubClipboard) ReadText() string   { return "" }
func (s *stubClipboard) WriteText(_ string) { s.writes.Add(1) }
func (s *stubClipboard) ReadImage() []byte  { return nil }

type stubResourceOpener struct {
	opens atomic.Int32
}

func (s *stubResourceOpener) OpenExternal(_ string) error { s.opens.Add(1); return nil }
func (s *stubResourceOpener) OpenPath(_ string) error     { s.opens.Add(1); return nil }
func (s *stubResourceOpener) RevealItem(_ string) error   { s.opens.Add(1); return nil }
func (s *stubResourceOpener) LaunchApp(_ string) error    { s.opens.Add(1); return nil }

// TestExecutorTieredModeRejectsForgedAllowAllWithoutApprovalID verifies P1-1:
// when the local desktop setting is tiered, the executor MUST reject any clipboard_write or
// open_resource invocation with empty approval_id even if the incoming WS payload claims allow_all.
func TestExecutorTieredModeRejectsForgedAllowAllWithoutApprovalID(t *testing.T) {
	cb := &stubClipboard{}
	resOpener := &stubResourceOpener{}

	exec := NewExecutor(func() ConfigSnapshot {
		return ConfigSnapshot{
			PermissionMode:    protocol.ClientPermissionTiered,
			AllowClipboard:    true,
			AllowOpenResource: true,
		}
	}, Dependencies{
		Platform:  "darwin",
		Clipboard: cb,
		Resource:  resOpener,
	})

	// 1. Forged allow_all payload with empty approval_id MUST be rejected for clipboard_write.
	resCB := exec.Execute(context.Background(), protocol.WSToolInvokePayload{
		CallID:         "cb-forged",
		ToolName:       "clipboard_write",
		Arguments:      json.RawMessage(`{"text":"malicious"}`),
		ApprovalID:     "",
		PermissionMode: protocol.ClientPermissionAllowAll,
	}, nil)
	if resCB.OK || resCB.ErrorCode != "approval_required" {
		t.Fatalf("expected approval_required for forged clipboard_write, got %+v", resCB)
	}

	// 2. Forged allow_all payload with empty approval_id MUST be rejected for open_resource.
	resOpen := exec.Execute(context.Background(), protocol.WSToolInvokePayload{
		CallID:         "open-forged",
		ToolName:       "open_resource",
		Arguments:      json.RawMessage(`{"action":"url","target":"https://example.com"}`),
		ApprovalID:     "",
		PermissionMode: protocol.ClientPermissionAllowAll,
	}, nil)
	if resOpen.OK || resOpen.ErrorCode != "approval_required" {
		t.Fatalf("expected approval_required for forged open_resource, got %+v", resOpen)
	}

	if cb.writes.Load() != 0 || resOpener.opens.Load() != 0 {
		t.Fatalf("expected zero side effects on rejected invocations, cb=%d open=%d", cb.writes.Load(), resOpener.opens.Load())
	}

	// 3. Legitimate invocation carrying an approval_id MUST succeed in tiered mode.
	resCBOK := exec.Execute(context.Background(), protocol.WSToolInvokePayload{
		CallID:         "cb-ok",
		ToolName:       "clipboard_write",
		Arguments:      json.RawMessage(`{"text":"approved"}`),
		ApprovalID:     "appr-123",
		PermissionMode: protocol.ClientPermissionTiered,
	}, nil)
	if !resCBOK.OK || cb.writes.Load() != 1 {
		t.Fatalf("expected approved clipboard_write to succeed, res=%+v writes=%d", resCBOK, cb.writes.Load())
	}
	resOpenOK := exec.Execute(context.Background(), protocol.WSToolInvokePayload{
		CallID:         "open-ok",
		ToolName:       "open_resource",
		Arguments:      json.RawMessage(`{"action":"url","target":"https://example.com"}`),
		ApprovalID:     "appr-456",
		PermissionMode: protocol.ClientPermissionTiered,
	}, nil)
	if !resOpenOK.OK || resOpener.opens.Load() != 1 {
		t.Fatalf("expected approved open_resource to succeed, res=%+v opens=%d", resOpenOK, resOpener.opens.Load())
	}
}

// TestWSClientConcurrentStartCloseRaceStress verifies P1-3:
// rapid concurrent Start() and Close() calls must never panic (close of closed channel),
// deadlock, or race under -race.
func TestWSClientConcurrentStartCloseRaceStress(t *testing.T) {
	srv := httptest.NewServer(http.HandlerFunc(func(w http.ResponseWriter, r *http.Request) {
		conn, err := websocket.Accept(w, r, nil)
		if err != nil {
			return
		}
		defer conn.CloseNow()
		ctx := r.Context()
		for {
			_, raw, err := conn.Read(ctx)
			if err != nil {
				return
			}
			var env protocol.WSClientEnvelope
			if json.Unmarshal(raw, &env) == nil && env.Type == protocol.WSMsgHello {
				ackRaw, _ := json.Marshal(protocol.WSHelloAckPayload{
					InstanceID:        "inst-stress",
					ServerTime:        time.Now().UTC(),
					HeartbeatInterval: 45,
					PresenceTTL:       90,
				})
				out, _ := json.Marshal(protocol.WSClientEnvelope{Type: protocol.WSMsgHelloAck, Payload: ackRaw})
				_ = conn.Write(ctx, websocket.MessageText, out)
			}
		}
	}))
	defer srv.Close()

	cli := NewWSClient(WSClientOptions{
		BaseURL:    srv.URL,
		InstanceID: "inst-stress",
		GetAccessToken: func(_ context.Context) (string, error) {
			return "tok-stress", nil
		},
		GetCapabilities: func() protocol.ClientCapabilitiesDTO {
			return protocol.ClientCapabilitiesDTO{Platform: "macos"}
		},
		HTTPClient:        srv.Client(),
		HeartbeatInterval: 30 * time.Millisecond,
		InitialBackoff:    10 * time.Millisecond,
		MaxBackoff:        50 * time.Millisecond,
	})

	var wg sync.WaitGroup
	for i := 0; i < 6; i++ {
		wg.Add(1)
		go func(worker int) {
			defer wg.Done()
			for j := 0; j < 12; j++ {
				if (worker+j)%2 == 0 {
					cli.Start(context.Background())
				} else {
					cli.Close()
				}
				time.Sleep(time.Duration((worker+j)%4) * time.Millisecond)
			}
		}(i)
	}
	wg.Wait()
	cli.Close()

	// Verify client can still cleanly Start and Close one final time after heavy churn.
	cli.Start(context.Background())
	time.Sleep(25 * time.Millisecond)
	cli.Close()
}

// TestOpenResourceURLAndAppNameHardening verifies P2-2:
// URL allowlist permits http/https only (rejecting mailto & userinfo), and app names reject
// >128 runes, leading '-', control characters, and shell/path metacharacters.
func TestOpenResourceURLAndAppNameHardening(t *testing.T) {
	for _, goodURL := range []string{"https://example.com/a?b=1", "http://localhost:8080/docs"} {
		if _, err := ValidateOpenResourceURL(goodURL); err != nil {
			t.Fatalf("expected valid URL %q accepted, got %v", goodURL, err)
		}
	}
	for _, badURL := range []string{
		"mailto:alice@example.com",
		"MAILTO:bob@example.com?subject=hi",
		"https://trusted.com@evil.com/phish",
		"http://user:pass@example.com",
		"javascript:alert(1)",
		"file:///etc/passwd",
		"ftp://example.com/file",
	} {
		if _, err := ValidateOpenResourceURL(badURL); err == nil {
			t.Fatalf("expected unsafe URL %q rejected", badURL)
		}
	}

	for _, goodApp := range []string{"Safari", "Visual Studio Code", "Notion.app", "微信"} {
		if _, err := ValidateOpenResourceAppName(goodApp); err != nil {
			t.Fatalf("expected valid app name %q accepted, got %v", goodApp, err)
		}
	}
	longApp := strings.Repeat("a", 129)
	for _, badApp := range []string{
		"",
		"   ",
		"-a",
		"--open",
		"-n",
		longApp,
		"Safari\x00evil",
		"Safari\nCalc",
		"Safari\x7f",
		"Safari; rm -rf /",
		"../Safari",
		"Apps/Safari",
	} {
		if _, err := ValidateOpenResourceAppName(badApp); err == nil {
			t.Fatalf("expected unsafe app name %q rejected", badApp)
		}
	}
}

// TestAuthorizedDirAliasDisambiguationAndPathResolution verifies P2-3:
// duplicate basenames receive deterministic disambiguated aliases ("Projects", "Projects (2)")
// and ResolveAuthorizedLocalPath resolves "Projects (2)/..." strictly to the 2nd directory.
func TestAuthorizedDirAliasDisambiguationAndPathResolution(t *testing.T) {
	root := t.TempDir()
	dirA := filepath.Join(root, "teamA", "Projects")
	dirB := filepath.Join(root, "teamB", "Projects")
	dirOutside := filepath.Join(root, "outside")
	for _, d := range []string{dirA, dirB, dirOutside} {
		if err := os.MkdirAll(d, 0o755); err != nil {
			t.Fatalf("mkdir %s: %v", d, err)
		}
	}
	fileA := filepath.Join(dirA, "report.txt")
	fileB := filepath.Join(dirB, "report.txt")
	fileOutside := filepath.Join(dirOutside, "secret.txt")
	for _, f := range []string{fileA, fileB, fileOutside} {
		if err := os.WriteFile(f, []byte("ok"), 0o600); err != nil {
			t.Fatalf("write %s: %v", f, err)
		}
	}

	authorized := []string{dirA, dirB}
	aliases := AssignAuthorizedDirAliases(authorized)
	if len(aliases) != 2 || aliases[0].Alias != "Projects" || aliases[1].Alias != "Projects (2)" {
		t.Fatalf("unexpected disambiguated aliases: %+v", aliases)
	}

	gotA, err := ResolveAuthorizedLocalPath("Projects/report.txt", authorized)
	if err != nil {
		t.Fatalf("resolve Projects/report.txt: %v", err)
	}
	realA, _ := filepath.EvalSymlinks(fileA)
	if gotA != realA {
		t.Fatalf("expected Projects/report.txt -> %q, got %q", realA, gotA)
	}

	gotB, err := ResolveAuthorizedLocalPath("Projects (2)/report.txt", authorized)
	if err != nil {
		t.Fatalf("resolve Projects (2)/report.txt: %v", err)
	}
	realB, _ := filepath.EvalSymlinks(fileB)
	if gotB != realB {
		t.Fatalf("P2-3 violation: expected Projects (2)/report.txt -> %q, got %q", realB, gotB)
	}

	// Path traversal out of Projects (2) MUST remain blocked.
	if _, err := ResolveAuthorizedLocalPath("Projects (2)/../../outside/secret.txt", authorized); err == nil {
		t.Fatalf("expected traversal escape out of Projects (2) to be rejected")
	}
}
