package requestdriver

import (
	"buildgate/internal/codereview"
	"buildgate/internal/evidence"
	"buildgate/internal/request"
	"buildgate/internal/run"
	"buildgate/internal/sandbox"
	"buildgate/internal/sanitize"
	"buildgate/internal/unresolved"
	"errors"
	"fmt"
	"log"
	"path/filepath"
	"time"
	"unicode/utf8"
)

// unresolvedCauseOf is why runRecord says nothing about the work, "" when
// it is a result: a halted run's recorded cause (run.UnresolvedCauseOf), or
// a quarantined run whose only failure is a review that gave no verdict
// (reviewNoVerdictCause). It is the one test the ticket build, the
// corrective round and the PR-review round all apply.
func unresolvedCauseOf(runRecord *run.Run) unresolved.Cause {
	if cause := run.UnresolvedCauseOf(runRecord); cause != "" {
		return cause
	}
	return reviewNoVerdictCause(runRecord)
}

// reviewNoVerdictCause is the cause of a quarantined run every one of whose
// failed gates is a review that did not answer (reviewShapeOnly,
// reviewUnavailable: read from the gate results, the verdicts and the
// reviewer's availability, never from what the reviewer printed). Why it
// did not answer is the meter's record of the review's last launch
// (run.ModelRouteCause); a review whose model was served and still gave no
// verdict is unresolved.NoVerdict. "" for any other run.
func reviewNoVerdictCause(runRecord *run.Run) unresolved.Cause {
	if runRecord == nil || runRecord.State != run.StateQuarantined || !reviewShapeOnly(runRecord) || !reviewUnavailable(runRecord) {
		return ""
	}
	if cause := run.ModelRouteCause(run.LastReviewCalls(runRecord)); cause != "" {
		return cause
	}
	return unresolved.NoVerdict
}

// modelJobLostStep is the lost step of a model job or a ticket build whose
// failure is no verdict on the work, read from err's chain alone, where the
// fact was put when it was observed; the wording of err is never read, and is
// at most the reason line's detail. ok is false for any other error. Two
// facts make one:
//
//   - sandbox.ErrRouteCredential: the step made no model request because
//     its route's credential could not be used (the worker's credential
//     resolver, route selection when every route failed on its credential,
//     or the sandbox runtime refusing a credential that expires before the
//     step's budget ends): unresolved.RouteCredential.
//   - sandbox.ProviderQuotaError: the meter's record of a model job's launch
//     says the provider refused its requests with its own limit:
//     unresolved.ProviderQuota, with the refused route, which holds every
//     other launch on it while the request waits (request.RouteHolder), and
//     the provider's times, which the prompt says and the automatic resume
//     waits for. The job's own words are left out when the provider gave a
//     time: they quote the provider's refusal, not when it ends.
func modelJobLostStep(err error) (step request.LostStep, ok bool) {
	var quota sandbox.ProviderQuotaError
	switch {
	case errors.Is(err, sandbox.ErrRouteCredential):
		return request.LostStep{Cause: unresolved.RouteCredential, Detail: jobFailureDetail(err)}, true
	case errors.As(err, &quota):
		return providerQuotaStep(quota), true
	}
	return request.LostStep{}, false
}

// providerQuotaStep is modelJobLostStep's step for a model job the
// provider's limit refused. RetryAt, the time the prompt says, falls back to
// the reset of the refusal that ended the job when the provider sent no
// other.
func providerQuotaStep(quota sandbox.ProviderQuotaError) request.LostStep {
	step := request.LostStep{Cause: unresolved.ProviderQuota, RetryAt: quota.RetryAt, ResetAt: quota.ResetAt}
	if step.RetryAt == "" {
		step.RetryAt = quota.ResetAt
	}
	if quota.Route != "" {
		step.Routes = []string{quota.Route}
	}
	if step.RetryAt == "" {
		step.Detail = jobFailureDetail(quota.Err)
	}
	return step
}

// lostStepOf describes runRecord, a run that gave no verdict for cause, for
// request.EnterResumeReview: the run a resume continues (kept is false when
// its worktree was not kept), the time the provider said to try again, and
// the reset of the refusal that ended the step (ResetAt).
// That time is the meter's (run.ProviderRetryAt); when the meter recorded
// none, it is the time of day the provider's message gave in the run's
// retained review evidence (providerResetTimeInEvidence), which names no
// cause and decides nothing.
func lostStepOf(dataDir string, runRecord *run.Run, cause unresolved.Cause, kept bool) request.LostStep {
	step := request.LostStep{Cause: cause}
	if kept {
		step.RunID = runRecord.ID
	}
	if cause == unresolved.ProviderQuota {
		// The routes it refused hold every other launch on them while this
		// request waits (request.RouteHolder).
		step.Routes = run.QuotaRefusedRoutes(runRecord)
		step.RetryAt = run.ProviderRetryAt(runRecord)
		if step.RetryAt == "" {
			step.RetryAt = providerResetTimeInEvidence(dataDir, runRecord.ID)
		}
		// The reset of the refusal that ended the step, from the launch
		// whose ledger gave the cause: a halted run's last launch, a review
		// that did not answer's own.
		calls := run.LastCalls(runRecord)
		if run.UnresolvedCauseOf(runRecord) == "" {
			calls = run.LastReviewCalls(runRecord)
		}
		step.ResetAt = run.QuotaResetAt(calls)
	}
	return step
}

// reviewEvidenceFiles are the review's evidence files as retained in a run's
// directory.
var reviewEvidenceFiles = []string{codereview.EvidenceFile}

// maxReviewEvidenceBytes bounds the read of a retained review evidence file,
// which a worker wrote.
const maxReviewEvidenceBytes = 10 << 20

// providerResetTimeInEvidence is codereview.ProviderResetTime over the
// review evidence retained for run id, said with the clock it is on; "" when
// no file holds one.
func providerResetTimeInEvidence(dataDir, id string) string {
	for _, name := range reviewEvidenceFiles {
		data, err := evidence.ReadHostileFile(filepath.Join(run.Dir(dataDir, id), name), maxReviewEvidenceBytes)
		if err != nil {
			continue
		}
		if at := codereview.ProviderResetTime(data); at != "" {
			return at + " by the worker container's clock"
		}
	}
	return ""
}

// keepForResume flags a quarantined run whose review gave no verdict as
// kept for a resume, so that a resume adopts its worktree and re-reviews
// the build it already holds, and no reaper takes the worktree first. It
// reports whether the run is kept. A run built on an existing branch
// (a corrective or PR-review round) has no worktree of its own to keep.
func keepForResume(dataDir string, runRecord *run.Run) bool {
	if runRecord.OnBranch != "" || runRecord.WorkspacePath == "" {
		return false
	}
	kept := false
	err := run.WithLock(dataDir, runRecord.ID, func() error {
		fresh, err := run.Load(dataDir, runRecord.ID)
		if err != nil {
			return err
		}
		if fresh.State != run.StateQuarantined {
			return fmt.Errorf("run is %s, no longer quarantined", fresh.State)
		}
		fresh.KeptForResume = true
		if err := fresh.Persist(dataDir); err != nil {
			return err
		}
		kept = true
		return nil
	})
	if err != nil {
		log.Printf("run %s: not kept for a resume: %v", runRecord.ID, err)
	}
	return kept
}

// afterUnjudgedTicketRun moves r to resume_review when runRecord is a
// quarantined ticket run whose review gave no verdict: nothing was judged,
// so there is no quarantine and no corrective build. handled is false for
// any other run.
func afterUnjudgedTicketRun(dp Deps, dataDir string, r *request.Request, runRecord *run.Run, now time.Time) (handled bool, err error) {
	cause := reviewNoVerdictCause(runRecord)
	if cause == "" {
		return false, nil
	}
	return true, EnterResumeReview(dp, dataDir, r, lostStepOf(dataDir, runRecord, cause, keepForResume(dataDir, runRecord)), now)
}

// maxJobFailureDetailBytes caps the job's own words in the reason line.
const maxJobFailureDetailBytes = 300

// jobFailureDetail is err as one sanitised line of at most
// maxJobFailureDetailBytes, cut on a rune boundary.
func jobFailureDetail(err error) string {
	if err == nil {
		return ""
	}
	line := sanitize.Line(err.Error())
	if len(line) <= maxJobFailureDetailBytes {
		return line
	}
	cut := maxJobFailureDetailBytes
	for cut > 0 && !utf8.RuneStart(line[cut]) {
		cut--
	}
	return line[:cut] + "..."
}
