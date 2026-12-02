package requestdriver_test

import (
	"context"
	"os"
	"os/exec"
	"path/filepath"
	"testing"
	"time"

	"buildgate/internal/request"
	"buildgate/internal/requestdriver"
	"buildgate/internal/requestdriver/requestdrivertest"
	"buildgate/internal/testfixture"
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

// A spec the model drafted keeps the human approval (SC-006). The request is
// as a handed-over one in every other way: the same bytes as the drafted
// spec, with their hash recorded at submit; only SpecImported is false.
func TestADraftedSpecStillWaitsAtSpecReview(t *testing.T) {
	dataDir := t.TempDir()
	r := requestdrivertest.SubmittedHandedOverRequest(t, dataDir, requestdrivertest.DraftedSpec)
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

// repoWithFactoryYML is a git repository whose HEAD commit holds .factory.yml
// with content: the file is read from the commit, as the driver reads it.
func repoWithFactoryYML(t *testing.T, content string) string {
	t.Helper()
	dir := testfixture.NewGitRepo(t)
	if err := os.WriteFile(filepath.Join(dir, ".factory.yml"), []byte(content), 0o644); err != nil {
		t.Fatal(err)
	}
	for _, args := range [][]string{{"add", ".factory.yml"}, {"-c", "user.name=t", "-c", "user.email=t@example.invalid", "commit", "-q", "-m", "factory config"}} {
		if out, err := exec.Command("git", append([]string{"-C", dir}, args...)...).CombinedOutput(); err != nil {
			t.Fatalf("git %v: %v: %s", args, err, out)
		}
	}
	return dir
}

// advanceToReview drives r's spec_drafting pass with a read-back that records
// whether it ran, and reports that.
func advanceToReview(t *testing.T, dataDir string, r *request.Request) (readBackRan bool) {
	t.Helper()
	cfg := readBackConfig(func(context.Context, string, *request.Request, string, requestdriver.WorkerConfig) (*request.ReadBack, *request.SpecEvidence, error) {
		readBackRan = true
		return draftedReadBack(), &request.SpecEvidence{}, nil
	})
	if err := requestdriver.AdvanceSpecDrafting(newFakeDeps(t), context.Background(), dataDir, r, cfg, requestdrivertest.FailingSpecDraftRunner(t), time.Now()); err != nil {
		t.Fatal(err)
	}
	return readBackRan
}

// A request that opted in to review (its own flag, or the repository's
// committed .factory.yml) keeps both gates: its handed-over spec is read back
// and waits at spec_review.
func TestAPlanReviewOptInKeepsBothGates(t *testing.T) {
	for _, tc := range []string{"request", "repository"} {
		t.Run(tc, func(t *testing.T) {
			dataDir := t.TempDir()
			r := requestdrivertest.SubmittedHandedOverRequest(t, dataDir, requestdrivertest.CanonicalValidSpec)
			if tc == "request" {
				r.PlanReview = true
			} else {
				r.Workspace = repoWithFactoryYML(t, "verify_command: make verify\nplan_review: true\n")
			}
			if err := r.Save(dataDir); err != nil {
				t.Fatal(err)
			}
			ran := advanceToReview(t, dataDir, r)
			if r.State != request.StateSpecReview || !ran || r.ReadBack == nil {
				t.Fatalf("State = %q, read-back ran = %v, ReadBack = %+v; want spec_review after a read-back", r.State, ran, r.ReadBack)
			}
		})
	}
}

// Every condition that does not hold sends the handed-over spec to
// spec_review through the read-back, and leaves no approval pinned.
func TestAHandedOverSpecFallsBackToSpecReview(t *testing.T) {
	withDecision := requestdrivertest.CanonicalValidSpec[:len(requestdrivertest.CanonicalValidSpec)-len("None.\n")] + "1. [NEEDS DECISION] Keep the key for how long?\n"
	cases := []struct {
		name  string
		setup func(t *testing.T, dataDir string) *request.Request
	}{
		{"imported bytes changed after submit", func(t *testing.T, dataDir string) *request.Request {
			r := requestdrivertest.SubmittedHandedOverRequest(t, dataDir, requestdrivertest.CanonicalValidSpec)
			if err := os.WriteFile(request.ImportedSpecPath(dataDir, r.ID), []byte(requestdrivertest.CanonicalValidSpec+"\nA late edit.\n"), 0o600); err != nil {
				t.Fatal(err)
			}
			return r
		}},
		{"open decision", func(t *testing.T, dataDir string) *request.Request {
			return requestdrivertest.SubmittedHandedOverRequest(t, dataDir, withDecision)
		}},
		{"malformed .factory.yml", func(t *testing.T, dataDir string) *request.Request {
			r := requestdrivertest.SubmittedHandedOverRequest(t, dataDir, requestdrivertest.CanonicalValidSpec)
			r.Workspace = repoWithFactoryYML(t, "verify_command: [unclosed\n")
			if err := r.Save(dataDir); err != nil {
				t.Fatal(err)
			}
			return r
		}},
	}
	for _, tc := range cases {
		t.Run(tc.name, func(t *testing.T) {
			dataDir := t.TempDir()
			r := tc.setup(t, dataDir)
			ran := advanceToReview(t, dataDir, r)
			if r.State != request.StateSpecReview || !ran {
				t.Fatalf("State = %q, read-back ran = %v; want spec_review after a read-back", r.State, ran)
			}
			if len(r.ApprovedSHA256) != 0 {
				t.Errorf("ApprovedSHA256 = %v, want none", r.ApprovedSHA256)
			}
		})
	}
}
