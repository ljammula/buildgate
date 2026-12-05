package prcheck

import (
	"crypto/sha256"
	"encoding/hex"
	"encoding/json"
	"os"
	"path/filepath"
	"reflect"
	"strconv"
	"strings"
	"testing"
	"time"
	"unicode/utf8"
)

// leg builds a leg of one launch per Tests, with the given exit statuses.
func leg(side string, exits []int, launches ...Tests) *Leg {
	l := &Leg{Meta: Meta{Schema: 1, Side: side, HeadSHA: "h1", BaseSHA: "b1", MergeSHA: "m1", Verify: "make test", RunnerOS: "Linux"}}
	for i, ex := range exits {
		la := Launch{Exit: ex, Tests: Tests{}}
		if i < len(launches) {
			la.Tests = launches[i]
		}
		l.Launches = append(l.Launches, la)
		l.Meta.Runs = append(l.Meta.Runs, Run{Exit: ex})
	}
	return l
}

func tests(kv ...any) Tests {
	t := Tests{}
	for i := 0; i < len(kv); i += 2 {
		t[kv[i].(string)] = kv[i+1].(Outcome)
	}
	return t
}

var (
	green  = tests("a", Pass, "b", Pass, "c", Skipped)
	headOK = leg("head", []int{0}, green)
	baseOK = leg("base", []int{0}, green)
)

func firedNames(e Evidence) []string {
	var out []string
	for _, r := range e.Rules {
		if r.Fired {
			out = append(out, r.Name)
		}
	}
	return out
}

func noteKinds(e Evidence) []string {
	var out []string
	for _, n := range e.Notes {
		out = append(out, n.Kind)
	}
	return out
}

func input(base, head *Leg) Input {
	return Input{HeadSHA: "h1", PR: 7, OpenPRs: 1, RunURL: "https://example.test/run/1", Base: base, Head: head}
}

type decideCase struct {
	name       string
	in         Input
	conclusion string
	fired      []string
	newRed     []string
	gone       []string
	notes      []string
}

func decideCases() []decideCase {
	raw := func(kind byte, p string) []Change { return []Change{{Kind: kind, Path: p}} }
	with := func(in Input, f func(*Input)) Input { f(&in); return in }
	return []decideCase{
		{name: "rule 8 pass", in: input(baseOK, headOK), conclusion: "success", fired: []string{"pass"}, notes: nil},
		{name: "rule 0 stale", in: with(input(baseOK, headOK), func(i *Input) { i.HeadSHA = "other" }), conclusion: "none", fired: []string{"stale"}},
		{name: "rule 0 stale beats a failure", in: with(input(baseOK, headOK), func(i *Input) { i.HeadSHA = "other"; i.Changes = raw('M', ".factory.yml") }), conclusion: "none", fired: []string{"stale", "protected_path"}, notes: []string{"size"}},
		{name: "rule 1 shared head", in: with(input(baseOK, headOK), func(i *Input) { i.OpenPRs = 2 }), conclusion: "error", fired: []string{"shared_head"}},
		{name: "rule 2 protected path", in: with(input(baseOK, headOK), func(i *Input) { i.Changes = raw('M', ".github/workflows/ci.yml") }), conclusion: "failure", fired: []string{"protected_path"}, notes: []string{"size"}},
		{name: "rule 3 no result", in: input(baseOK, nil), conclusion: "failure", fired: []string{"no_result"}},
		{name: "rule 4 no base", in: input(nil, headOK), conclusion: "error", fired: []string{"no_base"}},
		{name: "rule 4 both missing", in: input(nil, nil), conclusion: "error", fired: []string{"no_base"}},
		{name: "rule 1 and 2 give failure", in: with(input(baseOK, headOK), func(i *Input) { i.OpenPRs = 3; i.Changes = raw('A', ".buildgate/x") }), conclusion: "failure", fired: []string{"shared_head", "protected_path"}, notes: []string{"size"}},
		{name: "rule 5 new red", in: input(baseOK, leg("head", []int{1, 1}, tests("a", Fail, "b", Pass, "c", Skipped), tests("a", Error, "b", Pass))),
			conclusion: "failure", fired: []string{"new_red"}, newRed: []string{"a"}},
		{name: "rule 5 a new failing test counts", in: input(baseOK, leg("head", []int{1}, tests("a", Pass, "b", Pass, "c", Skipped, "n", Fail))),
			conclusion: "failure", fired: []string{"new_red"}, newRed: []string{"n"}},
		{name: "rule 6 test gone", in: input(baseOK, leg("head", []int{0}, tests("a", Pass, "c", Skipped))),
			conclusion: "failure", fired: []string{"test_gone"}, gone: []string{"b"}},
		{name: "rule 6 skipped on head", in: input(baseOK, leg("head", []int{0}, tests("a", Skipped, "b", Pass, "c", Skipped))),
			conclusion: "failure", fired: []string{"test_gone"}, gone: []string{"a"}},
		{name: "rule 6 head parsed nothing loses every test", in: input(baseOK, leg("head", []int{0})),
			conclusion: "failure", fired: []string{"test_gone"}, gone: []string{"a", "b"}},
		{name: "rule 7 build error", in: input(baseOK, leg("head", []int{2, 2}, green)),
			conclusion: "failure", fired: []string{"new_red_exit"}},
		{name: "rule 7 in exit mode", in: input(leg("base", []int{0}), leg("head", []int{1, 1})),
			conclusion: "failure", fired: []string{"new_red_exit"}, notes: []string{"exit_mode"}},
		{name: "rule 7 not when rule 6 found tests", in: input(baseOK, leg("head", []int{1, 1}, tests("a", Pass, "c", Skipped))),
			conclusion: "failure", fired: []string{"test_gone"}, gone: []string{"b"}},
		{name: "exit mode sees no new failure", in: input(leg("base", []int{0}), leg("head", []int{0}, tests("n", Fail))),
			conclusion: "success", fired: []string{"pass"}, notes: []string{"exit_mode", "exit_report_disagree"}},
		{name: "note base red", in: input(leg("base", []int{1}, tests("a", Fail, "b", Pass)), leg("head", []int{1, 1}, tests("a", Fail, "b", Pass), tests("a", Fail, "b", Pass))),
			conclusion: "success", fired: []string{"pass"}, notes: []string{"base_red"}},
		{name: "note base red in exit mode", in: input(leg("base", []int{1}), leg("head", []int{1, 1})),
			conclusion: "success", fired: []string{"pass"}, notes: []string{"exit_mode", "base_red_exit"}},
		{name: "note flaky", in: input(baseOK, leg("head", []int{1, 0}, tests("a", Fail, "b", Pass, "c", Skipped), green)),
			conclusion: "success", fired: []string{"pass"}, notes: []string{"flaky"}},
		{name: "note exit and report disagree", in: input(leg("base", []int{0}, tests("a", Pass, "r", Fail)), leg("head", []int{0}, tests("a", Pass, "r", Fail))),
			conclusion: "success", fired: []string{"pass"}, notes: []string{"base_red", "exit_report_disagree"}},
		{name: "note truncated", in: input(baseOK, func() *Leg { l := leg("head", []int{0}, green); l.Meta.Truncated = true; return l }()),
			conclusion: "success", fired: []string{"pass"}, notes: []string{"truncated"}},
		{name: "notes size dependency and test lines", in: with(input(baseOK, headOK), func(i *Input) {
			i.Changes = []Change{{'M', "go.mod"}, {'M', "pkg/a_test.go"}, {'M', "pkg/a.go"}}
			i.Stats = []Stat{{Added: 3, Deleted: 1, Path: "go.mod"}, {Added: 1, Deleted: 9, Path: "pkg/a_test.go"}, {Added: 10, Deleted: 0, Path: "pkg/a.go"}}
		}), conclusion: "success", fired: []string{"pass"}, notes: []string{"size", "dependency_files", "test_lines_lost"}},
	}
}

func TestDecideTurnsRedOnlyOnTheListedRules(t *testing.T) {
	for _, c := range decideCases() {
		t.Run(c.name, func(t *testing.T) {
			e := Decide(c.in)
			if e.Conclusion != c.conclusion {
				t.Errorf("conclusion = %q, want %q", e.Conclusion, c.conclusion)
			}
			if got := firedNames(e); !reflect.DeepEqual(got, c.fired) {
				t.Errorf("fired = %v, want %v", got, c.fired)
			}
			if len(e.Rules) != 9 {
				t.Errorf("%d rules reported, want all 9", len(e.Rules))
			}
			if !reflect.DeepEqual(e.NewRed, c.newRed) && (len(e.NewRed) != 0 || len(c.newRed) != 0) {
				t.Errorf("new red = %v, want %v", e.NewRed, c.newRed)
			}
			if !reflect.DeepEqual(e.TestGone, c.gone) && (len(e.TestGone) != 0 || len(c.gone) != 0) {
				t.Errorf("test gone = %v, want %v", e.TestGone, c.gone)
			}
			if got := noteKinds(e); !reflect.DeepEqual(got, c.notes) && (len(got) != 0 || len(c.notes) != 0) {
				t.Errorf("notes = %v, want %v", got, c.notes)
			}
		})
	}
}

func TestDecideNeedsTwoRedHeadLaunches(t *testing.T) {
	failA := tests("a", Fail, "b", Pass, "c", Skipped)
	cases := []struct {
		name  string
		head  *Leg
		want  string
		fired []string
	}{
		{"failed in both launches", leg("head", []int{1, 1}, failA, failA), "failure", []string{"new_red"}},
		{"failed once, passed once", leg("head", []int{1, 0}, failA, green), "success", []string{"pass"}},
		{"failed where run, second launch did not run it", leg("head", []int{1, 0}, failA, tests("b", Pass, "c", Skipped)), "failure", []string{"new_red"}},
		{"second launch unparseable", leg("head", []int{1, 1}, failA, Tests{}), "failure", []string{"new_red"}},
		{"error in one, failure in the other counts as red", leg("head", []int{1, 1}, tests("a", Error, "b", Pass, "c", Skipped), failA), "failure", []string{"new_red"}},
		{"exit non-zero once only", leg("head", []int{1, 0}, green, green), "success", []string{"pass"}},
		{"exit non-zero twice", leg("head", []int{1, 1}, green, green), "failure", []string{"new_red_exit"}},
	}
	for _, c := range cases {
		e := Decide(input(baseOK, c.head))
		if e.Conclusion != c.want || !reflect.DeepEqual(firedNames(e), c.fired) {
			t.Errorf("%s: conclusion %q fired %v, want %q %v", c.name, e.Conclusion, firedNames(e), c.want, c.fired)
		}
	}
}

func TestDecideUsesPerTestModeWheneverTheBaseParsedTests(t *testing.T) {
	onlySkipped := leg("base", []int{0}, tests("s", Skipped))
	cases := []struct {
		name       string
		base, head *Leg
		mode       string
		want       string
		fired      []string
	}{
		{"red base with tests, same head", leg("base", []int{1}, tests("a", Fail, "b", Pass)), leg("head", []int{1, 1}, tests("a", Fail, "b", Pass), tests("a", Fail, "b", Pass)), "per_test", "success", []string{"pass"}},
		{"base with only a skipped test is per-test", onlySkipped, leg("head", []int{0}, tests("s", Skipped)), "per_test", "success", []string{"pass"}},
		{"head parsed nothing while base parsed tests", baseOK, leg("head", []int{0}), "per_test", "failure", []string{"test_gone"}},
		{"base without tests falls to exit mode", leg("base", []int{0}), leg("head", []int{0}, tests("n", Fail)), "exit", "success", []string{"pass"}},
		{"exit mode, head exits non-zero twice", leg("base", []int{0}), leg("head", []int{3, 3}), "exit", "failure", []string{"new_red_exit"}},
		{"red base exit is not a new red exit", leg("base", []int{1}, tests("a", Pass)), leg("head", []int{1, 1}, tests("a", Pass), tests("a", Pass)), "per_test", "success", []string{"pass"}},
	}
	for _, c := range cases {
		e := Decide(input(c.base, c.head))
		if e.Mode != c.mode || e.Conclusion != c.want || !reflect.DeepEqual(firedNames(e), c.fired) {
			t.Errorf("%s: mode %q conclusion %q fired %v, want %q %q %v", c.name, e.Mode, e.Conclusion, firedNames(e), c.mode, c.want, c.fired)
		}
	}
}

func TestDecideErrorsAndNeverPasses(t *testing.T) {
	missingBase := Decide(input(nil, headOK))
	shared := input(baseOK, headOK)
	shared.OpenPRs = 2
	for name, e := range map[string]Evidence{"missing base": missingBase, "shared head": Decide(shared)} {
		if e.Conclusion != "error" {
			t.Errorf("%s: conclusion %q, want error", name, e.Conclusion)
		}
		for _, r := range e.Rules {
			if r.Name == "pass" && r.Fired {
				t.Errorf("%s: the pass rule fired", name)
			}
		}
	}
	// Two PRs sharing a head and a leg that is not the head's are still errors, never success.
	both := input(nil, headOK)
	both.OpenPRs = 2
	if e := Decide(both); e.Conclusion != "error" || !reflect.DeepEqual(firedNames(e), []string{"shared_head", "no_base"}) {
		t.Errorf("both: %q %v", e.Conclusion, firedNames(e))
	}
}

func TestProtectedPathsCoverEveryChangeKind(t *testing.T) {
	z := func(rows ...string) []byte { return []byte(strings.Join(rows, "\x00") + "\x00") }
	raw := z(
		":100644 100644 aaaa bbbb M", ".github/workflows/ci.yml",
		":000000 100644 0000 bbbb A", ".GitHub/Workflows/x.yml",
		":100644 000000 aaaa 0000 D", ".Buildgate/cfg",
		":100644 120000 aaaa bbbb T", ".factory/a/b",
		":000000 100644 0000 bbbb A", "Jenkinsfile",
		":000000 100644 0000 bbbb A", ".factory.yml",
		":100644 100644 aaaa bbbb M", "docs/owner.md",
		":100644 100644 aaaa bbbb M", "extra/file.txt",
		":100644 100644 aaaa bbbb M", "src/main.go",
		":100644 100644 aaaa bbbb M", "sub/.factory/x",
		":100644 100644 aaaa bbbb M", ".github/CODEOWNERS",
	)
	changes, err := ParseRaw(raw)
	if err != nil || len(changes) != 11 {
		t.Fatalf("ParseRaw = %d changes, %v", len(changes), err)
	}
	wantKinds := "MADTAAMMMMM"
	for i, c := range changes {
		if c.Kind != wantKinds[i] {
			t.Errorf("change %d kind %c, want %c", i, c.Kind, wantKinds[i])
		}
	}
	got := ProtectedChanged(changes, []string{"docs/", "extra/*.txt"})
	want := []string{".Buildgate/cfg", ".GitHub/Workflows/x.yml", ".factory.yml", ".factory/a/b", ".github/workflows/ci.yml", "Jenkinsfile", "docs/owner.md", "extra/file.txt"}
	if !reflect.DeepEqual(got, want) {
		t.Errorf("protected = %q, want %q", got, want)
	}
	if got := ProtectedChanged(changes, nil); len(got) != 6 {
		t.Errorf("without owner patterns: %q, want the 6 built-in ones", got)
	}
	// A rename arrives as a delete plus an add: both ends are judged.
	renamed, _ := ParseRaw(z(":100644 000000 aaaa 0000 D", "src/old.go", ":000000 100644 0000 bbbb A", ".github/actions/new.yml"))
	if got := ProtectedChanged(renamed, nil); !reflect.DeepEqual(got, []string{".github/actions/new.yml"}) {
		t.Errorf("rename: %q", got)
	}
	if _, err := ParseRaw([]byte("garbage\x00")); err == nil {
		t.Error("garbage parsed as a raw diff")
	}
}

func TestParseNumstat(t *testing.T) {
	got, err := ParseNumstat([]byte("3\t1\ta.go\x00-\t-\timg.png\x0012\t0\tdir/b c.go\x00"))
	want := []Stat{{Added: 3, Deleted: 1, Path: "a.go"}, {Binary: true, Path: "img.png"}, {Added: 12, Path: "dir/b c.go"}}
	if err != nil || !reflect.DeepEqual(got, want) {
		t.Errorf("ParseNumstat = %v, %v", got, err)
	}
	if _, err := ParseNumstat([]byte("x\ty\tz\x00")); err == nil {
		t.Error("non-numeric counts accepted")
	}
}

func TestNotesNeverChangeTheConclusion(t *testing.T) {
	plain := Decide(input(baseOK, headOK))
	in := input(
		leg("base", []int{0}, tests("a", Pass, "b", Pass, "c", Skipped, "red", Fail)),
		leg("head", []int{1, 0}, tests("a", Pass, "b", Pass, "c", Skipped, "red", Fail, "fl", Fail), tests("a", Pass, "b", Pass, "c", Skipped, "red", Fail, "fl", Pass)))
	in.Base.Meta.Truncated = true
	in.Changes = []Change{{'M', "go.mod"}, {'D', "x_test.go"}}
	in.Stats = []Stat{{Added: 1, Deleted: 1, Path: "go.mod"}, {Deleted: 40, Path: "x_test.go"}}
	e := Decide(in)
	if plain.Conclusion != "success" || e.Conclusion != "success" {
		t.Fatalf("conclusions %q and %q, want success", plain.Conclusion, e.Conclusion)
	}
	want := []string{"size", "dependency_files", "test_lines_lost", "base_red", "flaky", "exit_report_disagree", "truncated"}
	if got := noteKinds(e); !reflect.DeepEqual(got, want) {
		t.Errorf("notes = %v, want %v", got, want)
	}
}

func TestEveryConclusionCarriesItsRecord(t *testing.T) {
	seen := map[string]bool{}
	for _, c := range decideCases() {
		e := Decide(c.in)
		seen[e.Conclusion] = true
		b, err := e.JSON()
		if err != nil {
			t.Fatal(err)
		}
		var rec struct {
			Schema     int    `json:"schema"`
			Conclusion string `json:"conclusion"`
			Rules      []struct {
				Name  string `json:"name"`
				Fired bool   `json:"fired"`
			} `json:"rules"`
		}
		if err := json.Unmarshal(b, &rec); err != nil {
			t.Fatalf("%s: %v", c.name, err)
		}
		if rec.Schema != 1 || rec.Conclusion != c.conclusion || len(rec.Rules) != 9 {
			t.Errorf("%s: record schema %d conclusion %q with %d rules", c.name, rec.Schema, rec.Conclusion, len(rec.Rules))
		}
		if d := e.Description(); d == "" || utf8.RuneCountInString(d) > 140 {
			t.Errorf("%s: description %q", c.name, d)
		}
		if !strings.Contains(e.Comment(strings.Repeat("0", 64), ""), "sha256 `"+strings.Repeat("0", 64)+"`") {
			t.Errorf("%s: the comment names no record hash", c.name)
		}
	}
	for _, k := range []string{"success", "failure", "error", "none"} {
		if !seen[k] {
			t.Errorf("no case ends in %q", k)
		}
	}
}

func TestDescriptionStatesTheOutcome(t *testing.T) {
	red := Decide(input(baseOK, leg("head", []int{1, 1}, tests("a", Fail, "b", Pass, "c", Skipped), tests("a", Fail))))
	if got, want := red.Description(), "buildgate check: FAIL (new red: 1 test)"; got != want {
		t.Errorf("description %q, want %q", got, want)
	}
	if got, want := Decide(input(baseOK, headOK)).Description(), "buildgate check: PASS"; got != want {
		t.Errorf("description %q, want %q", got, want)
	}
	long := Decide(input(baseOK, headOK))
	long.Conclusion, long.Headline = "failure", strings.Repeat("é", 400)
	if d := long.Description(); utf8.RuneCountInString(d) != 140 || !strings.HasSuffix(d, "…") {
		t.Errorf("long description has %d runes: %q", utf8.RuneCountInString(d), d)
	}
}

func worstCase() Evidence {
	long := strings.Repeat("x", 300)
	base, head1, head2 := Tests{"base_red": Fail}, Tests{"base_red": Fail, "fl": Fail}, Tests{"base_red": Fail, "fl": Pass}
	for i := 0; i < 2500; i++ {
		base["gone"+strconv.Itoa(i)] = Pass
		head1["new"+strconv.Itoa(i)+long] = Fail
		head2["new"+strconv.Itoa(i)+long] = Fail
	}
	in := input(leg("base", []int{0}, base), leg("head", []int{1, 1}, head1, head2))
	in.Base.Meta.Truncated = true
	in.RunURL = "https://example.test/run/1"
	for i := 0; i < 30; i++ {
		in.Changes = append(in.Changes, Change{'M', ".github/workflows/w" + strconv.Itoa(i) + ".yml"})
	}
	in.Changes = append(in.Changes, Change{'M', "go.mod"}, Change{'D', "x_test.go"})
	in.Stats = []Stat{{Deleted: 4, Path: "x_test.go"}}
	return Decide(in)
}

func TestCommentIsAtMostFortyLines(t *testing.T) {
	e := worstCase()
	if e.Conclusion != "failure" || e.NewRedTotal != 2500 || e.TestGoneTotal != 2500 || len(e.NewRed) != 2000 || len(e.TestGone) != 2000 {
		t.Fatalf("worst case is not the worst case: %s, %d new red (%d kept), %d gone (%d kept)", e.Conclusion, e.NewRedTotal, len(e.NewRed), e.TestGoneTotal, len(e.TestGone))
	}
	if got := len(noteKinds(e)); got != 7 {
		t.Fatalf("worst case has %d notes, want 7: %v", got, noteKinds(e))
	}
	c := e.Comment(strings.Repeat("a", 64), "no (not available for this repository)")
	lines := strings.Split(strings.TrimSuffix(c, "\n"), "\n")
	if len(lines) > 40 {
		t.Errorf("comment has %d lines:\n%s", len(lines), c)
	}
	for _, want := range []string{"- and 2495 more", "30 changed: `.github/workflows/w0.yml`", "and 25 more"} {
		if !strings.Contains(c, want) {
			t.Errorf("comment lacks %q:\n%s", want, c)
		}
	}
	// A short budget cuts the notes, never the rest.
	notes := e.notesLines(5)
	if len(notes) != 5 || notes[len(notes)-1] != "- and 5 more notes in evidence.json" {
		t.Errorf("notes in 5 lines: %q", notes)
	}
	if e.notesLines(2) != nil {
		t.Error("notes block shown with no room")
	}
	for _, l := range lines {
		if strings.Count(l, "`")%2 != 0 {
			t.Errorf("unbalanced code span: %s", l)
		}
	}
}

func TestCommentStatesTheLimits(t *testing.T) {
	const want = "Limits: pull request code produced both legs' results and could have forged them. A status of this name can be posted by any workflow here whose token writes statuses. This is not evidence for an unattended merge."
	for _, c := range decideCases() {
		lines := strings.Split(strings.TrimSuffix(Decide(c.in).Comment("ab", ""), "\n"), "\n")
		if lines[len(lines)-1] != want {
			t.Errorf("%s: last line %q", c.name, lines[len(lines)-1])
		}
		if lines[0] != "<!-- buildgate-check -->" || !strings.HasPrefix(lines[1], "### buildgate check: ") {
			t.Errorf("%s: header %q", c.name, lines[:2])
		}
	}
}

func TestCommentQuotesLegStringsAsData(t *testing.T) {
	hostile := "pkg/Test`Foo\nbar\u202e\u200b|x\x00@octocat </details>"
	head := leg("head", []int{1, 1}, tests("a", Pass, "b", Pass, "c", Skipped, hostile, Fail, strings.Repeat("a", 300), Fail), tests(hostile, Fail, strings.Repeat("a", 300), Fail))
	head.Meta.Verify = "echo `id`\n| rm -rf /\u2028# heading"
	e := Decide(input(baseOK, head))
	c := e.Comment(strings.Repeat("c", 64), "")
	for _, want := range []string{
		"- `pkg/TestFoo bar|x@octocat </details>`",
		"- `" + strings.Repeat("a", 119) + "…`",
		"| Verify | `echo id \\| rm -rf / # heading` (as the head leg reported it) |",
	} {
		if !strings.Contains(c, want) {
			t.Errorf("comment lacks %q:\n%s", want, c)
		}
	}
	for _, bad := range []string{"\u202e", "\u200b", "\x00", "\u2028"} {
		if strings.Contains(c, bad) {
			t.Errorf("comment keeps %q", bad)
		}
	}
	if n := len(strings.Split(strings.TrimSuffix(c, "\n"), "\n")); n > 40 {
		t.Errorf("%d lines", n)
	}
	if strings.Count(c, "# heading") != 1 || strings.Contains(c, "\n# heading") {
		t.Errorf("a leg string started a line:\n%s", c)
	}
	b, _ := e.JSON()
	if strings.Contains(string(b), "\\u202e") || strings.Contains(string(b), "`") {
		t.Errorf("record keeps a leg's control character or backtick:\n%s", b)
	}
}

func TestParseReportReadsRecordedRuns(t *testing.T) {
	cases := []struct {
		file string
		want Tests
	}{
		{"pytest/report.xml", tests("test_m::test_ok", Pass, "test_m::test_bad", Fail, "test_m::test_err", Fail, "test_m::test_skipped", Skipped)},
		{"go-test-json/report.json", tests("example.com/fx/TestOK", Pass, "example.com/fx/TestBad", Fail, "example.com/fx/TestSkip", Skipped, "example.com/fx/TestSub", Pass, "example.com/fx/TestSub/inner", Pass)},
		{"vitest/report.xml", tests("a.test.js::add > ok", Pass, "a.test.js::add > bad", Fail, "a.test.js::add > skipped", Skipped)},
		{"surefire/report.xml", tests("com.example.BusyTest::spins", Error)},
	}
	for _, c := range cases {
		raw, err := os.ReadFile(filepath.Join("testdata", c.file))
		if err != nil {
			t.Fatal(err)
		}
		if got := ParseReport(raw); !reflect.DeepEqual(got, c.want) {
			t.Errorf("%s: %v, want %v", c.file, got, c.want)
		}
	}
}

func TestParseReportEdgeCases(t *testing.T) {
	dup := `{"Action":"pass","Package":"p","Test":"T"}` + "\n" + `{"Action":"fail","Package":"p","Test":"T"}` + "\n" + `{"Action":"fail","Package":"p"}` + "\nnot json\n"
	if got := ParseReport([]byte("  \n" + dup)); !reflect.DeepEqual(got, tests("p/T", Fail)) {
		t.Errorf("go json: %v", got)
	}
	xml := `<testsuite><testcase classname="c" name="n"/><testcase classname="c" name="n"><skipped/></testcase><testcase classname="c" name="n"><error/></testcase></testsuite>`
	if got := ParseReport([]byte(xml)); !reflect.DeepEqual(got, tests("c::n", Error)) {
		t.Errorf("junit duplicate: %v", got)
	}
	for _, s := range []string{"", "plain text", "<broken", "[1]"} {
		if got := ParseReport([]byte(s)); len(got) != 0 {
			t.Errorf("%q parsed %v", s, got)
		}
	}
}

func writeLeg(t *testing.T, dir, meta string, reports map[string]string) {
	t.Helper()
	if err := os.MkdirAll(dir, 0o755); err != nil {
		t.Fatal(err)
	}
	if meta != "" {
		if err := os.WriteFile(filepath.Join(dir, "meta.json"), []byte(meta), 0o644); err != nil {
			t.Fatal(err)
		}
	}
	for name, body := range reports {
		p := filepath.Join(dir, name)
		if err := os.MkdirAll(filepath.Dir(p), 0o755); err != nil {
			t.Fatal(err)
		}
		if err := os.WriteFile(p, []byte(body), 0o644); err != nil {
			t.Fatal(err)
		}
	}
}

func TestReadLegReadsMetaAndBothLaunches(t *testing.T) {
	dir := t.TempDir()
	meta := `{"schema":1,"side":"head","merge_sha":"m","base_sha":"b","head_sha":"h","verify":"v","runs":[{"exit":1,"seconds":2.5},{"exit":1,"seconds":2}],"runner_os":"Linux","truncated":false}`
	writeLeg(t, dir, meta, map[string]string{
		"reports/go.json":   `{"Action":"fail","Package":"p","Test":"A"}`,
		"reports.2/go.json": `{"Action":"pass","Package":"p","Test":"A"}`,
	})
	l, err := ReadLeg(dir, "head")
	if err != nil {
		t.Fatal(err)
	}
	sum := sha256.Sum256([]byte(`{"Action":"fail","Package":"p","Test":"A"}`))
	if got := l.Launches[0].Reports; len(got) != 1 || got[0].Path != "go.json" || got[0].SHA256 != hex.EncodeToString(sum[:]) || l.Launches[1].Seconds != 2 {
		t.Errorf("reports = %+v", got)
	}
	if len(l.Launches) != 2 || l.Launches[0].Exit != 1 || l.Launches[0].Tests["p/A"] != Fail || l.Launches[1].Tests["p/A"] != Pass || l.Meta.HeadSHA != "h" {
		t.Errorf("leg = %+v", l)
	}
	for name, c := range map[string]struct{ meta, side string }{
		"wrong side":   {meta, "base"},
		"schema 2":     {strings.Replace(meta, `"schema":1`, `"schema":2`, 1), "head"},
		"no runs":      {`{"schema":1,"side":"head","runs":[]}`, "head"},
		"three runs":   {`{"schema":1,"side":"head","runs":[{},{},{}]}`, "head"},
		"not json":     {`nope`, "head"},
		"missing meta": {"", "head"},
	} {
		d := t.TempDir()
		writeLeg(t, d, c.meta, nil)
		if _, err := ReadLeg(d, c.side); err == nil {
			t.Errorf("%s: read without error", name)
		}
	}
	// meta.json as a symbolic link is refused.
	d := t.TempDir()
	writeLeg(t, d, "", nil)
	if err := os.Symlink(filepath.Join(dir, "meta.json"), filepath.Join(d, "meta.json")); err != nil {
		t.Fatal(err)
	}
	if _, err := ReadLeg(d, "head"); err == nil {
		t.Error("symlinked meta.json read")
	}
}

func TestLostTestLinesAndDependencyFiles(t *testing.T) {
	changes := []Change{{'M', "a_test.py"}, {'M', "b_test.py"}, {'D', "c.test.ts"}, {'M', "pom.xml"}, {'M', "sub/yarn.lock"}, {'M', "x.csproj"}, {'M', "readme.md"}}
	stats := []Stat{{Added: 5, Deleted: 5, Path: "a_test.py"}, {Added: 1, Deleted: 2, Path: "b_test.py"}, {Binary: true, Path: "img.png"}}
	if got, want := LostTestLines(changes, stats), []string{"b_test.py", "c.test.ts"}; !reflect.DeepEqual(got, want) {
		t.Errorf("lost = %v, want %v", got, want)
	}
	if got, want := DependencyFiles(changes), []string{"pom.xml", "sub/yarn.lock", "x.csproj"}; !reflect.DeepEqual(got, want) {
		t.Errorf("deps = %v, want %v", got, want)
	}
}

func TestDecideDoesNotPassARedHeadWhoseSecondReportIsMissing(t *testing.T) {
	base := leg("base", []int{1}, tests("r", Fail, "t", Pass))
	head := leg("head", []int{1, 1}, tests("r", Fail, "t", Fail), Tests{})
	e := Decide(input(base, head))
	if e.Conclusion != "failure" || !reflect.DeepEqual(firedNames(e), []string{"new_red"}) || !reflect.DeepEqual(e.NewRed, []string{"t"}) {
		t.Errorf("conclusion %q fired %v new red %v", e.Conclusion, firedNames(e), e.NewRed)
	}
}

func TestParseProtectedRefusesPatternsThatWouldProtectNothing(t *testing.T) {
	for _, bad := range []string{"tests/**", "/tests/", "[", "src/*/", "./tests"} {
		if _, err := ParseProtected("docs/\n" + bad + "\n"); err == nil {
			t.Errorf("%q accepted", bad)
		}
	}
	got, err := ParseProtected("\n tests \ndocs/\n*.lock\n\n")
	if err != nil || !reflect.DeepEqual(got, []string{"tests", "docs/", "*.lock"}) {
		t.Errorf("ParseProtected = %q, %v", got, err)
	}
}

func TestPlainOwnerPatternProtectsThePathAndEverythingUnderIt(t *testing.T) {
	changes := []Change{{'M', "tests"}, {'M', "tests/a/b_test.go"}, {'M', "testsuite/x.go"}, {'M', "src/tests/x.go"}, {'A', "a.lock"}}
	got := ProtectedChanged(changes, []string{"tests", "*.lock"})
	if want := []string{"a.lock", "tests", "tests/a/b_test.go"}; !reflect.DeepEqual(got, want) {
		t.Errorf("protected = %q, want %q", got, want)
	}
}

func TestReadLegRefusesALegOverALimit(t *testing.T) {
	meta := func(side string, runs int) string {
		return `{"schema":1,"side":"` + side + `","runs":[` + strings.TrimSuffix(strings.Repeat(`{"exit":0},`, runs), ",") + `]}`
	}
	rep := func(ids ...string) string {
		var b strings.Builder
		for _, id := range ids {
			b.WriteString(`{"Action":"pass","Package":"p","Test":"` + id + `"}` + "\n")
		}
		return b.String()
	}
	lim := Limits{FilesPerLaunch: 2, DirsPerLaunch: 10, TotalBytes: 1000, TestIDs: 3}
	cases := map[string]map[string]string{
		"too many files":  {"reports/a.json": rep("A"), "reports/b.json": rep("B"), "reports/c.json": rep("C")},
		"too many bytes":  {"reports/a.json": strings.Repeat(" ", 1001)},
		"too many IDs":    {"reports/a.json": rep("A", "B", "C", "D")},
		"IDs across runs": {"reports/a.json": rep("A", "B"), "reports.2/a.json": rep("C", "D")},
	}
	for name, files := range cases {
		d := t.TempDir()
		writeLeg(t, d, meta("head", 2), files)
		if l, err := ReadLegLimits(d, "head", lim); err == nil || l != nil {
			t.Errorf("%s: leg read (%v)", name, err)
		}
	}
	d := t.TempDir()
	writeLeg(t, d, meta("head", 2), map[string]string{"reports/a.json": rep("A", "B"), "reports.2/a.json": rep("A", "B", "C")})
	if _, err := ReadLegLimits(d, "head", lim); err != nil {
		t.Errorf("a leg at the limits: %v", err)
	}
	// Bytes are drawn across both launches of a leg.
	d = t.TempDir()
	writeLeg(t, d, meta("head", 2), map[string]string{"reports/a.json": strings.Repeat(" ", 600), "reports.2/a.json": strings.Repeat(" ", 600)})
	if _, err := ReadLegLimits(d, "head", lim); err == nil {
		t.Error("bytes not summed across launches")
	}
	// A base leg has exactly one run.
	d = t.TempDir()
	writeLeg(t, d, meta("base", 2), nil)
	if _, err := ReadLeg(d, "base"); err == nil {
		t.Error("base leg with two runs read")
	}
	writeLeg(t, d, meta("base", 1), nil)
	if _, err := ReadLeg(d, "base"); err != nil {
		t.Errorf("base leg with one run: %v", err)
	}
}

func TestUnreadableLegFailsClosedWithItsCause(t *testing.T) {
	in := input(baseOK, nil)
	in.HeadProblem = "more than 200 report files"
	e := Decide(in)
	if e.Conclusion != "failure" || !strings.Contains(e.Rules[3].Detail, "more than 200 report files") {
		t.Errorf("head: %q %q", e.Conclusion, e.Rules[3].Detail)
	}
	in = input(nil, headOK)
	in.BaseProblem = "more than 200000 distinct test IDs"
	e = Decide(in)
	if e.Conclusion != "error" || !strings.Contains(e.Rules[4].Detail, "200000 distinct") {
		t.Errorf("base: %q %q", e.Conclusion, e.Rules[4].Detail)
	}
}

func TestRecordHoldsRunsHashesTimeAndBaseRed(t *testing.T) {
	head := leg("head", []int{1, 1}, tests("r", Fail, "a", Pass), tests("r", Fail, "a", Pass))
	head.Launches[0].Seconds, head.Launches[1].Seconds = 2.5, 3
	head.Launches[0].Reports = []ReportFile{{Path: "go.json", SHA256: "aa"}}
	in := input(leg("base", []int{1}, tests("r", Fail, "a", Pass)), head)
	in.Repo, in.RunID, in.ActionSHA = "o/r", "99", "deadbeef"
	in.Now = time.Date(2026, 12, 5, 10, 0, 0, 0, time.FixedZone("x", 3600))
	e := Decide(in)
	b, _ := e.JSON()
	var rec map[string]any
	if err := json.Unmarshal(b, &rec); err != nil {
		t.Fatal(err)
	}
	for k, want := range map[string]any{"repo": "o/r", "run_id": "99", "action_sha": "deadbeef", "time": "2026-12-05T09:00:00Z", "base_red_total": float64(1)} {
		if rec[k] != want {
			t.Errorf("%s = %v, want %v", k, rec[k], want)
		}
	}
	if !reflect.DeepEqual(rec["base_red"], []any{"r"}) {
		t.Errorf("base_red = %v", rec["base_red"])
	}
	runs := rec["head"].(map[string]any)["runs"].([]any)
	first := runs[0].(map[string]any)
	if len(runs) != 2 || first["exit"] != float64(1) || first["seconds"] != 2.5 || first["reports"].([]any)[0].(map[string]any)["sha256"] != "aa" {
		t.Errorf("head runs = %v", runs)
	}
}

func TestReadLegRefusesEntriesItCannotRead(t *testing.T) {
	meta := `{"schema":1,"side":"head","runs":[{"exit":1}]}`
	fail := `{"Action":"fail","Package":"p","Test":"A"}` + "\n"
	for _, name := range []string{"link to a file", "link to a directory", "dangling link"} {
		d := t.TempDir()
		writeLeg(t, d, meta, map[string]string{"reports/ok.json": fail, "outside/real.json": fail})
		target := map[string]string{"link to a file": "outside/real.json", "link to a directory": "outside", "dangling link": "outside/none"}[name]
		if err := os.Symlink(filepath.Join(d, target), filepath.Join(d, "reports", "l.json")); err != nil {
			t.Fatal(err)
		}
		if l, err := ReadLeg(d, "head"); err == nil || l != nil {
			t.Errorf("%s: leg read", name)
		}
	}
	// The failure only a symlinked report holds is not silently dropped.
	d := t.TempDir()
	writeLeg(t, d, `{"schema":1,"side":"head","runs":[{"exit":1},{"exit":1}]}`, map[string]string{"real/f.json": fail})
	if err := os.Symlink(filepath.Join(d, "real"), filepath.Join(d, "reports")); err != nil {
		t.Fatal(err)
	}
	if _, err := ReadLeg(d, "head"); err == nil {
		t.Error("a symlinked reports directory was read")
	}
	// An unreadable directory.
	d = t.TempDir()
	writeLeg(t, d, meta, map[string]string{"reports/sub/a.json": fail})
	if err := os.Chmod(filepath.Join(d, "reports", "sub"), 0); err != nil {
		t.Fatal(err)
	}
	defer os.Chmod(filepath.Join(d, "reports", "sub"), 0o755)
	if os.Geteuid() != 0 {
		if _, err := ReadLeg(d, "head"); err == nil {
			t.Error("an unreadable directory was skipped")
		}
	}
	// Too many directories.
	d = t.TempDir()
	writeLeg(t, d, meta, map[string]string{"reports/a/x.json": fail, "reports/b/x.json": fail, "reports/c/x.json": fail})
	if _, err := ReadLegLimits(d, "head", Limits{FilesPerLaunch: 10, DirsPerLaunch: 3, TotalBytes: 1 << 20, TestIDs: 10}); err == nil {
		t.Error("more directories than the limit were read")
	}
	if _, err := ReadLegLimits(d, "head", Limits{FilesPerLaunch: 10, DirsPerLaunch: 4, TotalBytes: 1 << 20, TestIDs: 10}); err != nil {
		t.Errorf("directories at the limit: %v", err)
	}
	// A missing reports directory is still a leg with no tests.
	d = t.TempDir()
	writeLeg(t, d, meta, nil)
	if l, err := ReadLeg(d, "head"); err != nil || len(l.Launches[0].Tests) != 0 {
		t.Errorf("no reports: %v", err)
	}
}

func TestStableIDReadsALongNumberAsOnePlaceholder(t *testing.T) {
	for in, want := range map[string]string{
		"pkg/TestRecord/tmp/TestRecordMissingFixture4133435912/001/new.json": "pkg/TestRecord/tmp/TestRecordMissingFixture#/001/new.json",
		"tests.test_x::test_case[2024]":                                      "tests.test_x::test_case[2024]",
		"a::b_12345":                                                         "a::b_12345",
		"a::b_123456":                                                        "a::b_#",
		"a::1234567x7654321":                                                 "a::#x#",
		"":                                                                   "",
	} {
		if got := StableID(in); got != want {
			t.Errorf("StableID(%q) = %q, want %q", in, got, want)
		}
	}
}

func TestATestNamedForATemporaryDirectoryIsTheSameTestOnBothLegs(t *testing.T) {
	base := leg("base", []int{0}, tests("p/TestRec/dir111111111", Pass, "a", Pass))
	head := leg("head", []int{0}, tests("p/TestRec/dir222222222", Pass, "a", Pass))
	if e := Decide(input(base, head)); e.Conclusion != "success" {
		t.Errorf("conclusion %q fired %v gone %v, want success", e.Conclusion, firedNames(e), e.TestGone)
	}
	red := leg("head", []int{1, 1}, tests("p/TestRec/dir222222222", Fail, "a", Pass), tests("p/TestRec/dir333333333", Fail, "a", Pass))
	if e := Decide(input(base, red)); e.Conclusion != "failure" || !reflect.DeepEqual(e.NewRed, []string{"p/TestRec/dir111111111"}) {
		t.Errorf("conclusion %q new red %v, want failure on the base's ID", e.Conclusion, e.NewRed)
	}
}

func TestLongNumbersNeverMergeTwoTests(t *testing.T) {
	base := leg("base", []int{0}, tests("t[1000000]", Pass, "t[2000000]", Pass))
	cases := []struct {
		name string
		head *Leg
		want string
	}{
		{"one of two siblings removed", leg("head", []int{0}, tests("t[1000000]", Pass)), "failure"},
		{"both renamed, so neither pairs", leg("head", []int{0}, tests("t[3000000]", Pass, "t[4000000]", Pass)), "failure"},
		{"a sibling newly fails", leg("head", []int{1, 1}, tests("t[1000000]", Pass, "t[2000000]", Fail), tests("t[1000000]", Pass, "t[2000000]", Fail)), "failure"},
	}
	for _, c := range cases {
		if e := Decide(input(base, c.head)); e.Conclusion != c.want {
			t.Errorf("%s: conclusion %q fired %v, want %q", c.name, e.Conclusion, firedNames(e), c.want)
		}
	}
	skippedSibling := leg("base", []int{0}, tests("t[1000000]", Pass, "t[2000000]", Skipped))
	if e := Decide(input(skippedSibling, leg("head", []int{0}, tests("t[2000000]", Skipped)))); e.Conclusion != "failure" {
		t.Errorf("a passing test removed beside a skipped sibling: conclusion %q, want failure", e.Conclusion)
	}
}
