package main

import (
	"errors"
	"io"
	"os"
	"os/exec"
	"path/filepath"
	"slices"
	"strings"
	"testing"
	"time"

	"buildgate/internal/request"
	"buildgate/internal/run"
	"buildgate/internal/workflow"
)

// -baseline-check reaches RunWorkflowInput: the workflow stops on it.
func TestBaselineCheckReachesTheWorkflow(t *testing.T) {
	if !(runOptions{BaselineCheck: true}).workflowInput().BaselineCheck {
		t.Fatal("runOptions.BaselineCheck did not reach RunWorkflowInput.BaselineCheck")
	}
	if (runOptions{}).workflowInput().BaselineCheck {
		t.Fatal("an ordinary run asked for a baseline check")
	}
}

// A check takes a workspace and nothing that names a build, and moves its
// records into a data directory of its own beside the configured one.
func TestPrepareBaselineCheck(t *testing.T) {
	newRun := func(args ...string) *ticketRun {
		tr := &ticketRun{}
		tr.flags, tr.rf = newRunFlags()
		if err := tr.flags.Parse(args); err != nil {
			t.Fatal(err)
		}
		tr.ticket, tr.spec, tr.workspace, tr.dataDir = tr.rf.ticket, tr.rf.spec, tr.rf.workspace, tr.rf.dataDir
		tr.repository, tr.priorRun, tr.onBranch, tr.skipProjectCheck, tr.fullSuiteCadence = tr.rf.repository, tr.rf.priorRun, tr.rf.onBranch, tr.rf.skipProjectCheck, tr.rf.fullSuiteCadence
		return tr
	}
	for _, args := range [][]string{
		{"-baseline-check", "-workspace", "w", "-ticket", "t"},
		{"-baseline-check", "-workspace", "w", "-repository", "r"},
	} {
		if err := newRun(args...).prepareBaselineCheck(); err == nil {
			t.Errorf("%v accepted", args)
		}
	}
	data := filepath.Join(t.TempDir(), "data")
	tr := newRun("-baseline-check", "-workspace", "w", "-data-dir", data)
	if err := tr.prepareBaselineCheck(); err != nil {
		t.Fatal(err)
	}
	defer tr.runDeferred()
	if *tr.ticket != "baseline-check" || !strings.HasPrefix(*tr.dataDir, filepath.Join(data, "baseline-checks")+string(os.PathSeparator)) {
		t.Fatalf("ticket %q, data dir %q, want the check's own beside %s", *tr.ticket, *tr.dataDir, data)
	}
	if body, err := os.ReadFile(*tr.spec); err != nil || !strings.Contains(string(body), "## Goal") {
		t.Fatalf("spec %s: %v", *tr.spec, err)
	}
}

// A passed check leaves nothing; a halted one keeps its logs and loses its
// run record, so nothing that counts runs counts it.
func TestFinishBaselineCheck(t *testing.T) {
	write := func(checkDir string, state run.State) string {
		dataDir := filepath.Join(checkDir, "data")
		r := &run.Run{ID: "baseline-check-1", State: state}
		if err := r.Save(dataDir); err != nil {
			t.Fatal(err)
		}
		logPath := filepath.Join(dataDir, "runs", r.ID, "baseline_verify.log")
		if err := os.WriteFile(logPath, []byte("exit 3\n"), 0o600); err != nil {
			t.Fatal(err)
		}
		return logPath
	}
	passed := filepath.Join(t.TempDir(), "baseline-checks", "check-a")
	write(passed, run.StateSliceRunning)
	finishBaselineCheck(passed, nil, nil)
	if _, err := os.Stat(passed); !os.IsNotExist(err) {
		t.Errorf("a passed check left %s: %v", passed, err)
	}
	failed := filepath.Join(t.TempDir(), "baseline-checks", "check-b")
	logPath := write(failed, run.StateHalted)
	finishBaselineCheck(failed, nil, nil)
	if _, err := os.Stat(logPath); err != nil {
		t.Errorf("a failed check lost its log: %v", err)
	}
	if records, _ := filepath.Glob(filepath.Join(failed, "data", "runs", "*", "run.json")); len(records) != 0 {
		t.Errorf("a failed check kept run records %v", records)
	}
}

func TestBaselineCheckPassPrintsCommandTimings(t *testing.T) {
	dataDir := t.TempDir()
	const id = "baseline-check-pass"
	if err := run.SaveBaselineVerify(run.Dir(dataDir, id), &run.BaselineVerify{Passed: true, DurationMs: 1234}); err != nil {
		t.Fatal(err)
	}
	result := workflow.RunWorkflowResult{BaselineChecked: true, Attempts: []run.Attempt{
		{Kind: run.BaselineVerifyAttemptKind, StartedAt: "2026-10-23T12:00:00Z", FinishedAt: "2026-10-23T12:00:01Z", ExitCode: 0},
		{Kind: run.FullSuiteVerifyAttemptKind, StartedAt: "2026-10-23T12:00:02Z", FinishedAt: "2026-10-23T12:00:04Z", ExitCode: 0},
	}}
	out := captureStdout(t, func() {
		if err := finishRunWorkflow(nil, nil, runOptions{DataDir: dataDir, ID: id}, "", result); err != nil {
			t.Fatalf("finishRunWorkflow: %v", err)
		}
	})
	if !strings.Contains(out, "baseline check: verify 1.234s: passed") || !strings.Contains(out, "baseline check: full suite 2s: passed") {
		t.Fatalf("output=%q, want both command timings", out)
	}
}

func TestBaselineCheckFailurePrintsDetailsAndTimings(t *testing.T) {
	checkDir := filepath.Join(t.TempDir(), "baseline-checks", "check-f")
	dataDir := filepath.Join(checkDir, "data")
	const id = "baseline-check-fail"
	r := &run.Run{
		ID:             id,
		State:          run.StateHalted,
		HaltReasonCode: run.HaltReasonBaselineVerifyFailed,
		Triage:         "full suite failed its tests",
		Attempts: []run.Attempt{
			{Kind: run.BaselineVerifyAttemptKind, StartedAt: "2026-10-23T12:00:00Z", FinishedAt: "2026-10-23T12:00:01Z", ExitCode: 1},
			{Kind: run.FullSuiteVerifyAttemptKind, StartedAt: "2026-10-23T12:00:02Z", FinishedAt: "2026-10-23T12:00:03.500Z", ExitCode: 2},
		},
	}
	if err := r.Save(dataDir); err != nil {
		t.Fatal(err)
	}
	if err := run.SaveBaselineVerify(run.Dir(dataDir, id), &run.BaselineVerify{
		Command:      "make verify",
		ExitCode:     1,
		FailingTests: []string{"TestSSL"},
		FailingCount: 1,
		DurationMs:   2345,
	}); err != nil {
		t.Fatal(err)
	}
	out := captureStderr(t, func() { finishBaselineCheck(checkDir, nil, nil) })
	for _, want := range []string{
		"baseline check: verify 2.345s: failed: TestSSL",
		"baseline check: full suite 1.5s: failed: exit 2; full suite failed its tests",
		"baseline check failed; its logs are in " + checkDir,
	} {
		if !strings.Contains(out, want) {
			t.Errorf("output=%q, want %q", out, want)
		}
	}
}

func TestBaselineCheckFailurePrintsAFullSuiteLeftover(t *testing.T) {
	checkDir := filepath.Join(t.TempDir(), "baseline-checks", "check-l")
	dataDir := filepath.Join(checkDir, "data")
	r := &run.Run{
		ID:             "baseline-check-leftover",
		State:          run.StateHalted,
		HaltReasonCode: run.HaltReasonBaselineVerifyFailed,
		HaltError:      "temporal workflow did not complete: " + workflow.FullSuiteLeftoverPrefix + "passed, but the command leaves coverage.xml outside the ticket's Allowed-Files. Ignore it",
		Attempts: []run.Attempt{
			{Kind: run.BaselineVerifyAttemptKind, StartedAt: "2026-10-23T12:00:00Z", FinishedAt: "2026-10-23T12:00:01Z"},
			{Kind: run.FullSuiteVerifyAttemptKind, StartedAt: "2026-10-23T12:00:02Z", FinishedAt: "2026-10-23T12:00:04Z"},
		},
	}
	if err := r.Save(dataDir); err != nil {
		t.Fatal(err)
	}
	out := captureStderr(t, func() { finishBaselineCheck(checkDir, nil, nil) })
	if want := "baseline check: full suite 2s: passed, but the command leaves coverage.xml"; !strings.Contains(out, want) {
		t.Errorf("output=%q, want %q", out, want)
	}
}

// doctor's row runs the check only on an otherwise healthy setup, and shows
// a failed check's sentence without the Temporal wrapping.
func TestDoctorCheckBaseline(t *testing.T) {
	ran := false
	in := doctorInputs{targetRepo: "/repo", baselineCheck: func(string) error { ran = true; return nil }}
	if c := doctorCheckBaseline(in, 1); ran || c.Err == nil || !c.Advisory {
		t.Fatalf("with an earlier failure: ran=%v row=%+v, want skipped", ran, c)
	}
	if c := doctorCheckBaseline(in, 0); !ran || c.Err != nil {
		t.Fatalf("healthy: ran=%v row=%+v, want a passed check", ran, c)
	}
	in.baselineCheck = func(string) error {
		return errors.New("temporal workflow did not complete: baseline verify activity: activity error (type: RunBaselineVerifyActivity): baseline verify failed: exit 3. No model call was made (type: BaselineVerifyFailure, retryable: false)")
	}
	c := doctorCheckBaseline(in, 0)
	if c.Err == nil || c.Advisory || c.Err.Error() != "baseline verify failed: exit 3. No model call was made" {
		t.Fatalf("failed check row = %+v", c)
	}
	// -fix on a HEAD the onboarding flow will add files to checks the
	// onboarding commit instead: HEAD is not run.
	ran = false
	in.baselineCheck = func(string) error { ran = true; return nil }
	in.onboardingPending = true
	if c := doctorCheckBaseline(in, 0); ran || c.Err == nil || !c.Advisory || !strings.Contains(c.Err.Error(), "onboarding commit") {
		t.Fatalf("onboarding pending: ran=%v row=%+v, want skipped for the onboarding commit", ran, c)
	}
}

// quickstart runs the check unless a passed check on this exact HEAD
// (same .factory.yml and AGENTS.md blobs) is on record, and a failed check
// stops it with the check's sentence. An earlier request proves nothing.
func TestQuickstartBaselineCheck(t *testing.T) {
	dp := newTestDeps(t)
	var calls [][]string
	host := dp.host.(*fakeHost)
	host.baselineCheckFn = func(args []string) error {
		calls = append(calls, args)
		return errors.New("workflow error: baseline verify failed: exit 1. No model call was made (type: BaselineVerifyFailure, retryable: false)")
	}
	dataDir := t.TempDir()
	repo := commitFiles(t, map[string]string{".factory.yml": "verify_command: make test\n", "AGENTS.md": "a\n"})
	err := quickstartBaselineCheck(dp, io.Discard, "/cfg.yml", dataDir, repo, "", "make test")
	if err == nil || !strings.HasPrefix(err.Error(), "baseline verify failed: exit 1") || len(calls) != 1 {
		t.Fatalf("first request: err=%v calls=%v, want the check run and its sentence", err, calls)
	}
	if !slices.Equal(calls[0], []string{"-baseline-check", "-workspace", repo, "-data-dir", dataDir, "-config", "/cfg.yml", "-verify-command", "make test"}) {
		t.Errorf("args = %v", calls[0])
	}
	// An earlier request is not a passed check.
	if err := request.New("req-1", repo, "p", request.Source{}, time.Now()).Save(dataDir); err != nil {
		t.Fatal(err)
	}
	if err := quickstartBaselineCheck(dp, io.Discard, "/cfg.yml", dataDir, repo, "", "make test"); err == nil || len(calls) != 2 {
		t.Fatalf("earlier request, no record: err=%v calls=%d, want the check run", err, len(calls))
	}
	// A passed check on this HEAD skips it.
	if err := recordPassedBaseline(dp, dataDir, repo, "", "make test", "make test", baselineResults{}, time.Now()); err != nil {
		t.Fatal(err)
	}
	if err := quickstartBaselineCheck(dp, io.Discard, "/cfg.yml", dataDir, repo, "", "make test"); err != nil || len(calls) != 2 {
		t.Fatalf("matching record: err=%v calls=%d, want no check", err, len(calls))
	}
	// A record whose .factory.yml blob differs from HEAD's does not.
	rec, err := readBaselineRecord(dataDir, repo)
	if err != nil {
		t.Fatal(err)
	}
	rec.FactoryYMLBlob = "0000000000000000000000000000000000000000"
	if err := writeBaselineRecord(dataDir, repo, rec); err != nil {
		t.Fatal(err)
	}
	if err := quickstartBaselineCheck(dp, io.Discard, "/cfg.yml", dataDir, repo, "", "make test"); err == nil || len(calls) != 3 {
		t.Fatalf("stale .factory.yml blob: err=%v calls=%d, want the check run", err, len(calls))
	}
	// An unreadable record runs it too.
	if err := os.WriteFile(baselineRecordPath(dataDir, repo), []byte("{"), 0o600); err != nil {
		t.Fatal(err)
	}
	if err := quickstartBaselineCheck(dp, io.Discard, "/cfg.yml", dataDir, repo, "", "make test"); err == nil || len(calls) != 4 {
		t.Fatalf("unreadable record: err=%v calls=%d, want the check run", err, len(calls))
	}
}

// The verify command quickstart resolved reaches the baseline even when it
// was detected, not passed as a flag: the check would otherwise run the
// flag default.
func TestQuickstartBaselineCheckGetsTheDetectedVerifyCommand(t *testing.T) {
	dp := newTestDeps(t)
	var got []string
	dp.host.(*fakeHost).baselineCheckFn = func(args []string) error { got = args; return nil }
	repo := commitFiles(t, map[string]string{"go.mod": "module m\n"})
	verify, _ := detectVerifyCommand(repo)
	if verify == "" {
		t.Fatal("fixture detects no verify command")
	}
	if err := quickstartBaselineCheck(dp, io.Discard, "", t.TempDir(), repo, "", verify); err != nil {
		t.Fatal(err)
	}
	if !slices.Contains(got, "-verify-command") || !slices.Contains(got, verify) {
		t.Fatalf("args = %v, want -verify-command %q", got, verify)
	}
}

// A passed check records the commit and the blob ids of .factory.yml and
// AGENTS.md under the operator's data dir; a halted one records nothing.
func TestFinishBaselineCheckRecordsAPass(t *testing.T) {
	dp := newTestDeps(t)
	repo := commitFiles(t, map[string]string{".factory.yml": "verify_command: x\n"})
	opData := t.TempDir()
	record := func() error {
		return recordPassedBaseline(dp, opData, repo, "", "x", "y", baselineResults{}, time.Now())
	}
	mk := func(name string, state run.State, marker bool) string {
		checkDir := filepath.Join(opData, "baseline-checks", name)
		r := &run.Run{ID: "baseline-check-1", State: state}
		if err := r.Save(filepath.Join(checkDir, "data")); err != nil {
			t.Fatal(err)
		}
		if marker {
			if err := os.WriteFile(filepath.Join(checkDir, "data", baselineCheckPassedMarker), nil, 0o600); err != nil {
				t.Fatal(err)
			}
		}
		return checkDir
	}
	finishBaselineCheck(mk("check-halted", run.StateHalted, false), record, nil)
	if _, err := readBaselineRecord(opData, repo); err == nil {
		t.Fatal("a halted check left a record")
	}
	finishBaselineCheck(mk("check-unmarked", run.StateSliceRunning, false), record, nil)
	if _, err := readBaselineRecord(opData, repo); err == nil {
		t.Fatal("a check that never reported a pass left a record")
	}
	finishBaselineCheck(mk("check-passed", run.StateSliceRunning, true), record, nil)
	rec, err := readBaselineRecord(opData, repo)
	if err != nil {
		t.Fatal(err)
	}
	head := strings.TrimSpace(gitOutput(t, repo, "rev-parse", "HEAD"))
	yml := strings.TrimSpace(gitOutput(t, repo, "rev-parse", "HEAD:.factory.yml"))
	if rec.Commit != head || rec.FactoryYMLBlob != yml || rec.AgentsBlob != "" || rec.Repository != strings.TrimSpace(gitOutput(t, repo, "rev-parse", "--show-toplevel")) || rec.VerifyCommand != "x" || rec.FullSuiteCommand != "y" || rec.CheckedAt == "" {
		t.Fatalf("record = %+v, want commit %s, .factory.yml blob %s, no AGENTS.md", rec, head, yml)
	}
	if info, err := os.Stat(baselineRecordPath(opData, repo)); err != nil || info.Mode().Perm() != 0o600 {
		t.Fatalf("record file: %v %v", info, err)
	}
}

func gitOutput(t *testing.T, repo string, args ...string) string {
	t.Helper()
	out, err := exec.Command("git", append([]string{"-C", repo}, args...)...).Output()
	if err != nil {
		t.Fatalf("git %v: %v", args, err)
	}
	return string(out)
}

// The record names the commit the check read .factory.yml from, not the
// HEAD a later commit moved to while the check ran.
func TestRecordPassedBaselineNamesTheCheckedCommit(t *testing.T) {
	dp := newTestDeps(t)
	repo := commitFiles(t, map[string]string{".factory.yml": "verify_command: a\n"})
	git := func(args ...string) string {
		out, err := exec.Command("git", append([]string{"-C", repo, "-c", "user.name=t", "-c", "user.email=t@example.com"}, args...)...).Output()
		if err != nil {
			t.Fatalf("git %v: %v", args, err)
		}
		return strings.TrimSpace(string(out))
	}
	checked, checkedBlob := git("rev-parse", "HEAD"), git("rev-parse", "HEAD:.factory.yml")
	if err := os.WriteFile(filepath.Join(repo, ".factory.yml"), []byte("verify_command: b\n"), 0o644); err != nil {
		t.Fatal(err)
	}
	git("commit", "-q", "-am", "later")
	opData := t.TempDir()
	if err := recordPassedBaseline(dp, opData, repo, checked, "a", "a", baselineResults{}, time.Now()); err != nil {
		t.Fatal(err)
	}
	rec, err := readBaselineRecord(opData, repo)
	if err != nil {
		t.Fatal(err)
	}
	if rec.Commit != checked || rec.FactoryYMLBlob != checkedBlob {
		t.Fatalf("record = %s %s, want the checked commit %s and its blob %s", rec.Commit, rec.FactoryYMLBlob, checked, checkedBlob)
	}
	if baselineRecordCurrent(dp, opData, repo) {
		t.Fatal("a record of the older .factory.yml is current for the later HEAD")
	}
}

// A passing check's record keeps the largest sandbox memory reading over the
// runs of its data dir, which finishBaselineCheck would otherwise remove.
func TestBaselineRecordKeepsThePeakMemoryOfTheCheck(t *testing.T) {
	dp := newTestDeps(t)
	repo := commitFiles(t, map[string]string{".factory.yml": "verify_command: x\n"})
	opData := t.TempDir()
	checkDir := filepath.Join(opData, "baseline-checks", "check-mem")
	data := filepath.Join(checkDir, "data")
	if err := (&run.Run{ID: "baseline-check-1", State: run.StateSliceRunning}).Save(data); err != nil {
		t.Fatal(err)
	}
	if err := os.WriteFile(filepath.Join(data, baselineCheckPassedMarker), nil, 0o600); err != nil {
		t.Fatal(err)
	}
	for id, body := range map[string]string{
		"baseline-check-1": "{\"name\":\"bg-0123456789abcdef\",\"peak_bytes\":1000000,\"stall_us\":0}\n{\"name\":\"bg-0123456789abcdef\",\"peak_bytes\":3000000,\"stall_us\":0}\n",
		"other-run":        "{\"name\":\"bg-fedcba9876543210\",\"peak_bytes\":2000000,\"stall_us\":0}\n",
	} {
		if err := os.MkdirAll(run.Dir(data, id), 0o750); err != nil {
			t.Fatal(err)
		}
		if err := os.WriteFile(filepath.Join(run.Dir(data, id), "sandbox_memory.jsonl"), []byte(body), 0o600); err != nil {
			t.Fatal(err)
		}
	}
	finishBaselineCheck(checkDir, func() error {
		results := baselineResults{PeakMemoryBytes: baselineCheckPeakMemory(data)}
		return recordPassedBaseline(dp, opData, repo, "", "x", "y", results, time.Now())
	}, nil)
	rec, err := readBaselineRecord(opData, repo)
	if err != nil {
		t.Fatal(err)
	}
	if rec.PeakMemoryBytes != 3000000 {
		t.Fatalf("peak = %d, want 3000000", rec.PeakMemoryBytes)
	}
	if got := peakMemoryText(3 << 30); got != ", peak 3.0 GiB" {
		t.Fatalf("peakMemoryText = %q", got)
	}
	if got := peakMemoryText(0); got != "" {
		t.Fatalf("peakMemoryText(0) = %q", got)
	}
}
