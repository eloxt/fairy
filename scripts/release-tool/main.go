package main

import (
	"context"
	"errors"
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
		fmt.Fprintf(os.Stderr, "[release-tool] error: %s\n", qiniuQuerySecretRe.ReplaceAllString(err.Error(), "$1=***"))
		os.Exit(1)
	}
}

func resolveQiniuCredentials() (ak, sk string) {
	ak = strings.TrimSpace(os.Getenv("QINIU_ACCESS_KEY"))
	if ak == "" {
		ak = strings.TrimSpace(os.Getenv("QINIU_AK"))
	}
	sk = strings.TrimSpace(os.Getenv("QINIU_SECRET_KEY"))
	if sk == "" {
		sk = strings.TrimSpace(os.Getenv("QINIU_SK"))
	}
	return ak, sk
}

func checkGitWorktreeClean(repoRoot string) error {
	cmd := exec.Command("git", "status", "--porcelain")
	cmd.Dir = repoRoot
	out, err := cmd.CombinedOutput()
	if err != nil {
		return fmt.Errorf("check git worktree cleanliness: %w (%s)", err, strings.TrimSpace(string(out)))
	}
	if strings.TrimSpace(string(out)) != "" {
		return fmt.Errorf("git worktree has uncommitted changes; commit/stash before publishing or pass --allow-dirty")
	}
	return nil
}

func runCLI(args []string) error {
	fs := flag.NewFlagSet("release-tool", flag.ContinueOnError)
	clientFlag := fs.String("client", clientDesktop, "Client toolchain: desktop (MyGo) or macos (Xcode FairyMac)")
	versionFlag := fs.String("version", "", "Release semver (defaults to VERSION file)")
	channelFlag := fs.String("channel", "beta", "Release channel: beta or stable")
	minSupportedFlag := fs.String("min-supported", "", "Optional minimum supported version")
	targetsFlag := fs.String("targets", "", "Comma-separated target platforms (defaults: desktop=darwin+windows, macos=darwin-arm64,darwin-amd64)")
	signIdentityFlag := fs.String("sign-identity", "-", "macOS codesign identity (default '-' ad-hoc; Developer ID requires APPLE_NOTARY_PROFILE)")
	downloadPageFlag := fs.String("download-page-url", "", "Optional HTTPS fallback download page URL")
	keyPrefixFlag := fs.String("key-prefix", defaultQiniuKeyPrefix, "Qiniu Kodo object key prefix (default 'fairy/releases')")
	outDirFlag := fs.String("out-dir", "", "Output directory (defaults to dist/v<version>)")
	repoRootFlag := fs.String("repo-root", "", "Repository root (defaults to git root or parent of scripts/release-tool)")
	dryRunFlag := fs.Bool("dry-run", false, "Build, sign, and self-verify locally without uploading to Qiniu")
	skipUploadFlag := fs.Bool("skip-upload", false, "Skip uploading to Qiniu after local build, signing, and 5-domain self-verification")
	skipBuildFlag := fs.Bool("skip-build", false, "Dry-run fast mode: skip compiling binaries and verify packaging/signing pipeline")
	skipSignAppFlag := fs.Bool("skip-sign-app", false, "Skip macOS codesign for local packaging/verification")
	skipNotarizeFlag := fs.Bool("skip-notarize", false, "Skip Apple notarization/stapling for local packaging/verification")
	prebuiltAppFlag := fs.String("prebuilt-app", "", "macOS client only: path to prebuilt Fairy.app or target=path pairs")
	keepXcodeProjFlag := fs.Bool("keep-xcodeproj", false, "macOS client only: keep generated macos/FairyMac.xcodeproj after archiving")
	allowDirtyFlag := fs.Bool("allow-dirty", false, "Allow non-dry-run publish from a dirty git worktree")
	rollbackFlag := fs.Bool("rollback", false, "Rollback channel pointers to --to-version from archived v<ver>/manifests/")
	toVersionFlag := fs.String("to-version", "", "Target version for --rollback")

	if err := fs.Parse(args); err != nil {
		if errors.Is(err, flag.ErrHelp) {
			return nil
		}
		return err
	}

	targetsExplicit := false
	fs.Visit(func(f *flag.Flag) {
		if f.Name == "targets" {
			targetsExplicit = true
		}
	})

	client, err := ValidateClientMode(*clientFlag)
	if err != nil {
		return err
	}

	noUpload := *dryRunFlag || *skipUploadFlag
	if !noUpload && (*skipBuildFlag || *skipSignAppFlag || *skipNotarizeFlag) {
		return fmt.Errorf("--skip-build, --skip-sign-app, and --skip-notarize are only permitted in local non-upload mode (--dry-run or --skip-upload)")
	}
	if client != clientMacOS && (*skipSignAppFlag || *skipNotarizeFlag || *keepXcodeProjFlag) {
		return fmt.Errorf("--skip-sign-app, --skip-notarize, and --keep-xcodeproj are only supported with --client macos")
	}
	if strings.TrimSpace(*prebuiltAppFlag) != "" && client != clientMacOS {
		return fmt.Errorf("--prebuilt-app is only supported with --client macos")
	}

	channel := strings.TrimSpace(*channelFlag)
	if channel != "beta" && channel != "stable" {
		return fmt.Errorf("invalid --channel %q (must be beta or stable)", channel)
	}

	notaryProfile := strings.TrimSpace(os.Getenv("APPLE_NOTARY_PROFILE"))
	if err := ValidateCLIArgSafety(*signIdentityFlag, notaryProfile); err != nil {
		return err
	}

	repoRoot := strings.TrimSpace(*repoRootFlag)
	if repoRoot == "" {
		repoRoot = detectRepoRoot()
	}
	repoRoot, err = filepath.Abs(repoRoot)
	if err != nil {
		return fmt.Errorf("resolve --repo-root: %w", err)
	}

	ak, sk := resolveQiniuCredentials()
	qCfg := QiniuConfig{
		AccessKey:  ak,
		SecretKey:  sk,
		Bucket:     strings.TrimSpace(os.Getenv("QINIU_BUCKET")),
		CDNDomain:  strings.TrimSpace(os.Getenv("QINIU_CDN_DOMAIN")),
		KeyPrefix:  strings.TrimSpace(*keyPrefixFlag),
		UploadHost: strings.TrimSpace(os.Getenv("QINIU_UPLOAD_HOST")),
	}

	// Load offline Ed25519 key (ephemeral key permitted strictly in --dry-run/--skip-upload when env unset).
	privKeyPath := strings.TrimSpace(os.Getenv("FAIRY_UPDATE_PRIVKEY_FILE"))
	var keys ReleaseKeyPair
	if privKeyPath != "" {
		keys, err = LoadPrivateKeyFile(privKeyPath)
		if err != nil {
			return err
		}
	} else if noUpload {
		keys, err = GenerateEphemeralDryRunKey()
		if err != nil {
			return err
		}
		fmt.Fprintln(os.Stdout, "[release-tool] local dry-run/skip-upload: FAIRY_UPDATE_PRIVKEY_FILE not set; using ephemeral Ed25519 key for local verification")
	} else {
		return fmt.Errorf("FAIRY_UPDATE_PRIVKEY_FILE is required for release publishing")
	}

	if *rollbackFlag {
		if noUpload {
			return fmt.Errorf("--rollback cannot be combined with --dry-run or --skip-upload")
		}
		targetVer := strings.TrimPrefix(strings.TrimSpace(*toVersionFlag), "v")
		if err := ValidateSemVer(targetVer); err != nil {
			return fmt.Errorf("--to-version: %w", err)
		}
		ctx, cancel := context.WithTimeout(context.Background(), 5*time.Minute)
		defer cancel()
		return RollbackChannel(ctx, qCfg, channel, targetVer, keys)
	}

	// Resolve and validate targets early (before worktree/project checks) so invalid targets fail fast.
	targets, err := ResolveReleaseTargets(client, *targetsFlag, targetsExplicit)
	if err != nil {
		return err
	}

	prebuiltMap, err := ParsePrebuiltAppMap(*prebuiltAppFlag, targets)
	if err != nil {
		return err
	}

	// Enforce clean git worktree for real publishes unless --allow-dirty is explicitly set.
	if !noUpload && !*allowDirtyFlag {
		if err := checkGitWorktreeClean(repoRoot); err != nil {
			return err
		}
	}

	// Validate Apple notarization policy fail-closed BEFORE building anything.
	if !*skipSignAppFlag && !*skipNotarizeFlag {
		if err := ValidateSigningPolicy(*signIdentityFlag, notaryProfile); err != nil {
			return err
		}
	}

	// Resolve and validate single-source VERSION + client project metadata + CHANGELOG.md.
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

	var macProjCfg MacOSProjectConfig
	if client == clientMacOS {
		macProjCfg, err = ValidateMacOSProjectYML(repoRoot, version)
		if err != nil {
			return err
		}
	} else {
		if err := ValidateMyGoJSONVersion(repoRoot, version); err != nil {
			return err
		}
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

	// Resolve public HTTPS base URL including the Qiniu object key prefix (default fairy/releases).
	baseURL := ""
	keyPrefix := qCfg.normalizedPrefix()
	if qCfg.CDNDomain != "" {
		if strings.Contains(qCfg.CDNDomain, "://") {
			return fmt.Errorf("QINIU_CDN_DOMAIN must not include https:// scheme")
		}
		baseURL = "https://" + strings.TrimRight(qCfg.CDNDomain, "/")
	} else if noUpload {
		baseURL = "https://dl.dry-run.invalid"
	} else {
		return fmt.Errorf("QINIU_CDN_DOMAIN is required when publishing")
	}
	if keyPrefix != "" {
		baseURL += "/" + keyPrefix
	}

	if !noUpload {
		if err := qCfg.Validate(); err != nil {
			return err
		}
	}

	outDir := strings.TrimSpace(*outDirFlag)
	if outDir == "" {
		outDir = filepath.Join(repoRoot, "dist", "v"+version)
	}
	outDir, err = filepath.Abs(outDir)
	if err != nil {
		return fmt.Errorf("resolve --out-dir: %w", err)
	}
	if err := os.MkdirAll(outDir, 0o755); err != nil {
		return err
	}

	commitSHA := detectGitSHA(repoRoot)
	buildTime := time.Now().UTC().Format(time.RFC3339)

	fmt.Fprintf(os.Stdout, "[release-tool] building Fairy v%s (client=%s, channel=%s, targets=%s, dry-run=%v, skip-upload=%v)\n",
		version, client, channel, strings.Join(targets, ","), *dryRunFlag, *skipUploadFlag)

	artifacts := make([]TargetArtifact, 0, len(targets))
	for _, target := range targets {
		fmt.Fprintf(os.Stdout, "[release-tool] -> building %s...\n", target)
		var art TargetArtifact
		if client == clientMacOS {
			art, err = BuildMacOSTargetArtifacts(MacOSBuildOptions{
				RepoRoot:      repoRoot,
				OutDir:        outDir,
				Target:        target,
				Version:       version,
				BaseURL:       baseURL,
				Channel:       channel,
				SignIdentity:  *signIdentityFlag,
				NotaryProfile: notaryProfile,
				Keys:          keys,
				DryRun:        *dryRunFlag,
				SkipUpload:    *skipUploadFlag,
				SkipBuild:     *skipBuildFlag,
				SkipSignApp:   *skipSignAppFlag,
				SkipNotarize:  *skipNotarizeFlag,
				KeepXcodeProj: *keepXcodeProjFlag,
				PrebuiltApp:   prebuiltMap[target],
			}, macProjCfg)
		} else {
			art, err = BuildTargetArtifacts(
				repoRoot, outDir, target, version, commitSHA, buildTime, baseURL, channel,
				*signIdentityFlag, notaryProfile, keys, noUpload, *skipBuildFlag,
			)
		}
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

	// Final local cryptographic self-verification gate across all 5 Ed25519 domains before any upload.
	if err := VerifyAllFiveDomains(keys.Public, version, latestJSON, latestSig, sumsTxt, sumsSig, updatedArts); err != nil {
		return fmt.Errorf("self-verify 5-domain signatures: %w", err)
	}

	if noUpload {
		fmt.Fprintf(os.Stdout, "[release-tool] local verification succeeded (client=%s)! Artifacts & 5-domain verified dual manifests written to %s\n", client, outDir)
		return nil
	}

	ctx, cancel := context.WithTimeout(context.Background(), 20*time.Minute)
	defer cancel()
	if err := PublishToQiniu(ctx, qCfg, version, channel, updatedArts, latestJSON, latestSig, sumsTxt, sumsSig, keys.Public); err != nil {
		return err
	}

	fmt.Fprintf(os.Stdout, "[release-tool] published Fairy v%s (client=%s) to %s/%s/ and refreshed Fusion CDN.\n", version, client, baseURL, channel)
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
			if _, err := os.Stat(filepath.Join(cur, "macos", "project.yml")); err == nil {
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
