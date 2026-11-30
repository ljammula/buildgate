package languageprofile

import (
	"os"
	"path/filepath"
	"testing"
)

// writeFiles writes each name with its content under a fresh directory.
func writeFiles(t *testing.T, files map[string]string) string {
	t.Helper()
	dir := t.TempDir()
	for name, content := range files {
		if err := os.WriteFile(filepath.Join(dir, name), []byte(content), 0o644); err != nil {
			t.Fatal(err)
		}
	}
	return dir
}

// TestDetectVerifyCommandOrder proves the one suggestion's order: a Makefile
// verify: target, then test:, then the test command of the one matching
// profile that has one (Node's only with its test script); nothing for a
// manifest that names no runner, or when two matching profiles have one; a
// matching profile with no command neither suggests nor blocks.
func TestDetectVerifyCommandOrder(t *testing.T) {
	cases := []struct {
		name         string
		files        map[string]string
		want, source string
	}{
		{"makefile verify wins", map[string]string{"Makefile": "verify:\n\tgo test ./...\ntest:\n", "go.mod": "module x\n"}, "make verify", "Makefile"},
		{"makefile test", map[string]string{"Makefile": "test:\n\techo\n"}, "make test", "Makefile"},
		{"npm test script", map[string]string{"package.json": `{"scripts":{"test":"vitest"}}`}, "npm test", "package.json"},
		{"package.json without a test script", map[string]string{"package.json": `{"scripts":{"build":"tsc"}}`}, "", ""},
		{"go profile", map[string]string{"go.mod": "module x\n"}, "go test ./...", "profile go"},
		{"rust profile", map[string]string{"Cargo.toml": "[package]\n"}, "cargo test --workspace", "profile rust"},
		{"python names no runner", map[string]string{"pyproject.toml": "[project]\n"}, "", ""},
		{"two profiles", map[string]string{"go.mod": "module x\n", "package.json": `{"scripts":{"test":"jest"}}`}, "", ""},
		{"go beside a tooling-only package.json", map[string]string{"go.mod": "module x\n", "package.json": `{"scripts":{"lint":"prettier"}}`}, "go test ./...", "profile go"},
		{"npm test beside a python manifest", map[string]string{"package.json": `{"scripts":{"test":"jest"}}`, "requirements.txt": "x\n"}, "npm test", "package.json"},
		{"rust beside a gemfile", map[string]string{"Cargo.toml": "[package]\n", "Gemfile": ""}, "cargo test --workspace", "profile rust"},
	}
	for _, c := range cases {
		got, source := DetectVerifyCommand(writeFiles(t, c.files))
		if got != c.want || source != c.source {
			t.Errorf("%s: DetectVerifyCommand = %q (%s), want %q (%s)", c.name, got, source, c.want, c.source)
		}
	}
}

// TestHasMakefileVerifyTarget: only a verify: target at the start of a line
// counts; a test: target, a mention elsewhere or no Makefile does not.
func TestHasMakefileVerifyTarget(t *testing.T) {
	for name, tc := range map[string]struct {
		files map[string]string
		want  bool
	}{
		"verify target":       {map[string]string{"Makefile": "verify:\n\tgo test ./...\n"}, true},
		"test target":         {map[string]string{"Makefile": "test:\n\tgo test ./...\n"}, false},
		"indented verify":     {map[string]string{"Makefile": "all:\n\techo verify:\n"}, false},
		"space before colon":  {map[string]string{"Makefile": "verify : test\n"}, true},
		"double colon":        {map[string]string{"Makefile": "verify::\n\tgo test ./...\n"}, true},
		"assignment":          {map[string]string{"Makefile": "verify:=yes\n"}, false},
		"posix assignment":    {map[string]string{"Makefile": "verify ::= yes\n"}, false},
		"GNUmakefile":         {map[string]string{"GNUmakefile": "verify:\n\techo\n"}, true},
		"lower-case makefile": {map[string]string{"makefile": "verify:\n\techo\n"}, true},
		"no Makefile":         {map[string]string{"go.mod": "module x\n"}, false},
	} {
		if got := HasMakefileVerifyTarget(writeFiles(t, tc.files)); got != tc.want {
			t.Errorf("%s: HasMakefileVerifyTarget = %v, want %v", name, got, tc.want)
		}
	}
}
