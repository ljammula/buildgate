package main

import (
	"context"
	"os"
	"path/filepath"
	"strings"
	"testing"

	"buildgate/internal/codereview"
	"buildgate/internal/run"
)

// TestRunMainWithReadyAcceptsCodeReviewPolicyFlag: -code-review-policy must
// be a recognized member of runMainWithReady's own
// flag.FlagSet, not just something buildTicketRunArgs/sessionconfig knows
// how to spell.
func TestRunMainWithReadyAcceptsCodeReviewPolicyFlag(t *testing.T) {
	dp := newTestDeps(t)
	dir := t.TempDir()
	spec := filepath.Join(dir, "spec.md")
	if err := os.WriteFile(spec, []byte("# fixture spec\nTests-Required: no -- integration fixture doesn't exercise tests_red_on_base\n"), 0o644); err != nil {
		t.Fatal(err)
	}

	err := runMainWithReady(dp, context.Background(), []string{
		"-ticket", "t", "-workspace", dir, "-spec", spec,
		"-code-review-policy", "advisory",
	}, nil)
	if err != nil && strings.Contains(err.Error(), "flag provided but not defined") {
		t.Fatalf("runMainWithReady rejected -code-review-policy as an unknown flag: %v", err)
	}
}

// TestRunMainWithReadyRejectsInvalidCodeReviewPolicy covers
// -code-review-policy's own up-front validation (codereview.ValidPolicy),
// refused before any sandbox/relay work starts.
func TestRunMainWithReadyRejectsInvalidCodeReviewPolicy(t *testing.T) {
	dp := newTestDeps(t)
	dir := t.TempDir()
	spec := filepath.Join(dir, "spec.md")
	if err := os.WriteFile(spec, []byte("# fixture spec\n"), 0o644); err != nil {
		t.Fatal(err)
	}
	scriptPath, err := filepath.Abs("testdata/fake_build_app.sh")
	if err != nil {
		t.Fatalf("abs script path: %v", err)
	}

	err = runMainWithReady(dp, context.Background(), []string{
		"-ticket", "t", "-workspace", dir, "-spec", spec,
		"-build-app-script", scriptPath,
		"-code-review-policy", "sometimes",
	}, nil)
	if err == nil || !strings.Contains(err.Error(), "-code-review-policy must be one of off/advisory/required") {
		t.Fatalf("runMainWithReady(-code-review-policy sometimes) = %v, want the invalid-value refusal", err)
	}
}

// TestIntegrationCodeReviewOffRunsNoPhaseAtAll is test (d) from the
// M2-B brief: -code-review-policy off (the default) must record no
// "code_review" attempt and no "code_review" gate at all, on an
// otherwise ordinary accepted run -- the phase must not even be
// reachable, not merely a no-op gate.
//
// Tests (a)/(b)/(c)/(e) from that same brief -- required+high-finding
// quarantine, advisory+high-finding acceptance with findings in the PR
// body, required+unavailable quarantine, and a dirty-workspace halt --
// all need the code-review phase's own sandboxed container to actually
// run combined_review.py (real or fixture) end to end. That needs a model
// route: runReviewPhase halts immediately (relaySpec == nil) when
// roles.review resolves to none, and testdata/fake_docker.sh plays a
// worker, not a model. See
// TestRunMainWithReadyRequiredCodeReviewPolicyHaltsWithNoRelayConfigured
// below for the seam this PR uses instead: proving the flag actually
// reaches a real check, without needing Docker or a relay to do it.
func TestIntegrationCodeReviewOffRunsNoPhaseAtAll(t *testing.T) {
	// not parallel-safe: newFixtureRepo (via testfixture.NewGitRepo) calls
	// t.Setenv, which panics if called after t.Parallel().
	ws := newFixtureRepo(t)
	r := runFactorydWithSpecAndFlags(t, ws, "commit", "true", "# fixture spec\nTests-Required: no -- integration fixture doesn't exercise tests_red_on_base\n", "30s", nil, []string{"-code-review-policy", "off"})

	if r.State != run.StateAccepted {
		t.Fatalf("state = %q, want %q", r.State, run.StateAccepted)
	}
	for _, a := range r.Attempts {
		if a.Kind == "code_review" {
			t.Errorf("Attempts = %+v, want no code_review attempt with -code-review-policy off", r.Attempts)
		}
	}
	for _, g := range r.GateResults {
		if g.Check == "code_review" {
			t.Errorf("GateResults = %+v, want no code_review gate with -code-review-policy off", r.GateResults)
		}
	}
	if r.CodeReview != nil {
		t.Errorf("CodeReview = %+v, want nil with -code-review-policy off", r.CodeReview)
	}
}

// TestRunMainWithReadyRequiredCodeReviewPolicyHaltsWithNoRelayConfigured
// proves -code-review-policy required actually reaches a real,
// reachable code path (runReviewPhase's own relaySpec-nil halt) without
// needing Docker or a relay running at all -- see
// TestIntegrationCodeReviewOffRunsNoPhaseAtAll's own doc comment for why
// the phase's happy/failure paths can't be exercised end to end in this
// harness. Uses -build-app-script pointing at the fixture (an offline,
// non-model-backed "build"), which never resolves any relay, then adds
// -code-review-policy required with no review route at all: the code
// review phase must halt instead of being silently skipped, the exact
// silent-bypass class of bug the phase-2 halt this test exercises exists
// to prevent.
func TestRunMainWithReadyRequiredCodeReviewPolicyHaltsWithNoRelayConfigured(t *testing.T) {
	// not parallel-safe: newFixtureRepo (via testfixture.NewGitRepo) calls
	// t.Setenv, which panics if called after t.Parallel().
	ws := newFixtureRepo(t)
	r := runFactorydWithSpecAndFlags(t, ws, "commit", "true", "# fixture spec\nTests-Required: no -- integration fixture doesn't exercise tests_red_on_base\n", "30s", nil, []string{"-code-review-policy", "required"})

	if r.State != run.StateHalted {
		t.Fatalf("state = %q, want %q (code review required with no relay configured must halt, not silently skip)", r.State, run.StateHalted)
	}
	if r.HaltError == "" || !strings.Contains(r.HaltError, "code review needs model access and cannot be silently skipped") {
		t.Errorf("HaltError = %q, want it to name the missing relay", r.HaltError)
	}
	for _, a := range r.Attempts {
		if a.Kind == "code_review" {
			t.Errorf("Attempts = %+v, want no code_review attempt when the phase halted before ever launching a container", r.Attempts)
		}
	}
}

// A single-ticket run given -code-review-default off (as a worker's build of
// a request with no review gate is) runs with the review off and records it
// as off by default only when nothing else sets its policy: not when its own
// -config sets code_review_policy (a path only a single-ticket run takes; a
// worker's build gets the worker's start-time settings, see
// TestResolveCodeReviewPolicyFromWorkerStyleSettings), and not when the
// operator's -code-review-policy off does.
func TestIntegrationSingleTicketRunRecordsTheReviewOffByDefaultOnlyWhenNothingSetsIt(t *testing.T) {
	spec := "# fixture spec\nTests-Required: no -- integration fixture doesn't exercise tests_red_on_base\n"
	t.Run("nothing set", func(t *testing.T) {
		ws := newFixtureRepo(t)
		r := runFactorydWithSpecAndFlags(t, ws, "commit", "true", spec, "30s", nil, []string{"-code-review-default", "off"})
		if r.State != run.StateAccepted || !r.CodeReviewOffByDefault {
			t.Fatalf("state %q, off by default %v; want accepted with the review off by default", r.State, r.CodeReviewOffByDefault)
		}
		for _, g := range r.GateResults {
			if g.Check == "code_review" {
				t.Errorf("GateResults = %+v, want no code_review gate", r.GateResults)
			}
		}
	})
	t.Run("session config sets required", func(t *testing.T) {
		ws := newFixtureRepo(t)
		// The package's session config (sandbox_docker and the worker uid),
		// plus the key, given to this run with -config.
		base, err := os.ReadFile(filepath.Join(os.Getenv("XDG_CONFIG_HOME"), "factoryd", "config.yml"))
		if err != nil {
			t.Fatal(err)
		}
		config := filepath.Join(t.TempDir(), "config.yml")
		if err := os.WriteFile(config, append(base, "code_review_policy: required\n"...), 0o600); err != nil {
			t.Fatal(err)
		}
		r := runFactorydWithSpecAndFlags(t, ws, "commit", "true", spec, "30s", nil, []string{"-config", config, "-code-review-default", "off"})
		if r.CodeReviewOffByDefault {
			t.Error("recorded the review as off by default; the session config set required")
		}
		if r.State != run.StateHalted || !strings.Contains(r.HaltError, "code review needs model access") {
			t.Errorf("state %q, halt %q; want the required review's halt with no review route", r.State, r.HaltError)
		}
	})
	t.Run("operator's flag sets off", func(t *testing.T) {
		ws := newFixtureRepo(t)
		r := runFactorydWithSpecAndFlags(t, ws, "commit", "true", spec, "30s", nil, []string{"-code-review-policy", "off", "-code-review-default", "off"})
		if r.State != run.StateAccepted || r.CodeReviewOffByDefault {
			t.Errorf("state %q, off by default %v; want accepted, not recorded as the default", r.State, r.CodeReviewOffByDefault)
		}
	})
}

// TestResolveCodeReviewPolicyFromWorkerStyleSettings: a worker's build runs
// on the session settings the worker started with and -code-review-default
// off for a request with no review gate. A code_review_policy in those
// settings wins and is not recorded as the default; with none, the review is
// off and recorded as off by default; the operator's flag wins over both; any
// default other than off is refused.
func TestResolveCodeReviewPolicyFromWorkerStyleSettings(t *testing.T) {
	cases := []struct {
		name         string
		args         []string
		settings     string
		want         string
		offByDefault bool
	}{
		{"settings set required", []string{"-code-review-default", "off"}, "required", "required", false},
		{"settings set nothing", []string{"-code-review-default", "off"}, "", "off", true},
		{"flag wins over the settings and the default", []string{"-code-review-policy", "advisory", "-code-review-default", "off"}, "required", "advisory", false},
		{"no default, nothing set", nil, "", codereview.DefaultPolicy, false},
	}
	for _, tc := range cases {
		t.Run(tc.name, func(t *testing.T) {
			tr := &ticketRun{}
			tr.flags, tr.rf = newRunFlags()
			if err := tr.flags.Parse(tc.args); err != nil {
				t.Fatal(err)
			}
			tr.codeReviewPolicy = tr.rf.codeReviewPolicy
			tr.settings.CodeReviewPolicy = tc.settings
			if err := tr.resolveCodeReviewPolicy(); err != nil {
				t.Fatal(err)
			}
			if *tr.codeReviewPolicy != tc.want || tr.codeReviewOffByDefault != tc.offByDefault {
				t.Errorf("policy %q, off by default %v; want %q, %v", *tr.codeReviewPolicy, tr.codeReviewOffByDefault, tc.want, tc.offByDefault)
			}
		})
	}
	tr := &ticketRun{}
	tr.flags, tr.rf = newRunFlags()
	if err := tr.flags.Parse([]string{"-code-review-default", "advisory"}); err != nil {
		t.Fatal(err)
	}
	tr.codeReviewPolicy = tr.rf.codeReviewPolicy
	if err := tr.resolveCodeReviewPolicy(); err == nil || !strings.Contains(err.Error(), "-code-review-default must be off or empty") {
		t.Errorf("-code-review-default advisory: %v, want a refusal", err)
	}
}
