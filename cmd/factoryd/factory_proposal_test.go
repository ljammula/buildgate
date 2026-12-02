package main

import (
	"os"
	"path/filepath"
	"slices"
	"strings"
	"testing"

	"buildgate/internal/projectconfig"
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
