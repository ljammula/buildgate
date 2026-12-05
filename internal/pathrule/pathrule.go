// Package pathrule matches repository-relative file paths against path
// patterns: the allowed_paths and Allowed-Files matchers, the test-file
// pattern matcher and the CI definition path list. It imports only the
// standard library.
package pathrule

import (
	"path"
	"strings"
)

// PathAllowed reports whether the repository-relative file matches one of
// patterns, anchored at the repository root: a pattern ending in "/" allows
// every path under that directory, and any other pattern is a path.Match glob
// against the whole path ("*.md" allows root-level markdown only, "docs/*.md"
// that directory's). "**" is not supported (projectconfig refuses it).
func PathAllowed(file string, patterns []string) bool {
	for _, p := range patterns {
		if strings.HasSuffix(p, "/") {
			if strings.HasPrefix(file, p) {
				return true
			}
			continue
		}
		if ok, err := path.Match(p, file); err == nil && ok {
			return true
		}
	}
	return false
}

// IsTestFile reports whether the repo-relative file counts as a test file
// under patterns: the single matcher behind the tests_red_on_base gate and the
// plan-time feasibility check. A pattern ending in "/" names a test
// directory and matches any file with that directory as a path segment
// sequence anywhere in its path ("__tests__/" matches "__tests__/a.js" and
// "src/x/__tests__/a.js", not "my__tests__/a.js"). Any other pattern is a
// path.Match glob matched against the full path and the basename; a
// malformed pattern never matches.
func IsTestFile(file string, patterns []string) bool {
	for _, p := range patterns {
		if strings.HasSuffix(p, "/") {
			if strings.HasPrefix(p, "/") {
				continue
			}
			if strings.Contains("/"+file, "/"+p) {
				return true
			}
			continue
		}
		if matched, err := path.Match(p, file); err == nil && matched {
			return true
		}
		if matched, err := path.Match(p, path.Base(file)); err == nil && matched {
			return true
		}
	}
	return false
}

// CoveredByAllowed reports whether changed file f satisfies one of a
// ticket's declared Allowed-Files patterns (it also answers whether a path a
// spec criterion names is covered by the union of several tickets' lists). Three forms, checked in order:
//
//   - exact path match (the original, and still the common, form — every
//     already-declared ticket keeps working unchanged);
//   - a directory prefix ending in "/", matching that directory and
//     everything under it recursively — for a whole directory of
//     tool-generated files (e.g. a Flutter `gen-l10n` output directory)
//     whose exact filenames a ticket author can't enumerate up front;
//   - a shell glob (path.Match semantics: "*" matches within one path
//     segment, "?" matches one character, no "/" crossing) — for a known
//     filename pattern within a single directory, e.g.
//     "app/l10n/app_localizations*.dart".
func CoveredByAllowed(f string, patterns []string) bool {
	for _, pattern := range patterns {
		if f == pattern {
			return true
		}
		if strings.HasSuffix(pattern, "/") {
			if strings.HasPrefix(f, pattern) {
				return true
			}
			continue
		}
		if ok, err := path.Match(pattern, f); err == nil && ok {
			return true
		}
	}
	return false
}

// ciDefinitionDirs and ciDefinitionFiles are the CI definition paths
// (safety-contract.md, "The CI definition paths are built-in protected
// paths"): the files that define the checks judging a pull request. A
// directory entry protects everything under it, a file entry that path
// alone, both at the repository root and in any letter case. No config
// exempts them.
var (
	ciDefinitionDirs = []string{
		".github/workflows", ".github/actions", ".gitlab", ".circleci",
		".buildkite", ".azure-pipelines", ".woodpecker",
	}
	ciDefinitionFiles = []string{
		".gitlab-ci.yml", ".travis.yml", "azure-pipelines.yml",
		"bitbucket-pipelines.yml", "jenkinsfile", ".drone.yml", ".woodpecker.yml",
	}
)

// IsCIDefinition reports whether c is a CI definition path.
func IsCIDefinition(c string) bool {
	l := strings.ToLower(strings.TrimPrefix(c, "./"))
	for _, f := range ciDefinitionFiles {
		if l == f {
			return true
		}
	}
	for _, d := range ciDefinitionDirs {
		if strings.HasPrefix(l, d+"/") {
			return true
		}
	}
	return false
}
