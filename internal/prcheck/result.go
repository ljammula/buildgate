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
	"crypto/sha256"
	"encoding/hex"
	"encoding/json"
	"errors"
	"fmt"
	"io"
	"io/fs"
	"os"
	"path/filepath"
	"sort"
	"strings"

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

// add records one outcome for id, keeping the worst. The ID is stored as
// StableID gives it, so two IDs that differ only in a long number are one test.
func (t Tests) add(id string, o Outcome) {
	id = StableID(id)
	if old, ok := t[id]; !ok || o > old {
		t[id] = o
	}
}

// StableID replaces each run of six or more ASCII digits in a test ID with
// "#". Such a run is most often a value made fresh on every run (a temporary
// directory's suffix, a timestamp, a random seed), which would otherwise make
// the base's test absent from the head.
func StableID(id string) string {
	var b strings.Builder
	run := 0
	flush := func(end int) {
		if run >= 6 {
			b.WriteByte('#')
		} else {
			b.WriteString(id[end-run : end])
		}
		run = 0
	}
	for i := 0; i < len(id); i++ {
		if id[i] >= '0' && id[i] <= '9' {
			run++
			continue
		}
		flush(i)
		b.WriteByte(id[i])
	}
	flush(len(id))
	return b.String()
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

// ReportFile is one report file of a launch: its path under the launch's
// report directory and the sha256 of its bytes.
type ReportFile struct {
	Path   string
	SHA256 string
}

// Launch is one launch of a leg: its exit status, its seconds, the report
// files read and the tests they held.
type Launch struct {
	Exit    int
	Seconds float64
	Reports []ReportFile
	Tests   Tests
}

// Leg is one side's result: its meta and one Launch per recorded run (the
// head leg of a red result has two).
type Leg struct {
	Meta     Meta
	Launches []Launch
}

// Limits bound what one leg may make the verdict job read. A leg over any of
// them is unreadable, which fails closed (no_result on the head, no_base on
// the base).
type Limits struct {
	FilesPerLaunch int
	DirsPerLaunch  int
	TotalBytes     int64
	TestIDs        int
}

// DefaultLimits are the limits ReadLeg applies: 200 report files and 1,000 directories per launch,
// 64 MiB of reports per leg and 200,000 distinct test IDs per leg.
var DefaultLimits = Limits{FilesPerLaunch: 200, DirsPerLaunch: 1000, TotalBytes: 64 << 20, TestIDs: 200000}

const maxRuns = 2

// ReadLeg reads the leg directory dir that must hold the leg of the named
// side under DefaultLimits.
func ReadLeg(dir, side string) (*Leg, error) { return ReadLegLimits(dir, side, DefaultLimits) }

// ReadLegLimits reads the leg directory dir: meta.json, reports/ and, for a
// second launch, reports.2/. A leg whose meta.json is missing, not a regular
// file, not schema 1, of another side, without one or two runs (a base leg
// has exactly one), or over a limit is an error, which the caller treats as a
// missing leg. Symbolic links and other non-regular files are never followed.
func ReadLegLimits(dir, side string, lim Limits) (*Leg, error) {
	raw, err := readRegular(filepath.Join(dir, "meta.json"), 1<<20)
	if err != nil {
		return nil, err
	}
	var m Meta
	if err := json.Unmarshal(raw, &m); err != nil {
		return nil, errors.New("meta.json is not valid JSON")
	}
	maxN := maxRuns
	if side == "base" {
		maxN = 1
	}
	if m.Schema != 1 || m.Side != side || len(m.Runs) == 0 || len(m.Runs) > maxN {
		return nil, fmt.Errorf("meta.json is not a schema 1 %s leg with 1 to %d runs", side, maxN)
	}
	leg := &Leg{Meta: m}
	budget := lim.TotalBytes
	ids := map[string]bool{}
	for i, r := range m.Runs {
		name := "reports"
		if i > 0 {
			name = fmt.Sprintf("reports.%d", i+1)
		}
		files, tests, err := readReports(filepath.Join(dir, name), lim, &budget)
		if err != nil {
			return nil, fmt.Errorf("%s: %w", name, err)
		}
		for id := range tests {
			ids[id] = true
		}
		if len(ids) > lim.TestIDs {
			return nil, fmt.Errorf("the leg holds more than %d distinct test IDs", lim.TestIDs)
		}
		leg.Launches = append(leg.Launches, Launch{Exit: r.Exit, Seconds: r.Seconds, Reports: files, Tests: tests})
	}
	return leg, nil
}

// readRegular reads a regular file of at most limit bytes and nothing else.
func readRegular(path string, limit int64) ([]byte, error) {
	fi, err := os.Lstat(path)
	if err != nil {
		return nil, err
	}
	if !fi.Mode().IsRegular() || fi.Size() > limit {
		return nil, errors.New(filepath.Base(path) + " is not a regular file of a readable size")
	}
	f, err := os.Open(path)
	if err != nil {
		return nil, err
	}
	defer f.Close()
	return io.ReadAll(io.LimitReader(f, limit))
}

// listReports lists the regular files under dir. A missing dir holds none.
// Anything else the walk meets that is not a regular file or a directory (a
// symbolic link, a device, a socket), a directory it cannot read, more files
// than the limit, or more directories than the limit makes the launch
// unreadable.
func listReports(dir string, lim Limits) ([]string, error) {
	var names []string
	var problem error
	dirs := 0
	_ = filepath.WalkDir(dir, func(p string, d fs.DirEntry, err error) error {
		switch {
		case err != nil && p == dir && errors.Is(err, fs.ErrNotExist):
			return nil
		case err != nil:
			problem = errors.New("a directory under the reports cannot be read")
		case d.IsDir():
			if dirs++; dirs > lim.DirsPerLaunch {
				problem = fmt.Errorf("more than %d report directories", lim.DirsPerLaunch)
			}
		case !d.Type().IsRegular():
			problem = errors.New("a report entry is not a regular file or directory (a symbolic link, device or socket)")
		case len(names) >= lim.FilesPerLaunch:
			problem = fmt.Errorf("more than %d report files", lim.FilesPerLaunch)
		default:
			names = append(names, p)
		}
		if problem != nil {
			return fs.SkipAll
		}
		return nil
	})
	return names, problem
}

// readReports parses every regular file under dir (in path order) and merges
// their tests, drawing the bytes it reads from budget. A missing directory
// holds no tests; an entry listReports refuses, or more bytes than the
// budget, is an error.
func readReports(dir string, lim Limits, budget *int64) ([]ReportFile, Tests, error) {
	names, err := listReports(dir, lim)
	if err != nil {
		return nil, nil, err
	}
	sort.Strings(names)
	tests := Tests{}
	var files []ReportFile
	for _, p := range names {
		raw, err := readRegular(p, *budget)
		if err != nil {
			return nil, nil, fmt.Errorf("a report file is unreadable or over the %d byte limit of the leg", lim.TotalBytes)
		}
		*budget -= int64(len(raw))
		sum := sha256.Sum256(raw)
		rel, _ := filepath.Rel(dir, p)
		files = append(files, ReportFile{Path: filepath.ToSlash(rel), SHA256: hex.EncodeToString(sum[:])})
		for id, o := range ParseReport(raw) {
			tests.add(id, o)
		}
	}
	return files, tests, nil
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
