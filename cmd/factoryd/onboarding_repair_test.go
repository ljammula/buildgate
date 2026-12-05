package main

import (
	"context"
	"encoding/json"
	"errors"
	"fmt"
	"os"
	"path/filepath"
	"slices"
	"strings"
	"testing"
	"time"
	"unicode"

	"buildgate/internal/hostcontrol"
	"buildgate/internal/projectconfig"
	"buildgate/internal/run"
	"buildgate/internal/sandbox"
	"buildgate/internal/sandbox/sandboxtest"
	"buildgate/internal/toolchain"
)

// The setup agent's revisions in the tests below.
const (
	revisionA = `{"verify_command": "python3 -m pytest -q -p no:cacheprovider", "setup": ["pip install -e .[tests]"]}`
	revisionB = `{"verify_command": "python3 -m pytest -q --deselect tests/test_pty.py::test_spawn", "setup": ["pip install -e .[tests]", "pip install pexpect"], "excluded": ["tests/test_pty.py::test_spawn"]}`
	revisionC = `{"verify_command": "python3 -m pytest -q -x", "setup": ["pip install -e ."]}`
)

// launchWrites makes the fixture's sandbox launches stand in for the
// drafting model and then the setup agent: launch n writes launches[n-1]'s
// files into the job's scratch directory, and a launch past the list writes
// nothing.
func (f *onboardingFixture) launchWrites(launches ...map[string]string) {
	n := 0
	f.runtime.Run = func(req sandbox.SandboxRequest) {
		n++
		if n <= len(launches) {
			draftJobWrites(f.t, launches[n-1])(req)
		}
	}
}

// repairLaunches is the sandbox requests that ran the setup agent.
func (f *onboardingFixture) repairLaunches() []sandbox.SandboxRequest {
	var out []sandbox.SandboxRequest
	for _, req := range f.runtime.Requests() {
		if slices.Contains(req.Command, "--repair-file") {
			out = append(out, req)
		}
	}
	return out
}

// scriptBaselines makes the fixture's baseline checks pass or fail in turn
// (a check past the list passes), each leaving the record the real check
// leaves: a failure goes through finishBaselineCheck with a halted run.
func (f *onboardingFixture) scriptBaselines(pass ...bool) {
	f.scriptBaselinesHalting(run.HaltReasonBaselineVerifyFailed, pass...)
}

func (f *onboardingFixture) scriptBaselinesHalting(reason string, pass ...bool) {
	fakeHostOf(f.dp).baselineCheckFn = func(args []string) error {
		f.baseline = append(f.baseline, args)
		if f.onBaseline != nil {
			f.onBaseline()
		}
		n, commit := len(f.baseline), argAfter(args, "-baseline-commit")
		if n <= len(pass) && !pass[n-1] {
			return f.failBaselineAt(commit, n, reason)
		}
		return recordPassedBaseline(f.dp, f.dataDir, f.repo, commit, "go test ./...", "go test ./...", baselineResults{Verify: "passed in 3s", FullSuite: "passed in 9s"}, time.Now())
	}
}

// failBaselineAt ends check n on commit as the real check does when it
// halts with reason: a halted run in its own directory, finished by
// finishBaselineCheck with the real failure recorder.
func (f *onboardingFixture) failBaselineAt(commit string, n int, reason string) error {
	checkDir := filepath.Join(f.dataDir, baselineChecksDir, fmt.Sprintf("check-%d", n))
	dataDir := filepath.Join(checkDir, "data")
	r := &run.Run{ID: fmt.Sprintf("baseline-check-%d", n), State: run.StateHalted, HaltReasonCode: reason}
	if err := r.Save(dataDir); err != nil {
		f.t.Fatal(err)
	}
	logPath := filepath.Join(checkDir, "verify.log")
	if err := os.WriteFile(logPath, []byte("FAILED tests/test_pty.py::test_spawn - OSError: out of pty devices\n"), 0o600); err != nil {
		f.t.Fatal(err)
	}
	verify := &run.BaselineVerify{Command: "python3 -m pytest -q", BaseSHA: commit, ExitCode: 1, FailingTests: []string{"tests/test_pty.py::test_spawn"}, FailingCount: 2, LogPath: logPath}
	if len(f.leftPaths) > 0 {
		// The command passed and left paths the repository does not ignore.
		verify = &run.BaselineVerify{Command: "npm test", BaseSHA: commit, Passed: true, LeftOutOfScope: f.leftPaths, LeftOutOfScopeCount: len(f.leftPaths), LogPath: logPath}
	}
	if err := run.SaveBaselineVerify(run.Dir(dataDir, r.ID), verify); err != nil {
		f.t.Fatal(err)
	}
	captureStderr(f.t, func() {
		finishBaselineCheck(checkDir, nil, func(rec *failedBaselineRecord) error {
			return recordFailedBaseline(f.dataDir, f.repo, commit, rec, time.Now())
		})
	})
	return fmt.Errorf("baseline check failed; its logs are in %s", checkDir)
}

// lastPrintedHash is the last candidate hash the flow printed.
func (f *onboardingFixture) lastPrintedHash() string {
	f.t.Helper()
	const marker = "candidate sha256: "
	i := strings.LastIndex(f.out.String(), marker)
	if i < 0 {
		f.t.Fatalf("no candidate hash in the output:\n%s", f.out)
	}
	return strings.Fields(f.out.String()[i+len(marker):])[0]
}

// repairOnboarding is a Python repository with neither file at HEAD whose
// drafting model drafts AGENTS.md and proposes testProposal, and whose setup
// agent then writes each of revisions in turn.
func repairOnboarding(t *testing.T, revisions ...string) (*onboardingFixture, onboardingConfig) {
	t.Helper()
	f, cfg := proposalOnboarding(t, pythonRepoFiles, nil)
	launches := []map[string]string{{"AGENTS.md": onboardingTestAgents, agentsDraftProposalName: testProposal}}
	for _, r := range revisions {
		launches = append(launches, map[string]string{agentsDraftProposalName: r})
	}
	f.launchWrites(launches...)
	return f, cfg
}

// runInteractive runs the flow with answers typed at its prompts.
func (f *onboardingFixture) runInteractive(cfg onboardingConfig, answers string) (onboardingOutcome, error) {
	cfg.Interactive = true
	return newOnboarding(f.dp, cfg, newQuickstartPrompter(strings.NewReader(answers)), f.out).run(context.Background())
}

// requireRepairStopped checks a repair that ended without a pull request:
// the baseline failure is the error, nothing was pushed or opened, no local
// branch is left, and the candidate is kept.
func (f *onboardingFixture) requireRepairStopped(err error, why string) {
	f.t.Helper()
	if err == nil || !strings.Contains(err.Error(), "baseline check failed") {
		f.t.Fatalf("err = %v, want the baseline failure", err)
	}
	if !strings.Contains(f.out.String(), "The setup agent did not make the baseline check pass ("+why) {
		f.t.Errorf("output does not say %q:\n%s", why, f.out)
	}
	if f.opener.called || f.pushes != 0 {
		f.t.Error("a repair that did not pass pushed or opened a pull request")
	}
	if f.branchExists() {
		f.t.Error("the onboarding branch is left after the repair stopped")
	}
	if _, err := os.Stat(filepath.Join(f.candidateDir(), projectconfig.FileName)); err != nil {
		f.t.Errorf("the candidate was not kept: %v", err)
	}
}

// TestOnboardingRepairsAFailedBaselineWithinThreeTries: red, red, green: the
// setup agent is launched twice, each given the failed check; the revision
// that passed is the committed candidate, the operator is asked once more,
// for its bytes, and the pull request says how many revisions there were.
func TestOnboardingRepairsAFailedBaselineWithinThreeTries(t *testing.T) {
	f, cfg := repairOnboarding(t, revisionA, revisionB)
	f.scriptBaselines(false, false, true)
	out, err := f.runInteractive(cfg, "y\ny\n")
	if err != nil || out.PRURL != f.opener.url || !out.Approved {
		t.Fatalf("outcome %+v, err %v\n%s", out, err, f.out)
	}
	if n := len(f.repairLaunches()); n != 2 {
		t.Fatalf("%d setup agent launches, want 2", n)
	}
	if len(f.baseline) != 3 || out.RepairTries != 2 {
		t.Errorf("baseline checks = %d, repair tries = %d; want 3 and 2", len(f.baseline), out.RepairTries)
	}
	committed, found, err := projectconfig.LoadAt(f.repo, out.Commit)
	if err != nil || !found || !strings.Contains(committed.VerifyCommand, "--deselect tests/test_pty.py::test_spawn") || !slices.Contains(committed.Setup, "pip install pexpect") {
		t.Fatalf("committed .factory.yml = %+v, %v, %v; want the second revision", committed, found, err)
	}
	if argAfter(f.baseline[2], "-baseline-commit") != out.Commit || f.opener.calledHeadSHA != out.Commit {
		t.Errorf("the pull request's commit %s is not the one whose check passed %v", f.opener.calledHeadSHA, f.baseline[2])
	}
	if n := strings.Count(f.out.String(), "[y/N]"); n != 2 {
		t.Errorf("%d approvals asked, want 2: the candidate, then the revised bytes", n)
	}
	if !strings.Contains(f.out.String(), "The failed baseline named 2 tests; the proposal excludes 1.") {
		t.Errorf("the count line is missing:\n%s", f.out)
	}
	if !strings.Contains(f.opener.calledBody, "verify_command and setup were revised 2 time(s) by the setup agent after the baseline failed") {
		t.Errorf("pull request body:\n%s", f.opener.calledBody)
	}
}

// TestOnboardingPullRequestNamesExcludedTests: the tests a revision excludes
// are comment lines in the committed .factory.yml, a list in the pull request
// body, and in the baseline record.
func TestOnboardingPullRequestNamesExcludedTests(t *testing.T) {
	f, cfg := repairOnboarding(t, revisionB)
	f.scriptBaselines(false, true)
	out, err := f.runInteractive(cfg, "y\ny\n")
	if err != nil || out.PRURL == "" {
		t.Fatalf("outcome %+v, err %v", out, err)
	}
	const name = "tests/test_pty.py::test_spawn"
	if got := f.git("show", out.Commit+":"+projectconfig.FileName); !strings.Contains(got, factoryYMLExcludedPrefix+name) {
		t.Errorf("committed .factory.yml lacks the exclusion comment:\n%s", got)
	}
	if !strings.Contains(f.opener.calledBody, "- `"+name+"`") || !strings.Contains(f.opener.calledBody, "failing on the base commit in the sandbox") {
		t.Errorf("pull request body does not name the excluded test:\n%s", f.opener.calledBody)
	}
	rec, err := readBaselineRecord(f.dataDir, f.repo)
	if err != nil || !slices.Equal(rec.Excluded, []string{name}) || rec.Commit != out.Commit {
		t.Errorf("baseline record = %+v, %v", rec, err)
	}
}

// TestOnboardingRepairStopsAtTheBudget: the setup agent's tries share 45
// minutes from the first failed check, on the clock dp gives; each job's
// budget is what is left, and none starts when less than the 2-minute floor is.
func TestOnboardingRepairStopsAtTheBudget(t *testing.T) {
	f, cfg := repairOnboarding(t, revisionA, revisionB, revisionC)
	clock := time.Date(2026, 12, 1, 9, 0, 0, 0, time.UTC)
	fakeHostOf(f.dp).nowFn = func() time.Time { return clock }
	f.onBaseline = func() { clock = clock.Add(30 * time.Minute) }
	f.scriptBaselines(false, false, false, false)
	_, err := f.runInteractive(cfg, "y\n")
	f.requireRepairStopped(err, "under 2 minutes of its 45-minute budget were left")
	launches := f.repairLaunches()
	if len(launches) != 2 || len(f.baseline) != 3 {
		t.Fatalf("%d setup agent launches, %d checks; want 2 and 3", len(launches), len(f.baseline))
	}
	if first := strings.Join(launches[0].Command, " "); !strings.Contains(first, fmt.Sprintf("--timeout-minutes %d", agentsDraftTimeoutMinutes)) {
		t.Errorf("first repair job = %s, want the first draft's %d minutes", first, agentsDraftTimeoutMinutes)
	}
	if second := strings.Join(launches[1].Command, " "); !strings.Contains(second, "--timeout-minutes 15") {
		t.Errorf("second job = %s, want the 15 minutes left", second)
	}
}

// TestOnboardingRepairStopsAfterThreeTries: three revisions that all fail
// end the loop, with every failed check's logs named.
func TestOnboardingRepairStopsAfterThreeTries(t *testing.T) {
	f, cfg := repairOnboarding(t, revisionA, revisionB, revisionC, revisionA)
	f.scriptBaselines(false, false, false, false, true)
	_, err := f.runInteractive(cfg, "y\n")
	f.requireRepairStopped(err, "3 revisions did not pass")
	if n := len(f.repairLaunches()); n != onboardingRepairMaxTries || len(f.baseline) != 4 {
		t.Errorf("%d setup agent launches, %d checks; want 3 and 4", n, len(f.baseline))
	}
	for n := 1; n <= 4; n++ {
		if dir := filepath.Join(f.dataDir, baselineChecksDir, fmt.Sprintf("check-%d", n)); !strings.Contains(f.out.String(), dir) {
			t.Errorf("output does not name %s", dir)
		}
	}
	// The approved candidate is put back; the last revision is kept beside it.
	kept, err := os.ReadFile(filepath.Join(f.candidateDir(), projectconfig.FileName))
	if err != nil || !strings.Contains(string(kept), `verify_command: "python3 -m pytest -q"`) || factoryYMLRevision(kept) != 0 {
		t.Errorf("kept candidate = %s, %v; want the approved one", kept, err)
	}
	last := filepath.Join(f.candidateDir(), onboardingLastRevisionName)
	if body, err := os.ReadFile(last); err != nil || factoryYMLRevision(body) != 3 || !strings.Contains(f.out.String(), last) {
		t.Errorf("last revision %s = %q, %v; want revision 3, named in the output", last, body, err)
	}
}

// TestOnboardingRepairStopsOnARepeatedProposal: a revision equal to one this
// onboarding already tried, the approved candidate's included, ends the loop.
func TestOnboardingRepairStopsOnARepeatedProposal(t *testing.T) {
	for name, tc := range map[string]struct {
		revisions []string
		launches  int
		checks    int
	}{
		"the candidate's own":   {[]string{testProposal}, 1, 1},
		"an earlier revision's": {[]string{revisionA, revisionA}, 2, 2},
	} {
		t.Run(name, func(t *testing.T) {
			f, cfg := repairOnboarding(t, tc.revisions...)
			f.scriptBaselines(false, false, true)
			_, err := f.runInteractive(cfg, "y\n")
			f.requireRepairStopped(err, "it proposed what was already tried")
			if n := len(f.repairLaunches()); n != tc.launches || len(f.baseline) != tc.checks {
				t.Errorf("%d setup agent launches, %d checks; want %d and %d", n, len(f.baseline), tc.launches, tc.checks)
			}
		})
	}
}

// TestOnboardingRepairNeverPushesBeforeTheFinalApproval: the revision that
// passed is committed locally only; nothing is pushed and no pull request
// opens until the operator approves its bytes: an n leaves no branch, and
// under -approve-onboarding the first candidate's hash prints the revision's
// for a rerun, which then opens the pull request for exactly those bytes.
func TestOnboardingRepairNeverPushesBeforeTheFinalApproval(t *testing.T) {
	t.Run("answered n", func(t *testing.T) {
		f, cfg := repairOnboarding(t, revisionA)
		f.scriptBaselines(false, true)
		f.opener.err = errors.New("refused: no pull request before the final approval")
		out, err := f.runInteractive(cfg, "y\nn\n")
		if err != nil || out.Approved || out.PRURL != "" {
			t.Fatalf("outcome %+v, err %v", out, err)
		}
		if f.opener.called || f.pushes != 0 || f.branchExists() {
			t.Error("a revision not approved was pushed, proposed or left on a branch")
		}
		if want := "-approve-onboarding " + f.lastPrintedHash(); !strings.Contains(f.out.String(), want) {
			t.Errorf("output lacks %q:\n%s", want, f.out)
		}
	})
	t.Run("hash mode", repairInHashMode)
}

// repairInHashMode: under -approve-onboarding with the first candidate's
// hash, the revision that passed prints its own hash and opens nothing; the
// rerun with that hash opens the pull request for exactly those bytes.
func repairInHashMode(t *testing.T) {
	f, cfg := repairOnboarding(t, revisionA)
	f.scriptBaselines(false, true, true)
	if _, err := f.run(cfg); err != nil {
		t.Fatal(err)
	}
	first := f.printedHash()
	f.opener.err = errors.New("refused: no pull request before the final approval")
	cfg.ApproveHash = first
	f.out.Reset()
	out, err := f.run(cfg)
	if err != nil || out.Approved || out.PRURL != "" {
		t.Fatalf("approving run: outcome %+v, err %v", out, err)
	}
	if f.opener.called || f.pushes != 0 || f.branchExists() {
		t.Fatal("the revision was pushed or proposed under the first candidate's hash")
	}
	revised := f.lastPrintedHash()
	if revised == first || !strings.Contains(f.out.String(), "The setup agent changed verify_command/setup") {
		t.Fatalf("revised hash %s, first %s:\n%s", revised, first, f.out)
	}
	f.opener.err = nil
	cfg.ApproveHash = revised
	out, err = f.run(cfg)
	if err != nil || out.PRURL == "" {
		t.Fatalf("rerun with the revised hash: outcome %+v, err %v", out, err)
	}
	if len(f.baseline) != 3 || argAfter(f.baseline[2], "-baseline-commit") != out.Commit {
		t.Errorf("baseline checks = %v; want one more on the approved revision's commit", f.baseline)
	}
	committed, _, err := projectconfig.LoadAt(f.repo, out.Commit)
	if err != nil || committed.VerifyCommand != "python3 -m pytest -q -p no:cacheprovider" {
		t.Errorf("committed .factory.yml = %+v, %v", committed, err)
	}
	if n := len(f.repairLaunches()); n != 1 {
		t.Errorf("%d setup agent launches, want 1", n)
	}
	if !strings.Contains(f.opener.calledBody, "revised 1 time(s) by the setup agent") || out.RepairTries != 1 {
		t.Errorf("repair tries %d; pull request body:\n%s", out.RepairTries, f.opener.calledBody)
	}
}

// TestOnboardingRepairKeepsTheApprovedSandboxBlock: every revision's commit
// carries the approved sandbox: block byte for byte; a revision that would
// carry another stops the loop and puts the approved candidate back.
func TestOnboardingRepairKeepsTheApprovedSandboxBlock(t *testing.T) {
	npm := map[string]string{"package.json": "{}\n", "package-lock.json": "{}\n"}
	blockAt := func(f *onboardingFixture, sha string) string {
		cfg, found, err := projectconfig.LoadAt(f.repo, sha)
		if err != nil || !found || cfg.Sandbox == nil {
			t.Fatalf("no sandbox block at %s: %v", sha, err)
		}
		return cfg.Sandbox.SHA256()
	}
	t.Run("kept", func(t *testing.T) {
		f := newOnboardingFixture(t, npm)
		setTestRouteKey(t, "REQUEST_JOB_ROLE_TEST_KEY", "sk-test")
		f.seedAgents(onboardingTestAgents)
		f.launchWrites(map[string]string{agentsDraftProposalName: `{"verify_command": "npm test", "setup": ["npm rebuild"]}`})
		f.scriptBaselines(false, true)
		out, err := f.runInteractive(f.config(), "y\ny\n")
		if err != nil || out.PRURL == "" {
			t.Fatalf("outcome %+v, err %v\n%s", out, err, f.out)
		}
		if first := argAfter(f.baseline[0], "-baseline-commit"); blockAt(f, first) != blockAt(f, out.Commit) {
			t.Error("the revision's commit carries another sandbox block than the approved one")
		}
	})
	t.Run("edited by the operator", func(t *testing.T) {
		f := newOnboardingFixture(t, npm)
		setTestRouteKey(t, "REQUEST_JOB_ROLE_TEST_KEY", "sk-test")
		f.seedAgents(onboardingTestAgents)
		edited := strings.Replace(factoryYMLWithSandbox(f.repo, "npm test"), `install: ["npm ci"]`, `install: ["npm ci --no-audit"]`, 1)
		edited += "# kept: the operator's own note\nfull_suite_command: \"npm run test:all\"\n"
		if !strings.Contains(edited, "--no-audit") {
			t.Fatalf("no install line to edit:\n%s", edited)
		}
		if err := os.WriteFile(filepath.Join(f.candidateDir(), projectconfig.FileName), []byte(edited), 0o644); err != nil {
			t.Fatal(err)
		}
		f.launchWrites(map[string]string{agentsDraftProposalName: `{"verify_command": "npm test -- --runInBand", "setup": ["npm rebuild"]}`})
		f.scriptBaselines(false, true)
		out, err := f.runInteractive(f.config(), "y\ny\n")
		if err != nil || out.PRURL == "" {
			t.Fatalf("outcome %+v, err %v\n%s", out, err, f.out)
		}
		first := argAfter(f.baseline[0], "-baseline-commit")
		if blockAt(f, first) != blockAt(f, out.Commit) {
			t.Error("the operator's edited sandbox block did not survive the revision")
		}
		got := f.git("show", out.Commit+":"+projectconfig.FileName) + "\n"
		for _, line := range strings.SplitAfter(edited, "\n") {
			if strings.HasPrefix(line, "verify_command:") || line == "" {
				continue
			}
			if !strings.Contains(got, line) {
				t.Errorf("the approved line %q is not in the revision:\n%s", line, got)
			}
		}
		if !strings.Contains(got, `verify_command: "npm test -- --runInBand"`) {
			t.Errorf("the revision's verify_command is missing:\n%s", got)
		}
		// The second approval shows the change against the approved bytes.
		for _, want := range []string{"--- a/.factory.yml (approved)", `-verify_command: "npm test"`, `+verify_command: "npm test -- --runInBand"`, ` full_suite_command: "npm run test:all"`} {
			if !strings.Contains(f.out.String(), want) {
				t.Errorf("the revision's diff lacks %q:\n%s", want, f.out)
			}
		}
	})
	t.Run("a commit with another block", func(t *testing.T) {
		f := newOnboardingFixture(t, npm)
		flow := newOnboarding(f.dp, f.config(), newQuickstartPrompter(strings.NewReader("")), f.out)
		flow.repo, flow.key = f.repo, f.key()
		approved, err := projectconfig.Parse([]byte(factoryYMLWithSandbox(f.repo, "npm test")))
		if err != nil || approved.Sandbox == nil {
			t.Fatalf("no drafted block: %v", err)
		}
		f.git("checkout", "-q", "-b", "other")
		other := strings.Replace(factoryYMLWithSandbox(f.repo, "npm test"), `install: ["npm ci"]`, `install: ["npm ci --no-audit"]`, 1)
		if err := os.WriteFile(filepath.Join(f.repo, projectconfig.FileName), []byte(other), 0o644); err != nil {
			t.Fatal(err)
		}
		f.git("add", projectconfig.FileName)
		f.git("-c", "user.name=t", "-c", "user.email=t@example.com", "commit", "-q", "-m", "other block")
		if flow.sameSandboxBlock(f.git("rev-parse", "HEAD"), approved.Sandbox) {
			t.Error("a commit with another sandbox block passed as the approved one")
		}
	})
}

// TestOnboardingRepairIsNotRunForAnOperatorsCommandOrACommittedFile: an
// explicit verify command and a .factory.yml already at HEAD are never
// rewritten: the failed check ends the onboarding as before.
func TestOnboardingRepairIsNotRunForAnOperatorsCommandOrACommittedFile(t *testing.T) {
	committed := map[string]string{projectconfig.FileName: "verify_command: \"go test ./...\"\n"}
	for k, v := range goRepoFiles {
		committed[k] = v
	}
	for name, tc := range map[string]struct {
		files    map[string]string
		override string
	}{
		"the operator's verify command": {goRepoFiles, "make my-verify"},
		".factory.yml at HEAD":          {committed, ""},
	} {
		t.Run(name, func(t *testing.T) {
			f := newOnboardingFixture(t, tc.files)
			setTestRouteKey(t, "REQUEST_JOB_ROLE_TEST_KEY", "sk-test")
			f.seedAgents(onboardingTestAgents)
			f.launchWrites(map[string]string{agentsDraftProposalName: revisionA})
			f.scriptBaselines(false, true)
			cfg := f.config()
			if tc.override != "" {
				cfg.VerifyCommand, cfg.VerifyOverride = tc.override, tc.override
			}
			_, err := f.runInteractive(cfg, "y\ny\n")
			if err == nil || len(f.runtime.Requests()) != 0 || len(f.baseline) != 1 {
				t.Fatalf("err %v, %d launches, %d checks; want the failure, no setup agent, one check", err, len(f.runtime.Requests()), len(f.baseline))
			}
			if !strings.Contains(f.out.String(), "The baseline check failed on the onboarding commit") || f.opener.called || f.branchExists() {
				t.Errorf("output:\n%s", f.out)
			}
		})
	}
}

// TestOnboardingRepairIsNotRunForAnUnresolvedBaseline: a check that halted
// without a verdict on the commands (a dependency fetch, a full sandbox
// disk) leaves no failed record, so no setup agent runs, even beside a
// failed record of an earlier commit.
func TestOnboardingRepairIsNotRunForAnUnresolvedBaseline(t *testing.T) {
	for _, reason := range []string{"dependency_fetch", "sandbox_disk"} {
		t.Run(reason, func(t *testing.T) {
			f, cfg := repairOnboarding(t, revisionA)
			stale := &failedBaselineRecord{Verify: &run.BaselineVerify{Command: "x", ExitCode: 1}}
			if err := recordFailedBaseline(f.dataDir, f.repo, strings.Repeat("d", 40), stale, time.Now()); err != nil {
				t.Fatal(err)
			}
			f.scriptBaselinesHalting(reason, false, true)
			_, err := f.runInteractive(cfg, "y\ny\n")
			if err == nil || len(f.repairLaunches()) != 0 || len(f.baseline) != 1 {
				t.Fatalf("err %v, %d setup agent launches, %d checks; want the failure alone", err, len(f.repairLaunches()), len(f.baseline))
			}
			if f.opener.called || f.branchExists() {
				t.Error("an unresolved check pushed or left a branch")
			}
		})
	}
}

// TestProposeJobLaunchesWithTheRegistryProxyAndTheToolchainImage: the job that
// proposes commands runs on the image a run of the repository would (here a
// derived one, for a Go the base lacks) and reaches the registry proxy, a
// sidecar its package tooling is pointed at.
func TestProposeJobLaunchesWithTheRegistryProxyAndTheToolchainImage(t *testing.T) {
	t.Setenv(hostcontrol.AutostartEnvVar, "1")
	const derived = "localhost:5050/buildgate-toolchain@sha256:cccc"
	f, cfg := proposalOnboarding(t, map[string]string{"go.mod": "module m\n\ngo 1.27\n"}, map[string]string{"AGENTS.md": onboardingTestAgents, agentsDraftProposalName: `{"verify_command": "go test ./..."}`})
	fakeDockerOf(f.dp).imageToolsFn = func(context.Context, string, string) (toolchain.Installed, string, error) {
		installed, codename := parseImageToolchains(workerImageToolchains)
		return installed, codename, nil
	}
	fakeDockerOf(f.dp).toolImageFn = func(context.Context, string, string, []string) (string, error) { return derived, nil }
	if _, err := f.run(cfg); err != nil {
		t.Fatal(err)
	}
	reqs := f.runtime.Requests()
	if len(reqs) != 1 {
		t.Fatalf("%d launches, want 1", len(reqs))
	}
	req := reqs[0]
	if req.Image != derived {
		t.Errorf("image = %q, want the derived %q", req.Image, derived)
	}
	if !slices.ContainsFunc(req.Sidecars, func(s sandbox.SidecarEndpoint) bool { return s.Name == "registry-proxy" && s.IP == "10.200.0.9" }) {
		t.Errorf("sidecars = %+v, want the registry proxy", req.Sidecars)
	}
	if !slices.ContainsFunc(req.Environment, func(e string) bool { return strings.HasPrefix(e, "GOPROXY=http://10.200.0.9:8092/") }) {
		t.Errorf("environment = %q, want GOPROXY at the proxy", req.Environment)
	}
}

// TestRepairInputHoldsOnlyTheRecordAndASanitizedTail: the setup agent's
// repair.json holds the commands and the record's structural fields, and the
// log's last 64 KiB with no control byte but a newline or a tab; it is staged
// at /inputs/run and named on the job's command line.
func TestRepairInputHoldsOnlyTheRecordAndASanitizedTail(t *testing.T) {
	logPath := filepath.Join(t.TempDir(), "verify.log")
	head := strings.Repeat("early line\n", 10000)
	tail := "\x1b[31m--- FAIL: TestPTY\x1b[0m\r\nbell\x07 nul\x00 done\tok\n"
	if err := os.WriteFile(logPath, []byte(head+tail), 0o600); err != nil {
		t.Fatal(err)
	}
	b := &run.BaselineVerify{Command: "go test ./...", ExitCode: 1, FailingTests: []string{"TestPTY"}, FailingCount: 4, Cause: run.BaselineCauseMissingProgram, CauseDetail: "script", LogPath: logPath, NamedAs: []string{"ticket words"}}
	r := newProposalRepair("go test ./...", []string{"go mod download"}, b)
	if len(r.LogTail) > proposalRepairLogTailMaxBytes || r.LogTail == "" {
		t.Fatalf("log tail is %d bytes, want 1 to %d", len(r.LogTail), proposalRepairLogTailMaxBytes)
	}
	if strings.ContainsFunc(r.LogTail, func(c rune) bool { return unicode.IsControl(c) && c != '\n' && c != '\t' }) {
		t.Errorf("log tail holds a control byte: %q", r.LogTail[len(r.LogTail)-80:])
	}
	if !strings.HasSuffix(r.LogTail, "--- FAIL: TestPTY\nbell nul done\tok\n") || !strings.HasPrefix(r.LogTail, "early line\n") {
		t.Errorf("log tail ends %q", r.LogTail[max(0, len(r.LogTail)-60):])
	}
	body, err := json.Marshal(r)
	if err != nil {
		t.Fatal(err)
	}
	var keys map[string]any
	if err := json.Unmarshal(body, &keys); err != nil {
		t.Fatal(err)
	}
	var got []string
	for k := range keys {
		got = append(got, k)
	}
	slices.Sort(got)
	if want := []string{"cause", "cause_detail", "exit_code", "failing_count", "failing_tests", "left_out_of_scope", "log_tail", "setup", "setup_failed", "verify_command"}; !slices.Equal(got, want) {
		t.Errorf("repair.json keys = %q, want %q", got, want)
	}

	workspace, dataDir := committedRuntimeJobWorkspace(t)
	rt := &sandboxtest.WorkerRuntime{DiskFree: []uint64{1 << 40}}
	var staged []byte
	rt.Run = func(req sandbox.SandboxRequest) {
		for _, m := range req.Mounts {
			if m.Target == "/inputs/run" {
				staged, _ = os.ReadFile(filepath.Join(m.Source, agentsDraftRepairFileName))
			}
		}
		draftJobWrites(t, map[string]string{agentsDraftProposalName: revisionA})(req)
	}
	in := agentsDraftTestInput(workspace, dataDir, filepath.Join(dataDir, "meter-ledgers"), rt)
	in.Propose, in.ProposalOnly, in.Repair = true, true, r
	res, err := runAgentsDraftJob(context.Background(), in)
	if err != nil || res.Proposal == nil {
		t.Fatalf("result %+v, err %v", res, err)
	}
	if command := strings.Join(rt.Requests()[0].Command, " "); !strings.Contains(command, "--repair-file /inputs/run/"+agentsDraftRepairFileName) {
		t.Errorf("command = %s, want the staged repair file", command)
	}
	if string(staged) == "" || !strings.Contains(string(staged), `"verify_command": "go test ./..."`) || strings.Contains(string(staged), "ticket words") {
		t.Errorf("staged repair.json:\n%.300s", staged)
	}
}

// TestRepairRepeatIsTheSameFile: two revisions that write the same file are
// one, however their setup lists the workspaces install the file already
// has; another command is not a repeat.
func TestRepairRepeatIsTheSameFile(t *testing.T) {
	approved := []byte("verify_command: \"npm test\"\nsetup:\n  - \"npm ci\"\n  - \"npm run build\"\n# gates:\n")
	r := &revisions{approved: approved, extra: []string{"npm ci"}}
	key := func(p factoryProposal) string {
		k, err := r.repeatKey(&p)
		if err != nil {
			t.Fatal(err)
		}
		return k
	}
	base := key(factoryProposal{VerifyCommand: "npm test", Setup: []string{"npm ci", "npm run build"}})
	if key(factoryProposal{VerifyCommand: "npm test", Setup: []string{"npm run build"}}) != base {
		t.Error("a revision that writes the approved file again is not a repeat")
	}
	if key(factoryProposal{VerifyCommand: "npm test -- --ci", Setup: []string{"npm run build"}}) == base {
		t.Error("another verify command is taken for a repeat")
	}
}

// TestOnboardingRepairProxyIsNarrowedToTheApprovedBlock: the setup agent's
// registry proxy has only the approved sandbox: block's registries, as the
// baseline check's has.
func TestOnboardingRepairProxyIsNarrowedToTheApprovedBlock(t *testing.T) {
	f := newOnboardingFixture(t, map[string]string{"package.json": "{}\n", "package-lock.json": "{}\n"})
	setTestRouteKey(t, "REQUEST_JOB_ROLE_TEST_KEY", "sk-test")
	f.seedAgents(onboardingTestAgents)
	f.launchWrites(map[string]string{agentsDraftProposalName: `{"verify_command": "npm test -- --ci"}`})
	f.scriptBaselines(false, true)
	if out, err := f.runInteractive(f.config(), "y\ny\n"); err != nil || out.PRURL == "" {
		t.Fatalf("outcome %+v, err %v", out, err)
	}
	launches := f.repairLaunches()
	if len(launches) != 1 {
		t.Fatalf("%d setup agent launches, want 1", len(launches))
	}
	env := strings.Join(launches[0].Environment, " ")
	if !strings.Contains(env, "npm_config_registry=") || strings.Contains(env, "PIP_INDEX_URL=") || strings.Contains(env, "GOPROXY=") {
		t.Errorf("environment = %s; want the npm route alone", env)
	}
}

// TestProposingJobRunsWithoutAProxyTheSessionLacks: with no digest-pinned
// registry_proxy_image, or registry_proxy off, the proposing job and the
// setup agent run without a registry proxy, and one line says so.
func TestProposingJobRunsWithoutAProxyTheSessionLacks(t *testing.T) {
	for name, set := range map[string]func(*onboardingConfig){
		"no image": func(c *onboardingConfig) { c.Agents.Settings.RegistryProxyImage = "" },
		"registry_proxy off": func(c *onboardingConfig) {
			c.Agents.Settings.RegistryProxyConfigured, c.Agents.Settings.RegistryProxy = true, false
		},
	} {
		t.Run(name, func(t *testing.T) {
			f, cfg := repairOnboarding(t, revisionA)
			set(&cfg)
			f.scriptBaselines(false, true)
			if out, err := f.runInteractive(cfg, "y\ny\n"); err != nil || out.PRURL == "" {
				t.Fatalf("outcome %+v, err %v\n%s", out, err, f.out)
			}
			reqs := f.runtime.Requests()
			if len(reqs) != 2 || len(f.repairLaunches()) != 1 {
				t.Fatalf("%d launches, %d of the setup agent; want 2 and 1", len(reqs), len(f.repairLaunches()))
			}
			for _, req := range reqs {
				if len(req.Sidecars) != 0 {
					t.Errorf("sidecars = %+v, want none", req.Sidecars)
				}
			}
			if !strings.Contains(f.out.String(), "The proposing job runs without the registry proxy: ") {
				t.Errorf("output does not say the job runs without the proxy:\n%s", f.out)
			}
		})
	}
}

// TestOnboardingRevisionApprovalShowsTheCommittedBytes: the second approval
// reads the files from the revision's commit; bytes there that do not hash to
// the checked candidate are refused, and nothing is pushed.
func TestOnboardingRevisionApprovalShowsTheCommittedBytes(t *testing.T) {
	f, cfg := repairOnboarding(t, revisionA)
	f.scriptBaselines(false, true)
	tamper := false
	f.onBaseline = func() { tamper = len(f.baseline) == 2 }
	real := fakeHostOf(f.dp).blobAtCommitFn
	fakeHostOf(f.dp).blobAtCommitFn = func(ctx context.Context, dir, commit, path string) ([]byte, bool, error) {
		body, found, err := real(ctx, dir, commit, path)
		if tamper && path == projectconfig.FileName {
			body = append(body, []byte("# changed after the check\n")...)
		}
		return body, found, err
	}
	_, err := f.runInteractive(cfg, "y\ny\n")
	if err == nil || !strings.Contains(err.Error(), "is not the checked candidate's") {
		t.Fatalf("err = %v, want the refusal", err)
	}
	if f.opener.called || f.pushes != 0 || f.branchExists() {
		t.Error("a revision whose committed bytes differ was pushed, proposed or left on a branch")
	}
}

// TestRepairJSONIsWhatTheScriptReads: repair.json for a check with no setup
// and no failing test, whose commands left a path, writes every list as a
// JSON array, never null; it is byte for byte the fixture the script's own
// tests load (agent/pi/tests/fixtures/repair_empty_lists.json), so both sides
// of the boundary read one file. FACTORYD_UPDATE_GOLDEN=1 rewrites it.
func TestRepairJSONIsWhatTheScriptReads(t *testing.T) {
	r := newProposalRepair("npm test", nil, &run.BaselineVerify{Command: "npm test", Passed: true, LeftOutOfScope: []string{"package-lock.json"}, LeftOutOfScopeCount: 1})
	body, err := proposalRepairJSON(r)
	if err != nil {
		t.Fatal(err)
	}
	body = append(body, '\n')
	if strings.Contains(string(body), "null") {
		t.Fatalf("repair.json holds a null:\n%s", body)
	}
	fixture := filepath.Join("..", "..", "agent", "pi", "tests", "fixtures", "repair_empty_lists.json")
	if os.Getenv("FACTORYD_UPDATE_GOLDEN") == "1" {
		if err := os.WriteFile(fixture, body, 0o644); err != nil {
			t.Fatal(err)
		}
	}
	want, err := os.ReadFile(fixture)
	if err != nil {
		t.Fatal(err)
	}
	if string(want) != string(body) {
		t.Errorf("repair.json differs from the script's fixture %s (FACTORYD_UPDATE_GOLDEN=1 rewrites it):\n%s", fixture, body)
	}
}

// TestOnboardingRepairsACheckThatLeftPaths: a check whose verify command
// passed but left a path the repository does not ignore is repaired: the
// setup agent is given the path.
func TestOnboardingRepairsACheckThatLeftPaths(t *testing.T) {
	f, cfg := repairOnboarding(t, revisionA)
	f.leftPaths = []string{"package-lock.json"}
	f.scriptBaselines(false, true)
	var staged []byte
	run := f.runtime.Run
	f.runtime.Run = func(req sandbox.SandboxRequest) {
		for _, m := range req.Mounts {
			if m.Target == "/inputs/run" {
				staged, _ = os.ReadFile(filepath.Join(m.Source, agentsDraftRepairFileName))
			}
		}
		run(req)
	}
	out, err := f.runInteractive(cfg, "y\ny\n")
	if err != nil || out.PRURL == "" || len(f.repairLaunches()) != 1 {
		t.Fatalf("outcome %+v, err %v, %d setup agent launches\n%s", out, err, len(f.repairLaunches()), f.out)
	}
	var repair proposalRepair
	if err := json.Unmarshal(staged, &repair); err != nil || !slices.Equal(repair.LeftOutOfScope, []string{"package-lock.json"}) {
		t.Errorf("repair.json = %s, %v; want the left path", staged, err)
	}
}
