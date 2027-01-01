package filesecurity

import (
	"errors"
	"os"
	"path/filepath"
	"runtime"
	"testing"
)

func TestCheckSensitivePath(t *testing.T) {
	tests := []struct {
		name    string
		path    string
		blocked bool
	}{
		// Blocked sensitive directories
		{"ssh dir tilde", "~/.ssh/id_rsa", true},
		{"ssh dir config", "/Users/alice/.ssh/config", true},
		{"ssh dir windows", `C:\Users\alice\.ssh\known_hosts`, true},
		{"aws dir", "~/.aws/credentials", true},
		{"aws config", "/home/bob/.aws/config", true},
		{"kube dir", "~/.kube/config", true},
		{"gnupg dir", "~/.gnupg/secring.gpg", true},
		{"docker dir", "~/.docker/config.json", true},
		{"macos keychains", "/Users/alice/Library/Keychains/login.keychain-db", true},
		{"keychain folder", "work/my-keychain/secrets.txt", true},

		// Blocked env files
		{"dot env", ".env", true},
		{"dot env nested", "project/.env", true},
		{"dot env local", "project/.env.local", true},
		{"dot env prod", "project/.env.production", true},
		{"dot env upper", "project/.ENV.SECRET", true},
		{"dot env exact upper", "project/.ENV", true},
		{"dot env local mixed", "project/.Env.Local", true},
		{"dot envrc", "project/.envrc", true},
		{"dot env trailing dot win", "project/.env.", true},
		{"dot env ntfs ads win", "project/.env:$DATA", true},
		{"ssh upper tilde", "~/.SSH/id_ed25519", true},
		{"ssh trailing dot win", "home/.ssh./id_rsa", true},
		{"id_rsa upper", "keys/ID_RSA", true},
		{"pem upper", "certs/SERVER.PEM", true},
		{"pem trailing dot win", "certs/server.pem.", true},
		{"credentials mixed", "gcp/Credentials.JSON", true},
		{"credentials trailing dot win", "gcp/credentials.json.", true},

		// Allowed safe env templates
		{"env example", "project/.env.example", false},
		{"env sample", "project/.env.sample", false},
		{"env template", "project/.env.template", false},
		{"env dist", "project/.env.dist", false},
		{"env schema", "project/.env.schema", false},

		// Blocked key / cert / credential files
		{"pem cert", "certs/server.pem", true},
		{"private key", "certs/tls.key", true},
		{"p12 bundle", "certs/client.p12", true},
		{"pfx bundle", "certs/client.pfx", true},
		{"kdbx vault", "vault/personal.kdbx", true},
		{"id_rsa name", "keys/work_id_rsa", true},
		{"id_ed25519 name", "keys/id_ed25519.pub", true},
		{"id_ecdsa name", "keys/my_id_ecdsa", true},
		{"credentials json", "gcp/credentials.json", true},
		{"service account json", "gcp/service-account-prod.json", true},
		{"secret json", "config/app-secrets.json", true},
		{"fairy sqlite db", "data/fairy.db", true},
		{"fairy sqlite wal", "data/fairy.db-wal", true},
		{"fairy cache sqlite db", "data/fairy_cache.db", true},
		{"fairy cache sqlite wal", "data/fairy_cache.db-wal", true},
		{"fairy cache sqlite shm", "data/fairy_cache.db-shm", true},
		{"fairy cache sqlite journal", "data/fairy_cache.db-journal", true},
		{"sys etc passwd", "/etc/passwd", true},
		{"sys private etc hosts", "/private/etc/hosts", true},
		{"sys macos System", "/System/Library/CoreServices/SystemVersion.plist", true},
		{"sys linux proc", "/proc/self/environ", true},
		{"sys linux sys", "/sys/kernel/notes", true},
		{"sys var root", "/var/root/.profile", true},
		{"sys private var root", "/private/var/root/secret", true},
		{"sys var db", "/var/db/dslocal/nodes/Default/users/root.plist", true},
		{"sys private var db", "/private/var/db/shadow/hash", true},
		{"sys win windows", `C:\Windows\System32\drivers\etc\hosts`, true},
		{"sys win programdata", `C:\ProgramData\Microsoft\secret.dat`, true},
		{"npmrc file", "project/.npmrc", true},
		{"netrc file", "home/.netrc", true},
		{"git credentials", "home/.git-credentials", true},
		{"master key", "config/master.key", true},
		// 11 browser & Fairy sensitive directory rules (synced with macOS FileSecurity.swift)
		{"browser edge", "/Users/alice/Library/Application Support/Microsoft Edge/Default/Cookies", true},
		{"browser brave", "/Users/alice/Library/Application Support/BraveSoftware/Brave-Browser/Default/Cookies", true},
		{"browser safari", "/Users/alice/Library/Safari/Bookmarks.plist", true},
		{"browser firefox", "/Users/alice/Library/Application Support/Firefox/Profiles/abc/logins.json", true},
		{"browser google chrome", "/Users/alice/Library/Application Support/Google/Chrome/Default/Cookies", true},
		{"browser google chrome canary", "/Users/alice/Library/Application Support/Google/Chrome Canary/Default/Cookies", true},
		{"app support fairy", "/Users/alice/Library/Application Support/Fairy/browser-profile/Cookies", true},
		{"app support com.eloxt.fairy", "/Users/alice/Library/Application Support/com.eloxt.fairy/state.db", true},
		{"browser arc", "/Users/alice/Library/Application Support/Arc/User Data/Default/Cookies", true},
		{"browser vivaldi", "/Users/alice/Library/Application Support/Vivaldi/Default/Cookies", true},
		{"browser chromium", "/Users/alice/Library/Application Support/Chromium/Default/Cookies", true},
		{"browser mixed case", "~/Library/Application Support/GOOGLE/CHROME/Default/Cookies", true},

		// Normal benign files (including /tmp and /var/folders temp workspaces)
		{"tmp workspace", "/tmp/fairy-test/notes.txt", false},
		{"private tmp workspace", "/private/tmp/fairy-test/notes.txt", false},
		{"macos var folders temp", "/var/folders/ab/cd/T/TestWork/notes.md", false},
		{"macos private var folders temp", "/private/var/folders/ab/cd/T/TestWork/notes.md", false},
		{"project named system", "/Users/alice/projects/system/app.go", false},
		{"readme", "docs/README.md", false},
		{"go source", "server/main.go", false},
		{"package json", "web/package.json", false},
		{"tsconfig json", "web/tsconfig.json", false},
		{"notes txt", "工作区/周报.txt", false},
		{"png image", "assets/chart.png", false},
		{"keyboard doc", "docs/keyboard-shortcuts.md", false},
	}

	for _, tc := range tests {
		t.Run(tc.name, func(t *testing.T) {
			got, reason := CheckSensitivePath(tc.path)
			if got != tc.blocked {
				t.Fatalf("CheckSensitivePath(%q) = (%v, %q), want blocked=%v", tc.path, got, reason, tc.blocked)
			}
		})
	}
}

func TestIsUnsafeRawPathAndParentEscape(t *testing.T) {
	unsafeCases := []string{
		"",
		"   ",
		"foo\x00bar",
		"foo\nbar",
		`\\server\share\file.txt`,
		`\\?\C:\Windows\System32`,
		`//server/share/file.txt`,
	}
	for _, p := range unsafeCases {
		if bad, _ := IsUnsafeRawPath(p); !bad {
			t.Errorf("expected IsUnsafeRawPath(%q) = true", p)
		}
	}

	safeCases := []string{
		"docs/readme.md",
		"/Users/alice/docs/a.txt",
		`C:\Users\alice\docs\a.txt`,
		"工作区/周报.md",
	}
	for _, p := range safeCases {
		if bad, reason := IsUnsafeRawPath(p); bad {
			t.Errorf("expected IsUnsafeRawPath(%q) = false, got true (%s)", p, reason)
		}
	}

	if !HasRelativeParentEscape("../etc/passwd") {
		t.Error("expected ../etc/passwd to be detected as parent escape")
	}
	if !HasRelativeParentEscape("a/b/../../../secret") {
		t.Error("expected a/b/../../../secret to be detected as parent escape")
	}
	if !HasRelativeParentEscape("~/Documents/../../etc/hosts") {
		t.Error("expected ~/Documents/../../etc/hosts to be detected as parent escape")
	}
	if !HasRelativeParentEscape("~/../otheruser/secret.txt") {
		t.Error("expected ~/../otheruser/secret.txt to be detected as parent escape")
	}
	if HasRelativeParentEscape("a/b/../c.txt") {
		t.Error("expected a/b/../c.txt to remain inside root")
	}
	if HasRelativeParentEscape("~/Documents/sub/../notes.md") {
		t.Error("expected ~/Documents/sub/../notes.md to remain inside home")
	}
	if HasRelativeParentEscape("~") {
		t.Error("expected ~ not to be flagged as parent escape")
	}

	// IsOtherUserTildePath
	for _, bad := range []string{"~otheruser/secret.txt", "~root", "~root/.ssh/id_rsa", "~alice/docs"} {
		if !IsOtherUserTildePath(bad) {
			t.Errorf("expected IsOtherUserTildePath(%q) = true", bad)
		}
	}
	for _, okPath := range []string{"~", "~/Documents/notes.txt", "/Users/alice/notes.txt", "relative/path.txt"} {
		if IsOtherUserTildePath(okPath) {
			t.Errorf("expected IsOtherUserTildePath(%q) = false", okPath)
		}
	}
}

func TestIsWithinRootPOSIXAndWindows(t *testing.T) {
	tests := []struct {
		name    string
		root    string
		target  string
		wantOK  bool
		wantRel string
	}{
		{"posix exact", "/workspace/proj", "/workspace/proj", true, "."},
		{"posix child", "/workspace/proj", "/workspace/proj/src/main.go", true, "src/main.go"},
		{"posix prefix sibling trap", "/workspace/proj", "/workspace/proj2/secret.txt", false, ""},
		{"posix dotdot escape", "/workspace/proj", "/workspace/proj/../secret.txt", false, ""},
		{"posix different tree", "/workspace/proj", "/etc/passwd", false, ""},
		{"windows case insensitive child", `C:\Users\Alice\Docs`, `c:\users\alice\docs\Report\Q1.md`, true, "Report/Q1.md"},
		{"windows exact", `D:\Work`, `d:/work/`, true, "."},
		{"windows different drive", `C:\Work`, `D:\Work\a.txt`, false, ""},
		{"windows sibling trap", `C:\Work`, `C:\WorkBackup\a.txt`, false, ""},
		{"windows UNC rejected", `C:\Work`, `\\server\share\a.txt`, false, ""},
	}

	for _, tc := range tests {
		t.Run(tc.name, func(t *testing.T) {
			rel, ok := IsWithinRoot(tc.root, tc.target)
			if ok != tc.wantOK {
				t.Fatalf("IsWithinRoot(%q, %q) ok=%v, want %v (rel=%q)", tc.root, tc.target, ok, tc.wantOK, rel)
			}
			if ok && rel != tc.wantRel {
				t.Fatalf("IsWithinRoot(%q, %q) rel=%q, want %q", tc.root, tc.target, rel, tc.wantRel)
			}
		})
	}
}

func TestResolveAndValidateFS_SymlinksAndNonExistent(t *testing.T) {
	base := t.TempDir()
	authDir := filepath.Join(base, "authorized")
	outsideDir := filepath.Join(base, "outside")
	if err := os.MkdirAll(filepath.Join(authDir, "sub"), 0o755); err != nil {
		t.Fatal(err)
	}
	if err := os.MkdirAll(outsideDir, 0o755); err != nil {
		t.Fatal(err)
	}

	okFile := filepath.Join(authDir, "sub", "hello.txt")
	if err := os.WriteFile(okFile, []byte("hi"), 0o644); err != nil {
		t.Fatal(err)
	}
	envFile := filepath.Join(authDir, ".env")
	if err := os.WriteFile(envFile, []byte("SECRET=1"), 0o600); err != nil {
		t.Fatal(err)
	}
	envExample := filepath.Join(authDir, ".env.example")
	if err := os.WriteFile(envExample, []byte("SECRET="), 0o644); err != nil {
		t.Fatal(err)
	}
	outsideSecret := filepath.Join(outsideDir, "secret.txt")
	if err := os.WriteFile(outsideSecret, []byte("top-secret"), 0o600); err != nil {
		t.Fatal(err)
	}

	dirs := []AuthorizedDir{{Alias: "工作区", Path: authDir}}

	// 1. Valid alias relative path
	res, err := ResolveAndValidateFS(dirs, "工作区/sub/hello.txt", ResolveOptions{})
	if err != nil {
		t.Fatalf("expected valid alias path to succeed, got %v", err)
	}
	if res.DisplayPath != "工作区/sub/hello.txt" || res.RelPath != "sub/hello.txt" {
		t.Fatalf("unexpected resolved path: %+v", res)
	}

	// 2. Valid non-existent file inside new nested folder when AllowNonExistent=true
	resNew, err := ResolveAndValidateFS(dirs, "newdir/nested/note.md", ResolveOptions{AllowNonExistent: true})
	if err != nil {
		t.Fatalf("expected AllowNonExistent path to succeed, got %v", err)
	}
	if resNew.RelPath != "newdir/nested/note.md" {
		t.Fatalf("unexpected RelPath: %q", resNew.RelPath)
	}

	// 3. RequireDir rejects regular file and accepts directory
	if _, err := ResolveAndValidateFS(dirs, "sub/hello.txt", ResolveOptions{RequireDir: true}); !errors.Is(err, ErrDirectoryRequired) {
		t.Fatalf("expected ErrDirectoryRequired for file, got %v", err)
	}
	if _, err := ResolveAndValidateFS(dirs, "sub", ResolveOptions{RequireDir: true}); err != nil {
		t.Fatalf("expected sub dir to pass RequireDir, got %v", err)
	}

	// 4. Sensitive .env blocked, .env.example allowed
	if _, err := ResolveAndValidateFS(dirs, ".env", ResolveOptions{}); !errors.Is(err, ErrSensitiveFileBlocked) {
		t.Fatalf("expected .env blocked, got %v", err)
	}
	if _, err := ResolveAndValidateFS(dirs, ".env.example", ResolveOptions{}); err != nil {
		t.Fatalf("expected .env.example allowed, got %v", err)
	}

	// 5. Parent directory traversal escape blocked
	if _, err := ResolveAndValidateFS(dirs, "../outside/secret.txt", ResolveOptions{}); !errors.Is(err, ErrPathOutsideAuthorizedDirs) {
		t.Fatalf("expected ../ escape blocked with ErrPathOutsideAuthorizedDirs, got %v", err)
	}

	// 6. Symlink escaping outside authorized root blocked (both existing file and non-existent child via symlinked dir)
	if runtime.GOOS != "windows" {
		escFileLink := filepath.Join(authDir, "escape.txt")
		if err := os.Symlink(outsideSecret, escFileLink); err != nil {
			t.Fatal(err)
		}
		if _, err := ResolveAndValidateFS(dirs, "escape.txt", ResolveOptions{}); !errors.Is(err, ErrPathOutsideAuthorizedDirs) {
			t.Fatalf("expected symlink escape file blocked, got %v", err)
		}

		escDirLink := filepath.Join(authDir, "escape_dir")
		if err := os.Symlink(outsideDir, escDirLink); err != nil {
			t.Fatal(err)
		}
		if _, err := ResolveAndValidateFS(dirs, "escape_dir/new_pwn.txt", ResolveOptions{AllowNonExistent: true}); !errors.Is(err, ErrPathOutsideAuthorizedDirs) {
			t.Fatalf("expected symlink dir write escape blocked, got %v", err)
		}

		// Dangling symlinks pointing outside or to sensitive paths MUST NOT be walked past!
		danglingOutside := filepath.Join(authDir, "dangling_out.txt")
		if err := os.Symlink(filepath.Join(outsideDir, "nonexistent_target.txt"), danglingOutside); err != nil {
			t.Fatal(err)
		}
		if _, err := ResolveAndValidateFS(dirs, "dangling_out.txt", ResolveOptions{AllowNonExistent: true}); !errors.Is(err, ErrPathOutsideAuthorizedDirs) {
			t.Fatalf("expected dangling symlink file blocked with ErrPathOutsideAuthorizedDirs, got %v", err)
		}

		danglingDir := filepath.Join(authDir, "dangling_dir")
		if err := os.Symlink(filepath.Join(outsideDir, "nonexistent_dir"), danglingDir); err != nil {
			t.Fatal(err)
		}
		if _, err := ResolveAndValidateFS(dirs, "dangling_dir/sub/new.txt", ResolveOptions{AllowNonExistent: true}); !errors.Is(err, ErrPathOutsideAuthorizedDirs) {
			t.Fatalf("expected dangling symlink parent dir blocked with ErrPathOutsideAuthorizedDirs, got %v", err)
		}

		danglingSens := filepath.Join(authDir, "dangling_sens")
		if err := os.Symlink(filepath.Join(outsideDir, ".ssh", "id_rsa"), danglingSens); err != nil {
			t.Fatal(err)
		}
		if _, err := ResolveAndValidateFS(dirs, "dangling_sens", ResolveOptions{AllowNonExistent: true}); !errors.Is(err, ErrSensitiveFileBlocked) {
			t.Fatalf("expected dangling symlink to sensitive path blocked with ErrSensitiveFileBlocked, got %v", err)
		}
	}

	// 7. Sibling prefix collision (/tmp/.../authorized vs /tmp/.../authorized-other) MUST be rejected.
	siblingDir := authDir + "-other"
	if err := os.MkdirAll(siblingDir, 0o755); err != nil {
		t.Fatal(err)
	}
	siblingFile := filepath.Join(siblingDir, "nope.txt")
	if err := os.WriteFile(siblingFile, []byte("no"), 0o644); err != nil {
		t.Fatal(err)
	}
	if _, err := ResolveAndValidateFS(dirs, siblingFile, ResolveOptions{}); !errors.Is(err, ErrPathOutsideAuthorizedDirs) {
		t.Fatalf("expected sibling prefix collision blocked, got %v", err)
	}
}

func TestShouldIgnoreWalkEntry(t *testing.T) {
	for _, ignored := range []string{".git", "node_modules", ".DS_Store", ".venv", "__pycache__", "target", "dist"} {
		if !ShouldIgnoreWalkEntry(ignored) {
			t.Errorf("expected %q to be ignored", ignored)
		}
	}
	for _, kept := range []string{"src", "docs", "README.md", ".github"} {
		if ShouldIgnoreWalkEntry(kept) {
			t.Errorf("expected %q not to be ignored", kept)
		}
	}
}
