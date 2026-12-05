package prcheck

import (
	"bytes"
	"errors"
	"fmt"
	"path"
	"sort"
	"strconv"
	"strings"

	"buildgate/internal/languageprofile"
	"buildgate/internal/pathrule"
)

// Change is one path of `git diff --raw -z --no-renames`: Kind is the status
// letter (A, M, D, T; a rename is a delete plus an add).
type Change struct {
	Kind byte
	Path string
}

// Stat is one path of `git diff --numstat -z --no-renames`. A binary file has
// Binary set and no line counts.
type Stat struct {
	Added, Deleted int
	Binary         bool
	Path           string
}

// ParseRaw parses `git diff --raw -z --no-renames` output: records
// ":<mode> <mode> <sha> <sha> <status>" NUL path NUL.
func ParseRaw(raw []byte) ([]Change, error) {
	var out []Change
	toks := bytes.Split(bytes.TrimSuffix(raw, []byte{0}), []byte{0})
	if len(raw) == 0 {
		return nil, nil
	}
	for i := 0; i < len(toks); i += 2 {
		fields := strings.Fields(string(toks[i]))
		if len(fields) != 5 || !strings.HasPrefix(fields[0], ":") || i+1 >= len(toks) || len(toks[i+1]) == 0 {
			return nil, errors.New("malformed raw diff record")
		}
		out = append(out, Change{Kind: fields[4][0], Path: string(toks[i+1])})
	}
	return out, nil
}

// ParseNumstat parses `git diff --numstat -z --no-renames` output: records
// "<added>\t<deleted>\t<path>" NUL, with "-" counts for a binary file.
func ParseNumstat(raw []byte) ([]Stat, error) {
	var out []Stat
	if len(raw) == 0 {
		return nil, nil
	}
	for _, rec := range bytes.Split(bytes.TrimSuffix(raw, []byte{0}), []byte{0}) {
		parts := strings.SplitN(string(rec), "\t", 3)
		if len(parts) != 3 || parts[2] == "" {
			return nil, errors.New("malformed numstat record")
		}
		s := Stat{Path: parts[2]}
		a, errA := strconv.Atoi(parts[0])
		d, errD := strconv.Atoi(parts[1])
		if parts[0] == "-" && parts[1] == "-" {
			s.Binary = true
		} else if errA != nil || errD != nil {
			return nil, errors.New("malformed numstat counts")
		}
		s.Added, s.Deleted = a, d
		out = append(out, s)
	}
	return out, nil
}

// ProtectedChanged returns, sorted and without repeats, the changed paths (of
// any change kind) that are protected: a CI definition path, .factory.yml, a
// path whose first component is .factory or .buildgate in any letter case, or
// a path one of the owner's patterns allows.
func ProtectedChanged(changes []Change, owner []string) []string {
	seen := map[string]bool{}
	for _, c := range changes {
		if isProtected(c.Path, owner) {
			seen[c.Path] = true
		}
	}
	return sortedSet(seen)
}

func isProtected(p string, owner []string) bool {
	lower := strings.ToLower(p)
	first, _, _ := strings.Cut(lower, "/")
	switch {
	case pathrule.IsCIDefinition(p), lower == ".factory.yml":
		return true
	case first == ".factory" || first == ".buildgate":
		return true
	}
	for _, pat := range owner {
		if !strings.ContainsAny(pat, "*?[\\") && !strings.HasSuffix(pat, "/") {
			// A plain name protects that path and everything under it.
			if p == pat || strings.HasPrefix(p, pat+"/") {
				return true
			}
			continue
		}
		if pathrule.PathAllowed(p, []string{pat}) {
			return true
		}
	}
	return false
}

// ParseProtected reads the owner's protected-path patterns, one per line.
// A pattern with "**", one starting with "/" or "./", one with a glob
// character and a trailing "/", or one path.Match reports as malformed would
// match nothing and so protect nothing: it is an error. A glob matches within
// one directory level ("config/*" does not cover "config/sub/x"), and a plain
// name protects everything under it.
func ParseProtected(text string) ([]string, error) {
	var out []string
	for _, line := range strings.Split(text, "\n") {
		p := strings.TrimSpace(line)
		if p == "" {
			continue
		}
		if strings.Contains(p, "**") || strings.HasPrefix(p, "/") {
			return nil, fmt.Errorf("protected pattern %q: \"**\" and a leading \"/\" are not supported", p)
		}
		if strings.HasPrefix(p, "./") || (strings.HasSuffix(p, "/") && strings.ContainsAny(p, "*?[\\")) {
			return nil, fmt.Errorf("protected pattern %q would match nothing", p)
		}
		if _, err := path.Match(p, ""); err != nil {
			return nil, fmt.Errorf("protected pattern %q is malformed", p)
		}
		out = append(out, p)
	}
	return out, nil
}

func sortedSet(m map[string]bool) []string {
	out := make([]string, 0, len(m))
	for k := range m {
		out = append(out, k)
	}
	sort.Strings(out)
	return out
}

// dependencyPatterns is every profile's manifests and lockfiles, read from
// languageprofile.
func dependencyPatterns() []string {
	seen := map[string]bool{}
	for _, p := range languageprofile.Catalog() {
		for _, m := range p.DependencyManifests {
			seen[m] = true
		}
	}
	for _, l := range languageprofile.Lockfiles() {
		seen[l] = true
	}
	return sortedSet(seen)
}

// DependencyFiles returns the changed paths whose name is a dependency
// manifest or lockfile of some language profile.
func DependencyFiles(changes []Change) []string {
	pats := dependencyPatterns()
	seen := map[string]bool{}
	for _, c := range changes {
		base := path.Base(c.Path)
		for _, p := range pats {
			if ok, err := path.Match(p, base); err == nil && ok {
				seen[c.Path] = true
			}
		}
	}
	return sortedSet(seen)
}

// LostTestLines returns the test files (by the profiles' test patterns) that
// were deleted or that lost lines on balance (more deleted than added).
func LostTestLines(changes []Change, stats []Stat) []string {
	pats := languageprofile.DefaultTestPatterns()
	seen := map[string]bool{}
	for _, c := range changes {
		if c.Kind == 'D' && pathrule.IsTestFile(c.Path, pats) {
			seen[c.Path] = true
		}
	}
	for _, s := range stats {
		if !s.Binary && s.Deleted > s.Added && pathrule.IsTestFile(s.Path, pats) {
			seen[s.Path] = true
		}
	}
	return sortedSet(seen)
}
