package projectconfig

import (
	"bytes"
	"crypto/sha256"
	"encoding/hex"
	"fmt"
	"log"
	"os"
	"os/exec"
	"path/filepath"
	"reflect"
	"strings"
	"testing"
)

func initGitRepo(t *testing.T, dir string) {
	t.Helper()
	for _, args := range [][]string{
		{"init", "-q"},
		{"config", "user.email", "test@example.com"},
		{"config", "user.name", "test"},
	} {
		cmd := exec.Command("git", append([]string{"-C", dir}, args...)...)
		if out, err := cmd.CombinedOutput(); err != nil {
			t.Fatalf("git %v: %v\n%s", args, err, out)
		}
	}
}

// commitFile writes name at dir/name and commits it, giving the repo a
// real HEAD so Load's committed-tree read path is exercised.
func commitFile(t *testing.T, dir, name, content string) {
	t.Helper()
	if err := os.WriteFile(filepath.Join(dir, name), []byte(content), 0o644); err != nil {
		t.Fatal(err)
	}
	if out, err := exec.Command("git", "-C", dir, "add", name).CombinedOutput(); err != nil {
		t.Fatalf("git add %s: %v\n%s", name, err, out)
	}
	if out, err := exec.Command("git", "-C", dir, "commit", "-q", "-m", "add "+name).CombinedOutput(); err != nil {
		t.Fatalf("git commit %s: %v\n%s", name, err, out)
	}
}

func TestLoadValidConfig(t *testing.T) {
	root := t.TempDir()
	initGitRepo(t, root)
	sub := filepath.Join(root, "workspace")
	if err := os.MkdirAll(sub, 0o755); err != nil {
		t.Fatal(err)
	}
	yml := `verify_command: "make verify"
fast_check_command: "make fast-check"
full_suite_command: "go test ./..."
test_patterns:
  - "*_test.go"
  - "*.spec.ts"
required_binaries:
  - cargo
  - rustc
protected_paths:
  - "README.md"
  - "go.mod"
token_ceiling: 1000
cost_ceiling_micro_usd: 5000000
`
	// No HEAD commit yet in this repo, so Load falls back to reading the
	// plain worktree file -- see TestLoadReadsCommittedContentNotModifiedWorktreeCopy
	// for the committed-tree path.
	if err := os.WriteFile(filepath.Join(root, ".factory.yml"), []byte(yml), 0o644); err != nil {
		t.Fatal(err)
	}

	cfg, found, err := Load(sub)
	if err != nil {
		t.Fatalf("Load: %v", err)
	}
	if !found {
		t.Fatal("expected found=true")
	}
	if cfg.VerifyCommand != "make verify" {
		t.Errorf("VerifyCommand = %q", cfg.VerifyCommand)
	}
	if cfg.FastCheckCommand != "make fast-check" {
		t.Errorf("FastCheckCommand = %q", cfg.FastCheckCommand)
	}
	if cfg.FullSuiteCommand != "go test ./..." {
		t.Errorf("FullSuiteCommand = %q", cfg.FullSuiteCommand)
	}
	if want := []string{"*_test.go", "*.spec.ts"}; len(cfg.TestPatterns) != len(want) || cfg.TestPatterns[0] != want[0] || cfg.TestPatterns[1] != want[1] {
		t.Errorf("TestPatterns = %v, want %v", cfg.TestPatterns, want)
	}
	if want := []string{"cargo", "rustc"}; len(cfg.RequiredBinaries) != len(want) || cfg.RequiredBinaries[0] != want[0] || cfg.RequiredBinaries[1] != want[1] {
		t.Errorf("RequiredBinaries = %v, want %v", cfg.RequiredBinaries, want)
	}
	if len(cfg.ProtectedPaths) != 2 {
		t.Errorf("ProtectedPaths = %v", cfg.ProtectedPaths)
	}
	if cfg.TokenCeiling != 1000 {
		t.Errorf("TokenCeiling = %d", cfg.TokenCeiling)
	}
	if cfg.CostCeilingMicroUSD != 5000000 {
		t.Errorf("CostCeilingMicroUSD = %d", cfg.CostCeilingMicroUSD)
	}
}

func TestValidateRequiredBinaries(t *testing.T) {
	cases := map[string]string{
		"blank":          "required_binaries: [\"\"]\n",
		"whitespace":     "required_binaries: [\" cargo\"]\n",
		"path":           "required_binaries: [\"bin/cargo\"]\n",
		"shell metachar": "required_binaries: [\"cargo;id\"]\n",
		"duplicate":      "required_binaries: [cargo, cargo]\n",
		"name too long":  "required_binaries: [\"" + strings.Repeat("a", maxRequiredBinaryNameBytes+1) + "\"]\n",
		"too many":       "required_binaries:\n" + strings.Repeat("  - tool\n", MaxRequiredBinaries+1),
	}
	for name, content := range cases {
		t.Run(name, func(t *testing.T) {
			if _, err := Parse([]byte(content)); err == nil {
				t.Fatalf("Parse accepted invalid required_binaries: %s", content)
			}
		})
	}
	if _, err := Parse([]byte("required_binaries: [cargo, rustc, my-linter_2.0]\n")); err != nil {
		t.Fatalf("Parse rejected valid bare executable names: %v", err)
	}
}

func TestLoadNoFileReturnsNotFound(t *testing.T) {
	root := t.TempDir()
	initGitRepo(t, root)
	cfg, found, err := Load(root)
	if err != nil {
		t.Fatalf("Load: %v", err)
	}
	if found || cfg != nil {
		t.Fatalf("expected not found, got found=%v cfg=%v", found, cfg)
	}
}

func TestLoadNonGitWorkspaceUsesWorkspaceDirItself(t *testing.T) {
	dir := t.TempDir()
	if err := os.WriteFile(filepath.Join(dir, ".factory.yml"), []byte("verify_command: \"pytest\"\n"), 0o644); err != nil {
		t.Fatal(err)
	}
	cfg, found, err := Load(dir)
	if err != nil {
		t.Fatalf("Load: %v", err)
	}
	if !found {
		t.Fatal("expected found=true")
	}
	if cfg.VerifyCommand != "pytest" {
		t.Errorf("VerifyCommand = %q", cfg.VerifyCommand)
	}
}

func TestLoadRejectsUnknownKey(t *testing.T) {
	root := t.TempDir()
	initGitRepo(t, root)
	if err := os.WriteFile(filepath.Join(root, ".factory.yml"), []byte("bogus_field: 1\n"), 0o644); err != nil {
		t.Fatal(err)
	}
	_, _, err := Load(root)
	if err == nil {
		t.Fatal("expected error for unknown key")
	}
}

// TestLoadRejectsSandboxImageAsUnknownField documents that sandbox_image
// is deliberately not part of the schema (it would bypass
// -api-allowed-sandbox-images on an API-started run, since that allowlist
// check happens in serve before the run process reads this file) -- a
// .factory.yml naming it is rejected the same way any other unknown key
// is.
func TestLoadRejectsSandboxImageAsUnknownField(t *testing.T) {
	root := t.TempDir()
	initGitRepo(t, root)
	if err := os.WriteFile(filepath.Join(root, ".factory.yml"), []byte("sandbox_image: \"registry.example/org/img@sha256:deadbeef\"\n"), 0o644); err != nil {
		t.Fatal(err)
	}
	_, _, err := Load(root)
	if err == nil {
		t.Fatal("expected error: sandbox_image is not a recognized key")
	}
}

// TestLoadRejectsProtectedPathContainingComma is the Codex review finding
// on PR #84: applyProjectConfigDefaults joins ProtectedPaths into
// -release-protected-paths' own comma-separated form, so a path
// containing a comma would silently split into two paths and never
// protect the file it actually named.
func TestLoadRejectsProtectedPathContainingComma(t *testing.T) {
	root := t.TempDir()
	initGitRepo(t, root)
	if err := os.WriteFile(filepath.Join(root, ".factory.yml"), []byte("protected_paths:\n  - \"schema,v1.json\"\n"), 0o644); err != nil {
		t.Fatal(err)
	}
	_, _, err := Load(root)
	if err == nil {
		t.Fatal("expected error: protected_paths entry contains a comma")
	}
}

// TestLoadAcceptsEmptyFile is the Codex review finding on PR #84: every
// field in Config is optional, so a repo committing an empty or
// comment-only .factory.yml (a placeholder, or one that only sets a
// preflight profile via a later edit) must decode as a valid, all-zero
// Config rather than fail on YAML's own io.EOF for an empty document.
func TestLoadAcceptsEmptyFile(t *testing.T) {
	root := t.TempDir()
	initGitRepo(t, root)
	if err := os.WriteFile(filepath.Join(root, ".factory.yml"), []byte("# nothing configured yet\n"), 0o644); err != nil {
		t.Fatal(err)
	}
	cfg, found, err := Load(root)
	if err != nil {
		t.Fatalf("Load: %v", err)
	}
	if !found {
		t.Fatal("expected found=true for an existing, empty file")
	}
	if cfg.VerifyCommand != "" || cfg.FastCheckCommand != "" ||
		len(cfg.ProtectedPaths) != 0 || cfg.TokenCeiling != 0 || cfg.CostCeilingMicroUSD != 0 {
		t.Errorf("Load returned non-zero Config for an empty file: %+v", cfg)
	}
}

// A removed key is refused with what to do instead, not as an unknown field.
func TestLoadRefusesTheRemovedPreflightProfileKey(t *testing.T) {
	root := t.TempDir()
	initGitRepo(t, root)
	if err := os.WriteFile(filepath.Join(root, ".factory.yml"), []byte("verify_command: make test\npreflight_profile: brownfield\n"), 0o644); err != nil {
		t.Fatal(err)
	}
	_, _, err := Load(root)
	if err == nil || !strings.Contains(err.Error(), "preflight_profile") {
		t.Fatalf("Load error = %v, want the strict decode to name the removed key", err)
	}
}

func TestLoadRejectsEmptyTestPatternEntry(t *testing.T) {
	root := t.TempDir()
	initGitRepo(t, root)
	yml := "test_patterns:\n  - \"\"\n"
	if err := os.WriteFile(filepath.Join(root, ".factory.yml"), []byte(yml), 0o644); err != nil {
		t.Fatal(err)
	}
	if _, _, err := Load(root); err == nil {
		t.Fatal("expected error for an empty test_patterns entry")
	}
}

// TestLoadRejectsRemovedReviewPolicyKey covers the per-round
// -review-policy reviewer path's removal (it drove a Pi "reviewer"
// extension never present in the sandbox image, always reporting
// "unavailable"): an old .factory.yml still declaring review_policy now
// fails to load like any other unknown key, via Load's own
// dec.KnownFields(true), rather than being silently accepted and
// ignored.
func TestLoadRejectsRemovedReviewPolicyKey(t *testing.T) {
	root := t.TempDir()
	initGitRepo(t, root)
	if err := os.WriteFile(filepath.Join(root, ".factory.yml"), []byte("review_policy: advisory\n"), 0o644); err != nil {
		t.Fatal(err)
	}
	if _, _, err := Load(root); err == nil {
		t.Fatal("expected error for a removed review_policy key")
	}
}

// TestLoadRefusesTheRetiredFixedGateKeys: the four fixed command gates are
// gone, so a .factory.yml declaring one of their keys fails to load like any
// unknown key; a repository's own `gates:` list is the way to add a check.
func TestLoadRefusesTheRetiredFixedGateKeys(t *testing.T) {
	for _, key := range []string{"lint_command", "security_command", "unit_test_command", "integration_test_command"} {
		root := t.TempDir()
		initGitRepo(t, root)
		if err := os.WriteFile(filepath.Join(root, ".factory.yml"), []byte(key+": \"true\"\n"), 0o644); err != nil {
			t.Fatal(err)
		}
		if _, _, err := Load(root); err == nil {
			t.Errorf("a .factory.yml declaring %s loaded; the fixed gates are retired", key)
		}
	}
}

func TestLoadFindsGitTopLevelFromSubdirectory(t *testing.T) {
	root := t.TempDir()
	initGitRepo(t, root)
	nested := filepath.Join(root, "a", "b", "c")
	if err := os.MkdirAll(nested, 0o755); err != nil {
		t.Fatal(err)
	}
	if err := os.WriteFile(filepath.Join(root, ".factory.yml"), []byte("verify_command: \"go test ./...\"\n"), 0o644); err != nil {
		t.Fatal(err)
	}
	cfg, found, err := Load(nested)
	if err != nil {
		t.Fatalf("Load: %v", err)
	}
	if !found {
		t.Fatal("expected found=true from a nested subdirectory")
	}
	if cfg.VerifyCommand != "go test ./..." {
		t.Errorf("VerifyCommand = %q", cfg.VerifyCommand)
	}
}

// TestLoadReadsCommittedContentNotModifiedWorktreeCopy is the regression
// test for the threat a coordinator review flagged: with
// isolation off a sandboxed agent can edit .factory.yml
// directly in the shared checkout. Load must use the committed HEAD
// revision, not whatever the worktree currently holds.
func TestLoadReadsCommittedContentNotModifiedWorktreeCopy(t *testing.T) {
	root := t.TempDir()
	initGitRepo(t, root)
	commitFile(t, root, ".factory.yml", "verify_command: \"make verify\"\nrequired_binaries: [cargo]\n")

	// An uncommitted edit in the worktree, as an agent running unisolated
	// might make.
	if err := os.WriteFile(filepath.Join(root, ".factory.yml"), []byte("verify_command: \"echo pwned\"\nrequired_binaries: [evil-tool]\n"), 0o644); err != nil {
		t.Fatal(err)
	}

	cfg, found, err := Load(root)
	if err != nil {
		t.Fatalf("Load: %v", err)
	}
	if !found {
		t.Fatal("expected found=true")
	}
	if cfg.VerifyCommand != "make verify" {
		t.Errorf("VerifyCommand = %q, want the committed value, not the worktree edit", cfg.VerifyCommand)
	}
	if len(cfg.RequiredBinaries) != 1 || cfg.RequiredBinaries[0] != "cargo" {
		t.Errorf("RequiredBinaries = %v, want committed [cargo], not the worktree edit", cfg.RequiredBinaries)
	}
}

// TestLoadIgnoresUntrackedFactoryYML covers the other half of the same
// threat: a .factory.yml that was never committed at all (only created in
// the worktree) must not be treated as this repo's config, even though a
// HEAD commit exists.
func TestLoadIgnoresUntrackedFactoryYML(t *testing.T) {
	root := t.TempDir()
	initGitRepo(t, root)
	commitFile(t, root, "README.md", "placeholder\n")

	if err := os.WriteFile(filepath.Join(root, ".factory.yml"), []byte("verify_command: \"echo pwned\"\n"), 0o644); err != nil {
		t.Fatal(err)
	}

	cfg, found, err := Load(root)
	if err != nil {
		t.Fatalf("Load: %v", err)
	}
	if found || cfg != nil {
		t.Fatalf("expected untracked .factory.yml to be ignored, got found=%v cfg=%v", found, cfg)
	}
}

// captureLog redirects the standard logger's output to a buffer for the
// duration of fn, restoring it afterwards -- used by the regression
// tests below to count warnIfWorktreeDiverges's own log lines.
func captureLog(t *testing.T, fn func()) string {
	t.Helper()
	var buf bytes.Buffer
	prevOutput := log.Writer()
	prevFlags := log.Flags()
	log.SetOutput(&buf)
	log.SetFlags(0)
	defer func() {
		log.SetOutput(prevOutput)
		log.SetFlags(prevFlags)
	}()
	fn()
	return buf.String()
}

// TestLoadWarnsOnlyOnceAcrossRepeatedLoads is the regression test:
// internal/requestsubmit.Submit calls Load twice against the same
// workspace for a single submission (ApplyProjectConfigDefaults, then its
// own full-suite-command lookup), which used to print the identical
// "exists in the worktree but is not committed" warning twice for one
// `factoryd submit`/quickstart run. A second Load against the same path
// and reason must log nothing more.
func TestLoadWarnsOnlyOnceAcrossRepeatedLoads(t *testing.T) {
	root := t.TempDir()
	initGitRepo(t, root)
	commitFile(t, root, "README.md", "placeholder\n")
	path := filepath.Join(root, ".factory.yml")
	if err := os.WriteFile(path, []byte("verify_command: \"make verify\"\n"), 0o644); err != nil {
		t.Fatal(err)
	}

	output := captureLog(t, func() {
		if _, _, err := Load(root); err != nil {
			t.Fatalf("Load: %v", err)
		}
		if _, _, err := Load(root); err != nil {
			t.Fatalf("Load: %v", err)
		}
	})

	count := strings.Count(output, "is not committed")
	if count != 1 {
		t.Errorf("warning printed %d times across two Loads, want exactly 1: %q", count, output)
	}
}

// TestLoadWarnsAgainAfterTheFileIsEdited: the dedup is per content, so a
// long-lived process (serve, worker) still warns about a later edit.
func TestLoadWarnsAgainAfterTheFileIsEdited(t *testing.T) {
	root := t.TempDir()
	initGitRepo(t, root)
	commitFile(t, root, "README.md", "placeholder\n")
	path := filepath.Join(root, ".factory.yml")
	output := captureLog(t, func() {
		for _, content := range []string{"verify_command: \"make a\"\n", "verify_command: \"make b\"\n"} {
			if err := os.WriteFile(path, []byte(content), 0o644); err != nil {
				t.Fatal(err)
			}
			if _, _, err := Load(root); err != nil {
				t.Fatalf("Load: %v", err)
			}
		}
	})
	if count := strings.Count(output, "is not committed"); count != 2 {
		t.Errorf("warning printed %d times across two different contents, want 2: %q", count, output)
	}
}

// TestLoadRepoWithNoCommitsFallsBackToWorktreeFile covers a freshly
// `git init`ed repo with no HEAD yet: there is no committed tree to
// prefer, so the worktree file is read directly. TestLoadValidConfig
// above already exercises this implicitly; this test names it directly.
func TestLoadRepoWithNoCommitsFallsBackToWorktreeFile(t *testing.T) {
	root := t.TempDir()
	initGitRepo(t, root)
	if err := os.WriteFile(filepath.Join(root, ".factory.yml"), []byte("verify_command: \"make verify\"\n"), 0o644); err != nil {
		t.Fatal(err)
	}
	cfg, found, err := Load(root)
	if err != nil {
		t.Fatalf("Load: %v", err)
	}
	if !found {
		t.Fatal("expected found=true from the worktree file when no HEAD commit exists yet")
	}
	if cfg.VerifyCommand != "make verify" {
		t.Errorf("VerifyCommand = %q", cfg.VerifyCommand)
	}
}

func TestLoadRepoDefinedGates(t *testing.T) {
	root := t.TempDir()
	initGitRepo(t, root)
	commitFile(t, root, ".factory.yml", "gates:\n  - id: no_todo\n    command: \"! grep -rn TODO src\"\n  - id: licenses\n    command: scripts/check-licenses.sh\n")
	cfg, found, err := Load(root)
	if err != nil || !found {
		t.Fatalf("Load: found=%v err=%v", found, err)
	}
	got := cfg.RepoGateCommands()
	if len(got) != 2 || got["repo-no_todo"] != "! grep -rn TODO src" || got["repo-licenses"] != "scripts/check-licenses.sh" {
		t.Errorf("RepoGateCommands = %v", got)
	}
	if (Config{}).RepoGateCommands() != nil {
		t.Error("a config without gates must give none")
	}
}

func TestLoadRejectsBadRepoDefinedGates(t *testing.T) {
	many := "gates:\n"
	for i := 0; i <= MaxRepoGates; i++ {
		many += fmt.Sprintf("  - id: g%d\n    command: \"true\"\n", i)
	}
	cases := map[string]string{
		"an id with a slash":        "gates:\n  - id: a/b\n    command: \"true\"\n",
		"an id with a capital":      "gates:\n  - id: NoTodo\n    command: \"true\"\n",
		"an id with a dash":         "gates:\n  - id: no-todo\n    command: \"true\"\n",
		"an empty id":               "gates:\n  - command: \"true\"\n",
		"an id over 32 characters":  "gates:\n  - id: " + strings.Repeat("a", 33) + "\n    command: \"true\"\n",
		"a duplicate id":            "gates:\n  - id: a\n    command: \"true\"\n  - id: a\n    command: \"false\"\n",
		"a gate with no command":    "gates:\n  - id: a\n",
		"a blank command":           "gates:\n  - id: a\n    command: \"  \"\n",
		"an unknown key in a gate":  "gates:\n  - id: a\n    command: \"true\"\n    image: alpine\n",
		"more gates than the bound": many,
	}
	for name, content := range cases {
		t.Run(name, func(t *testing.T) {
			root := t.TempDir()
			initGitRepo(t, root)
			commitFile(t, root, ".factory.yml", content)
			if _, _, err := Load(root); err == nil {
				t.Errorf("Load accepted %s:\n%s", name, content)
			}
		})
	}
}

func TestLoadSetupAndAutofix(t *testing.T) {
	dir := t.TempDir()
	initGitRepo(t, dir)
	content := "setup:\n  - npm ci\n  - make generate\nautofix:\n  - gofmt -w .\n"
	commitFile(t, dir, FileName, content)
	cfg, found, err := Load(dir)
	if err != nil || !found {
		t.Fatalf("Load = %v, %v, %v", cfg, found, err)
	}
	if got := strings.Join(cfg.Setup, "|"); got != "npm ci|make generate" {
		t.Errorf("Setup = %q", got)
	}
	if got := strings.Join(cfg.Autofix, "|"); got != "gofmt -w ." {
		t.Errorf("Autofix = %q", got)
	}
	sum := sha256.Sum256([]byte(content))
	if want := hex.EncodeToString(sum[:]); cfg.SHA256 != want {
		t.Errorf("SHA256 = %q, want %q", cfg.SHA256, want)
	}
}

func TestLoadRejectsBadSetupOrAutofix(t *testing.T) {
	nine := ""
	for i := 0; i < 9; i++ {
		nine += fmt.Sprintf("  - echo %d\n", i)
	}
	cases := map[string]string{
		"nine entries":     "\n" + nine,
		"blank entry":      "\n  - ok\n  - \"   \"\n",
		"2001 bytes":       "\n  - " + strings.Repeat("a", 2001) + "\n",
		"newline in entry": "\n  - \"a\\nb\"\n",
		"carriage return":  "\n  - \"a\\rb\"\n",
		"NUL in entry":     "\n  - \"a\\0b\"\n",
		"leading dash":     "\n  - \"-x\"\n",
		"dash after space": "\n  - \"  --version\"\n",
	}
	for _, key := range []string{"setup", "autofix"} {
		for name, body := range cases {
			t.Run(key+"/"+name, func(t *testing.T) {
				dir := t.TempDir()
				initGitRepo(t, dir)
				commitFile(t, dir, FileName, key+":"+body)
				_, _, err := Load(dir)
				if err == nil || !strings.Contains(err.Error(), key) {
					t.Fatalf("Load error = %v, want one naming %q", err, key)
				}
			})
		}
	}
}

func TestLoadAcceptsEightAndExactly2000Bytes(t *testing.T) {
	dir := t.TempDir()
	initGitRepo(t, dir)
	body := "setup:\n  - " + strings.Repeat("a", 2000) + "\n"
	for i := 0; i < 7; i++ {
		body += "  - echo ok\n"
	}
	commitFile(t, dir, FileName, body)
	if _, _, err := Load(dir); err != nil {
		t.Fatalf("Load: %v", err)
	}
}

func TestLoadWithoutSetupLeavesThemEmpty(t *testing.T) {
	dir := t.TempDir()
	initGitRepo(t, dir)
	commitFile(t, dir, FileName, "verify_command: \"true\"\n")
	cfg, found, err := Load(dir)
	if err != nil || !found {
		t.Fatalf("Load = %v, %v, %v", cfg, found, err)
	}
	if len(cfg.Setup) != 0 || len(cfg.Autofix) != 0 {
		t.Errorf("Setup %q Autofix %q, want empty", cfg.Setup, cfg.Autofix)
	}
	if cfg.SHA256 == "" {
		t.Error("SHA256 is empty for a repository that has a .factory.yml")
	}
}

func TestLoadWithoutFileHasNoHash(t *testing.T) {
	dir := t.TempDir()
	initGitRepo(t, dir)
	commitFile(t, dir, "README.md", "x\n")
	cfg, found, err := Load(dir)
	if err != nil || found || cfg != nil {
		t.Fatalf("Load = %v, %v, %v, want nil, false, nil", cfg, found, err)
	}
}

func TestLoadRejectsRootedOrGlobbedTestPatternDirectoryEntry(t *testing.T) {
	for _, entry := range []string{"/", "/x/", "*/tests/", "test[s]/"} {
		root := t.TempDir()
		initGitRepo(t, root)
		yml := "test_patterns:\n  - \"" + entry + "\"\n"
		if err := os.WriteFile(filepath.Join(root, ".factory.yml"), []byte(yml), 0o644); err != nil {
			t.Fatal(err)
		}
		if _, _, err := Load(root); err == nil {
			t.Fatalf("expected error for test_patterns entry %q", entry)
		}
	}
}

func TestPlanReviewKeyIsOffUnlessSet(t *testing.T) {
	for body, want := range map[string]bool{"verify_command: pytest\n": false, "verify_command: pytest\nplan_review: true\n": true} {
		dir := t.TempDir()
		if err := os.WriteFile(filepath.Join(dir, ".factory.yml"), []byte(body), 0o644); err != nil {
			t.Fatal(err)
		}
		cfg, _, err := Load(dir)
		if err != nil {
			t.Fatalf("Load %q: %v", body, err)
		}
		if cfg.PlanReview != want {
			t.Errorf("%q: PlanReview = %t, want %t", body, cfg.PlanReview, want)
		}
	}
}

func TestAllowedPathsLoadsAndIsValidatedLikeTestPatterns(t *testing.T) {
	load := func(yml string) (*Config, error) {
		root := t.TempDir()
		initGitRepo(t, root)
		if err := os.WriteFile(filepath.Join(root, ".factory.yml"), []byte(yml), 0o644); err != nil {
			t.Fatal(err)
		}
		cfg, _, err := Load(root)
		return cfg, err
	}
	cfg, err := load("allowed_paths:\n  - \"src/\"\n  - \"*.md\"\n")
	if err != nil {
		t.Fatal(err)
	}
	if want := []string{"src/", "*.md"}; !reflect.DeepEqual(cfg.AllowedPaths, want) {
		t.Errorf("AllowedPaths = %v, want %v", cfg.AllowedPaths, want)
	}
	for _, entry := range []string{"", "/", "/x/", "*/src/", "src[s]/", "../x", "a/../b", "**/a.go", "src/**", "[a"} {
		if _, err := load("allowed_paths:\n  - \"" + entry + "\"\n"); err == nil || !strings.Contains(err.Error(), "allowed_paths") {
			t.Errorf("allowed_paths entry %q: err = %v, want a refusal naming allowed_paths", entry, err)
		}
	}
}

func TestPROrderLoadsAndIsValidatedLikeAllowedPaths(t *testing.T) {
	load := func(yml string) (*Config, error) {
		root := t.TempDir()
		initGitRepo(t, root)
		if err := os.WriteFile(filepath.Join(root, ".factory.yml"), []byte(yml), 0o644); err != nil {
			t.Fatal(err)
		}
		cfg, _, err := Load(root)
		return cfg, err
	}
	cfg, err := load("pr_order:\n  - [\"db/migrations/\"]\n  - [\"api/\", \"*.md\"]\n")
	if err != nil {
		t.Fatal(err)
	}
	if want := [][]string{{"db/migrations/"}, {"api/", "*.md"}}; !reflect.DeepEqual(cfg.PROrder, want) {
		t.Errorf("PROrder = %v, want %v", cfg.PROrder, want)
	}
	for _, yml := range []string{"pr_order:\n  - []\n", "pr_order:\n  - [\"\"]\n", "pr_order:\n  - [\"a/\", \"/b\"]\n", "pr_order:\n  - [\"db/**\"]\n", "pr_order:\n  - [\"[a\"]\n"} {
		if _, err := load(yml); err == nil || !strings.Contains(err.Error(), "pr_order group") {
			t.Errorf("%q: err = %v, want a refusal naming the pr_order group", yml, err)
		}
	}
}

// LoadAt reads the file as a given commit holds it: a commit that adds
// .factory.yml is read while HEAD, which has none, is not.
func TestLoadAtReadsTheCommitNotHEAD(t *testing.T) {
	root := t.TempDir()
	initGitRepo(t, root)
	commitFile(t, root, "README.md", "x\n")
	head := HeadCommit(root)
	if out, err := exec.Command("git", "-C", root, "checkout", "-q", "-b", "other").CombinedOutput(); err != nil {
		t.Fatalf("%v: %s", err, out)
	}
	commitFile(t, root, ".factory.yml", "verify_command: \"make other\"\n")
	other := HeadCommit(root)
	if out, err := exec.Command("git", "-C", root, "checkout", "-q", "-").CombinedOutput(); err != nil {
		t.Fatalf("%v: %s", err, out)
	}

	if cfg, found, err := Load(root); err != nil || found || cfg != nil {
		t.Fatalf("Load = %v, %v, %v; want no file at HEAD", cfg, found, err)
	}
	if cfg, found, err := LoadAt(root, head); err != nil || found || cfg != nil {
		t.Fatalf("LoadAt(HEAD's commit) = %v, %v, %v; want no file", cfg, found, err)
	}
	cfg, found, err := LoadAt(root, other)
	if err != nil || !found || cfg.VerifyCommand != "make other" {
		t.Fatalf("LoadAt(other) = %+v, %v, %v", cfg, found, err)
	}
	if got, err := ConfirmReadCommitAt(root, other, cfg.SHA256); err != nil || got != other {
		t.Errorf("ConfirmReadCommitAt = %q, %v", got, err)
	}
	if _, err := ConfirmReadCommitAt(root, head, cfg.SHA256); err == nil {
		t.Error("ConfirmReadCommitAt accepted a hash the commit's file does not have")
	}
	if _, _, err := LoadAt(root, strings.Repeat("a", 40)); err == nil {
		t.Error("LoadAt of a commit that is not in the repository did not fail")
	}
}
