package requestdriver_test

import (
	"context"
	"errors"
	"slices"
	"strings"
	"testing"
	"time"

	"buildgate/internal/request"
	"buildgate/internal/requestdriver"
	"buildgate/internal/requestdriver/requestdrivertest"
	"buildgate/internal/sandbox"
	"buildgate/internal/unresolved"
)

// providerBody is what the provider's refusal said, as the job's log quoted
// it into the job's error: it is not the operator's line.
const providerBody = `model route error: factoryd-relay API error (429): {"type":"usage_limit_reached","plan_type":"plus"`

// quotaJobError is a model job's failure as cmd/factoryd's launch returns it
// when the meter's record says the provider's limit refused the job.
func quotaJobError(route, retryAt, resetAt string) error {
	return sandbox.ProviderQuotaError{Route: route, RetryAt: retryAt, ResetAt: resetAt,
		Err: errors.New(`draft_spec.py exited 2; its log's last reason line: "` + providerBody + `" (see logs/draft_spec.log)`)}
}

// specDraftingRequest saves a text request in spec_drafting.
func specDraftingRequest(t *testing.T, dataDir string) *request.Request {
	t.Helper()
	if err := request.SaveText(dataDir, "req-1", "text"); err != nil {
		t.Fatal(err)
	}
	r := request.New("req-1", "/repos/app", "app", request.Source{Kind: request.SourceText}, time.Now())
	r.State = request.StateSpecDrafting
	if err := r.Save(dataDir); err != nil {
		t.Fatal(err)
	}
	return r
}

// A spec drafting job the provider's limit refused is no verdict on the
// work: the request waits in resume_review with cause provider_quota, the
// refused route held and the reset time said, not the provider's body; once
// the limit has reset the factory resumes it by itself and the drafting
// reruns.
func TestASpecDraftingJobRefusedByTheProviderLimitWaitsAndResumesAfterTheReset(t *testing.T) {
	dataDir := t.TempDir()
	r := specDraftingRequest(t, dataDir)
	resetAt := time.Now().Add(2 * time.Hour).UTC().Truncate(time.Second).Format(time.RFC3339)
	jobErr := quotaJobError("codex", "", resetAt)
	runner, calls := stubSpecDraftRunner("", nil, jobErr)
	if err := requestdriver.AdvanceSpecDrafting(newFakeDeps(t), context.Background(), dataDir, r, requestdriver.WorkerConfig{}, runner, time.Now()); err != nil {
		t.Fatal(err)
	}
	got := requestdrivertest.LoadRequest(t, dataDir, "req-1")
	if got.State != request.StateResumeReview || got.Resume == nil || got.Resume.Cause != unresolved.ProviderQuota || got.Resume.FromState != request.StateSpecDrafting {
		t.Fatalf("state %s resume %+v (error %q), want resume_review from spec_drafting with cause provider_quota", got.State, got.Resume, got.Error)
	}
	if got.Resume.LostRunID != "" || !slices.Equal(got.Resume.Routes, []string{"codex"}) || got.Resume.ResetAt != resetAt || got.Resume.RetryAt != resetAt {
		t.Errorf("Resume = %+v, want no run, route codex held, reset and retry at %s", got.Resume, resetAt)
	}
	if !strings.Contains(got.Error, "try again after "+resetAt) || strings.Contains(got.Error, "usage_limit_reached") {
		t.Errorf("Error = %q, want the reset time and not the provider's body", got.Error)
	}
	if holder, err := request.RouteHolder(dataDir, "codex", "", time.Now()); err != nil || holder == nil || holder.ID != "req-1" {
		t.Errorf("RouteHolder(codex) = %v, %v; want the waiting request to hold the route", holder, err)
	}

	at, _ := time.Parse(time.RFC3339, resetAt)
	if resumed, _ := autoResume(t, dataDir, "req-1", autoResumeConfig(), at); resumed {
		t.Fatal("resumed before the reset")
	}
	resumed, after := autoResume(t, dataDir, "req-1", autoResumeConfig(), at.Add(request.AutoResumeMargin+time.Second))
	if !resumed || after.State != request.StateSpecDrafting || after.AutoResumed == nil || after.AutoResumed.RetryAt != resetAt {
		t.Fatalf("resumed = %t, state %s, AutoResumed %+v; want spec_drafting resumed after the reset", resumed, after.State, after.AutoResumed)
	}

	again, againCalls := stubSpecDraftRunner(requestdrivertest.DraftedSpec, &request.SpecEvidence{}, nil)
	if err := requestdriver.AdvanceSpecDrafting(newFakeDeps(t), context.Background(), dataDir, after, requestdriver.WorkerConfig{}, again, time.Now()); err != nil {
		t.Fatal(err)
	}
	if *calls != 1 || *againCalls != 1 {
		t.Errorf("drafting calls = %d then %d, want the job run again after the resume", *calls, *againCalls)
	}
	if final := requestdrivertest.LoadRequest(t, dataDir, "req-1"); final.State != request.StateSpecReview {
		t.Errorf("state after the rerun = %s (error %q), want spec_review", final.State, final.Error)
	}
}

// A provider refusal that gave no time keeps the job's words as the detail
// (nothing else says what happened) and is not resumed by the factory; the
// route is still held.
func TestASpecDraftingJobRefusedWithNoResetTimeWaitsForTheOperator(t *testing.T) {
	dataDir := t.TempDir()
	r := specDraftingRequest(t, dataDir)
	runner, _ := stubSpecDraftRunner("", nil, quotaJobError("codex", "", ""))
	if err := requestdriver.AdvanceSpecDrafting(newFakeDeps(t), context.Background(), dataDir, r, requestdriver.WorkerConfig{}, runner, time.Now()); err != nil {
		t.Fatal(err)
	}
	got := requestdrivertest.LoadRequest(t, dataDir, "req-1")
	if got.State != request.StateResumeReview || got.Resume.Cause != unresolved.ProviderQuota || !slices.Equal(got.Resume.Routes, []string{"codex"}) {
		t.Fatalf("state %s resume %+v, want resume_review on provider_quota holding codex", got.State, got.Resume)
	}
	if !strings.Contains(got.Error, "the job reported: draft_spec.py exited 2") {
		t.Errorf("Error = %q, want the job's detail when the provider gave no time", got.Error)
	}
	if _, due := got.AutoResumeDue(time.Now().Add(24 * time.Hour)); due {
		t.Error("a refusal with no reset time is resumed by the factory")
	}
}

// The provider's retry time is the one the prompt says when the meter
// recorded both.
func TestAPlanDraftingJobRefusedByTheProviderLimitWaitsInResumeReview(t *testing.T) {
	dataDir, id := requestdrivertest.ApprovedPlanningFixture(t, requestdrivertest.TwoCriteriaSpec, "make verify")
	usePlanningJob(t, dataDir, id)
	r := requestdrivertest.LoadRequest(t, dataDir, id)
	retryAt := time.Now().Add(time.Hour).UTC().Truncate(time.Second).Format(time.RFC3339)
	resetAt := time.Now().Add(2 * time.Hour).UTC().Truncate(time.Second).Format(time.RFC3339)
	runner := func(context.Context, string, *request.Request, requestdriver.WorkerConfig, string) ([]requestdriver.DraftedTicket, *request.PlanEvidence, error) {
		return nil, nil, quotaJobError("codex", retryAt, resetAt)
	}
	if err := requestdriver.AdvancePlanning(newFakeDeps(t), context.Background(), dataDir, r, requestdriver.WorkerConfig{}, runner, time.Now()); err != nil {
		t.Fatal(err)
	}
	got := requestdrivertest.LoadRequest(t, dataDir, id)
	if got.State != request.StateResumeReview || got.Resume.Cause != unresolved.ProviderQuota || got.Resume.FromState != request.StatePlanning {
		t.Fatalf("state %s resume %+v (error %q), want resume_review from planning on provider_quota", got.State, got.Resume, got.Error)
	}
	if got.Resume.RetryAt != retryAt || got.Resume.ResetAt != resetAt || !strings.Contains(got.Error, "try again after "+retryAt) {
		t.Errorf("Resume %+v, Error %q: want retry %s said and reset %s recorded", got.Resume, got.Error, retryAt, resetAt)
	}
}

// Any other failure of a model job still halts the request.
func TestASpecDraftingJobThatFailedForAnotherReasonHalts(t *testing.T) {
	dataDir := t.TempDir()
	r := specDraftingRequest(t, dataDir)
	runner, _ := stubSpecDraftRunner("", nil, errors.New("draft_spec.py exited 2; "+providerBody))
	if err := requestdriver.AdvanceSpecDrafting(newFakeDeps(t), context.Background(), dataDir, r, requestdriver.WorkerConfig{}, runner, time.Now()); err != nil {
		t.Fatal(err)
	}
	if got := requestdrivertest.LoadRequest(t, dataDir, "req-1"); got.State != request.StateHalted {
		t.Errorf("state %s, want halted: the error's words name no cause", got.State)
	}
}
