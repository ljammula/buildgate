package main

import (
	"strings"
	"testing"

	"buildgate/internal/languageprofile"
)

// TestFactoryYMLContentLayout pins the byte layout quickstart and
// `doctor -fix` write: the verify_command line first (when non-empty), then
// the commented gates example, with a placeholder when there is no lint command.
func TestFactoryYMLContentLayout(t *testing.T) {
	t.Parallel()
	const commentedGate = "# gates:\n" +
		"#   - id: lint\n" +
		"#     command: \"cargo clippy\"\n"
	if got, want := factoryYMLContent("cargo test", "cargo clippy"), "verify_command: \"cargo test\"\n"+commentedGate; got != want {
		t.Errorf("factoryYMLContent = %q, want %q", got, want)
	}
	if got, want := factoryYMLContent("", "cargo clippy"), commentedGate; got != want {
		t.Errorf("factoryYMLContent with no verify command = %q, want %q", got, want)
	}
	if got, want := factoryYMLContent("npm test", ""), "verify_command: \"npm test\"\n# gates:\n#   - id: lint\n#     command: \""+lintCommandPlaceholder+"\"\n"; got != want {
		t.Errorf("factoryYMLContent with no lint command = %q, want %q", got, want)
	}
}

// TestDraftedFactoryYMLGateExampleMatchesTheLanguageProfile: the commented
// gates example in a drafted .factory.yml is the detected profile's lint
// command, and a placeholder for a repository whose profile has no lint
// command or that matches no single profile: never another ecosystem's.
func TestDraftedFactoryYMLGateExampleMatchesTheLanguageProfile(t *testing.T) {
	goLint := languageprofile.MustByID("go").LintCommand
	if goLint == "" {
		t.Fatal("the Go profile has no lint command")
	}
	for name, tc := range map[string]struct {
		files    map[string]string
		wantLint string
	}{
		"go":         {map[string]string{"go.mod": "module m\n"}, goLint},
		"python":     {map[string]string{"pyproject.toml": "[project]\nname = \"x\"\n"}, lintCommandPlaceholder},
		"node":       {map[string]string{"package.json": "{}\n"}, lintCommandPlaceholder},
		"no profile": {map[string]string{"README.md": "x\n"}, lintCommandPlaceholder},
		"two":        {map[string]string{"go.mod": "module m\n", "package.json": "{}\n"}, lintCommandPlaceholder},
	} {
		got := factoryYMLWithSandbox(commitFiles(t, tc.files), "x")
		if tc.wantLint != goLint && strings.Contains(got, goLint) {
			t.Errorf("%s: drafted .factory.yml names the Go lint command:\n%s", name, got)
		}
		if !strings.Contains(got, "# gates:\n#   - id: lint\n#     command: \""+tc.wantLint+"\"\n") {
			t.Errorf("%s: drafted .factory.yml lacks the profile's lint example %q:\n%s", name, tc.wantLint, got)
		}
	}
}
