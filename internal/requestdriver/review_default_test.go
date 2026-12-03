package requestdriver_test

import (
	"context"
	"testing"
	"time"

	"buildgate/internal/codereview"
	"buildgate/internal/forge"
	"buildgate/internal/request"
	"buildgate/internal/requestdriver"
	"buildgate/internal/requestdriver/requestdrivertest"
	"buildgate/internal/run"
)

// reviewPolicyArg is the -code-review-policy value args carry, and whether
// they carry the flag at all.
func reviewPolicyArg(args []string) (string, bool) {
	return requestdrivertest.ArgValue(args, "-code-review-policy"), requestdrivertest.HasFlag(args, "-code-review-policy")
}

// TestBuildTicketRunArgsTurnsTheReviewOffForASpecItsSubmissionApproved: an
// entry of a request built from a handed-over spec its submission approved
// runs with the review off when the operator set no policy, and with the
// operator's policy, once, when they did.
func TestBuildTicketRunArgsTurnsTheReviewOffForASpecItsSubmissionApproved(t *testing.T) {
	entry := &requestdriver.QueueEntry{ID: "t1", Workspace: "/repo", SpecPath: "/repo/spec.md", VerifyCommand: "make verify", ReviewOffByDefault: true}
	if got, ok := reviewPolicyArg(requestdriver.BuildTicketRunArgs("data", entry, requestdriver.WorkerConfig{})); !ok || got != codereview.PolicyOff {
		t.Errorf("no policy set: -code-review-policy = %q (present %v), want off", got, ok)
	}
	args := requestdriver.BuildTicketRunArgs("data", entry, requestdriver.WorkerConfig{CodeReviewPolicy: codereview.PolicyRequired, CodeReviewPolicyExplicit: true})
	n := 0
	for _, a := range args {
		if a == "-code-review-policy" {
			n++
		}
	}
	if got, _ := reviewPolicyArg(args); n != 1 || got != codereview.PolicyRequired {
		t.Errorf("policy set: args = %v, want one -code-review-policy required", args)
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
	if got, ok := reviewPolicyArg(builds[0]); ok {
		t.Errorf("-code-review-policy %q forwarded, want none", got)
	}
}

// Handed over and approved by its submission, a request's first build runs
// with the review off; a request whose spec waited at spec_review for a person
// (the request's own plan_review, or the repository's) forwards no policy, so
// the build's default, the review on, applies. A set policy wins either way.
func TestTheFirstBuildOfASpecItsSubmissionApprovedRunsWithTheReviewOff(t *testing.T) {
	cases := []struct {
		name       string
		optIn      string // "", "request" or "repository"
		cfg        requestdriver.WorkerConfig
		wantPolicy string // "" for no flag
	}{
		{"approved by its submission", "", requestdriver.WorkerConfig{}, codereview.PolicyOff},
		{"approved by its submission, policy set", "", requestdriver.WorkerConfig{CodeReviewPolicy: codereview.PolicyAdvisory, CodeReviewPolicyExplicit: true}, codereview.PolicyAdvisory},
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
			got, ok := reviewPolicyArg(builds[0])
			if tc.wantPolicy == "" {
				if ok {
					t.Errorf("-code-review-policy %q forwarded, want none", got)
				}
			} else if got != tc.wantPolicy {
				t.Errorf("-code-review-policy = %q (present %v), want %q", got, ok, tc.wantPolicy)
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
		if got, ok := reviewPolicyArg(args); got != codereview.PolicyOff {
			t.Errorf("%s: -code-review-policy = %q (present %v), want off", name, got, ok)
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
		got, ok := reviewPolicyArg(builds[0])
		if approvedBySubmission && got != codereview.PolicyOff {
			t.Errorf("approved by submission: -code-review-policy = %q (present %v), want off", got, ok)
		}
		if !approvedBySubmission && ok {
			t.Errorf("a person's approval: -code-review-policy %q forwarded, want none", got)
		}
	}
}
