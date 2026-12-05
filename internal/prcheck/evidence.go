package prcheck

import (
	"encoding/json"
	"fmt"
	"sort"
	"strings"
	"unicode"
)

const (
	listCap        = 2000 // entries of a list kept in the record
	maxStringRunes = 120  // a string that came from a leg, as shown
	maxListShown   = 5    // entries of a list in the comment
	maxCommentLine = 40
	maxDescription = 140
	footerLines    = 3 // blank, record, limits
)

// limitsLine is the comment's limits paragraph, verbatim.
const limitsLine = "Limits: pull request code produced both legs' results and could have forged them. A status of this name can be posted by any workflow here whose token writes statuses. This is not evidence for an unattended merge."

// Rule is one verdict rule's result. Every rule is reported, fired or not.
type Rule struct {
	Order  int    `json:"order"`
	Name   string `json:"name"`
	Fired  bool   `json:"fired"`
	Detail string `json:"detail"`
}

// LegSummary is what the record keeps of one leg. Its strings came from the
// leg and are cleaned to one line.
type LegSummary struct {
	Present   bool           `json:"present"`
	Runs      []LaunchRecord `json:"runs,omitempty"`
	Passed    int            `json:"passed"`
	Failed    int            `json:"failed"`
	Skipped   int            `json:"skipped"`
	Verify    string         `json:"verify,omitempty"`
	RunnerOS  string         `json:"runner_os,omitempty"`
	MergeSHA  string         `json:"merge_sha,omitempty"`
	BaseSHA   string         `json:"base_sha,omitempty"`
	HeadSHA   string         `json:"head_sha,omitempty"`
	Truncated bool           `json:"truncated,omitempty"`
}

// LaunchRecord is one launch of a leg as recorded: its exit, seconds and the
// sha256 of every report file it read.
type LaunchRecord struct {
	Exit    int          `json:"exit"`
	Seconds float64      `json:"seconds"`
	Reports []ReportHash `json:"reports"`
}

// ReportHash is one report file of a launch and the sha256 of its bytes.
type ReportHash struct {
	Path   string `json:"path"`
	SHA256 string `json:"sha256"`
}

// Note is something worth a reviewer's eye that never changes the conclusion.
type Note struct {
	Kind  string   `json:"kind"`
	Text  string   `json:"text"`
	Items []string `json:"items,omitempty"`
	Total int      `json:"total,omitempty"`
}

// Evidence is the record of one verdict, schema 1: the conclusion, every
// rule's result and what they were decided from. Lists are capped at 2000
// entries, with the full count beside each.
type Evidence struct {
	Schema                int        `json:"schema"`
	Conclusion            string     `json:"conclusion"`
	Headline              string     `json:"headline"`
	HeadSHA               string     `json:"head_sha"`
	PR                    int        `json:"pr"`
	OpenPRs               int        `json:"open_prs"`
	RunURL                string     `json:"run_url,omitempty"`
	Repo                  string     `json:"repo,omitempty"`
	RunID                 string     `json:"run_id,omitempty"`
	ActionSHA             string     `json:"action_sha,omitempty"`
	Time                  string     `json:"time,omitempty"`
	Mode                  string     `json:"mode"`
	Rules                 []Rule     `json:"rules"`
	Base                  LegSummary `json:"base"`
	Head                  LegSummary `json:"head"`
	BaseRed               []string   `json:"base_red"`
	BaseRedTotal          int        `json:"base_red_total"`
	NewRed                []string   `json:"new_red"`
	NewRedTotal           int        `json:"new_red_total"`
	TestGone              []string   `json:"test_gone"`
	TestGoneTotal         int        `json:"test_gone_total"`
	ProtectedChanged      []string   `json:"protected_changed"`
	ProtectedChangedTotal int        `json:"protected_changed_total"`
	Notes                 []Note     `json:"notes"`
}

// JSON is the record as written to evidence.json.
func (e Evidence) JSON() ([]byte, error) {
	b, err := json.MarshalIndent(e, "", "  ")
	return append(b, '\n'), err
}

// oneLine turns a string that came from a leg into one line of at most max
// characters: whitespace runs become one space, control and format characters
// and backticks are dropped, and a longer string is cut with an ellipsis.
// (internal/sanitize does the same for SC-018 values but is not an allowed
// import of this package, so this is its small standard-library twin.)
func oneLine(s string, max int) string {
	var b strings.Builder
	space := false
	for _, r := range s {
		switch {
		case unicode.IsSpace(r):
			space = b.Len() > 0
			continue
		case unicode.IsControl(r), unicode.Is(unicode.Cf, r), r == '`':
			continue
		}
		if space {
			b.WriteByte(' ')
			space = false
		}
		b.WriteRune(r)
	}
	out := []rune(b.String())
	if len(out) > max {
		out = append(out[:max-1], '…')
	}
	return string(out)
}

// quote shows a leg's string as data: cleaned, cut and in a code span.
func quote(s string) string {
	c := oneLine(s, maxStringRunes)
	if c == "" {
		c = "(empty)"
	}
	return "`" + c + "`"
}

// cell is quote for a table cell, where a pipe would end the cell.
func cell(s string) string { return strings.ReplaceAll(quote(s), "|", `\|`) }

func summarize(l *Leg) LegSummary {
	if l == nil {
		return LegSummary{}
	}
	s := LegSummary{Present: true, Verify: oneLine(l.Meta.Verify, maxStringRunes), RunnerOS: oneLine(l.Meta.RunnerOS, 40),
		MergeSHA: oneLine(l.Meta.MergeSHA, 64), BaseSHA: oneLine(l.Meta.BaseSHA, 64), HeadSHA: oneLine(l.Meta.HeadSHA, 64),
		Truncated: l.Meta.Truncated}
	for _, la := range l.Launches {
		rec := LaunchRecord{Exit: la.Exit, Seconds: la.Seconds, Reports: []ReportHash{}}
		for _, f := range la.Reports {
			rec.Reports = append(rec.Reports, ReportHash{Path: oneLine(f.Path, maxStringRunes), SHA256: oneLine(f.SHA256, 64)})
		}
		s.Runs = append(s.Runs, rec)
	}
	for _, o := range effective(l) {
		switch {
		case o.Failed():
			s.Failed++
		case o == Skipped:
			s.Skipped++
		default:
			s.Passed++
		}
	}
	return s
}

func plural(n int, word string) string {
	if n == 1 {
		return fmt.Sprintf("1 %s", word)
	}
	return fmt.Sprintf("%d %ss", n, word)
}

// headline names the fired rules of the conclusion's class.
func headline(e Evidence) string {
	fired := map[string]bool{}
	for _, r := range e.Rules {
		fired[r.Name] = r.Fired
	}
	var parts []string
	add := func(name, text string) {
		if fired[name] {
			parts = append(parts, text)
		}
	}
	switch e.Conclusion {
	case ConclusionFailure:
		add("protected_path", fmt.Sprintf("protected paths changed: %d", e.ProtectedChangedTotal))
		add("no_result", "no head result")
		add("new_red", "new red: "+plural(e.NewRedTotal, "test"))
		add("test_gone", plural(e.TestGoneTotal, "test")+" gone")
		add("new_red_exit", "verify fails on head")
	case ConclusionError:
		add("shared_head", fmt.Sprintf("%d pull requests share this head", e.OpenPRs))
		add("no_base", "no base result")
	case ConclusionNone:
		return "stale result, no status posted"
	}
	return strings.Join(parts, ", ")
}

func (e Evidence) title() string {
	switch e.Conclusion {
	case ConclusionSuccess:
		return "PASS"
	case ConclusionFailure:
		return "FAIL (" + e.Headline + ")"
	case ConclusionError:
		return "ERROR (" + e.Headline + ")"
	}
	return "STALE (" + e.Headline + ")"
}

// Description is the commit status description: at most 140 characters.
func (e Evidence) Description() string {
	d := []rune(oneLine("buildgate check: "+e.title(), maxDescription*4))
	if len(d) > maxDescription {
		d = append(d[:maxDescription-1], '…')
	}
	return string(d)
}

func exitsText(runs []LaunchRecord) string {
	var exits []int
	for _, r := range runs {
		exits = append(exits, r.Exit)
	}
	switch {
	case len(exits) == 1:
		return fmt.Sprintf("exit %d", exits[0])
	case len(exits) == 2 && exits[0] == exits[1]:
		return fmt.Sprintf("exit %d, twice", exits[0])
	case len(exits) == 2:
		return fmt.Sprintf("exit %d, then %d", exits[0], exits[1])
	}
	return "no exit"
}

func legText(s LegSummary) string {
	if !s.Present {
		return "no result"
	}
	if s.Passed+s.Failed+s.Skipped == 0 {
		return exitsText(s.Runs) + " · no per-test report"
	}
	return fmt.Sprintf("%s · %d passed · %d failed · %d skipped", exitsText(s.Runs), s.Passed, s.Failed, s.Skipped)
}

func shortSHA(s string) string {
	if r := []rune(s); len(r) > 7 {
		return string(r[:7])
	}
	return s
}

// listText shows at most five items, as code spans, then "and N more".
func listText(items []string, total int) string {
	var parts []string
	for i, it := range items {
		if i == maxListShown {
			break
		}
		parts = append(parts, quote(it))
	}
	if total > len(parts) {
		parts = append(parts, fmt.Sprintf("and %d more", total-len(parts)))
	}
	return strings.Join(parts, ", ")
}

// listLines is a bullet list of at most five entries and an "and N more".
func listLines(heading string, items []string, total int) []string {
	lines := []string{"", heading}
	for i, it := range items {
		if i == maxListShown {
			break
		}
		lines = append(lines, "- "+quote(it))
	}
	if shown := min(len(items), maxListShown); total > shown {
		lines = append(lines, fmt.Sprintf("- and %d more", total-shown))
	}
	return lines
}

func noteLine(n Note) string {
	if len(n.Items) == 0 {
		return "- " + n.Text
	}
	return "- " + n.Text + ": " + listText(n.Items, max(n.Total, len(n.Items)))
}

func (e Evidence) tableLines() []string {
	verify, who := e.Head.Verify, "head"
	if !e.Head.Present {
		verify, who = e.Base.Verify, "base"
	}
	base := "base unknown"
	if e.Base.Present {
		base = "base " + cell(shortSHA(e.Base.BaseSHA))
	}
	protected := "none changed"
	if e.ProtectedChangedTotal > 0 {
		protected = fmt.Sprintf("%d changed: %s", e.ProtectedChangedTotal, strings.ReplaceAll(listText(e.ProtectedChanged, e.ProtectedChangedTotal), "|", `\|`))
	}
	return []string{
		"| | |", "|---|---|",
		fmt.Sprintf("| Change | head %s on %s |", cell(shortSHA(e.HeadSHA)), base),
		fmt.Sprintf("| Verify | %s (as the %s leg reported it) |", cell(verify), who),
		"| Base | " + legText(e.Base) + " |",
		"| Head | " + legText(e.Head) + " |",
		"| Protected paths | " + protected + " |",
	}
}

// Comment renders the pull request comment: at most 40 lines. evidenceSHA is
// the sha256 of the evidence.json bytes the comment's record line names, and
// attested is what the record line says of the attestation after "attested: "
// (empty means "no"). The attestation is made over evidence.json, so its
// outcome is known only after the record is written and never sits inside it.
func (e Evidence) Comment(evidenceSHA, attested string) string {
	lines := []string{"<!-- buildgate-check -->", "### buildgate check: " + e.title(), ""}
	lines = append(lines, e.tableLines()...)
	if e.NewRedTotal > 0 {
		lines = append(lines, listLines("**New red** (failed on head, did not fail on base)", e.NewRed, e.NewRedTotal)...)
	}
	if e.TestGoneTotal > 0 {
		lines = append(lines, listLines("**Test gone** (passed on base, absent or skipped on head)", e.TestGone, e.TestGoneTotal)...)
	}
	lines = append(lines, e.notesLines(maxCommentLine-len(lines)-footerLines)...)
	record := fmt.Sprintf("Record: `evidence.json` sha256 `%s`", oneLine(evidenceSHA, 64))
	if e.RunURL != "" {
		record += " · run " + e.RunURL
	}
	if attested = oneLine(attested, maxStringRunes); attested == "" {
		attested = "no"
	}
	record += " · attested: " + attested
	lines = append(lines, "", record, limitsLine)
	return strings.Join(lines, "\n") + "\n"
}

// notesLines is the notes block in at most avail lines, or nothing.
func (e Evidence) notesLines(avail int) []string {
	if len(e.Notes) == 0 || avail < 3 {
		return nil
	}
	out := []string{"", "**Notes** (never red)"}
	room := avail - 2
	for i, n := range e.Notes {
		if len(e.Notes)-i > room && room == 1 {
			out = append(out, fmt.Sprintf("- and %d more notes in evidence.json", len(e.Notes)-i))
			break
		}
		out = append(out, noteLine(n))
		room--
	}
	return out
}

// notes derives the never-red notes of the legs and the diff.
func notes(in Input, perTest bool, baseEff, headEff Tests) []Note {
	var out []Note
	add := func(n Note, ok bool) {
		if ok {
			out = append(out, n)
		}
	}
	files := len(in.Stats)
	if files == 0 {
		files = len(in.Changes)
	}
	added, deleted := 0, 0
	for _, s := range in.Stats {
		added, deleted = added+s.Added, deleted+s.Deleted
	}
	add(Note{Kind: "size", Text: fmt.Sprintf("%s changed, +%d -%d", plural(files, "file"), added, deleted)}, files > 0)
	dep := DependencyFiles(in.Changes)
	add(listNote("dependency_files", "dependency files changed", dep), len(dep) > 0)
	lost := LostTestLines(in.Changes, in.Stats)
	add(listNote("test_lines_lost", "test files that lost lines or were deleted", lost), len(lost) > 0)
	for _, n := range legNotes(in, perTest, baseEff, headEff) {
		add(n, true)
	}
	return out
}

func listNote(kind, text string, items []string) Note {
	list, total := capList(items)
	return Note{Kind: kind, Text: text, Items: list, Total: total}
}

// legNotes are the notes that come from the two legs' results.
func legNotes(in Input, perTest bool, baseEff, headEff Tests) []Note {
	var out []Note
	if in.Base == nil {
		return out
	}
	if perTest && in.Head != nil {
		if both := sharedRed(baseEff, headEff, true); len(both) > 0 {
			out = append(out, Note{Kind: "base_red", Text: fmt.Sprintf("base red: %s fail on base and on head", plural(len(both), "test"))})
		}
	}
	if !perTest {
		out = append(out, Note{Kind: "exit_mode", Text: "exit mode: no per-test report on the base, so a removed test, or any change to what verify runs, is not detected"})
		if !allZero(in.Base) {
			out = append(out, Note{Kind: "base_red_exit", Text: "base red in exit mode: new failures cannot be told apart"})
		}
	}
	out = append(out, flakyAndDisagreement(in)...)
	if in.Base.Meta.Truncated || (in.Head != nil && in.Head.Meta.Truncated) {
		out = append(out, Note{Kind: "truncated", Text: "reports truncated: a leg held more than the report limit"})
	}
	return out
}

func flakyAndDisagreement(in Input) []Note {
	var out []Note
	if in.Head != nil && len(in.Head.Launches) == 2 {
		var flaky []string
		first, second := in.Head.Launches[0].Tests, in.Head.Launches[1].Tests
		for id, o := range first {
			if p, ok := second[id]; ok && o.Failed() != p.Failed() && (o == Pass || p == Pass) {
				flaky = append(flaky, id)
			}
		}
		if len(flaky) > 0 {
			sort.Strings(flaky)
			out = append(out, listNote("flaky", "flaky: failed once and passed once on head", flaky))
		}
	}
	var sides []string
	for _, s := range []struct {
		name string
		leg  *Leg
	}{{"base", in.Base}, {"head", in.Head}} {
		if s.leg != nil && exitZeroWithFailure(s.leg) {
			sides = append(sides, s.name)
		}
	}
	if len(sides) > 0 {
		out = append(out, Note{Kind: "exit_report_disagree", Text: "exit status and report disagree: exit 0 with a failed test on " + strings.Join(sides, " and ")})
	}
	return out
}

func exitZeroWithFailure(l *Leg) bool {
	for _, la := range l.Launches {
		if la.Exit != 0 {
			continue
		}
		for _, o := range la.Tests {
			if o.Failed() {
				return true
			}
		}
	}
	return false
}
