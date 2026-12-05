// Package languageprofile is the one home of buildgate's knowledge of
// language ecosystems: each compiled-in Profile names a project family's root
// markers, version sources, dependency manifests, test-file patterns and the
// rest. Most fields are hints that help operators inspect and configure a
// project; a few feed the factory's own checks, each named on its field or
// function (DefaultTestPatterns is the tests_red_on_base gate's default). A
// profile never executes a command. Code elsewhere that needs an ecosystem
// fact reads it from here; internal/claims' TestEcosystemFactsLiveInLanguageProfile
// lists the files that still spell one themselves, and that list only shrinks.
package languageprofile

import (
	"encoding/json"
	"fmt"
	"os"
	"path/filepath"
	"sort"
)

// Profile is a compiled-in, data-only description of a project family.
// Commands are suggestions for a human-authored .factory.yml, never run by
// the profile resolver.
type Profile struct {
	ID                    string
	Name                  string
	Markers               []string
	RequiredBinaries      []string
	VersionSources        []string
	ToolchainProvisioning string
	DependencyManifests   []string
	// Lockfiles are the DependencyManifests a package manager writes to pin
	// resolved versions. Together (Lockfiles) they are what the factory
	// recognises as a dependency lockfile by name: the release policy's
	// dependency-lockfile rule, pinned-commit refusals, the change-size count
	// and the plan review notes read them (evidence.KnownLockfileNames).
	Lockfiles               []string
	ProjectImageManifests   []string
	RegistryProxyEcosystems []string
	VerifyCommand           string
	// VerifyScript, when set, is the package.json script VerifyCommand runs:
	// the command is suggested only when package.json declares it (without
	// it `npm test` exits non-zero, "Missing script").
	VerifyScript     string
	FullSuiteCommand string
	TestCommand      string
	LintCommand      string
	// InstallCommand is the reviewed candidate for a `.factory.yml` sandbox
	// block's install, with CachePaths the paths it writes. InstallRequires
	// is the root file that must be present for the candidate to apply (a
	// lockfile). Empty InstallCommand means no candidate.
	InstallCommand  string
	CachePaths      []string
	InstallRequires string
	// WorkspacesKey is the top-level key of the root manifest (InstallRequires'
	// sibling, package.json) that declares workspaces, whose install links
	// packages into CachePaths from outside them: such a repository's install
	// cannot be captured as a cache path. Empty for an ecosystem with none.
	WorkspacesKey string
	TestPatterns  []string
	// TestDirectories names the directories whose files this ecosystem's
	// test runners treat as tests by location, not by file name (Jest's
	// __tests__, Minitest's test). Doctor suggests one as a test_patterns
	// directory entry when it holds files TestPatterns misses. Empty for an
	// ecosystem whose runner finds tests by file name only (Go, pytest).
	TestDirectories       []string
	BaselineFailureFormat string
}

const (
	ToolchainAutomatic       = "automatic"
	ToolchainConfiguredImage = "configured-image"
	ToolchainImageOnly       = "image-only"
	BaselineGoTest           = "go-test"
	BaselinePytest           = "pytest"
	BaselineUnparsed         = "unparsed"
)

// Match reports a profile and the exact marker files found at the repository
// root. Nested-workspace discovery is deliberately left to a later protocol.
type Match struct {
	Profile Profile
	Markers []string
}

var profiles = []Profile{
	{ID: "go", Name: "Go", Markers: []string{"go.mod"}, RequiredBinaries: []string{"go"}, VersionSources: []string{"go.mod"}, ToolchainProvisioning: ToolchainAutomatic, DependencyManifests: []string{"go.mod", "go.sum"}, Lockfiles: []string{"go.sum"}, ProjectImageManifests: []string{"go.mod", "go.sum"}, RegistryProxyEcosystems: []string{"Go modules"}, VerifyCommand: "go build ./... && go test -run '^$' ./...", FullSuiteCommand: "go test ./...", TestCommand: "go test ./...", LintCommand: "golangci-lint run ./...", TestPatterns: []string{"*_test.go"}, BaselineFailureFormat: BaselineGoTest},
	{ID: "python", Name: "Python", Markers: []string{"pyproject.toml", "requirements.txt", "setup.py"}, RequiredBinaries: []string{"python3"}, VersionSources: []string{".python-version", "pyproject.toml"}, ToolchainProvisioning: ToolchainAutomatic, InstallCommand: "python3 -m venv --copies .venv && .venv/bin/pip install -r requirements.txt", CachePaths: []string{".venv"}, InstallRequires: "requirements.txt", DependencyManifests: []string{"pyproject.toml", "requirements.txt", "poetry.lock", "uv.lock"}, Lockfiles: []string{"poetry.lock", "uv.lock"}, ProjectImageManifests: []string{"requirements.txt"}, RegistryProxyEcosystems: []string{"PyPI"}, TestPatterns: []string{"test_*.py", "*_test.py"}, BaselineFailureFormat: BaselinePytest},
	{ID: "node", Name: "Node.js", Markers: []string{"package.json"}, RequiredBinaries: []string{"node", "npm"}, VersionSources: []string{".nvmrc", ".node-version", "package.json"}, ToolchainProvisioning: ToolchainConfiguredImage, InstallCommand: "npm ci", CachePaths: []string{"node_modules"}, InstallRequires: "package-lock.json", WorkspacesKey: "workspaces", VerifyCommand: "npm test", VerifyScript: "test", DependencyManifests: []string{"package.json", "package-lock.json", "npm-shrinkwrap.json", "yarn.lock", "pnpm-lock.yaml"}, Lockfiles: []string{"package-lock.json", "npm-shrinkwrap.json", "yarn.lock", "pnpm-lock.yaml"}, ProjectImageManifests: []string{"package.json", "package-lock.json"}, RegistryProxyEcosystems: []string{"npm"}, TestPatterns: []string{"*.test.js", "*.test.ts", "*.test.tsx", "*.spec.js", "*.spec.ts", "*.spec.tsx", "__tests__/"}, TestDirectories: []string{"__tests__", "test", "tests", "spec"}, BaselineFailureFormat: BaselineUnparsed},
	{ID: "rust", Name: "Rust", Markers: []string{"Cargo.toml"}, RequiredBinaries: []string{"cargo", "rustc"}, VersionSources: []string{"rust-toolchain", "rust-toolchain.toml"}, ToolchainProvisioning: ToolchainImageOnly, DependencyManifests: []string{"Cargo.toml", "Cargo.lock"}, Lockfiles: []string{"Cargo.lock"}, VerifyCommand: "cargo test --workspace", FullSuiteCommand: "cargo test --workspace", TestCommand: "cargo test --workspace", LintCommand: "cargo clippy --workspace --all-targets -- -D warnings", TestPatterns: []string{"*_test.rs"}, BaselineFailureFormat: BaselineUnparsed},
	{ID: "ruby", Name: "Ruby", Markers: []string{"Gemfile", "*.gemspec"}, RequiredBinaries: []string{"ruby", "bundle"}, VersionSources: []string{".ruby-version", "Gemfile"}, ToolchainProvisioning: ToolchainAutomatic, DependencyManifests: []string{"Gemfile", "Gemfile.lock"}, Lockfiles: []string{"Gemfile.lock"}, ProjectImageManifests: []string{"Gemfile", "Gemfile.lock"}, RegistryProxyEcosystems: []string{"RubyGems"}, TestPatterns: []string{"*_spec.rb", "*_test.rb"}, TestDirectories: []string{"test", "spec"}, BaselineFailureFormat: BaselineUnparsed},
	{ID: "php-composer", Name: "PHP / Composer", Markers: []string{"composer.json"}, RequiredBinaries: []string{"php", "composer"}, VersionSources: []string{".php-version", "composer.json"}, ToolchainProvisioning: ToolchainImageOnly, DependencyManifests: []string{"composer.json", "composer.lock"}, Lockfiles: []string{"composer.lock"}, TestPatterns: []string{"test_*.php", "*Test.php"}, BaselineFailureFormat: BaselineUnparsed},
	{ID: "java-maven", Name: "Java / Maven", Markers: []string{"pom.xml"}, RequiredBinaries: []string{"java", "mvn"}, VersionSources: []string{".java-version", ".sdkmanrc", "pom.xml"}, ToolchainProvisioning: ToolchainAutomatic, DependencyManifests: []string{"pom.xml"}, ProjectImageManifests: []string{"pom.xml"}, RegistryProxyEcosystems: []string{"Maven Central"}, VerifyCommand: "mvn test", FullSuiteCommand: "mvn test", TestCommand: "mvn test", TestPatterns: []string{"*Test.java"}, BaselineFailureFormat: BaselineUnparsed},
	{ID: "java-gradle", Name: "Java / Gradle", Markers: []string{"build.gradle", "build.gradle.kts"}, RequiredBinaries: []string{"java", "gradle"}, VersionSources: []string{"gradle/wrapper/gradle-wrapper.properties", "build.gradle", "build.gradle.kts", ".java-version"}, ToolchainProvisioning: ToolchainImageOnly, DependencyManifests: []string{"build.gradle", "build.gradle.kts", "gradle.lockfile"}, Lockfiles: []string{"gradle.lockfile"}, TestPatterns: []string{"*Test.java"}, BaselineFailureFormat: BaselineUnparsed},
	{ID: "dotnet", Name: ".NET", Markers: []string{"*.sln", "*.csproj", "*.fsproj"}, RequiredBinaries: []string{"dotnet"}, VersionSources: []string{"global.json", "*.csproj", "*.fsproj"}, ToolchainProvisioning: ToolchainImageOnly, DependencyManifests: []string{"*.csproj", "*.fsproj", "packages.lock.json"}, Lockfiles: []string{"packages.lock.json"}, TestPatterns: []string{"*Test.cs", "*Tests.cs"}, BaselineFailureFormat: BaselineUnparsed},
	{ID: "dart", Name: "Dart", Markers: []string{"pubspec.yaml"}, RequiredBinaries: []string{"dart"}, VersionSources: []string{".tool-versions", "pubspec.yaml"}, ToolchainProvisioning: ToolchainImageOnly, DependencyManifests: []string{"pubspec.yaml", "pubspec.lock"}, Lockfiles: []string{"pubspec.lock"}, TestPatterns: []string{"*_test.dart"}, BaselineFailureFormat: BaselineUnparsed},
}

// ByID returns a copy of the profile whose ID is id.
func ByID(id string) (Profile, bool) {
	for _, p := range profiles {
		if p.ID == id {
			return p.clone(), true
		}
	}
	return Profile{}, false
}

// MustByID is ByID for a compiled-in caller that names a profile this
// package defines: an unknown id is a programming error, caught by that
// caller's tests.
func MustByID(id string) Profile {
	p, ok := ByID(id)
	if !ok {
		panic("languageprofile: no profile " + id)
	}
	return p
}

// DefaultTestPatterns is every profile's TestPatterns, each once, in profile
// order: the test_patterns a repository gets when its .factory.yml sets none
// (policy.DefaultTestPatterns), which the tests_red_on_base gate, the
// plan-time feasibility check, the change-size count, the challenger's held
// files (reproduction.CheckPath) and the plan review notes read. It applies
// to every repository whatever its language. A pattern is a
// file glob, or a directory ending in "/".
func DefaultTestPatterns() []string {
	var out []string
	seen := map[string]bool{}
	for _, profile := range profiles {
		for _, pattern := range profile.TestPatterns {
			if !seen[pattern] {
				seen[pattern] = true
				out = append(out, pattern)
			}
		}
	}
	return out
}

// Lockfiles is every profile's Lockfiles, each once, in profile order: the
// dependency-lockfile basenames the factory recognises by name alone
// (evidence.KnownLockfileNames).
func Lockfiles() []string {
	var out []string
	seen := map[string]bool{}
	for _, profile := range profiles {
		for _, name := range profile.Lockfiles {
			if !seen[name] {
				seen[name] = true
				out = append(out, name)
			}
		}
	}
	return out
}

// Facts are the file names and patterns the profiles hold, globs included:
// every marker, version source, dependency manifest, project-image manifest
// and test pattern. They are what internal/claims looks for when it
// checks that no other package spells an ecosystem fact itself.
func Facts() []string {
	seen := map[string]bool{}
	var out []string
	add := func(values []string) {
		for _, v := range values {
			if v != "" && !seen[v] {
				seen[v] = true
				out = append(out, v)
			}
		}
	}
	for _, profile := range profiles {
		add(profile.Markers)
		add(profile.VersionSources)
		add(profile.DependencyManifests)
		add(profile.ProjectImageManifests)
	}
	for _, pattern := range DefaultTestPatterns() {
		if !seen[pattern] {
			seen[pattern] = true
			out = append(out, pattern)
		}
	}
	sort.Strings(out)
	return out
}

// Catalog returns a copy of the profiles in stable ID order.
func Catalog() []Profile {
	out := make([]Profile, 0, len(profiles))
	for _, profile := range profiles {
		out = append(out, profile.clone())
	}
	sort.Slice(out, func(i, j int) bool { return out[i].ID < out[j].ID })
	return out
}

// clone is p with every slice copied, so a caller cannot change the
// compiled-in profile.
func (p Profile) clone() Profile {
	for _, s := range []*[]string{&p.Markers, &p.RequiredBinaries, &p.VersionSources, &p.DependencyManifests, &p.Lockfiles,
		&p.ProjectImageManifests, &p.RegistryProxyEcosystems, &p.CachePaths, &p.TestPatterns, &p.TestDirectories} {
		*s = append([]string(nil), (*s)...)
	}
	return p
}

// Detect returns every compiled profile whose root marker is present. It
// rejects marker symlinks and non-regular files rather than following them.
// Multiple matches are returned so the caller can report ambiguity instead
// of selecting one by precedence.
func Detect(root string) ([]Match, error) {
	var matches []Match
	for _, profile := range profiles {
		var found []string
		for _, marker := range profile.Markers {
			if filepath.Base(marker) != marker || marker == "." || marker == ".." {
				return nil, fmt.Errorf("profile %s has an invalid root marker %q", profile.ID, marker)
			}
			if marker[0] == '*' {
				entries, err := os.ReadDir(root)
				if err != nil && !os.IsNotExist(err) {
					return nil, fmt.Errorf("read project root for profile %s: %w", profile.ID, err)
				}
				pattern := marker
				for _, entry := range entries {
					ok, err := filepath.Match(pattern, entry.Name())
					if err != nil {
						return nil, fmt.Errorf("profile %s has invalid marker pattern %q: %w", profile.ID, marker, err)
					}
					if ok && entry.Type().IsRegular() {
						found = append(found, entry.Name())
					}
				}
				continue
			}
			path := filepath.Join(root, marker)
			info, err := os.Lstat(path)
			if os.IsNotExist(err) {
				continue
			}
			if err != nil {
				return nil, fmt.Errorf("inspect project marker %s: %w", marker, err)
			}
			if !info.Mode().IsRegular() {
				return nil, fmt.Errorf("project marker %s is not a regular file", marker)
			}
			found = append(found, marker)
		}
		if len(found) > 0 {
			sort.Strings(found)
			matches = append(matches, Match{Profile: profile, Markers: found})
		}
	}
	sort.Slice(matches, func(i, j int) bool { return matches[i].Profile.ID < matches[j].Profile.ID })
	return matches, nil
}

// UsesWorkspaces reports whether the repository at root declares workspaces:
// the profile's WorkspacesKey in package.json is a non-empty array, or an
// object with a non-empty "packages" array.
// An unreadable or malformed manifest reports false.
func (p Profile) UsesWorkspaces(root string) bool {
	if p.WorkspacesKey == "" {
		return false
	}
	data, err := os.ReadFile(filepath.Join(root, "package.json"))
	if err != nil {
		return false
	}
	var manifest map[string]json.RawMessage
	if json.Unmarshal(data, &manifest) != nil {
		return false
	}
	var packages []json.RawMessage
	if json.Unmarshal(manifest[p.WorkspacesKey], &packages) == nil {
		return len(packages) > 0
	}
	var object struct {
		Packages []json.RawMessage `json:"packages"`
	}
	return json.Unmarshal(manifest[p.WorkspacesKey], &object) == nil && len(object.Packages) > 0
}

// SoleMatch returns the root markers of profile id found as regular files in
// root, and only when no other profile has a marker there: a repository that
// is also another ecosystem's (a gemspec beside a package.json) is not id's.
// Unlike Detect it never errors on a marker that is a symlink or not a regular
// file; it skips it, so one profile's odd marker cannot fail another's lookup.
func SoleMatch(root, id string) []string {
	var own []string
	for _, profile := range profiles {
		var found []string
		for _, marker := range profile.Markers {
			if marker[0] == '*' {
				entries, _ := os.ReadDir(root)
				for _, entry := range entries {
					if ok, _ := filepath.Match(marker, entry.Name()); ok && entry.Type().IsRegular() {
						found = append(found, entry.Name())
					}
				}
				continue
			}
			if info, err := os.Lstat(filepath.Join(root, marker)); err == nil && info.Mode().IsRegular() {
				found = append(found, marker)
			}
		}
		if len(found) == 0 {
			continue
		}
		if profile.ID != id {
			return nil
		}
		sort.Strings(found)
		own = found
	}
	return own
}
