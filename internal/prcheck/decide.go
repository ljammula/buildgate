package prcheck

import (
	"fmt"
	"sort"
	"time"
)

// The conclusions of Decide. None means no status is posted (a stale result).
const (
	ConclusionSuccess = "success"
	ConclusionFailure = "failure"
	ConclusionError   = "error"
	ConclusionNone    = "none"
)

// Input is everything Decide judges: the preconditions the verdict job read
// from the forge and git, the two legs (nil for a missing or unreadable one),
// the changed paths and the owner's protected patterns.
type Input struct {
	HeadSHA    string // the head commit the verdict job fetched
	PR         int
	OpenPRs    int // open pull requests of this repository whose head is HeadSHA
	RunURL     string
	Base, Head *Leg
	Changes    []Change
	Stats      []Stat
	Protected  []string // the owner's protected-paths patterns

	// BaseProblem and HeadProblem say why a leg is nil (unreadable or over a
	// limit); they are recorded in the no_base and no_result details.
	BaseProblem, HeadProblem string

	// Where the result came from, recorded as given.
	Repo, RunID, ActionSHA string
	Now                    time.Time
}

// Decide applies the verdict rules, in order, to in. It is a pure function:
// no file is read and no process runs. Every rule is evaluated and reported.
// The conclusion is none when the result is stale, else failure if any failure
// rule fired, else error if shared_head or no_base fired, else success.
func Decide(in Input) Evidence {
	e := Evidence{Schema: 1, HeadSHA: oneLine(in.HeadSHA, 64), PR: in.PR, OpenPRs: in.OpenPRs, RunURL: oneLine(in.RunURL, 200),
		Repo: oneLine(in.Repo, 200), RunID: oneLine(in.RunID, 40), ActionSHA: oneLine(in.ActionSHA, 64)}
	if !in.Now.IsZero() {
		e.Time = in.Now.UTC().Format(time.RFC3339)
	}
	e.Base, e.Head = summarize(in.Base), summarize(in.Head)
	perTest := in.Base != nil && hasTests(in.Base)
	e.Mode = "exit"
	if perTest {
		e.Mode = "per_test"
	}
	baseEff := effective(in.Base)
	headEff := effective(alignToBase(baseEff, in.Head))

	var newRed, gone []string
	if perTest && in.Head != nil {
		newRed = newlyRed(baseEff, headEff)
		gone = testsGone(baseEff, headEff)
	}
	protected := ProtectedChanged(in.Changes, in.Protected)
	headNonZero := in.Head != nil && allNonZero(in.Head)
	exitRed := in.Base != nil && in.Head != nil && allZero(in.Base) && headNonZero && len(newRed) == 0 && len(gone) == 0

	e.Rules = []Rule{
		{Order: 0, Name: "stale", Fired: stale(in), Detail: "a leg's head commit is not the head the verdict job fetched"},
		{Order: 1, Name: "shared_head", Fired: in.OpenPRs > 1, Detail: fmt.Sprintf("%d open pull requests share the head commit", in.OpenPRs)},
		{Order: 2, Name: "protected_path", Fired: len(protected) > 0, Detail: fmt.Sprintf("%d protected paths changed", len(protected))},
		{Order: 3, Name: "no_result", Fired: in.Head == nil && in.Base != nil, Detail: withProblem("the head leg has no result and the base leg has", in.HeadProblem)},
		{Order: 4, Name: "no_base", Fired: in.Base == nil, Detail: withProblem("the base leg has no result", in.BaseProblem)},
		{Order: 5, Name: "new_red", Fired: len(newRed) > 0, Detail: fmt.Sprintf("%d tests failed on head and not on base (per-test mode only)", len(newRed))},
		{Order: 6, Name: "test_gone", Fired: len(gone) > 0, Detail: fmt.Sprintf("%d tests passed on base and are absent or skipped on head (per-test mode only)", len(gone))},
		{Order: 7, Name: "new_red_exit", Fired: exitRed, Detail: "verify exited zero on base and non-zero on head, with no test found by rules 5 and 6"},
	}
	e.Conclusion = conclude(e.Rules)
	e.Rules = append(e.Rules, Rule{Order: 8, Name: "pass", Fired: e.Conclusion == ConclusionSuccess, Detail: "no rule fired"})

	e.NewRed, e.NewRedTotal = capList(newRed)
	e.TestGone, e.TestGoneTotal = capList(gone)
	e.ProtectedChanged, e.ProtectedChangedTotal = capList(protected)
	e.BaseRed, e.BaseRedTotal = capList(sharedRed(baseEff, headEff, in.Head != nil))
	e.Notes = notes(in, perTest, baseEff, headEff)
	e.Headline = headline(e)
	return e
}

func withProblem(detail, problem string) string {
	if problem == "" {
		return detail
	}
	return detail + ": " + oneLine(problem, maxStringRunes)
}

func stale(in Input) bool {
	for _, l := range []*Leg{in.Base, in.Head} {
		if l != nil && l.Meta.HeadSHA != in.HeadSHA {
			return true
		}
	}
	return false
}

// conclude reads the fired rules: rule 0 gives none, a fired failure rule (2,
// 3, 5, 6, 7) failure, a fired rule 1 or 4 error, else success.
func conclude(rules []Rule) string {
	fired := map[string]bool{}
	for _, r := range rules {
		fired[r.Name] = r.Fired
	}
	switch {
	case fired["stale"]:
		return ConclusionNone
	case fired["protected_path"], fired["no_result"], fired["new_red"], fired["test_gone"], fired["new_red_exit"]:
		return ConclusionFailure
	case fired["shared_head"], fired["no_base"]:
		return ConclusionError
	}
	return ConclusionSuccess
}

func hasTests(l *Leg) bool {
	for _, la := range l.Launches {
		if len(la.Tests) > 0 {
			return true
		}
	}
	return false
}

func allNonZero(l *Leg) bool {
	for _, la := range l.Launches {
		if la.Exit == 0 {
			return false
		}
	}
	return len(l.Launches) > 0
}

func allZero(l *Leg) bool {
	for _, la := range l.Launches {
		if la.Exit != 0 {
			return false
		}
	}
	return len(l.Launches) > 0
}

// effective folds a leg's launches into one outcome per test. Absence from a
// launch carries no information, so only the launches that ran the test count:
// it is failed when it failed in every launch that ran it (its worst outcome
// then), else it takes the mildest outcome among the launches where it did not
// fail.
func effective(l *Leg) Tests {
	out := Tests{}
	if l == nil {
		return out
	}
	for _, la := range l.Launches {
		for id := range la.Tests {
			if _, done := out[id]; !done {
				out[id] = foldLaunches(l.Launches, id)
			}
		}
	}
	return out
}

func foldLaunches(launches []Launch, id string) Outcome {
	allFailed, worst := true, Pass
	mildest, haveMild := Fail, false
	for _, la := range launches {
		o, ran := la.Tests[id]
		if !ran {
			continue
		}
		if o > worst {
			worst = o
		}
		if o.Failed() {
			continue
		}
		allFailed = false
		if o < mildest {
			mildest, haveMild = o, true
		}
	}
	if allFailed || !haveMild {
		return worst
	}
	return mildest
}

func newlyRed(base, head Tests) []string {
	var out []string
	for id, o := range head {
		if o.Failed() && !base[id].Failed() {
			out = append(out, id)
		}
	}
	sort.Strings(out)
	return out
}

func testsGone(base, head Tests) []string {
	var out []string
	for id, o := range base {
		if o != Pass {
			continue
		}
		if ho, ok := head[id]; !ok || ho == Skipped {
			out = append(out, id)
		}
	}
	sort.Strings(out)
	return out
}

// capList returns at most listCap entries of items (sorted, cleaned to one
// line) and the full count.
func capList(items []string) ([]string, int) {
	total := len(items)
	if total > listCap {
		items = items[:listCap]
	}
	out := make([]string, len(items))
	for i, s := range items {
		out[i] = oneLine(s, maxStringRunes)
	}
	return out, total
}

// sharedRed is the tests that fail on the base and on the head.
func sharedRed(base, head Tests, haveHead bool) []string {
	var out []string
	if !haveHead {
		return out
	}
	for id, o := range base {
		if o.Failed() && head[id].Failed() {
			out = append(out, id)
		}
	}
	sort.Strings(out)
	return out
}

// alignToBase returns head with, in each launch, a test the base does not have
// renamed to the base test it matches by StableID, when each side has exactly
// one unmatched test with that StableID. A test named for a temporary
// directory or a timestamp is then the same test on both legs, and two tests
// are never merged into one. head itself is not changed.
func alignToBase(base Tests, head *Leg) *Leg {
	if head == nil {
		return nil
	}
	out := &Leg{Meta: head.Meta, Launches: make([]Launch, len(head.Launches))}
	for i, la := range head.Launches {
		la.Tests = align(base, la.Tests)
		out.Launches[i] = la
	}
	return out
}

func align(base, head Tests) Tests {
	out := make(Tests, len(head))
	for id, o := range head {
		out[id] = o
	}
	baseOnly := unmatchedByStableID(base, head)
	for key, hs := range unmatchedByStableID(head, base) {
		if bs := baseOnly[key]; len(hs) == 1 && len(bs) == 1 {
			delete(out, hs[0])
			out[bs[0]] = head[hs[0]]
		}
	}
	return out
}

// unmatchedByStableID groups the IDs of a that b lacks and that hold a long
// number, by their StableID.
func unmatchedByStableID(a, b Tests) map[string][]string {
	m := map[string][]string{}
	for id := range a {
		if _, ok := b[id]; ok {
			continue
		}
		if key := StableID(id); key != id {
			m[key] = append(m[key], id)
		}
	}
	return m
}
