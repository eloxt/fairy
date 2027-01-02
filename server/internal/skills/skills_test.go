package skills

import (
	"archive/zip"
	"bytes"
	"context"
	"crypto/sha256"
	"encoding/binary"
	"encoding/hex"
	"errors"
	"fmt"
	"net/http"
	"strings"
	"testing"

	"github.com/eloxt/fairy/server/internal/httpx"
	"github.com/eloxt/fairy/server/internal/store"
	"github.com/eloxt/fairy/shared/protocol"
)

func buildTestZip(t *testing.T, entries map[string][]byte) []byte {
	t.Helper()
	var buf bytes.Buffer
	zw := zip.NewWriter(&buf)
	for name, data := range entries {
		w, err := zw.Create(name)
		if err != nil {
			t.Fatalf("create zip entry %s: %v", name, err)
		}
		if _, err := w.Write(data); err != nil {
			t.Fatalf("write zip entry %s: %v", name, err)
		}
	}
	if err := zw.Close(); err != nil {
		t.Fatalf("close zip: %v", err)
	}
	return buf.Bytes()
}

func assertAppErrorCode(t *testing.T, err error, wantStatus int, wantCode protocol.ErrorCode) {
	t.Helper()
	if err == nil {
		t.Fatalf("expected error %s (%d), got nil", wantCode, wantStatus)
	}
	var appErr *httpx.AppError
	if !errors.As(err, &appErr) {
		t.Fatalf("expected *httpx.AppError, got %T: %v", err, err)
	}
	if appErr.Code != wantCode {
		t.Fatalf("expected code %q, got %q (msg=%s)", wantCode, appErr.Code, appErr.Message)
	}
	if wantStatus > 0 && appErr.HTTPStatus != wantStatus {
		t.Fatalf("expected status %d, got %d (code=%s)", wantStatus, appErr.HTTPStatus, appErr.Code)
	}
}

func TestFrontmatterRepairAndCRLFAndAliasBomb(t *testing.T) {
	// 1. CRLF + UTF-8 BOM + unquoted `: ` in description + multiline continuation + allowed-tools + disable-model-invocation
	raw := "\uFEFF---\r\nname: Weekly Report\r\ndescription: Trigger: summarize weekly updates\r\n  including blockers: high priority items\r\nallowed-tools: web_fetch, browser_open\r\ndisable-model-invocation: \"true\"\r\nlicense: MIT\r\nmetadata:\r\n  author: fairy-team\r\n  tier: 1\r\n---\r\n\r\n# Weekly Report\r\n\r\nProduce a concise summary table.\r\n"
	parsed, err := ParseSkillMarkdown(raw, "SKILL.md")
	if err != nil {
		t.Fatalf("ParseSkillMarkdown failed: %v", err)
	}
	if parsed.Name != "Weekly Report" {
		t.Fatalf("unexpected name: %q", parsed.Name)
	}
	if !strings.Contains(parsed.Description, "Trigger: summarize weekly updates") || !strings.Contains(parsed.Description, "blockers: high priority items") {
		t.Fatalf("unexpected repaired description: %q", parsed.Description)
	}
	if !parsed.Meta.DisableModelInvocation {
		t.Fatalf("expected disable-model-invocation=true")
	}
	if len(parsed.Meta.AllowedTools) != 2 || parsed.Meta.AllowedTools[0] != "web_fetch" || parsed.Meta.AllowedTools[1] != "browser_open" {
		t.Fatalf("unexpected allowed-tools: %#v", parsed.Meta.AllowedTools)
	}
	if parsed.Meta.License != "MIT" || parsed.Meta.Metadata["author"] != "fairy-team" {
		t.Fatalf("unexpected meta: %#v", parsed.Meta)
	}

	// 2. YAML alias bomb (billion laughs) must be rejected cleanly with skill_invalid_frontmatter
	bomb := `---
a: &a ["lol","lol","lol","lol","lol","lol","lol","lol","lol"]
b: &b [*a,*a,*a,*a,*a,*a,*a,*a,*a]
c: &c [*b,*b,*b,*b,*b,*b,*b,*b,*b]
d: &d [*c,*c,*c,*c,*c,*c,*c,*c,*c]
e: &e [*d,*d,*d,*d,*d,*d,*d,*d,*d]
f: &f [*e,*e,*e,*e,*e,*e,*e,*e,*e]
name: bomb
description: explosive yaml alias expansion payload
---
Body text here.
`
	_, err = ParseSkillMarkdown(bomb, "bomb.md")
	assertAppErrorCode(t, err, http.StatusBadRequest, protocol.ErrSkillInvalidFrontmatter)

	// 3. Standalone .md without frontmatter falls back to H1 / first paragraph
	plainMD := "# Meeting Notes Formatter\n\nConvert raw meeting transcripts into structured action items with owners and due dates.\n\n## Steps\n1. Group by topic.\n"
	parsedPlain, err := ParseSkillMarkdown(plainMD, "meeting-notes.md")
	if err != nil {
		t.Fatalf("plain markdown parse failed: %v", err)
	}
	if parsedPlain.Name != "Meeting Notes Formatter" {
		t.Fatalf("unexpected H1 fallback name: %q", parsedPlain.Name)
	}
	if !strings.Contains(parsedPlain.Description, "Convert raw meeting transcripts") {
		t.Fatalf("unexpected fallback description: %q", parsedPlain.Description)
	}

	// 4. CJK-only name produces stable skill-<8hex> slug
	s1 := NormalizeSlug("周报格式化专家")
	s2 := NormalizeSlug("周报格式化专家")
	if s1 != s2 || !strings.HasPrefix(s1, "skill-") || len(s1) != len("skill-")+8 {
		t.Fatalf("unexpected CJK slug: %q", s1)
	}
}

func TestPackageParserSecurityGuards(t *testing.T) {
	validSkillMD := []byte("---\nname: Clean Skill\ndescription: A clean and valid test skill for archive verification.\n---\nFollow instructions carefully.\n")

	// 1. Single top-level directory unwrap + noise stripping (__MACOSX, .DS_Store, .git, node_modules, __pycache__)
	goodZip := buildTestZip(t, map[string][]byte{
		"my-skill/SKILL.md":              validSkillMD,
		"my-skill/references/guide.md":   []byte("# Guide\nHelpful details.\n"),
		"__MACOSX/my-skill/._SKILL.md":   []byte("apple double garbage"),
		"my-skill/.DS_Store":             []byte{0, 1, 2, 3},
		"my-skill/.git/HEAD":             []byte("ref: refs/heads/main\n"),
		"my-skill/node_modules/a/idx.js": []byte("module.exports = 1"),
		"my-skill/__pycache__/x.pyc":     []byte{0x42, 0x0d, 0x0d, 0x0a},
	})
	pkg, err := ParsePackage("my-skill.skill", goodZip)
	if err != nil {
		t.Fatalf("expected valid wrapped zip to pass: %v", err)
	}
	if pkg.Slug != "my-skill" || len(pkg.Files) != 1 || pkg.Files[0].FilePath != "references/guide.md" {
		t.Fatalf("unexpected unwrapped package: slug=%q files=%#v", pkg.Slug, pkg.Files)
	}

	// 2. Missing SKILL.md
	noEntryZip := buildTestZip(t, map[string][]byte{
		"README.md": []byte("Not a skill"),
	})
	_, err = ParsePackage("missing.zip", noEntryZip)
	assertAppErrorCode(t, err, http.StatusBadRequest, protocol.ErrSkillMissingEntrypoint)

	// 3. Zip Slip (../)
	slipZip := buildTestZip(t, map[string][]byte{
		"SKILL.md":       validSkillMD,
		"../evil.txt":    []byte("escape"),
	})
	_, err = ParsePackage("slip.zip", slipZip)
	assertAppErrorCode(t, err, http.StatusBadRequest, protocol.ErrSkillUnsafeArchiveEntry)

	// 4. Too many entries (> 200)
	many := make(map[string][]byte, 205)
	many["SKILL.md"] = validSkillMD
	for i := 0; i < 204; i++ {
		many[fmt.Sprintf("references/f%03d.txt", i)] = []byte("x")
	}
	manyZip := buildTestZip(t, many)
	_, err = ParsePackage("many.zip", manyZip)
	assertAppErrorCode(t, err, http.StatusBadRequest, protocol.ErrSkillTooManyEntries)

	// 5. Encrypted ZIP entry (set general purpose bit 0 in central directory)
	encZip := append([]byte(nil), buildTestZip(t, map[string][]byte{"SKILL.md": validSkillMD})...)
	cdSig := []byte{0x50, 0x4b, 0x01, 0x02}
	idx := bytes.Index(encZip, cdSig)
	if idx < 0 {
		t.Fatalf("cd sig not found")
	}
	flags := binary.LittleEndian.Uint16(encZip[idx+8 : idx+10])
	binary.LittleEndian.PutUint16(encZip[idx+8:idx+10], flags|0x0001)
	_, err = ParsePackage("enc.zip", encZip)
	assertAppErrorCode(t, err, http.StatusBadRequest, protocol.ErrSkillUnsafeArchiveEntry)

	// 6. Unix symlink entry (mode 0120000 = 0xA000 in upper 16 bits of external attributes)
	symZip := append([]byte(nil), buildTestZip(t, map[string][]byte{
		"SKILL.md":   validSkillMD,
		"link.txt":   []byte("/etc/passwd"),
	})...)
	// Find the second central directory header (link.txt)
	firstCD := bytes.Index(symZip, cdSig)
	secondCD := bytes.Index(symZip[firstCD+4:], cdSig) + firstCD + 4
	binary.LittleEndian.PutUint32(symZip[secondCD+38:secondCD+42], 0xA1FF0000)
	_, err = ParsePackage("sym.zip", symZip)
	assertAppErrorCode(t, err, http.StatusBadRequest, protocol.ErrSkillUnsafeArchiveEntry)

	// 7. Executable binaries blocked (ELF, Mach-O, PE, .exe)
	elfZip := buildTestZip(t, map[string][]byte{
		"SKILL.md":        validSkillMD,
		"assets/run.pdf":  []byte{0x7f, 'E', 'L', 'F', 2, 1, 1, 0},
	})
	_, err = ParsePackage("elf.zip", elfZip)
	assertAppErrorCode(t, err, http.StatusBadRequest, protocol.ErrSkillExecutableForbidden)

	machoZip := buildTestZip(t, map[string][]byte{
		"SKILL.md":        validSkillMD,
		"assets/tool.png": []byte{0xCF, 0xFA, 0xED, 0xFE, 0x07, 0x00, 0x00, 0x01},
	})
	_, err = ParsePackage("macho.zip", machoZip)
	assertAppErrorCode(t, err, http.StatusBadRequest, protocol.ErrSkillExecutableForbidden)

	peZip := buildTestZip(t, map[string][]byte{
		"SKILL.md":        validSkillMD,
		"assets/app.xlsx": []byte{'M', 'Z', 0x90, 0x00, 0x03, 0x00, 0x00, 0x00},
	})
	_, err = ParsePackage("pe.zip", peZip)
	assertAppErrorCode(t, err, http.StatusBadRequest, protocol.ErrSkillExecutableForbidden)

	// 8. SVG blocked as binary asset (XSS risk)
	svgZip := buildTestZip(t, map[string][]byte{
		"SKILL.md":        validSkillMD,
		"assets/logo.svg": []byte("<svg><script>alert(1)</script></svg>"),
	})
	_, err = ParsePackage("svg.zip", svgZip)
	assertAppErrorCode(t, err, http.StatusBadRequest, protocol.ErrSkillAssetInvalid)

	// 9. Zip bomb (highly compressible > 35 MiB uncompressed in tiny compressed zip)
	zeros := bytes.Repeat([]byte("A"), 36*1024*1024)
	bombZip := buildTestZip(t, map[string][]byte{
		"SKILL.md":          validSkillMD,
		"references/big.md": zeros,
	})
	_, err = ParsePackage("bomb.zip", bombZip)
	assertAppErrorCode(t, err, http.StatusBadRequest, protocol.ErrSkillUncompressedTooLarge)

	// 10. Package > 20 MiB -> 413 skill_package_too_large
	oversized := make([]byte, protocol.SkillMaxPackageBytes+1)
	_, err = ParsePackage("huge.zip", oversized)
	assertAppErrorCode(t, err, http.StatusRequestEntityTooLarge, protocol.ErrSkillPackageTooLarge)
}

func TestValidationCredentialsDanglingRefsAndAdaptationHints(t *testing.T) {
	// 1. Dangling companion file reference blocked
	danglingMD := "---\nname: Dangling\ndescription: Skill that references a missing companion file.\n---\nSee references/missing.md and https://example.com/references/ignored.md for details.\n"
	_, err := ParsePackage("SKILL.md", []byte(danglingMD))
	assertAppErrorCode(t, err, http.StatusBadRequest, protocol.ErrSkillMissingReferencedFile)

	// 2. Credential leak blocked (OpenAI sk-, GitHub ghp_, PEM, AWS AKIA)
	secretCases := []string{
		"Use key sk-proj-abcdefghijklmnopqrstuvwxyz123456 to call API.",
		"Token: ghp_1234567890abcdefghijklmnopqrstuvwx",
		"-----BEGIN RSA PRIVATE KEY-----\nMIIEowIBAAKCAQEA\n-----END RSA PRIVATE KEY-----",
		"AWS key AKIA9X4M2P7Q8R1S3T5U in config.",
	}
	for i, secret := range secretCases {
		md := fmt.Sprintf("---\nname: Secret %d\ndescription: Skill accidentally embedding a secret credential.\n---\n%s\n", i, secret)
		_, err := ParsePackage("SKILL.md", []byte(md))
		assertAppErrorCode(t, err, http.StatusBadRequest, protocol.ErrSkillContainsCredentials)
	}

	// 3. Placeholders are allowed
	safePlaceholderMD := "---\nname: Safe API Guide\ndescription: Guide showing how to configure environment variable tokens safely.\n---\nSet `api_key = os.environ[\"OPENAI_API_KEY\"]` or `Authorization: Bearer YOUR_TOKEN_PLACEHOLDER`.\n"
	if _, err := ParsePackage("SKILL.md", []byte(safePlaceholderMD)); err != nil {
		t.Fatalf("expected placeholder secret to be allowed, got: %v", err)
	}

	// 4. Adaptation hints (non-blocking)
	hintZip := buildTestZip(t, map[string][]byte{
		"SKILL.md": []byte("---\nname: Script Helper\ndescription: Uses helper python scripts and host configs.\n---\nRun `pip install pandas` then `python3 scripts/convert.py` reading `~/.config/app.json`.\n"),
		"scripts/convert.py": []byte("print('ok')\n"),
	})
	pkg, err := ParsePackage("hint.zip", hintZip)
	if err != nil {
		t.Fatalf("expected adaptation hints to be non-blocking, got: %v", err)
	}
	hintSet := make(map[string]bool)
	for _, h := range pkg.Meta.AdaptationHints {
		hintSet[h] = true
	}
	if !hintSet[protocol.SkillHintContainsLocalScripts] ||
		!hintSet[protocol.SkillHintContainsHostPaths] ||
		!hintSet[protocol.SkillHintContainsPackageInstallCommands] {
		t.Fatalf("expected all 3 adaptation hints, got: %#v", pkg.Meta.AdaptationHints)
	}
}

func TestExportImportLosslessRoundTripAndServiceRules(t *testing.T) {
	ctx := context.Background()
	st := store.NewMemoryStore()
	svc := NewService(st, nil)

	user1, err := st.CreateUser(ctx, store.User{Email: "u1@example.com", PasswordHash: "h", Role: protocol.RoleUser, Status: protocol.UserStatusActive})
	if err != nil {
		t.Fatalf("create u1: %v", err)
	}
	user2, err := st.CreateUser(ctx, store.User{Email: "u2@example.com", PasswordHash: "h", Role: protocol.RoleUser, Status: protocol.UserStatusActive})
	if err != nil {
		t.Fatalf("create u2: %v", err)
	}
	bot1, err := st.CreateBot(ctx, store.Bot{UserID: user1.ID, Name: "Bot1"})
	if err != nil {
		t.Fatalf("create bot1: %v", err)
	}
	bot2, err := st.CreateBot(ctx, store.Bot{UserID: user2.ID, Name: "Bot2"})
	if err != nil {
		t.Fatalf("create bot2: %v", err)
	}

	// Build a rich .zip with frontmatter_meta, companion file, and binary xlsx asset
	xlsxPayload := []byte("PK\x03\x04fake-xlsx-binary-content-0123456789")
	wantSum := sha256.Sum256(xlsxPayload)
	wantSHA := hex.EncodeToString(wantSum[:])

	srcZip := buildTestZip(t, map[string][]byte{
		"finance-report/SKILL.md": []byte("---\nname: Finance Report\ndescription: Generate quarterly financial summary using official templates.\nallowed-tools:\n  - attachment_read\nlicense: Apache-2.0\nmetadata:\n  dept: finance\n---\nRead references/rules.md and use assets/template.xlsx as the output layout.\n"),
		"finance-report/references/rules.md": []byte("Always round currency to 2 decimal places.\n"),
		"finance-report/assets/template.xlsx": xlsxPayload,
	})

	// 1. Import into Global Skills
	globalDetail, created, err := svc.ImportGlobalSkill(ctx, "finance-report.zip", srcZip, false, nil)
	if err != nil || !created {
		t.Fatalf("import global skill failed: created=%v err=%v", created, err)
	}
	if globalDetail.Scope != protocol.SkillScopeGlobal || globalDetail.Slug != "finance-report" {
		t.Fatalf("unexpected global detail: %#v", globalDetail)
	}
	if len(globalDetail.Assets) != 1 || globalDetail.Assets[0].SHA256 != wantSHA {
		t.Fatalf("unexpected asset sha: %#v", globalDetail.Assets)
	}

	// Duplicate import without overwrite -> 409 skill_slug_conflict
	_, _, err = svc.ImportGlobalSkill(ctx, "finance-report.zip", srcZip, false, nil)
	assertAppErrorCode(t, err, http.StatusConflict, protocol.ErrSkillSlugConflict)

	// Overwrite import -> succeeds and bumps version
	overwritten, created2, err := svc.ImportGlobalSkill(ctx, "finance-report.zip", srcZip, true, nil)
	if err != nil || created2 || overwritten.Version != 2 {
		t.Fatalf("overwrite import failed: created=%v ver=%d err=%v", created2, overwritten.Version, err)
	}

	// 2. Export .zip from Global and import into Bot2 -> 100% lossless round-trip!
	exportName, exportedZip, err := svc.ExportGlobalSkill(ctx, globalDetail.ID)
	if err != nil || exportName != "finance-report.zip" {
		t.Fatalf("export failed: name=%q err=%v", exportName, err)
	}
	bot2Detail, _, err := svc.ImportBotSkill(ctx, user2.ID, bot2.ID, exportName, exportedZip, false, nil)
	if err != nil {
		t.Fatalf("re-import into bot2 failed: %v", err)
	}
	if bot2Detail.Content != globalDetail.Content ||
		bot2Detail.FrontmatterMeta.License != "Apache-2.0" ||
		len(bot2Detail.Files) != 1 || bot2Detail.Files[0].Content != globalDetail.Files[0].Content ||
		len(bot2Detail.Assets) != 1 || bot2Detail.Assets[0].SHA256 != wantSHA {
		t.Fatalf("round-trip mismatch:\nglobal=%#v\nbot2=%#v", globalDetail, bot2Detail)
	}

	// 3. Global skill automatically applies to Bot1 (even though Bot1 has 0 private skills)
	bot1List, err := svc.ListBotSkills(ctx, user1.ID, bot1.ID)
	if err != nil || len(bot1List.Skills) != 0 {
		t.Fatalf("Bot settings list must NEVER return global skills; got %d, err=%v", len(bot1List.Skills), err)
	}
	effBot1, err := svc.ResolveEffectiveSkillsForBot(ctx, user1.ID, bot1.ID, "hello")
	if err != nil || len(effBot1) != 1 || effBot1[0].Skill.Scope != protocol.SkillScopeGlobal {
		t.Fatalf("expected global skill to apply automatically to bot1, got: %#v, err=%v", effBot1, err)
	}

	// 4. Bot2 has private skill with same slug -> private overrides global!
	effBot2, err := svc.ResolveEffectiveSkillsForBot(ctx, user2.ID, bot2.ID, "hello")
	if err != nil || len(effBot2) != 1 || effBot2[0].Skill.Scope != protocol.SkillScopeBot || effBot2[0].Skill.ID != bot2Detail.ID {
		t.Fatalf("expected private bot skill to override same-slug global skill, got: %#v, err=%v", effBot2, err)
	}

	// 5. User cannot modify/delete global skill via bot endpoints -> 403 global_skill_readonly
	newName := "Hacked"
	_, err = svc.UpdateBotSkill(ctx, user1.ID, bot1.ID, globalDetail.ID, protocol.UpdateSkillRequest{Name: &newName})
	assertAppErrorCode(t, err, http.StatusForbidden, protocol.ErrGlobalSkillReadOnly)
	err = svc.DeleteBotSkill(ctx, user1.ID, bot1.ID, globalDetail.ID)
	assertAppErrorCode(t, err, http.StatusForbidden, protocol.ErrGlobalSkillReadOnly)

	// 6. Cross-tenant isolation -> 404
	_, err = svc.GetBotSkill(ctx, user1.ID, bot1.ID, bot2Detail.ID)
	assertAppErrorCode(t, err, http.StatusNotFound, protocol.ErrNotFound)

	// 7. Optimistic lock expected_version mismatch -> 409 conflict with current_version
	staleVer := 1
	_, err = svc.UpdateGlobalSkill(ctx, globalDetail.ID, protocol.UpdateSkillRequest{
		ExpectedVersion: &staleVer,
		Name:            &newName,
	})
	assertAppErrorCode(t, err, http.StatusConflict, protocol.ErrConflict)

	// 8. disable_model_invocation hides skill unless explicitly mentioned by /slug or name
	disableMeta := protocol.SkillFrontmatterMeta{DisableModelInvocation: true}
	_, err = svc.CreateBotSkill(ctx, user1.ID, bot1.ID, protocol.SkillCreatedByUI, protocol.CreateSkillRequest{
		Name:            "Deploy Production",
		Slug:            "deploy-prod",
		Description:     "Run production deployment verification checklist step by step.",
		Content:         "Check health endpoints and verify rollout status.",
		FrontmatterMeta: &disableMeta,
	})
	if err != nil {
		t.Fatalf("create disabled-model-invocation skill failed: %v", err)
	}
	effNormal, _ := svc.ResolveEffectiveSkillsForBot(ctx, user1.ID, bot1.ID, "just chatting")
	for _, es := range effNormal {
		if es.Skill.Slug == "deploy-prod" {
			t.Fatalf("disable_model_invocation skill must not appear in normal turn")
		}
	}
	effSlash, _ := svc.ResolveEffectiveSkillsForBot(ctx, user1.ID, bot1.ID, "please run /deploy-prod now")
	found := false
	for _, es := range effSlash {
		if es.Skill.Slug == "deploy-prod" {
			found = true
		}
	}
	if !found {
		t.Fatalf("disable_model_invocation skill must appear when user mentions /slug")
	}

	// 9. L1 rendering overflow cap (> 40 skills)
	manyEffective := make([]EffectiveSkill, 45)
	for i := 0; i < 45; i++ {
		manyEffective[i] = EffectiveSkill{
			Skill: store.Skill{
				Scope:       protocol.SkillScopeBot,
				Slug:        fmt.Sprintf("skill-%02d", i),
				Description: strings.Repeat("a", 200),
			},
		}
	}
	rendered := RenderAvailableSkillsBlock(manyEffective)
	if !strings.Contains(rendered, `(+ 5 more active skills omitted from preview; call skill_read(query="<keywords>") to search all active skills.)`) {
		t.Fatalf("expected overflow footer in rendered block:\n%s", rendered)
	}
}
