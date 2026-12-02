package requestdriver_test

import (
	"context"
	"os"
	"path/filepath"
	"testing"
	"time"

	"buildgate/internal/request"
	"buildgate/internal/requestdriver"
	"buildgate/internal/requestdriver/requestdrivertest"
)

func failingReadBack(t *testing.T) requestdriver.WorkerConfig {
	t.Helper()
	return readBackConfig(func(context.Context, string, *request.Request, string, requestdriver.WorkerConfig) (*request.ReadBack, *request.SpecEvidence, error) {
		t.Fatal("the read-back ran")
		return nil, nil, nil
	})
}

// A spec the operator handed over, with no plan and no opt-in, is approved by
// its submission: no read-back job, no spec_review, the factory on the
// History entry, and one ticket, the spec itself, after the next pass.
func TestAHandedOverSpecBuildsWithoutSpecReview(t *testing.T) {
	dataDir := t.TempDir()
	r := requestdrivertest.SubmittedHandedOverRequest(t, dataDir, requestdrivertest.CanonicalValidSpec)
	r.VerifyCommand = "make verify"
	if err := r.Save(dataDir); err != nil {
		t.Fatal(err)
	}
	cfg := failingReadBack(t)
	if err := requestdriver.AdvanceSpecDrafting(newFakeDeps(t), context.Background(), dataDir, r, cfg, requestdrivertest.FailingSpecDraftRunner(t), time.Now()); err != nil {
		t.Fatal(err)
	}
	got := requestdrivertest.LoadRequest(t, dataDir, r.ID)
	if got.State != request.StatePlanning {
		t.Fatalf("State = %q, want planning", got.State)
	}
	for _, h := range got.History {
		if h.To == request.StateSpecReview {
			t.Fatalf("History entered spec_review: %+v", h)
		}
	}
	last := got.History[len(got.History)-1]
	if last.From != request.StateSpecDrafting || last.To != request.StatePlanning || last.By != "factory" {
		t.Errorf("last History entry = %+v, want the factory's spec_drafting -> planning", last)
	}
	if got.ReadBack != nil || got.ApprovedBy != "" {
		t.Errorf("ReadBack = %+v, ApprovedBy = %q, want neither", got.ReadBack, got.ApprovedBy)
	}
	if err := request.VerifyApprovedHashes(dataDir, got); err != nil || got.ApprovedSHA256["spec.md"] == "" {
		t.Errorf("spec.md not pinned and verifying: %v %v", got.ApprovedSHA256, err)
	}
	if err := requestdrivertest.DriveRequests(newFakeDeps(t), context.Background(), dataDir, cfg, requestdrivertest.FailingSpecDraftRunner(t), requestdrivertest.FailingPlanTicketsRunner(t), requestdrivertest.FailingBuildRunner(t)); err != nil {
		t.Fatal(err)
	}
	built := requestdrivertest.LoadRequest(t, dataDir, r.ID)
	if built.State != request.StateBuilding || built.TicketCount != 1 {
		t.Fatalf("State = %q (%s), tickets %d; want building with one ticket", built.State, built.Error, built.TicketCount)
	}
}

// A spec the model drafted keeps the human approval (SC-006), whatever
// SubmittedSpecSHA256 says.
func TestADraftedSpecStillWaitsAtSpecReview(t *testing.T) {
	dataDir := t.TempDir()
	r := requestdrivertest.SubmittedHandedOverRequest(t, dataDir, requestdrivertest.CanonicalValidSpec)
	r.SpecImported = false
	if err := r.Save(dataDir); err != nil {
		t.Fatal(err)
	}
	draft := func(context.Context, string, *request.Request, requestdriver.WorkerConfig) (string, *request.SpecEvidence, error) {
		return requestdrivertest.DraftedSpec, &request.SpecEvidence{}, nil
	}
	if err := requestdriver.AdvanceSpecDrafting(newFakeDeps(t), context.Background(), dataDir, r, failingReadBack(t), draft, time.Now()); err != nil {
		t.Fatal(err)
	}
	if r.State != request.StateSpecReview {
		t.Fatalf("State = %q, want spec_review", r.State)
	}
}

// A request that opted in to review (its own flag, or the repository's
// .factory.yml) keeps both gates: its handed-over spec is read back and waits
// at spec_review.
func TestAPlanReviewOptInKeepsBothGates(t *testing.T) {
	for _, tc := range []string{"request", "repository"} {
		t.Run(tc, func(t *testing.T) {
			dataDir := t.TempDir()
			r := requestdrivertest.SubmittedHandedOverRequest(t, dataDir, requestdrivertest.CanonicalValidSpec)
			if tc == "request" {
				r.PlanReview = true
			} else {
				r.Workspace = t.TempDir()
				if err := os.WriteFile(filepath.Join(r.Workspace, ".factory.yml"), []byte("verify_command: make verify\nplan_review: true\n"), 0o644); err != nil {
					t.Fatal(err)
				}
			}
			if err := r.Save(dataDir); err != nil {
				t.Fatal(err)
			}
			ran := false
			cfg := readBackConfig(func(context.Context, string, *request.Request, string, requestdriver.WorkerConfig) (*request.ReadBack, *request.SpecEvidence, error) {
				ran = true
				return draftedReadBack(), &request.SpecEvidence{}, nil
			})
			if err := requestdriver.AdvanceSpecDrafting(newFakeDeps(t), context.Background(), dataDir, r, cfg, requestdrivertest.FailingSpecDraftRunner(t), time.Now()); err != nil {
				t.Fatal(err)
			}
			if r.State != request.StateSpecReview || !ran || r.ReadBack == nil {
				t.Fatalf("State = %q, read-back ran = %v, ReadBack = %+v; want spec_review after a read-back", r.State, ran, r.ReadBack)
			}
		})
	}
}
