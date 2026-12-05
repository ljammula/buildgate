// Package prcheck decides the verdict of the pull request check: it reads the
// results of the two legs (the pull request's merge commit and its first
// parent) as data, applies the verdict rules to them and the changed paths,
// and renders the evidence record, the comment and the status description. It
// imports the standard library and three leaf packages only, so a CI job can
// build its binary with no module download; Decide reads no file and runs no
// process.
package prcheck

import (
	"bytes"
	"encoding/json"
	"errors"
	"fmt"
	"io"
	"os"
	"path/filepath"
	"sort"

	"buildgate/internal/junitxml"
)

// Outcome is what one test did. A higher value is worse: a test seen more
// than once takes its worst outcome (fail, error, skipped, pass).
type Outcome int

// The outcomes, mildest first.
const (
	Pass Outcome = iota
	Skipped
	Error
	Fail
)

// Failed reports whether the outcome counts as a failure (fail or error).
func (o Outcome) Failed() bool { return o == Error || o == Fail }

// Tests maps a test ID to its outcome in one launch of the verify command.
type Tests map[string]Outcome

// add records one outcome for id, keeping the worst.
func (t Tests) add(id string, o Outcome) {
	if old, ok := t[id]; !ok || o > old {
		t[id] = o
	}
}

// Run is one launch of the verify command, as meta.json records it.
type Run struct {
	Exit    int     `json:"exit"`
	Seconds float64 `json:"seconds"`
}

// Meta is a leg's meta.json, schema 1. Every field is a claim of the job that
// ran pull request code and is read as data.
type Meta struct {
	Schema    int    `json:"schema"`
	Side      string `json:"side"`
	MergeSHA  string `json:"merge_sha"`
	BaseSHA   string `json:"base_sha"`
	HeadSHA   string `json:"head_sha"`
	Verify    string `json:"verify"`
	Runs      []Run  `json:"runs"`
	RunnerOS  string `json:"runner_os"`
	Truncated bool   `json:"truncated"`
}

// Launch is one launch of a leg: its exit status and the tests its reports
// held.
type Launch struct {
	Exit  int
	Tests Tests
}

// Leg is one side's result: its meta and one Launch per recorded run (the
// head leg of a red result has two).
type Leg struct {
	Meta     Meta
	Launches []Launch
}

const (
	maxReportBytes = 64 << 20
	maxReportFiles = 1000
	maxRuns        = 2
)

// ReadLeg reads the leg directory dir that must hold the leg of the named
// side: meta.json, reports/ and, for a second launch, reports.2/. A leg whose
// meta.json is missing, not a regular file, not schema 1, of another side or
// without one or two runs is an error, which the caller treats as a missing
// leg. Symbolic links and other non-regular files are never followed.
func ReadLeg(dir, side string) (*Leg, error) {
	raw, err := readRegular(filepath.Join(dir, "meta.json"))
	if err != nil {
		return nil, err
	}
	var m Meta
	if err := json.Unmarshal(raw, &m); err != nil {
		return nil, fmt.Errorf("meta.json: %w", err)
	}
	if m.Schema != 1 || m.Side != side || len(m.Runs) == 0 || len(m.Runs) > maxRuns {
		return nil, fmt.Errorf("meta.json is not a schema 1 %s leg with one or two runs", side)
	}
	leg := &Leg{Meta: m}
	for i, r := range m.Runs {
		name := "reports"
		if i > 0 {
			name = fmt.Sprintf("reports.%d", i+1)
		}
		leg.Launches = append(leg.Launches, Launch{Exit: r.Exit, Tests: readReports(filepath.Join(dir, name))})
	}
	return leg, nil
}

// readRegular reads a regular file of bounded size and nothing else.
func readRegular(path string) ([]byte, error) {
	fi, err := os.Lstat(path)
	if err != nil {
		return nil, err
	}
	if !fi.Mode().IsRegular() || fi.Size() > maxReportBytes {
		return nil, errors.New(filepath.Base(path) + " is not a regular file of a readable size")
	}
	f, err := os.Open(path)
	if err != nil {
		return nil, err
	}
	defer f.Close()
	return io.ReadAll(io.LimitReader(f, maxReportBytes))
}

// readReports parses every regular file under dir (in path order, at most
// maxReportFiles) and merges their tests. A missing directory holds no tests.
func readReports(dir string) Tests {
	tests := Tests{}
	var files []string
	_ = filepath.WalkDir(dir, func(p string, d os.DirEntry, err error) error {
		if err == nil && d.Type().IsRegular() && len(files) < maxReportFiles {
			files = append(files, p)
		}
		return nil
	})
	sort.Strings(files)
	for _, p := range files {
		if raw, err := readRegular(p); err == nil {
			for id, o := range ParseReport(raw) {
				tests.add(id, o)
			}
		}
	}
	return tests
}

// ParseReport reads one report file by its first non-space byte: "<" is JUnit
// XML (test ID classname::name), "{" is go test -json (Package/Test), anything
// else holds no tests. A duplicate ID takes its worst outcome.
func ParseReport(raw []byte) Tests {
	trimmed := bytes.TrimSpace(raw)
	if len(trimmed) == 0 {
		return Tests{}
	}
	switch trimmed[0] {
	case '<':
		return parseJUnit(raw)
	case '{':
		return parseGoJSON(raw)
	}
	return Tests{}
}

func parseJUnit(raw []byte) Tests {
	tests := Tests{}
	cases, ok := junitxml.Read(raw)
	if !ok {
		return tests
	}
	for _, c := range cases {
		o := Pass
		switch {
		case c.Failure != nil:
			o = Fail
		case c.Error != nil:
			o = Error
		case c.Skipped != nil:
			o = Skipped
		}
		tests.add(c.ClassName+"::"+c.Name, o)
	}
	return tests
}

func parseGoJSON(raw []byte) Tests {
	tests := Tests{}
	for _, line := range bytes.Split(raw, []byte("\n")) {
		var ev struct {
			Action  string `json:"Action"`
			Package string `json:"Package"`
			Test    string `json:"Test"`
		}
		if json.Unmarshal(line, &ev) != nil || ev.Test == "" {
			continue
		}
		id := ev.Package + "/" + ev.Test
		switch ev.Action {
		case "pass":
			tests.add(id, Pass)
		case "fail":
			tests.add(id, Fail)
		case "skip":
			tests.add(id, Skipped)
		}
	}
	return tests
}
