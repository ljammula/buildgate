package pathrule

import "testing"

func TestIsTestFile(t *testing.T) {
	cases := []struct {
		file     string
		patterns []string
		want     bool
	}{
		{"__tests__/patch.js", []string{"__tests__/"}, true},
		{"src/a/__tests__/x.ts", []string{"__tests__/"}, true},
		{"my__tests__/x.js", []string{"__tests__/"}, false},
		{"__tests__x.js", []string{"__tests__/"}, false},
		{"src/__tests__", []string{"__tests__/"}, false},
		{"internal/foo/bar_test.go", []string{"*_test.go"}, true},
		{"internal/foo/bar_test.go", []string{"internal/*/bar_test.go"}, true},
		{"internal/foo/bar.go", []string{"*_test.go"}, false},
		{"a_test.go", []string{"[", "*_test.go"}, true},
		{"a_test.go", []string{"["}, false},
		{"/x/a.js", []string{"/x/"}, false},
	}
	for _, c := range cases {
		if got := IsTestFile(c.file, c.patterns); got != c.want {
			t.Errorf("IsTestFile(%q, %v) = %v, want %v", c.file, c.patterns, got, c.want)
		}
	}
}

func TestPathAllowedIsAnchoredAtTheRepositoryRoot(t *testing.T) {
	for _, tc := range []struct {
		pattern, file string
		want          bool
	}{
		{"src/", "src/a.go", true},
		{"src/", "src/deep/a.go", true},
		{"src/", "x/src/a.go", false},
		{"*.md", "README.md", true},
		{"*.md", "docs/a.md", false},
		{"docs/*.md", "docs/a.md", true},
		{"docs/*.md", "docs/x/a.md", false},
		{"a.go", "a.go", true},
		{"a.go", "x/a.go", false},
	} {
		if got := PathAllowed(tc.file, []string{tc.pattern}); got != tc.want {
			t.Errorf("PathAllowed(%q, %q) = %v, want %v", tc.file, tc.pattern, got, tc.want)
		}
	}
}

var ciDefinitionProtected = []string{
	".github/workflows/ci.yml", ".github/workflows/sub/x.yaml", ".GitHub/Workflows/CI.yml", ".github/actions/setup/action.yml",
	".gitlab-ci.yml", ".GitLab-CI.yml", ".gitlab/ci/a.yml", ".circleci/config.yml", ".CircleCI/config.yml",
	".buildkite/pipeline.yml", ".travis.yml", "azure-pipelines.yml", ".azure-pipelines/a.yml",
	"bitbucket-pipelines.yml", "Jenkinsfile", "JENKINSFILE", ".drone.yml", ".woodpecker.yml", ".woodpecker/a.yml",
}

var ciDefinitionNotProtected = []string{
	".github/CODEOWNERS", ".github/workflows", ".github/workflowsx/a.yml", ".githubx/workflows/a.yml",
	"docs/.github/workflows/a.yml", "src/Jenkinsfile", "Jenkinsfile.md", ".travis.yml.bak", ".gitlab-ci.yaml",
	".circleci", "azure-pipelines.yaml", "ci/azure-pipelines.yml",
}

func TestIsCIDefinition(t *testing.T) {
	for _, p := range ciDefinitionProtected {
		if !IsCIDefinition(p) {
			t.Errorf("IsCIDefinition(%q) = false, want true", p)
		}
	}
	for _, p := range ciDefinitionNotProtected {
		if IsCIDefinition(p) {
			t.Errorf("IsCIDefinition(%q) = true, want false", p)
		}
	}
}

func TestCoveredByAllowed(t *testing.T) {
	for _, tc := range []struct {
		file     string
		patterns []string
		want     bool
	}{
		{"a.go", []string{"a.go"}, true},
		{"src/a.go", []string{"src/"}, true},
		{"x/src/a.go", []string{"src/"}, false},
		{"docs/a.md", []string{"docs/*.md"}, true},
		{"docs/x/a.md", []string{"docs/*.md"}, false},
		{"a.go", []string{"["}, false},
	} {
		if got := CoveredByAllowed(tc.file, tc.patterns); got != tc.want {
			t.Errorf("CoveredByAllowed(%q, %v) = %v, want %v", tc.file, tc.patterns, got, tc.want)
		}
	}
}
