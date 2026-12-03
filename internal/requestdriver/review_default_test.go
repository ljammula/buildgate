package requestdriver_test

import (
	"context"
	"fmt"
	"strings"
	"testing"
	"time"

	"buildgate/internal/codereview"
	"buildgate/internal/forge"
	"buildgate/internal/request"
	"buildgate/internal/requestdriver"
	"buildgate/internal/requestdriver/requestdrivertest"
	"buildgate/internal/run"
)

// reviewArgs is every code-review flag args carry, with its value, in order:
// "" when there is none.
func reviewArgs(args []string) string {
	var out []string
	for i, a := range args {
		if (a == "-code-review-policy" || a == "-code-review-default") && i+1 < len(args) {
			out = append(out, a+" "+args[i+1])
		}
	}
	return strings.Join(out, " ")
}

const defaultOff = "-code-review-default off"

// TestBuildTicketRunArgsTurnsTheReviewOffForASpecItsSubmissionApproved: an
// entry of a request that waited at no human gate asks its build for the
// review off by default when the worker set no policy (the build applies it
// only if its own session config sets none), and carries the operator's
// policy alone when they set one.
func TestBuildTicketRunArgsTurnsTheReviewOffForASpecItsSubmissionApproved(t *testing.T) {
	entry := &requestdriver.QueueEntry{ID: "t1", Workspace: "/repo", SpecPath: "/repo/spec.md", VerifyCommand: "make verify", ReviewOffByDefault: true}
	if got := reviewArgs(requestdriver.BuildTicketRunArgs("data", entry, requestdriver.WorkerConfig{})); got != defaultOff {
		t.Errorf("no policy set: review args %q, want %q", got, defaultOff)
	}
	args := requestdriver.BuildTicketRunArgs("data", entry, requestdriver.WorkerConfig{CodeReviewPolicy: codereview.PolicyRequired, CodeReviewPolicyExplicit: true})
	if got := reviewArgs(args); got != "-code-review-policy required" {
		t.Errorf("policy set: review args %q, want -code-review-policy required alone", got)
	}
}

// markSpecApprovedBySubmission makes the request id one whose handed-over
// spec its submission approved, as ApproveSpecByFactory records it, and that
// waited at no human gate: the building fixtures reach building through
// spec_review and plan_review, so those History entries are replaced by the
// factory's own approvals, and their plan_review opt-in is cleared.
func markSpecApprovedBySubmission(t *testing.T, dataDir, id string) {
	t.Helper()
	r := requestdrivertest.LoadRequest(t, dataDir, id)
	r.SpecImported, r.PlanReview = true, false
	at := time.Now().UTC().Format(time.RFC3339Nano)
	history := []request.Transition{
		{From: request.StateSpecDrafting, To: request.StatePlanning, At: at, By: "factory"},
		{From: request.StatePlanning, To: request.StateBuilding, At: at, By: "factory"},
	}
	for _, h := range r.History {
		if h.To != request.StateSpecReview && h.To != request.StatePlanReview && h.From != request.StateSpecReview && h.From != request.StatePlanReview && h.To != request.StatePlanning {
			history = append(history, h)
		}
	}
	r.History = history
	if err := r.Save(dataDir); err != nil {
		t.Fatal(err)
	}
	if !requestdrivertest.LoadRequest(t, dataDir, id).BuildsFromSpecApprovedBySubmission() {
		t.Fatal("the fixture is not a request whose spec its submission approved")
	}
}

// A request whose handed-over spec its submission approved but whose plan of
// two tickets waited at plan_review for a person has had a human gate: its
// builds forward no policy, so the review's default, on, applies.
func TestABuildAfterPlanReviewKeepsTheReviewDefault(t *testing.T) {
	dp := newFakeDeps(t)
	dataDir, id := requestdrivertest.BuildingFixture(dp, t, 2)
	r := requestdrivertest.LoadRequest(t, dataDir, id)
	r.SpecImported, r.PlanReview = true, false
	r.History = append([]request.Transition{{From: request.StateSpecDrafting, To: request.StatePlanning, At: time.Now().UTC().Format(time.RFC3339Nano), By: "factory"}}, r.History...)
	if err := r.Save(dataDir); err != nil {
		t.Fatal(err)
	}
	if requestdrivertest.LoadRequest(t, dataDir, id).BuildsFromSpecApprovedBySubmission() {
		t.Fatal("a request whose plan waited at plan_review counts as having no human gate")
	}
	var builds [][]string
	runner := func(_ context.Context, args []string, onReady func(*run.Run)) error {
		builds = append(builds, args)
		ticket := requestdrivertest.ArgValue(args, "-ticket")
		onReady(&run.Run{ID: ticket, State: run.StateReady})
		return (&run.Run{ID: ticket, Ticket: ticket, Project: "app", State: run.StateHalted}).Save(dataDir)
	}
	if err := requestdrivertest.DriveRequests(dp, context.Background(), dataDir, requestdriver.WorkerConfig{}, requestdrivertest.FailingSpecDraftRunner(t), requestdrivertest.FailingPlanTicketsRunner(t), runner); err != nil {
		t.Fatal(err)
	}
	if len(builds) == 0 {
		t.Fatal("no ticket build ran")
	}
	if got := reviewArgs(builds[0]); got != "" {
		t.Errorf("review args %q forwarded, want none", got)
	}
}

// Handed over and approved by its submission, a request's first build runs
// with the review off; a request whose spec waited at spec_review for a person
// (the request's own plan_review, or the repository's) forwards no policy, so
// the build's default, the review on, applies. A set policy wins either way.
func TestTheFirstBuildOfASpecItsSubmissionApprovedRunsWithTheReviewOff(t *testing.T) {
	cases := []struct {
		name     string
		optIn    string // "", "request" or "repository"
		cfg      requestdriver.WorkerConfig
		wantArgs string // reviewArgs of the first build
	}{
		{"approved by its submission", "", requestdriver.WorkerConfig{}, defaultOff},
		{"approved by its submission, policy set", "", requestdriver.WorkerConfig{CodeReviewPolicy: codereview.PolicyAdvisory, CodeReviewPolicyExplicit: true}, "-code-review-policy advisory"},
		{"request plan_review", "request", requestdriver.WorkerConfig{}, ""},
		{"repository plan_review", "repository", requestdriver.WorkerConfig{}, ""},
	}
	for _, tc := range cases {
		t.Run(tc.name, func(t *testing.T) {
			dataDir := t.TempDir()
			r := requestdrivertest.SubmittedHandedOverRequest(t, dataDir, requestdrivertest.CanonicalValidSpec)
			r.VerifyCommand = "make verify"
			switch tc.optIn {
			case "request":
				r.PlanReview = true
			case "repository":
				r.Workspace = repoWithFactoryYML(t, "verify_command: make verify\nplan_review: true\n")
			}
			if err := r.Save(dataDir); err != nil {
				t.Fatal(err)
			}
			var builds [][]string
			runner := func(_ context.Context, args []string, onReady func(*run.Run)) error {
				builds = append(builds, args)
				id := requestdrivertest.ArgValue(args, "-ticket")
				onReady(&run.Run{ID: id, State: run.StateReady})
				return (&run.Run{ID: id, Ticket: id, Project: "app", State: run.StateHalted}).Save(dataDir)
			}
			dp := newFakeDeps(t)
			for i := 0; i < 6 && len(builds) == 0; i++ {
				if st := requestdrivertest.LoadRequest(t, dataDir, r.ID).State; st == request.StateSpecReview || st == request.StatePlanReview {
					if _, err := request.Approve(dataDir, r.ID, "alice", time.Now(), nil); err != nil {
						t.Fatalf("approve at %s: %v", st, err)
					}
				}
				if err := requestdrivertest.DriveRequests(dp, context.Background(), dataDir, tc.cfg, requestdrivertest.FailingSpecDraftRunner(t), requestdrivertest.FailingPlanTicketsRunner(t), runner); err != nil {
					t.Fatal(err)
				}
			}
			if len(builds) == 0 {
				got := requestdrivertest.LoadRequest(t, dataDir, r.ID)
				t.Fatalf("no ticket build ran: state %q (%s)", got.State, got.Error)
			}
			if got := reviewArgs(builds[0]); got != tc.wantArgs {
				t.Errorf("review args %q, want %q", got, tc.wantArgs)
			}
		})
	}
}

// Every build of the ticket gets the same policy: the advice round after an
// accepted first build of a request whose spec its submission approved runs
// with the review off too.
func TestAnAdviceRoundOfASpecItsSubmissionApprovedRunsWithTheReviewOff(t *testing.T) {
	f := newAdviceFixture(t, adviceFindings)
	markSpecApprovedBySubmission(t, f.dataDir, f.id)
	_, lastArgs := f.acceptingRounds(t)
	if err := f.drive(t, context.Background(), f.buildRunner); err != nil {
		t.Fatalf("drive: %v", err)
	}
	if len(f.buildArgs) != 1 || len(*lastArgs) == 0 {
		t.Fatalf("builds = %d, advice round args %v; want one build and one advice round", len(f.buildArgs), *lastArgs)
	}
	for name, args := range map[string][]string{"first build": f.buildArgs[0], "advice round": *lastArgs} {
		if got := reviewArgs(args); got != defaultOff {
			t.Errorf("%s: review args %q, want %q", name, got, defaultOff)
		}
	}
}

// A pull-request review round of such a request runs with the review off;
// the same round of any other request forwards no policy.
func TestAPRReviewRoundOfASpecItsSubmissionApprovedRunsWithTheReviewOff(t *testing.T) {
	threads := []forge.Thread{{ID: "thread-1", Path: "main.go", Line: 3, Author: "alice", Body: "rename this", CommentID: 5}}
	state := forge.ReviewState{State: "OPEN", BlocksReadyThreads: threads, ActionableThreads: threads}
	cfg := requestdriver.WorkerConfig{PrPollInterval: time.Minute, MaxReviewRounds: 2}
	for _, approvedBySubmission := range []bool{true, false} {
		dp := newFakeDeps(t)
		r, dataDir := requestdrivertest.StubPRReviewTestFixture(t, 1)
		if approvedBySubmission {
			markSpecApprovedBySubmission(t, dataDir, r.ID)
			r = requestdrivertest.LoadRequest(t, dataDir, r.ID)
		}
		stubPRReviewDeps(dp, t, state, nil)
		var builds [][]string
		dp.runTicketFn = func(ctx context.Context, args []string, onReady func(*run.Run)) error {
			builds = append(builds, args)
			return reviewFlaggedRoundRun(t, dataDir, requestdrivertest.ArgValue(args, "-ticket"), "x").Save(dataDir)
		}
		dp.replyToReviewCommentFn = func(context.Context, string, int64, string) error { return nil }
		dp.listReviewCommentsFn = func(context.Context, string) ([]requestdriver.ReviewComment, error) { return nil, nil }
		if err := requestdriver.AdvancePRReview(dp, context.Background(), dataDir, r, cfg, time.Now()); err != nil {
			t.Fatal(err)
		}
		if len(builds) == 0 {
			t.Fatalf("approved by submission %v: the comment started no round", approvedBySubmission)
		}
		got := reviewArgs(builds[0])
		if approvedBySubmission && got != defaultOff {
			t.Errorf("approved by submission: review args %q, want %q", got, defaultOff)
		}
		if !approvedBySubmission && got != "" {
			t.Errorf("a person's approval: review args %q forwarded, want none", got)
		}
	}
}

// A check corrective round after the first build of a request that waited at
// no human gate asks for the review off by default, as the first build did.
func TestACorrectiveRoundOfASpecItsSubmissionApprovedAsksForTheReviewOff(t *testing.T) {
	dp := newFakeDeps(t)
	dataDir, id := requestdrivertest.BuildingFixture(dp, t, 1)
	markSpecApprovedBySubmission(t, dataDir, id)
	branch := "factoryd/" + id + "-001"
	baseSHA, resultSHA := fmt.Sprintf("%040d", 1), fmt.Sprintf("%040d", 2)
	var first []string
	quarantined := checkQuarantinedBuildRunner(t, dataDir, branch, baseSHA, resultSHA, "repo-lint")
	buildRunner := func(ctx context.Context, args []string, onReady func(*run.Run)) error {
		first = args
		return quarantined(ctx, args, onReady)
	}
	calls, lastArgs := requestdrivertest.StubReviewCorrectiveRunner(&dp.runTicketFn, t, dataDir, func(dataDir, roundRunID string) *run.Run {
		return &run.Run{ID: roundRunID, State: run.StateAccepted, Branch: branch, PullRequestURL: "https://github.com/acme/app/pull/7"}
	})
	cfg := requestdriver.WorkerConfig{ReviewCorrectiveRounds: 1, OpenPullRequest: true}
	if err := requestdrivertest.DriveRequests(dp, context.Background(), dataDir, cfg, requestdrivertest.FailingSpecDraftRunner(t), requestdrivertest.FailingPlanTicketsRunner(t), buildRunner); err != nil {
		t.Fatalf("driveRequests: %v", err)
	}
	if *calls != 1 {
		t.Fatalf("corrective rounds = %d, want 1", *calls)
	}
	for name, args := range map[string][]string{"first build": first, "corrective round": *lastArgs} {
		if got := reviewArgs(args); got != defaultOff {
			t.Errorf("%s: review args %q, want %q", name, got, defaultOff)
		}
	}
}

// An advice round whose own build ran no code review leaves a comment that
// says so, never "a fresh review", read from the round's own run record.
func TestAnAdviceRoundWithNoReviewSaysItRanNone(t *testing.T) {
	f := newAdviceFixture(t, adviceFindings)
	requestdrivertest.StubReviewCorrectiveRunner(&f.dp.runTicketFn, t, f.dataDir, func(dataDir, id string) *run.Run {
		rr := f.adviceRun(t, id, run.StateAccepted, true)
		rr.CodeReview = nil
		return rr
	})
	if err := f.drive(t, context.Background(), f.buildRunner); err != nil {
		t.Fatalf("drive: %v", err)
	}
	if len(f.comments) != 1 {
		t.Fatalf("comments = %d, want one after the push", len(f.comments))
	}
	if c := f.comments[0]; strings.Contains(c, "fresh review") || !strings.Contains(c, "ran no AI code review") {
		t.Errorf("the comment claims a review the round did not run:\n%s", c)
	}
}
