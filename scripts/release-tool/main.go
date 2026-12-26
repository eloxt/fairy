package main

import (
	"context"
	"flag"
	"fmt"
	"os"
	"os/exec"
	"path/filepath"
	"strings"
	"time"
)

const defaultReleaseTargets = "darwin-arm64,darwin-amd64,windows-amd64,windows-arm64"

func main() {
	if err := runCLI(os.Args[1:]); err != nil {
		fmt.Fprintf(os.Stderr, "[release-tool] error: %v\n", err)
		os.Exit(1)
	}
}

func runCLI(args []string) error {
	fs := flag.NewFlagSet("release-tool", flag.ContinueOnError)
	versionFlag := fs.String("version", "", "Release semver (defaults to VERSION file)")
	channelFlag := fs.String("channel", "beta", "Release channel: beta or stable")
	minSupportedFlag := fs.String("min-supported", "", "Optional minimum supported version")
	targetsFlag := fs.String("targets", defaultReleaseTargets, "Comma-separated target platforms")
	signIdentityFlag := fs.String("sign-identity", "-", "macOS codesign identity (default '-' ad-hoc; Developer ID requires APPLE_NOTARY_PROFILE)")
	downloadPageFlag := fs.String("download-page-url", "", "Optional HTTPS fallback download page URL")
	outDirFlag := fs.String("out-dir", "", "Output directory (defaults to dist/v<version>)")
	repoRootFlag := fs.String("repo-root", "", "Repository root (defaults to git root or parent of scripts/release-tool)")
	dryRunFlag := fs.Bool("dry-run", false, "Build, sign, and self-verify locally without uploading to Qiniu")
	skipBuildFlag := fs.Bool("skip-build", false, "Dry-run fast mode: skip compiling binaries and verify packaging/signing pipeline")
	rollbackFlag := fs.Bool("rollback", false, "Rollback channel pointers to --to-version from archived v<ver>/manifests/")
	toVersionFlag := fs.String("to-version", "", "Target version for --rollback")

	if err := fs.Parse(args); err != nil {
		return err
	}

	channel := strings.TrimSpace(*channelFlag)
	if channel != "beta" && channel != "stable" {
		return fmt.Errorf("invalid --channel %q (must be beta or stable)", channel)
	}

	repoRoot := strings.TrimSpace(*repoRootFlag)
	if repoRoot == "" {
		repoRoot = detectRepoRoot()
	}

	qCfg := QiniuConfig{
		AccessKey:  strings.TrimSpace(os.Getenv("QINIU_AK")),
		SecretKey:  strings.TrimSpace(os.Getenv("QINIU_SK")),
		Bucket:     strings.TrimSpace(os.Getenv("QINIU_BUCKET")),
		CDNDomain:  strings.TrimSpace(os.Getenv("QINIU_CDN_DOMAIN")),
		UploadHost: strings.TrimSpace(os.Getenv("QINIU_UPLOAD_HOST")),
	}

	// Load offline Ed25519 key (ephemeral key permitted strictly in --dry-run when env unset).
	privKeyPath := strings.TrimSpace(os.Getenv("FAIRY_UPDATE_PRIVKEY_FILE"))
	var (
		keys ReleaseKeyPair
		err  error
	)
	if privKeyPath != "" {
		keys, err = LoadPrivateKeyFile(privKeyPath)
		if err != nil {
			return err
		}
	} else if *dryRunFlag {
		keys, err = GenerateEphemeralDryRunKey()
		if err != nil {
			return err
		}
		fmt.Fprintln(os.Stdout, "[release-tool] --dry-run: FAIRY_UPDATE_PRIVKEY_FILE not set; using ephemeral Ed25519 key for local verification")
	} else {
		return fmt.Errorf("FAIRY_UPDATE_PRIVKEY_FILE is required for release publishing")
	}

	if *rollbackFlag {
		if *dryRunFlag {
			return fmt.Errorf("--rollback cannot be combined with --dry-run")
		}
		targetVer := strings.TrimPrefix(strings.TrimSpace(*toVersionFlag), "v")
		if err := ValidateSemVer(targetVer); err != nil {
			return fmt.Errorf("--to-version: %w", err)
		}
		ctx, cancel := context.WithTimeout(context.Background(), 5*time.Minute)
		defer cancel()
		return RollbackChannel(ctx, qCfg, channel, targetVer, keys)
	}

	// Validate Apple notarization policy fail-closed BEFORE building anything.
	notaryProfile := strings.TrimSpace(os.Getenv("APPLE_NOTARY_PROFILE"))
	if err := ValidateSigningPolicy(*signIdentityFlag, notaryProfile); err != nil {
		return err
	}

	// Resolve and validate single-source VERSION + desktop/mygo.json + CHANGELOG.md.
	fileVer, err := ReadVersionFile(repoRoot)
	if err != nil {
		return err
	}
	version := strings.TrimPrefix(strings.TrimSpace(*versionFlag), "v")
	if version == "" {
		version = fileVer
	} else {
		if err := ValidateSemVer(version); err != nil {
			return err
		}
		if version != fileVer {
			return fmt.Errorf("--version %q does not match VERSION file %q", version, fileVer)
		}
	}
	if err := ValidateMyGoJSONVersion(repoRoot, version); err != nil {
		return err
	}
	changelog, err := ExtractChangelogFromRepo(repoRoot, version)
	if err != nil {
		return err
	}

	if minSup := strings.TrimSpace(*minSupportedFlag); minSup != "" {
		if err := ValidateSemVer(minSup); err != nil {
			return fmt.Errorf("--min-supported: %w", err)
		}
	}

	// Resolve public HTTPS base URL.
	baseURL := ""
	if qCfg.CDNDomain != "" {
		if strings.Contains(qCfg.CDNDomain, "://") {
			return fmt.Errorf("QINIU_CDN_DOMAIN must not include https:// scheme")
		}
		baseURL = "https://" + strings.TrimRight(qCfg.CDNDomain, "/")
	} else if *dryRunFlag {
		baseURL = "https://dl.dry-run.invalid"
	} else {
		return fmt.Errorf("QINIU_CDN_DOMAIN is required when publishing")
	}

	if !*dryRunFlag {
		if err := qCfg.Validate(); err != nil {
			return err
		}
	}

	outDir := strings.TrimSpace(*outDirFlag)
	if outDir == "" {
		outDir = filepath.Join(repoRoot, "dist", "v"+version)
	}
	if err := os.MkdirAll(outDir, 0o755); err != nil {
		return err
	}

	commitSHA := detectGitSHA(repoRoot)
	buildTime := time.Now().UTC().Format(time.RFC3339)

	rawTargets := strings.Split(*targetsFlag, ",")
	var targets []string
	for _, t := range rawTargets {
		t = strings.TrimSpace(t)
		if t != "" {
			targets = append(targets, t)
		}
	}
	if len(targets) == 0 {
		return fmt.Errorf("no target platforms specified")
	}

	fmt.Fprintf(os.Stdout, "[release-tool] building Fairy v%s (channel=%s, targets=%s, dry-run=%v)\n",
		version, channel, strings.Join(targets, ","), *dryRunFlag)

	artifacts := make([]TargetArtifact, 0, len(targets))
	for _, target := range targets {
		fmt.Fprintf(os.Stdout, "[release-tool] -> building %s...\n", target)
		art, err := BuildTargetArtifacts(
			repoRoot, outDir, target, version, commitSHA, buildTime, baseURL, channel,
			*signIdentityFlag, notaryProfile, keys, *dryRunFlag, *skipBuildFlag,
		)
		if err != nil {
			return err
		}
		artifacts = append(artifacts, art)
	}

	latestJSON, latestSig, sumsTxt, sumsSig, updatedArts, err := GenerateReleaseManifests(
		outDir, baseURL, channel, version, *minSupportedFlag, *downloadPageFlag,
		changelog, artifacts, keys, time.Now().UTC(),
	)
	if err != nil {
		return err
	}

	// Final local cryptographic self-verification gate before any upload.
	if err := VerifyLatestManifestSig(keys.Public, latestJSON, latestSig); err != nil {
		return fmt.Errorf("self-verify latest.json.sig: %w", err)
	}
	if err := VerifySHA256SumsSig(keys.Public, sumsTxt, sumsSig); err != nil {
		return fmt.Errorf("self-verify SHA256SUMS.txt.sig: %w", err)
	}

	if *dryRunFlag {
		fmt.Fprintf(os.Stdout, "[release-tool] dry-run succeeded! Artifacts & verified dual manifests written to %s\n", outDir)
		return nil
	}

	ctx, cancel := context.WithTimeout(context.Background(), 20*time.Minute)
	defer cancel()
	if err := PublishToQiniu(ctx, qCfg, version, channel, updatedArts, latestJSON, latestSig, sumsTxt, sumsSig); err != nil {
		return err
	}

	fmt.Fprintf(os.Stdout, "[release-tool] published Fairy v%s to %s/%s/ and refreshed Fusion CDN.\n", version, baseURL, channel)
	return nil
}

func detectRepoRoot() string {
	wd, err := os.Getwd()
	if err != nil {
		return "."
	}
	cur := wd
	for i := 0; i < 6; i++ {
		if _, err := os.Stat(filepath.Join(cur, "VERSION")); err == nil {
			if _, err := os.Stat(filepath.Join(cur, "desktop", "mygo.json")); err == nil {
				return cur
			}
		}
		parent := filepath.Dir(cur)
		if parent == cur {
			break
		}
		cur = parent
	}
	return wd
}

func detectGitSHA(repoRoot string) string {
	cmd := exec.Command("git", "rev-parse", "--short", "HEAD")
	cmd.Dir = repoRoot
	out, err := cmd.Output()
	if err != nil {
		return "unknown"
	}
	return strings.TrimSpace(string(out))
}
