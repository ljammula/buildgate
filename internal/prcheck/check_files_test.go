package prcheck

import (
	"encoding/json"
	"errors"
	"fmt"
	"os"
	"os/exec"
	"path/filepath"
	"regexp"
	"slices"
	"strings"
	"testing"

	"gopkg.in/yaml.v3"
)

// repoRoot is the module root: the nearest parent holding go.mod.
func repoRoot(t *testing.T) string {
	t.Helper()
	dir, err := os.Getwd()
	if err != nil {
		t.Fatal(err)
	}
	for {
		if _, err := os.Stat(filepath.Join(dir, "go.mod")); err == nil {
			return dir
		}
		parent := filepath.Dir(dir)
		if parent == dir {
			t.Fatal("no go.mod above the test's directory")
		}
		dir = parent
	}
}

func checkFile(t *testing.T, rel string) string {
	t.Helper()
	b, err := os.ReadFile(filepath.Join(repoRoot(t), "check", filepath.FromSlash(rel)))
	if err != nil {
		t.Fatal(err)
	}
	return string(b)
}

type step struct {
	ID    string            `yaml:"id"`
	Name  string            `yaml:"name"`
	If    string            `yaml:"if"`
	Uses  string            `yaml:"uses"`
	Run   string            `yaml:"run"`
	With  map[string]any    `yaml:"with"`
	Env   map[string]string `yaml:"env"`
	Shell string            `yaml:"shell"`
}

type action struct {
	Runs struct {
		Using string `yaml:"using"`
		Steps []step `yaml:"steps"`
	} `yaml:"runs"`
}

type job struct {
	Concurrency struct {
		Group  string `yaml:"group"`
		Cancel bool   `yaml:"cancel-in-progress"`
	} `yaml:"concurrency"`
	If          string            `yaml:"if"`
	Permissions map[string]string `yaml:"permissions"`
	Steps       []step            `yaml:"steps"`
	Env         map[string]string `yaml:"env"`
}

type workflow struct {
	Name        string            `yaml:"name"`
	On          map[string]any    `yaml:"on"`
	Permissions map[string]string `yaml:"permissions"`
	Jobs        map[string]job    `yaml:"jobs"`
}

func loadAction(t *testing.T, rel string) action {
	t.Helper()
	var a action
	if err := yaml.Unmarshal([]byte(checkFile(t, rel)), &a); err != nil {
		t.Fatalf("%s: %v", rel, err)
	}
	if a.Runs.Using != "composite" || len(a.Runs.Steps) == 0 {
		t.Fatalf("%s is not a composite action with steps", rel)
	}
	return a
}

func loadWorkflow(t *testing.T, rel string) workflow {
	t.Helper()
	var w workflow
	if err := yaml.Unmarshal([]byte(checkFile(t, rel)), &w); err != nil {
		t.Fatalf("%s: %v", rel, err)
	}
	return w
}

// codeLines is text without whole-line comments.
func codeLines(text string) string {
	var out []string
	for _, l := range strings.Split(text, "\n") {
		if !strings.HasPrefix(strings.TrimSpace(l), "#") {
			out = append(out, l)
		}
	}
	return strings.Join(out, "\n")
}

func checkYAMLFiles(t *testing.T) []string {
	t.Helper()
	root := filepath.Join(repoRoot(t), "check")
	var out []string
	err := filepath.WalkDir(root, func(p string, d os.DirEntry, err error) error {
		if err == nil && !d.IsDir() && (strings.HasSuffix(p, ".yml") || strings.HasSuffix(p, ".yaml")) {
			rel, _ := filepath.Rel(root, p)
			out = append(out, filepath.ToSlash(rel))
		}
		return err
	})
	if err != nil || len(out) < 5 {
		t.Fatalf("check/ holds %d YAML files (want the three actions and two templates): %v", len(out), err)
	}
	return out
}

func TestCheckTemplateRunJobHasAReadOnlyTokenAndNoSecret(t *testing.T) {
	w := loadWorkflow(t, "workflow-templates/buildgate-check.yml")
	if len(w.Permissions) != 0 {
		t.Errorf("workflow-level permissions = %v, want none", w.Permissions)
	}
	run, ok := w.Jobs["run"]
	if !ok || len(w.Jobs) != 1 {
		t.Fatalf("jobs = %v, want exactly run", w.Jobs)
	}
	if len(run.Permissions) != 1 || run.Permissions["contents"] != "read" {
		t.Errorf("run job permissions = %v, want contents: read only", run.Permissions)
	}
	if _, ok := w.On["pull_request"]; !ok || len(w.On) != 1 {
		t.Errorf("triggers = %v, want pull_request only", w.On)
	}
	// The run job sees no secret and no token, in its own file or in the two
	// actions it calls; the checkout keeps no credential.
	for _, rel := range []string{"workflow-templates/buildgate-check.yml", "checkout/action.yml", "run/action.yml", "run/run.sh"} {
		text := codeLines(checkFile(t, rel))
		for _, bad := range []string{"secrets.", "github.token", "GITHUB_TOKEN", "GH_TOKEN"} {
			if strings.Contains(text, bad) {
				t.Errorf("%s mentions %q", rel, bad)
			}
		}
	}
	for _, s := range loadAction(t, "checkout/action.yml").Runs.Steps {
		if strings.HasPrefix(s.Uses, "actions/checkout@") && s.With["persist-credentials"] != false {
			t.Errorf("check/checkout keeps the checkout credential: %v", s.With)
		}
	}
}

// cacheProblem says why a step can write a cache, or "". setup-go caches by
// default and needs cache: false; the other setup actions cache only when a
// cache input is set.
func cacheProblem(s step) string {
	u := strings.SplitN(s.Uses, "@", 2)[0]
	cache, set := s.With["cache"]
	switch {
	case strings.HasPrefix(u, "actions/cache") && u != "actions/cache/restore":
		return u + " can write a cache"
	case u == "actions/setup-go":
		if !set || (cache != false && cache != "false") {
			return "actions/setup-go caches unless cache: false"
		}
	case strings.HasPrefix(u, "actions/setup-"):
		if set && cache != false && cache != "false" {
			return u + " enables a cache"
		}
	}
	return ""
}

func TestCheckTemplateWritesNoCache(t *testing.T) {
	for _, rel := range []string{"workflow-templates/buildgate-check.yml", "checkout/action.yml", "run/action.yml"} {
		var steps []step
		if strings.HasPrefix(rel, "workflow-templates/") {
			steps = loadWorkflow(t, rel).Jobs["run"].Steps
		} else {
			steps = loadAction(t, rel).Runs.Steps
		}
		for _, s := range steps {
			if p := cacheProblem(s); p != "" {
				t.Errorf("%s: step %q: %s", rel, s.Name, p)
			}
		}
	}
	bad := []step{
		{Uses: "actions/setup-go@x"},
		{Uses: "actions/setup-go@x", With: map[string]any{"cache": true}},
		{Uses: "actions/setup-node@x", With: map[string]any{"cache": "npm"}},
		{Uses: "actions/setup-python@x", With: map[string]any{"cache": "pip"}},
		{Uses: "actions/setup-java@x", With: map[string]any{"cache": "gradle"}},
		{Uses: "actions/cache@x"},
	}
	for _, b := range bad {
		if cacheProblem(b) == "" {
			t.Errorf("%s with %v passes the no-cache check", b.Uses, b.With)
		}
	}
	for _, ok := range []step{
		{Uses: "actions/setup-go@x", With: map[string]any{"cache": false}},
		{Uses: "actions/setup-node@x"},
		{Uses: "actions/cache/restore@x"},
	} {
		if p := cacheProblem(ok); p != "" {
			t.Errorf("%s with %v refused: %s", ok.Uses, ok.With, p)
		}
	}
}

func TestVerdictTemplateRunsOnlyForTheCheckFileByPath(t *testing.T) {
	check := loadWorkflow(t, "workflow-templates/buildgate-check.yml")
	w := loadWorkflow(t, "workflow-templates/buildgate-verdict.yml")
	if len(w.On) != 1 {
		t.Fatalf("triggers = %v, want workflow_run only", w.On)
	}
	wr, ok := w.On["workflow_run"].(map[string]any)
	if !ok {
		t.Fatalf("no workflow_run trigger: %v", w.On)
	}
	names, _ := wr["workflows"].([]any)
	if len(names) != 1 || names[0] != check.Name || check.Name == w.Name {
		t.Errorf("workflow_run.workflows = %v, want exactly the check file's name %q and not its own %q", names, check.Name, w.Name)
	}
	if types, _ := wr["types"].([]any); len(types) != 1 || types[0] != "completed" {
		t.Errorf("types = %v, want completed", types)
	}
	cond := strings.Join(strings.Fields(w.Jobs["verdict"].If), " ")
	for _, want := range []string{
		"github.event.workflow_run.event == 'pull_request'",
		"github.event.workflow_run.path == '.github/workflows/buildgate-check.yml'",
	} {
		if !strings.Contains(cond, want) {
			t.Errorf("the verdict job's condition lacks %q: %s", want, cond)
		}
	}
	if strings.Contains(cond, "cancelled") {
		t.Errorf("the verdict job skips a cancelled run, which then gets no status: %s", cond)
	}
	if len(w.Permissions) != 0 {
		t.Errorf("workflow-level permissions = %v, want none", w.Permissions)
	}
	if got := w.Jobs["verdict"].Permissions; got["statuses"] != "write" || got["actions"] != "read" || got["contents"] != "read" {
		t.Errorf("verdict permissions = %v", got)
	}
}

func TestCheckFilesNeverUsePullRequestTarget(t *testing.T) {
	for _, rel := range checkYAMLFiles(t) {
		if strings.Contains(checkFile(t, rel), "pull_request_target") {
			t.Errorf("%s names pull_request_target", rel)
		}
	}
	root := filepath.Join(repoRoot(t), "check")
	sh, _ := os.ReadFile(filepath.Join(root, "run", "run.sh"))
	if strings.Contains(string(sh), "pull_request_target") {
		t.Error("run.sh names pull_request_target")
	}
}

var (
	usesLine   = regexp.MustCompile(`^\s*(?:-\s*)?uses:\s*(\S+)(.*)$`)
	pinnedUses = regexp.MustCompile(`^[\w.-]+/[\w./-]+@[0-9a-f]{40}$`)
	ownAction  = regexp.MustCompile(`^ljammula/buildgate/check/(checkout|run|verdict)@<sha>$`)
)

func TestEveryCheckActionIsPinnedToACommit(t *testing.T) {
	seen := 0
	for _, rel := range checkYAMLFiles(t) {
		template := strings.HasPrefix(rel, "workflow-templates/")
		for i, line := range strings.Split(checkFile(t, rel), "\n") {
			m := usesLine.FindStringSubmatch(line)
			if m == nil || strings.HasPrefix(strings.TrimSpace(line), "#") {
				continue
			}
			seen++
			ref, rest := m[1], strings.TrimSpace(m[2])
			switch {
			case template && ownAction.MatchString(ref):
				// The template's own placeholder, explained in check/README.md.
			case pinnedUses.MatchString(ref) && strings.HasPrefix(rest, "# v"):
				// A full commit SHA with its version in a trailing comment.
			default:
				t.Errorf("%s:%d: %q is not pinned to a 40-character commit with a version comment", rel, i+1, strings.TrimSpace(line))
			}
		}
	}
	if seen < 10 {
		t.Errorf("found only %d uses: lines under check/", seen)
	}
}

func verdictSteps(t *testing.T) []step { return loadAction(t, "verdict/action.yml").Runs.Steps }

func TestVerdictActionChecksOutNoPullRequestRef(t *testing.T) {
	steps := verdictSteps(t)
	checkouts := 0
	for _, s := range steps {
		if strings.HasPrefix(s.Uses, "actions/checkout@") {
			checkouts++
			if _, ok := s.With["ref"]; ok || s.With["persist-credentials"] != false {
				t.Errorf("checkout step %q: with = %v, want no ref and persist-credentials: false", s.Name, s.With)
			}
		}
	}
	if checkouts != 1 || !strings.HasPrefix(steps[0].Uses, "actions/checkout@") {
		t.Errorf("want one checkout, as the first step; got %d", checkouts)
	}
	text := codeLines(checkFile(t, "verdict/action.yml"))
	for _, bad := range []string{"github.event.pull_request", "github.head_ref", "refs/pull/${PR}/merge", "/merge"} {
		if strings.Contains(text, bad) {
			t.Errorf("the verdict action mentions %q", bad)
		}
	}
	for _, m := range regexp.MustCompile(`refs/pull/\S+`).FindAllString(text, -1) {
		if !strings.HasSuffix(strings.TrimRight(m, `"\`), "/head:refs/bg/pr-head") {
			t.Errorf("the verdict action names %q, which is not a fetch of a pull request head", m)
		}
	}
	if re := regexp.MustCompile(`\bgit\s+(checkout|switch|worktree|merge|pull|clone|restore|reset)\b`); re.MatchString(text) {
		t.Errorf("the verdict action runs git to move a tree: %s", re.FindString(text))
	}
}

type gitInvocation struct {
	Sub  string
	Args []string
}

var gitWord = regexp.MustCompile(`(?:^|[\s;&|(/])git(?:\s|$)`)

// shellWords reads the words of one simple command from the start of s: it
// stops at an unescaped newline or at ; | & < > ) outside quotes, joins a
// backslash-newline, and drops quotes.
func shellWords(s string) []string {
	var words []string
	var cur strings.Builder
	in, quote := false, byte(0)
	flush := func() {
		if in {
			words = append(words, cur.String())
			cur.Reset()
			in = false
		}
	}
	for i := 0; i < len(s); i++ {
		c := s[i]
		switch {
		case quote != 0:
			if c == quote {
				quote = 0
			} else {
				cur.WriteByte(c)
			}
		case c == '\\' && i+1 < len(s):
			i++
			if s[i] != '\n' {
				cur.WriteByte(s[i])
				in = true
			}
		case c == '"' || c == '\'':
			quote, in = c, true
		case c == ' ' || c == '\t':
			flush()
		case strings.IndexByte("\n;|&<>)", c) >= 0:
			flush()
			return words
		default:
			cur.WriteByte(c)
			in = true
		}
	}
	flush()
	return words
}

// parseGitCalls finds every git invocation in text, skipping its global
// options (-c k=v, -C dir, anything starting with a dash) to the subcommand.
// A call it cannot parse is an error.
func parseGitCalls(text string) ([]gitInvocation, error) {
	var out []gitInvocation
	for _, loc := range gitWord.FindAllStringIndex(text, -1) {
		if text[loc[1]-1] == '\n' || loc[1] >= len(text) {
			return out, errors.New("a git call whose subcommand is not on its line")
		}
		w := shellWords(text[loc[1]-1:])
		i := 0
		for i < len(w) && strings.HasPrefix(w[i], "-") {
			if w[i] == "-c" || w[i] == "-C" {
				i++
			}
			i++
		}
		if i >= len(w) || strings.ContainsAny(w[i], "$`(") {
			return out, fmt.Errorf("a git call it cannot parse: %q", strings.TrimSpace(text[loc[0]:min(len(text), loc[1]+60)]))
		}
		out = append(out, gitInvocation{Sub: w[i], Args: w[i+1:]})
	}
	return out, nil
}

// gitProblems lists what is wrong with the git calls in text: a subcommand
// outside fetch, diff and rev-parse, a diff without its safety flags, a call
// it cannot parse.
func gitProblems(text string) []string {
	var problems []string
	calls, err := parseGitCalls(codeLines(text))
	if err != nil {
		problems = append(problems, err.Error())
	}
	for _, c := range calls {
		switch c.Sub {
		case "fetch", "rev-parse":
		case "diff":
			for _, flag := range []string{"--no-ext-diff", "--no-textconv", "--no-renames", "-z"} {
				if !slices.Contains(c.Args, flag) {
					problems = append(problems, "git diff lacks "+flag)
				}
			}
		default:
			problems = append(problems, "git "+c.Sub)
		}
	}
	return problems
}

func TestVerdictActionRunsGitOnlyToFetchAndDiff(t *testing.T) {
	used := map[string]bool{}
	for _, s := range verdictSteps(t) {
		for _, p := range gitProblems(s.Run) {
			t.Errorf("step %q: %s", s.Name, p)
		}
		calls, _ := parseGitCalls(codeLines(s.Run))
		for _, c := range calls {
			used[c.Sub] = true
		}
	}
	if !used["fetch"] || !used["diff"] {
		t.Errorf("git used: %v, want fetch and diff", used)
	}
	for _, bad := range []string{
		"git -C . checkout x",
		"git --no-pager switch x",
		"git -c a=b -C d worktree add x",
		"git --git-dir=x merge y",
		"git\n",
		"git $CMD x",
		"git diff --raw a b",
		"x && git show HEAD:f",
	} {
		if len(gitProblems(bad)) == 0 {
			t.Errorf("%q passes the git check", bad)
		}
	}
	if p := gitProblems("git -c 'k=v w' --no-pager fetch --no-tags origin x\ngit diff --raw -z --no-renames --no-ext-diff --no-textconv a...b > out"); len(p) != 0 {
		t.Errorf("good calls refused: %v", p)
	}
}

func TestVerdictActionDownloadsOutsideTheWorkspace(t *testing.T) {
	downloads := 0
	for _, s := range verdictSteps(t) {
		if strings.HasPrefix(s.Uses, "actions/download-artifact@") {
			downloads++
			p, _ := s.With["path"].(string)
			if !strings.HasPrefix(p, "${{ runner.temp }}/bg-in/") || strings.Contains(p, "..") {
				t.Errorf("download %q goes to %q, not under runner.temp/bg-in", s.Name, p)
			}
		}
	}
	if downloads != 2 {
		t.Errorf("%d download steps, want 2 (base and head)", downloads)
	}
	text := checkFile(t, "verdict/action.yml")
	if strings.Contains(text, "github.workspace") || strings.Contains(text, "GITHUB_WORKSPACE") {
		t.Error("the verdict action names the workspace")
	}
	for _, want := range []string{"62914560", "size_in_bytes", `-in "$RUNNER_TEMP/bg-in"`} {
		if !strings.Contains(text, want) {
			t.Errorf("the verdict action lacks %q (the 60 MiB check, or prcheck reading the download)", want)
		}
	}
}

func TestVerdictActionPostsTheStatusLast(t *testing.T) {
	steps := verdictSteps(t)
	last := steps[len(steps)-1]
	if !strings.Contains(last.Run, "statuses/$HEAD_SHA") || !strings.Contains(last.Run, "context=buildgate/check") {
		t.Fatalf("the last step %q does not post the status: %s", last.Name, last.Run)
	}
	if last.Env["GH_TOKEN"] != "${{ inputs.status-token }}" {
		t.Errorf("the status uses token %q, want inputs.status-token", last.Env["GH_TOKEN"])
	}
	if !strings.Contains(last.Run, "state=error") {
		t.Error("the status step does not post error when the check could not run")
	}
	for i, s := range steps[:len(steps)-1] {
		if strings.Contains(s.Run, "statuses/") {
			t.Errorf("step %d %q writes a status before the last step", i, s.Name)
		}
	}
	// The status follows the record: evidence upload, attestation, comment.
	idx := map[string]int{}
	for i, s := range steps {
		switch {
		case s.Name == "Upload the evidence record":
			idx["evidence"] = i
		case s.ID == "attest":
			idx["attest"] = i
		case s.ID == "render":
			idx["render"] = i
		case s.ID == "comment":
			idx["comment"] = i
		case s.Name == "Keep the comment ID":
			idx["keep"] = i
		}
	}
	order := []string{"evidence", "attest", "render", "comment", "keep"}
	for i, name := range order {
		if _, ok := idx[name]; !ok {
			t.Fatalf("no %s step", name)
		}
		if i > 0 && idx[name] <= idx[order[i-1]] {
			t.Errorf("%s step is not after the %s step", name, order[i-1])
		}
	}
	if idx["keep"] >= len(steps)-1 {
		t.Error("the status is not after the comment")
	}
}

// runScript runs check/run/run.sh in workspace with the given environment and
// returns the result directory.
func runScript(t *testing.T, workspace, side, verify, reports string, extraEnv ...string) string {
	t.Helper()
	for _, tool := range []string{"bash", "jq"} {
		if _, err := exec.LookPath(tool); err != nil {
			t.Skipf("%s is not installed", tool)
		}
	}
	out := filepath.Join(t.TempDir(), "bg-result-"+side)
	cmd := exec.Command("bash", filepath.Join(repoRoot(t), "check", "run", "run.sh"))
	cmd.Dir = workspace
	cmd.Env = append(os.Environ(), "BG_SIDE="+side, "BG_VERIFY="+verify, "BG_REPORTS="+reports, "BG_OUT="+out,
		"BG_MERGE_SHA=m1", "BG_BASE_SHA=b1", "BG_HEAD_SHA=h1", "RUNNER_OS=Linux", "RUNNER_TEMP="+t.TempDir())
	cmd.Env = append(cmd.Env, extraEnv...)
	if b, err := cmd.CombinedOutput(); err != nil {
		t.Fatalf("run.sh exited non-zero (it must always exit 0): %v\n%s", err, b)
	}
	return out
}

func readFile(t *testing.T, p string) string {
	t.Helper()
	b, err := os.ReadFile(p)
	if err != nil {
		t.Fatal(err)
	}
	return string(b)
}

func TestRunScriptRecordsExitStatusAndReports(t *testing.T) {
	ws := t.TempDir()
	if err := os.MkdirAll(filepath.Join(ws, "build", "xml"), 0o755); err != nil {
		t.Fatal(err)
	}
	if err := os.WriteFile(filepath.Join(ws, "build", "xml", "TEST-a.xml"), []byte(`<testsuite><testcase classname="c" name="n"/></testsuite>`), 0o644); err != nil {
		t.Fatal(err)
	}
	verify := `test -z "$(ls -A "$BG_REPORT_DIR")" || exit 9
case "$BG_REPORT_DIR" in "` + ws + `"*) exit 8;; esac
echo '{"Action":"pass","Package":"p","Test":"A"}' > "$BG_REPORT_DIR/go.json"
echo hello
exit 0`
	out := runScript(t, ws, "base", verify, "build/**/TEST-*.xml\n../escape\n")

	var meta Meta
	if err := json.Unmarshal([]byte(readFile(t, filepath.Join(out, "meta.json"))), &meta); err != nil {
		t.Fatal(err)
	}
	if meta.Schema != 1 || meta.Side != "base" || meta.MergeSHA != "m1" || meta.BaseSHA != "b1" || meta.HeadSHA != "h1" ||
		meta.Verify != verify || meta.RunnerOS != "Linux" || meta.Truncated || len(meta.Runs) != 1 || meta.Runs[0].Exit != 0 {
		t.Errorf("meta = %+v", meta)
	}
	if got := readFile(t, filepath.Join(out, "reports", "go.json")); !strings.Contains(got, `"Test":"A"`) {
		t.Errorf("reports/go.json = %q", got)
	}
	if got := readFile(t, filepath.Join(out, "reports", "_workspace", "build", "xml", "TEST-a.xml")); !strings.Contains(got, "testcase") {
		t.Errorf("the globbed report was not copied: %q", got)
	}
	if got := readFile(t, filepath.Join(out, "log.tail")); !strings.Contains(got, "hello") {
		t.Errorf("log.tail = %q", got)
	}
	if _, err := os.Stat(filepath.Join(out, "reports.2")); err == nil {
		t.Error("a base leg ran twice")
	}
	leg, err := ReadLeg(out, "base")
	if err != nil {
		t.Fatalf("prcheck cannot read the leg run.sh wrote: %v", err)
	}
	if o, ok := leg.Launches[0].Tests["p/A"]; !ok || o != Pass {
		t.Errorf("tests = %v", leg.Launches[0].Tests)
	}
	if _, ok := leg.Launches[0].Tests["c::n"]; !ok {
		t.Errorf("the globbed JUnit report was not read: %v", leg.Launches[0].Tests)
	}
}

func TestRunScriptRunsARedHeadTwice(t *testing.T) {
	count := filepath.Join(t.TempDir(), "count")
	verify := `echo x >> "$BG_COUNT"
echo '{"Action":"fail","Package":"p","Test":"A"}' > "$BG_REPORT_DIR/go.json"
seq 1 300
exit 3`
	out := runScript(t, t.TempDir(), "head", verify, "", "BG_COUNT="+count)
	if n := strings.Count(readFile(t, count), "x"); n != 2 {
		t.Errorf("verify ran %d times on a red head, want 2", n)
	}
	var meta Meta
	if err := json.Unmarshal([]byte(readFile(t, filepath.Join(out, "meta.json"))), &meta); err != nil {
		t.Fatal(err)
	}
	if len(meta.Runs) != 2 || meta.Runs[0].Exit != 3 || meta.Runs[1].Exit != 3 {
		t.Errorf("runs = %+v, want two with exit 3", meta.Runs)
	}
	if got := readFile(t, filepath.Join(out, "reports.2", "go.json")); !strings.Contains(got, "fail") {
		t.Errorf("reports.2/go.json = %q", got)
	}
	tail := strings.Split(strings.TrimSpace(readFile(t, filepath.Join(out, "log.tail"))), "\n")
	if len(tail) != 200 || tail[len(tail)-1] != "300" {
		t.Errorf("log.tail has %d lines ending %q, want the last 200", len(tail), tail[len(tail)-1])
	}
	if _, err := ReadLeg(out, "head"); err != nil {
		t.Errorf("prcheck cannot read the head leg: %v", err)
	}

	// A green head and a red base each run once.
	green := runScript(t, t.TempDir(), "head", "exit 0", "")
	if _, err := os.Stat(filepath.Join(green, "reports.2")); err == nil {
		t.Error("a green head ran twice")
	}
	base := runScript(t, t.TempDir(), "base", "exit 1", "", "BG_COUNT="+count)
	var bm Meta
	if err := json.Unmarshal([]byte(readFile(t, filepath.Join(base, "meta.json"))), &bm); err != nil || len(bm.Runs) != 1 || bm.Runs[0].Exit != 1 {
		t.Errorf("red base meta = %+v, %v", bm, err)
	}
}

func TestRunScriptCapsTheReportsItCopies(t *testing.T) {
	verify := `for i in $(seq 1 205); do echo "{}" > "$BG_REPORT_DIR/r$i.json"; done; ln -s /etc/passwd "$BG_REPORT_DIR/link.json"`
	out := runScript(t, t.TempDir(), "base", verify, "")
	var meta Meta
	if err := json.Unmarshal([]byte(readFile(t, filepath.Join(out, "meta.json"))), &meta); err != nil {
		t.Fatal(err)
	}
	entries, _ := os.ReadDir(filepath.Join(out, "reports"))
	if len(entries) != 200 || !meta.Truncated {
		t.Errorf("%d report files copied, truncated=%v; want 200 and true", len(entries), meta.Truncated)
	}
	if _, err := os.Lstat(filepath.Join(out, "reports", "link.json")); err == nil {
		t.Error("a symbolic link was copied")
	}
	if _, err := ReadLeg(out, "base"); err != nil {
		t.Errorf("a capped leg must stay readable: %v", err)
	}
}

func TestVerdictActionFindsAForkPullRequestAndPostsNothingOutsideTheDefaultBranch(t *testing.T) {
	var pre step
	for _, s := range verdictSteps(t) {
		if s.ID == "pre" {
			pre = s
		}
	}
	if !strings.Contains(pre.Run, `repos/$REPO/pulls?state=open`) || strings.Contains(pre.Run, "commits/") {
		t.Errorf("the pull request is not found from the open pull requests of the repository:\n%s", pre.Run)
	}
	for _, want := range []string{
		`.head.sha == $sha and .base.repo.full_name == $repo`, // every match counts toward open_prs
		`select(.base.ref == $b)`,                             // the one judged is into the default branch
		`--arg b "$DEFAULT_BRANCH"`,
		`echo "proceed=false"`, // none into the default branch: nothing is posted
	} {
		if !strings.Contains(pre.Run, want) {
			t.Errorf("the lookup lacks %q", want)
		}
	}
	if pre.Env["DEFAULT_BRANCH"] != "${{ github.event.repository.default_branch }}" {
		t.Errorf("the default branch is %q", pre.Env["DEFAULT_BRANCH"])
	}
}

func TestVerdictActionTakesTheHeadCommitFromTheEventOnly(t *testing.T) {
	n := 0
	for _, s := range verdictSteps(t) {
		if v, ok := s.Env["HEAD_SHA"]; ok {
			n++
			if v != "${{ github.event.workflow_run.head_sha }}" {
				t.Errorf("step %q sets HEAD_SHA to %q", s.Name, v)
			}
		}
		if regexp.MustCompile(`\bHEAD_SHA=`).MatchString(s.Run) {
			t.Errorf("step %q assigns HEAD_SHA", s.Name)
		}
	}
	if n < 5 {
		t.Errorf("only %d steps take HEAD_SHA from the event", n)
	}
}

func TestVerdictActionDownloadsALegOnlyWhenItsSizeCheckPassed(t *testing.T) {
	steps := verdictSteps(t)
	for _, s := range steps {
		if s.ID != "pre" {
			continue
		}
		for _, want := range []string{`.expired == false and .size_in_bytes <= 62914560`, `base_ok=$(ok bg-result-base)`, `head_ok=$(ok bg-result-head)`} {
			if !strings.Contains(s.Run, want) {
				t.Errorf("the size check lacks %q", want)
			}
		}
	}
	for _, s := range steps {
		if !strings.HasPrefix(s.Uses, "actions/download-artifact@") {
			continue
		}
		leg := strings.TrimPrefix(s.With["name"].(string), "bg-result-")
		if !strings.Contains(s.If, "steps.pre.outputs."+leg+"_ok == 'true'") || !strings.Contains(s.If, "steps.pre.outputs.proceed == 'true'") {
			t.Errorf("download of %s is not conditioned on its size check: %q", leg, s.If)
		}
	}
}

func TestVerdictActionPostsNothingForAMovedHeadAndErrorsWhenItsLookupFails(t *testing.T) {
	steps := verdictSteps(t)
	last := steps[len(steps)-1]
	for _, want := range []string{"steps.pre.outcome == 'failure'", "steps.still.outputs.current != 'false'"} {
		if !strings.Contains(last.If, want) {
			t.Errorf("the status condition lacks %q: %s", want, last.If)
		}
	}
	stillAt, commentAt := -1, -1
	for i, s := range steps {
		switch s.ID {
		case "still":
			stillAt = i
			if !strings.Contains(s.Run, `.head.sha`) {
				t.Error("the head check does not read the pull request's head")
			}
		case "comment", "prior":
			if commentAt < 0 {
				commentAt = i
			}
			if !strings.Contains(s.If, "steps.still.outputs.current == 'true'") {
				t.Errorf("step %q is not conditioned on the head being current", s.Name)
			}
		}
	}
	if stillAt < 0 || stillAt > commentAt {
		t.Error("the head is not re-checked before the comment")
	}
	g := loadWorkflow(t, "workflow-templates/buildgate-verdict.yml").Jobs["verdict"]
	if g.Concurrency.Group != "buildgate-verdict-${{ github.event.workflow_run.head_sha }}" || g.Concurrency.Cancel {
		t.Errorf("verdict concurrency = %+v", g.Concurrency)
	}
}

func TestRunScriptSharesOneByteBudgetAcrossLaunchesAndBoundsTheLog(t *testing.T) {
	count := filepath.Join(t.TempDir(), "count")
	verify := `echo x >> "$BG_COUNT"
for i in 1 2 3; do head -c 400 /dev/zero > "$BG_REPORT_DIR/r$i.bin"; done
head -c 2000000 /dev/zero | tr '\0' x
exit 1`
	out := runScript(t, t.TempDir(), "head", verify, "", "BG_COUNT="+count, "BG_MAX_BYTES=1000")
	total := 0
	for _, d := range []string{"reports", "reports.2"} {
		entries, _ := os.ReadDir(filepath.Join(out, d))
		for _, e := range entries {
			fi, _ := e.Info()
			total += int(fi.Size())
		}
	}
	var meta Meta
	if err := json.Unmarshal([]byte(readFile(t, filepath.Join(out, "meta.json"))), &meta); err != nil {
		t.Fatal(err)
	}
	if total > 1000 || total < 800 || !meta.Truncated {
		t.Errorf("%d report bytes copied across both launches, truncated=%v; want at most 1000 and true", total, meta.Truncated)
	}
	if fi, err := os.Stat(filepath.Join(out, "log.tail")); err != nil || fi.Size() > 1<<20 {
		t.Errorf("log.tail: %v, %v", fi, err)
	}
}

func TestVerdictActionErrorsOnACancelledRun(t *testing.T) {
	steps := verdictSteps(t)
	for _, s := range steps {
		if s.ID == "prcheck" && (!strings.Contains(s.If, "github.event.workflow_run.conclusion != 'cancelled'") ||
			!strings.Contains(s.If, "github.event.workflow_run.conclusion != 'timed_out'")) {
			t.Errorf("Decide runs on a cancelled or timed-out run, whose legs may be partial: if %q", s.If)
		}
		if s.ID == "still" && !strings.Contains(s.If, "github.event.workflow_run.conclusion == 'timed_out'") {
			t.Errorf("a cancelled run's status is posted without checking the head is current: if %q", s.If)
		}
	}
	last := steps[len(steps)-1]
	if last.Env["RUN_CONCLUSION"] != "${{ github.event.workflow_run.conclusion }}" || !strings.Contains(last.Run, `"$RUN_CONCLUSION" = cancelled`) ||
		!strings.Contains(last.Run, `"$RUN_CONCLUSION" = timed_out`) {
		t.Errorf("the status step does not say a cancelled run is the cause: env %v", last.Env)
	}
	if strings.Contains(last.If, "cancelled") {
		t.Errorf("the status step is skipped for a cancelled run: %s", last.If)
	}
}
