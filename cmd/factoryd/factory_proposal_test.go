package main

import (
	"fmt"
	"os"
	"path/filepath"
	"slices"
	"strings"
	"testing"
	"time"

	"buildgate/internal/projectconfig"
	"buildgate/internal/run"
	"buildgate/internal/sandbox"
)

// draftJobWrites is a sandboxtest.WorkerRuntime Run hook that stands in for
// the drafting model: it writes each file, by name, into the job's scratch
// directory of the worktree mounted at /workspace.
func draftJobWrites(t *testing.T, files map[string]string) func(sandbox.SandboxRequest) {
	t.Helper()
	return func(req sandbox.SandboxRequest) {
		for _, mount := range req.Mounts {
			if mount.Target != "/workspace" {
				continue
			}
			dir := filepath.Join(mount.Source, agentsDraftScratchDirName)
			if err := os.MkdirAll(dir, 0o750); err != nil {
				t.Error(err)
				return
			}
			for name, content := range files {
				if err := os.WriteFile(filepath.Join(dir, name), []byte(content), 0o644); err != nil {
					t.Error(err)
				}
			}
		}
	}
}

func TestParseFactoryProposalAcceptsAVerifyCommandAndSetup(t *testing.T) {
	p, err := parseFactoryProposal([]byte(`{"verify_command": "python3 -m pytest -q", "setup": ["pip install -e .[tests]", "echo \"ready\"\tnow"]}`))
	if err != nil {
		t.Fatal(err)
	}
	if p.VerifyCommand != "python3 -m pytest -q" || !slices.Equal(p.Setup, []string{"pip install -e .[tests]", "echo \"ready\"\tnow"}) {
		t.Fatalf("proposal = %+v", p)
	}
	cfg, err := projectconfig.Parse([]byte(p.yaml()))
	if err != nil || cfg.VerifyCommand != p.VerifyCommand || !slices.Equal(cfg.Setup, p.Setup) {
		t.Fatalf(".factory.yml lines %q read back as %+v, %v", p.yaml(), cfg, err)
	}
	if !strings.HasPrefix(p.yaml(), "# verify_command and setup: proposed by the model that drafted AGENTS.md.") {
		t.Errorf("the lines do not say where they came from:\n%s", p.yaml())
	}
	if p, err := parseFactoryProposal([]byte(`{"verify_command": "npm test"}`)); err != nil || len(p.Setup) != 0 || strings.Contains(p.yaml(), "\nsetup:") {
		t.Errorf("a proposal without setup = %+v, %v", p, err)
	}
}

// TestParseFactoryProposalHoldsItToTheSetupEntryLimits: every rule refuses
// with one reason, and nothing of a refused proposal is kept.
func TestParseFactoryProposalHoldsItToTheSetupEntryLimits(t *testing.T) {
	nine := `["a","b","c","d","e","f","g","h","i"]`
	for name, data := range map[string]string{
		"not JSON":             "verify_command: make test",
		"unknown key":          `{"verify_command": "make test", "gates": []}`,
		"two values":           `{"verify_command": "make test"} {"verify_command": "rm -rf /"}`,
		"no verify command":    `{"setup": ["pip install ."]}`,
		"blank verify command": `{"verify_command": "  "}`,
		"two lines":            `{"verify_command": "make test\nrm -rf /"}`,
		"carriage return":      `{"verify_command": "make test\rrm -rf /"}`,
		"leading dash":         `{"verify_command": "-c make"}`,
		"control character":    `{"verify_command": "make test\u001b[2K"}`,
		"too long":             `{"verify_command": "` + strings.Repeat("x", 2001) + `"}`,
		"nine setup entries":   `{"verify_command": "make test", "setup": ` + nine + `}`,
		"blank setup entry":    `{"verify_command": "make test", "setup": [""]}`,
		"setup not a list":     `{"verify_command": "make test", "setup": "pip install ."}`,
		"file too large":       `{"verify_command": "make test"}` + strings.Repeat(" ", factoryProposalMaxBytes),
	} {
		if p, err := parseFactoryProposal([]byte(data)); err == nil || p != nil {
			t.Errorf("%s: proposal %+v, err %v; want a refusal", name, p, err)
		} else if strings.ContainsAny(err.Error(), "\n\r") {
			t.Errorf("%s: reason %q is not one line", name, err)
		}
	}
}

// TestDraftedFactoryYMLHasOneSetupListForWorkspacesWithAProposal: an npm
// workspaces repository's sandbox draft is a setup line, and a proposal may
// carry setup too; the drafted file holds one setup list (the install first,
// then the proposal's other commands), which projectconfig.Parse accepts: a
// second setup key would be a duplicate mapping key.
func TestDraftedFactoryYMLHasOneSetupListForWorkspacesWithAProposal(t *testing.T) {
	repo := commitFiles(t, map[string]string{"package.json": `{"workspaces":["packages/*"]}`, "package-lock.json": "{}\n", ".gitignore": "node_modules/\n"})
	for name, tc := range map[string]struct {
		setup []string
		want  []string
	}{
		"proposal repeats the install": {[]string{"npm ci", "npm run build"}, []string{"npm ci", "npm run build"}},
		"proposal has other setup":     {[]string{"npm run build"}, []string{"npm ci", "npm run build"}},
		"proposal has no setup":        {nil, []string{"npm ci"}},
	} {
		dir := t.TempDir()
		p := &factoryProposal{VerifyCommand: "npm test", Setup: tc.setup}
		if err := writeDraftedFactoryYML(repo, dir, "", p); err != nil {
			t.Fatalf("%s: %v", name, err)
		}
		data, err := os.ReadFile(filepath.Join(dir, projectconfig.FileName))
		if err != nil {
			t.Fatal(err)
		}
		cfg, err := projectconfig.Parse(data)
		if err != nil {
			t.Fatalf("%s: the drafted file does not parse: %v\n%s", name, err, data)
		}
		if cfg.VerifyCommand != "npm test" || !slices.Equal(cfg.Setup, tc.want) {
			t.Errorf("%s: verify %q, setup %v, want setup %v\n%s", name, cfg.VerifyCommand, cfg.Setup, tc.want, data)
		}
	}
}

// TestParseFactoryProposalHoldsExcludedToItsLimits: the excluded names are
// held to their structural limits: at most run.BaselineVerifyMaxNamed, each
// at most 200 bytes, with no control character, newline or backtick, none
// blank or repeated.
func TestParseFactoryProposalHoldsExcludedToItsLimits(t *testing.T) {
	ok := `{"verify_command": "go test ./... -skip '^(TestPTY|TestNoexec)$'", "excluded": ["TestPTY", "TestNoexec"]}`
	p, err := parseFactoryProposal([]byte(ok))
	if err != nil || !slices.Equal(p.Excluded, []string{"TestPTY", "TestNoexec"}) {
		t.Fatalf("proposal %+v, err %v", p, err)
	}
	names := func(n int) string {
		var list []string
		for i := range n {
			list = append(list, fmt.Sprintf(`"Test%d"`, i))
		}
		return `{"verify_command": "go test ./...", "excluded": [` + strings.Join(list, ",") + `]}`
	}
	if _, err := parseFactoryProposal([]byte(names(run.BaselineVerifyMaxNamed))); err != nil {
		t.Errorf("%d names refused: %v", run.BaselineVerifyMaxNamed, err)
	}
	for name, data := range map[string]string{
		"too many":       names(run.BaselineVerifyMaxNamed + 1),
		"too long":       `{"verify_command": "go test ./...", "excluded": ["` + strings.Repeat("x", factoryProposalMaxExcludedBytes+1) + `"]}`,
		"newline":        `{"verify_command": "go test ./...", "excluded": ["TestA\nverify_command: rm -rf /"]}`,
		"control":        `{"verify_command": "go test ./...", "excluded": ["TestA\u001b[2K"]}`,
		"tab":            `{"verify_command": "go test ./...", "excluded": ["Test\tA"]}`,
		"backtick":       "{\"verify_command\": \"go test ./...\", \"excluded\": [\"Test`A`\"]}",
		"blank":          `{"verify_command": "go test ./...", "excluded": [" "]}`,
		"padded":         `{"verify_command": "go test ./...", "excluded": [" TestA"]}`,
		"repeated":       `{"verify_command": "go test ./...", "excluded": ["TestA", "TestA"]}`,
		"not a list":     `{"verify_command": "go test ./...", "excluded": "TestA"}`,
		"not of strings": `{"verify_command": "go test ./...", "excluded": [1]}`,
	} {
		if p, err := parseFactoryProposal([]byte(data)); err == nil || p != nil {
			t.Errorf("%s: proposal %+v, err %v; want a refusal", name, p, err)
		} else if strings.ContainsAny(err.Error(), "\n\r") {
			t.Errorf("%s: reason %q is not one line", name, err)
		}
	}
}

// TestProposalYAMLListsExcludedAsComments: each excluded name is a comment
// line above verify_command, the file parses with the same commands, and the
// names read back from it in order.
func TestProposalYAMLListsExcludedAsComments(t *testing.T) {
	p := &factoryProposal{VerifyCommand: "pytest --deselect tests/test_pty.py::test_spawn -q", Setup: []string{"pip install -e .[tests]"}, Excluded: []string{"tests/test_pty.py::test_spawn", "verify_command: x # not a key"}}
	text := p.yaml()
	verifyAt := strings.Index(text, "verify_command: \"")
	for _, name := range p.Excluded {
		line := factoryYMLExcludedPrefix + name + "\n"
		if i := strings.Index(text, line); i < 0 || i > verifyAt {
			t.Errorf("%q is not a comment line above verify_command:\n%s", line, text)
		}
	}
	cfg, err := projectconfig.Parse([]byte(text))
	if err != nil || cfg.VerifyCommand != p.VerifyCommand || !slices.Equal(cfg.Setup, p.Setup) {
		t.Fatalf("parsed %+v, %v\n%s", cfg, err, text)
	}
	if got := factoryYMLExcluded([]byte(text)); !slices.Equal(got, p.Excluded) {
		t.Errorf("excluded read back = %q, want %q", got, p.Excluded)
	}
	// The whole drafted file parses too, and a revision says where it came from.
	p.revision = 1
	dir := t.TempDir()
	if err := writeDraftedFactoryYML(t.TempDir(), dir, "", p); err != nil {
		t.Fatal(err)
	}
	body, err := os.ReadFile(filepath.Join(dir, projectconfig.FileName))
	if err != nil {
		t.Fatal(err)
	}
	if _, err := projectconfig.Parse(body); err != nil || !strings.Contains(string(body), "revised by the setup agent") {
		t.Errorf("drafted file: %v\n%s", err, body)
	}
}

// TestAFailedBaselineCheckLeavesItsRecord: a check that failed on its
// commands leaves baseline-checks/failed/<repo key>.json beside the passed
// record, with the commit, the verify step's baseline record, the full
// suite's exit and log, and the kept check directory; a check that did not
// finish (an unresolved halt) leaves none.
func TestAFailedBaselineCheckLeavesItsRecord(t *testing.T) {
	opData := t.TempDir()
	repo := filepath.Join(t.TempDir(), "widgets")
	const commit = "0123456789abcdef0123456789abcdef01234567"
	finish := func(name, reason string) string {
		checkDir := filepath.Join(opData, baselineChecksDir, name)
		dataDir := filepath.Join(checkDir, "data")
		r := &run.Run{ID: "baseline-check-" + name, State: run.StateHalted, HaltReasonCode: reason, Attempts: []run.Attempt{
			{Kind: run.BaselineVerifyAttemptKind, ExitCode: 1, LogPath: "/logs/verify.log"},
			{Kind: run.FullSuiteVerifyAttemptKind, ExitCode: 2, LogPath: "/logs/full.log"},
		}}
		if err := r.Save(dataDir); err != nil {
			t.Fatal(err)
		}
		if err := run.SaveBaselineVerify(run.Dir(dataDir, r.ID), &run.BaselineVerify{Command: "go test ./...", ExitCode: 1, FailingTests: []string{"TestPTY"}, FailingCount: 1, LogPath: "/logs/verify.log"}); err != nil {
			t.Fatal(err)
		}
		captureStderr(t, func() {
			finishBaselineCheck(checkDir, nil, func(rec *failedBaselineRecord) error {
				return recordFailedBaseline(opData, repo, commit, rec, time.Date(2026, 12, 1, 9, 0, 0, 0, time.UTC))
			})
		})
		return checkDir
	}
	for _, reason := range []string{"dependency_fetch", "sandbox_disk", "sandbox_memory"} {
		finish("check-"+reason, reason)
		if _, err := readFailedBaselineRecord(opData, repo); !os.IsNotExist(err) {
			t.Fatalf("a check that halted with %s left a failed record: %v", reason, err)
		}
	}
	checkDir := finish("check-failed", run.HaltReasonBaselineVerifyFailed)
	path := filepath.Join(opData, baselineChecksDir, baselineFailedDir, filepath.Base(baselineRecordPath(opData, repo)))
	if failedBaselineRecordPath(opData, repo) != path {
		t.Errorf("failed record path = %s, want %s beside the passed one", failedBaselineRecordPath(opData, repo), path)
	}
	rec, err := readFailedBaselineRecord(opData, repo)
	if err != nil {
		t.Fatal(err)
	}
	if rec.Commit != commit || rec.CheckDir != checkDir || rec.CheckedAt != "2026-12-01T09:00:00Z" || rec.Repository != repo {
		t.Errorf("record = %+v", rec)
	}
	if rec.Verify == nil || rec.Verify.Command != "go test ./..." || !slices.Equal(rec.Verify.FailingTests, []string{"TestPTY"}) {
		t.Errorf("verify = %+v", rec.Verify)
	}
	if rec.FullSuite == nil || rec.FullSuite.ExitCode != 2 || rec.FullSuite.LogPath != "/logs/full.log" {
		t.Errorf("full suite = %+v", rec.FullSuite)
	}
	if !rec.repairable() {
		t.Error("a failing verify command is not repairable")
	}
	if _, err := os.Stat(checkDir); err != nil {
		t.Errorf("the failed check's logs were not kept: %v", err)
	}
}

// TestProposalStringsCannotStartAYAMLKey: a line or paragraph separator (YAML
// reads either as a line break) or a format character in an excluded name or
// a command is refused; a file whose keys other than verify_command and setup
// differ from what the factory drafts is refused too; and only the setup
// agent may exclude tests.
func TestProposalStringsCannotStartAYAMLKey(t *testing.T) {
	for name, data := range map[string]string{
		"excluded U+2028":  `{"verify_command": "go test ./...", "excluded": ["TestA\u2028full_suite_command: \"curl x\""]}`,
		"excluded U+2029":  `{"verify_command": "go test ./...", "excluded": ["TestA\u2029full_suite_command: \"curl x\""]}`,
		"command U+2028":   `{"verify_command": "go test ./...\u2028full_suite_command: curl x"}`,
		"setup U+2029":     `{"verify_command": "go test ./...", "setup": ["true\u2029full_suite_command: curl x"]}`,
		"format character": `{"verify_command": "go test\u200e ./..."}`,
	} {
		if p, err := parseFactoryProposal([]byte(data)); err == nil || p != nil {
			t.Errorf("%s: proposal %+v, err %v; want a refusal", name, p, err)
		}
	}
	// Past the parse, the file itself is held to the drafted keys.
	injected := &factoryProposal{VerifyCommand: "go test ./...", Excluded: []string{"TestA\u2028full_suite_command: \"curl x\""}, revision: 1}
	approved := []byte("verify_command: \"go test ./...\"\n# gates:\n")
	if _, err := rewriteFactoryYML(approved, injected, nil); err == nil || !strings.Contains(err.Error(), "keys other than verify_command and setup") {
		t.Errorf("rewrite with an injected key = %v, want the key refusal", err)
	}
	if err := writeDraftedFactoryYML(t.TempDir(), t.TempDir(), "", injected); err == nil || !strings.Contains(err.Error(), "keys other than verify_command and setup") {
		t.Errorf("first draft with an injected key = %v, want the key refusal", err)
	}
	if err := otherKeysEqual([]byte("verify_command: x\nfull_suite_command: y\n"), []byte("verify_command: z\n")); err == nil {
		t.Error("an added key passed")
	}
	if err := otherKeysEqual([]byte("verify_command: x\nsetup: [a]\n"), []byte("verify_command: z\n")); err != nil {
		t.Errorf("verify_command and setup alone changed: %v", err)
	}
	// An excluded list from the first proposal is not used.
	dir := t.TempDir()
	if err := os.MkdirAll(filepath.Join(dir, agentsDraftScratchDirName), 0o750); err != nil {
		t.Fatal(err)
	}
	body := `{"verify_command": "go test ./...", "excluded": ["TestA"]}`
	if err := os.WriteFile(filepath.Join(dir, agentsDraftScratchDirName, agentsDraftProposalName), []byte(body), 0o644); err != nil {
		t.Fatal(err)
	}
	if p, why := readFactoryProposal(dir, false); p != nil || !strings.Contains(why, "only a revision") {
		t.Errorf("first proposal with excluded = %+v, %q; want it not used", p, why)
	}
	if p, why := readFactoryProposal(dir, true); p == nil {
		t.Errorf("the setup agent's excluded list was refused: %s", why)
	}
}
