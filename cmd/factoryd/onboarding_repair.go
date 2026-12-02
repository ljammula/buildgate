package main

import (
	"context"
	"errors"
	"fmt"
	"os"
	"path/filepath"
	"slices"
	"strings"
	"time"

	"buildgate/internal/modelrole"
	"buildgate/internal/projectconfig"
	"buildgate/internal/requestdriver"
)

// The setup agent's bounds: at most onboardingRepairMaxTries revisions, all
// within onboardingRepairBudget of the first failed baseline check, and no
// baseline check started with less than onboardingRepairBaselineFloor left.
const (
	onboardingRepairMaxTries      = 3
	onboardingRepairBudget        = 15 * time.Minute
	onboardingRepairBaselineFloor = 2 * time.Minute
)

// now is the real hostBoundary.now.
func (realHost) now() time.Time { return time.Now() }

// runDraftJob runs the drafting job with in; a job that proposes runs on the
// image the repository's declared toolchains need, with the session's
// registry proxy (proposeJobInput).
func (o *onboarding) runDraftJob(ctx context.Context, in agentsDraftJobInput) (agentsDraftJobResult, error) {
	if in.Propose {
		var err error
		if in, err = o.proposeJobInput(ctx, in); err != nil {
			return agentsDraftJobResult{}, err
		}
	}
	return runAgentsDraftJob(ctx, in)
}

// proposeJobInput is in for a job that proposes commands it runs to confirm
// them: on the image a run of the repository uses (toolchainImageFor), with
// the registry proxy built from the session settings as a run's is
// (registryProxyPolicyFor, not narrowed: no sandbox block is committed yet),
// unless the session config turns registry_proxy off.
func (o *onboarding) proposeJobInput(ctx context.Context, in agentsDraftJobInput) (agentsDraftJobInput, error) {
	image, err := toolchainImageFor(o.dp, ctx, o.w, o.repo, in.SandboxImage, in.Settings.SandboxDocker)
	if err != nil {
		return in, err
	}
	in.SandboxImage = image
	if in.Settings.RegistryProxyConfigured && !in.Settings.RegistryProxy {
		return in, nil
	}
	if in.RegistryProxy, err = registryProxyPolicyFor(in.Settings, in.Settings.RegistryProxyImage, nil); err != nil {
		return in, err
	}
	in.RegistryProxyHooks = o.dp.docker.registryProxyHooks()
	return in, nil
}

// afterFailedBaseline is commitAndPropose's step after the baseline check
// failed on sha. A failure the setup agent may repair (repairable) is
// repaired (repairUntilGreen); a revision that passed is the operator's to
// approve (approveRevision) before anything is pushed. It reports the commit
// and hash to propose and whether to go on to the pull request; otherwise
// the error to return (nil when a revision waits for approval). Every stop
// leaves no local branch it made and keeps the candidate.
func (o *onboarding) afterFailedBaseline(ctx context.Context, missing []string, sha string, block *projectconfig.Sandbox, baselineErr error) (string, string, bool, error) {
	failure := fmt.Errorf("%s", baselineCheckSentence(baselineErr))
	failed, ok := o.repairable(missing, sha)
	if !ok {
		fmt.Fprintf(o.w, "\nThe baseline check failed on the onboarding commit, so nothing was pushed and no pull request was opened. Its logs are in the directory it names above, under %s. %s\n", filepath.Join(o.cfg.DataDir, baselineChecksDir), o.removeFailedBranch(ctx, sha))
		return "", "", false, failure
	}
	res, why := o.repairUntilGreen(ctx, missing, sha, block, failed)
	if res == nil {
		fmt.Fprintf(o.w, "\nThe setup agent did not make the baseline check pass (%s), so nothing was pushed and no pull request was opened. The failed checks' logs: %s. %s\n", why, strings.Join(o.repairLogs, ", "), o.dropRepairBranch(ctx, o.repairCommit))
		return "", "", false, failure
	}
	approved, err := o.approveRevision(res)
	if err != nil || !approved {
		msg := o.dropRepairBranch(ctx, res.sha)
		if err == nil {
			o.revisionPending = true
			fmt.Fprintf(o.w, "\nNothing was pushed. %s To approve exactly these revised files:\n  %s -approve-onboarding %s\n", msg, o.cfg.CommandName, res.hash)
		}
		return "", "", false, err
	}
	o.repairTries = res.tries
	return res.sha, res.hash, true, nil
}

// repairable reports whether a failed baseline check of sha is the setup
// agent's to repair, with the check's record: onboarding drafts .factory.yml
// (a committed file is never rewritten), the operator gave no verify command
// of their own, the check recorded a failure of the command itself at sha
// (failedBaselineRecord.repairable; a check that did not finish records
// none), and a model route resolves for the job. Each is a fact of the
// flow's state or the record's fields, never of a log line.
func (o *onboarding) repairable(missing []string, sha string) (*failedBaselineRecord, bool) {
	if !slices.Contains(missing, projectconfig.FileName) || o.cfg.VerifyOverride != "" {
		return nil, false
	}
	failed, err := readFailedBaselineRecord(o.cfg.DataDir, o.repo)
	if err != nil || failed.Commit != sha || !failed.repairable() {
		return nil, false
	}
	cfg := requestdriver.WorkerConfig{Sandboxes: o.cfg.Agents.Sandboxes, SandboxImage: o.cfg.Agents.SandboxImage, Settings: o.cfg.Agents.Settings}
	if _, err := resolveRequestJobRole(cfg, modelrole.StagePlanning, "AGENTS.md drafting", "", ""); err != nil {
		return nil, false
	}
	return failed, true
}

// repairResult is a revision whose baseline check passed: its local commit,
// the candidate's hash, the proposal, which try it was, and how many tests
// the last failed check named.
type repairResult struct {
	sha, hash    string
	proposal     *factoryProposal
	tries        int
	failingCount int
}

// repairUntilGreen asks the setup agent for revisions of the candidate's
// verify_command, setup and excluded list until one passes the baseline
// check: each is written into the candidate (writeRevision), committed
// locally on the onboarding branch (never pushed) and checked. It stops,
// with the reason, after onboardingRepairMaxTries, when the budget is spent,
// on a proposal equal to an earlier one of this onboarding (the approved
// candidate's included), on a job with no usable proposal, on a revision
// that would change the approved sandbox: block, or on a check that did not
// finish. The approved block's hash is compared on every commit.
func (o *onboarding) repairUntilGreen(ctx context.Context, missing []string, sha string, block *projectconfig.Sandbox, failed *failedBaselineRecord) (*repairResult, string) {
	start := o.dp.host.now()
	o.repairCommit = sha
	approved, err := readAgentsDraft(o.candidateDir(), projectconfig.FileName)
	if err != nil {
		return nil, "the approved candidate could not be read: " + oneLineAgentsDraftError(err)
	}
	current, err := proposalOfFactoryYML(approved)
	if err != nil {
		return nil, err.Error()
	}
	seen := []factoryProposal{*current}
	for try := 1; try <= onboardingRepairMaxTries; try++ {
		o.repairLogs = append(o.repairLogs, failed.CheckDir)
		minutes := min(agentsDraftTimeoutMinutes, int((onboardingRepairBudget-o.dp.host.now().Sub(start))/time.Minute))
		if minutes < 1 {
			return nil, "its 15-minute budget is spent"
		}
		if !o.dropFailedCommit(ctx, sha) {
			return nil, o.removeFailedBranch(ctx, sha)
		}
		p, why := o.repairProposal(ctx, try, current, failed, minutes)
		if p == nil {
			return nil, why
		}
		if slices.ContainsFunc(seen, p.sameAs) {
			return nil, "it proposed what was already tried"
		}
		seen, current = append(seen, *p), p
		hash, err := o.writeRevision(missing, p)
		if err == nil {
			sha, err = o.commit(ctx, missing, hash)
			o.repairCommit = firstNonEmptyString(sha, o.repairCommit)
		}
		if err != nil {
			return nil, "its revision could not be committed: " + oneLineAgentsDraftError(err)
		}
		if !o.sameSandboxBlock(sha, block) {
			_ = o.dropFailedCommit(ctx, sha)
			_ = o.restoreCandidate(approved)
			return nil, "its revision would change the approved sandbox: block"
		}
		if onboardingRepairBudget-o.dp.host.now().Sub(start) < onboardingRepairBaselineFloor {
			return nil, "too little of its 15-minute budget is left for another baseline check"
		}
		fmt.Fprintf(o.w, "\nChecking the setup agent's revision %d in the sandbox on %s (no model call)...\n", try, sha[:12])
		if o.baseline(sha, missing) == nil {
			return &repairResult{sha: sha, hash: hash, proposal: p, tries: try, failingCount: failingCount(failed)}, ""
		}
		next, err := readFailedBaselineRecord(o.cfg.DataDir, o.repo)
		if err != nil || next.Commit != sha || !next.repairable() {
			return nil, "the baseline check of its revision did not finish, or failed in a way it cannot repair"
		}
		failed = next
	}
	o.repairLogs = append(o.repairLogs, failed.CheckDir)
	return nil, fmt.Sprintf("%d revisions did not pass", onboardingRepairMaxTries)
}

// failingCount is how many tests the failed check named.
func failingCount(failed *failedBaselineRecord) int {
	if failed.Verify == nil {
		return 0
	}
	return failed.Verify.FailingCount
}

// sameAs reports whether p proposes what q does: the same verify command,
// setup commands and excluded names.
func (p *factoryProposal) sameAs(q factoryProposal) bool {
	return p.VerifyCommand == q.VerifyCommand && slices.Equal(p.Setup, q.Setup) && slices.Equal(p.Excluded, q.Excluded)
}

// proposalOfFactoryYML is the verify command, setup and excluded names a
// .factory.yml candidate holds.
func proposalOfFactoryYML(content []byte) (*factoryProposal, error) {
	cfg, err := projectconfig.Parse(content)
	if err != nil {
		return nil, fmt.Errorf("the approved candidate does not parse: %s", oneLineAgentsDraftError(err))
	}
	return &factoryProposal{VerifyCommand: cfg.VerifyCommand, Setup: cfg.Setup, Excluded: factoryYMLExcluded(content)}, nil
}

// repairProposal runs the setup agent once: the proposing job, for the
// proposal alone, given the failed check (repair.json) and at most minutes
// of model time. It returns the revision, or nil and why there is none.
func (o *onboarding) repairProposal(ctx context.Context, try int, current *factoryProposal, failed *failedBaselineRecord, minutes int) (*factoryProposal, string) {
	fmt.Fprintf(o.w, "\nThe baseline check failed; asking the setup agent for a revised verify_command and setup (revision %d of at most %d)...\n", try, onboardingRepairMaxTries)
	in := o.cfg.Agents
	in.Workspace, in.InstallDir = o.repo, o.candidateDir()
	in.Propose, in.ProposalOnly, in.TimeoutMinutes = true, true, minutes
	in.Repair = newProposalRepair(current.VerifyCommand, current.Setup, failed.Verify)
	res, err := o.runDraftJob(ctx, in)
	switch {
	case err != nil:
		return nil, "its job failed: " + oneLineAgentsDraftError(err)
	case res.Proposal == nil:
		return nil, res.ProposalProblem
	}
	res.Proposal.revised = true
	return res.Proposal, ""
}

// writeRevision rewrites the .factory.yml candidate from p with the one
// writer of a drafted file (writeDraftedFactoryYML: the sandbox: block is
// drafted from the repository as before, never from the proposal), and
// returns the candidate's new hash.
func (o *onboarding) writeRevision(missing []string, p *factoryProposal) (string, error) {
	path := filepath.Join(o.candidateDir(), projectconfig.FileName)
	if err := os.Remove(path); err != nil && !errors.Is(err, os.ErrNotExist) {
		return "", err
	}
	if err := writeDraftedFactoryYML(o.repo, o.candidateDir(), "", p); err != nil {
		return "", err
	}
	files, err := o.readCandidate(missing)
	if err != nil {
		return "", err
	}
	return onboardingHash(files), nil
}

// restoreCandidate puts the approved .factory.yml candidate back.
func (o *onboarding) restoreCandidate(approved []byte) error {
	path := filepath.Join(o.candidateDir(), projectconfig.FileName)
	if err := os.Remove(path); err != nil && !errors.Is(err, os.ErrNotExist) {
		return err
	}
	return writeFactoryYMLExclusive(path, string(approved))
}

// sameSandboxBlock reports whether commit sha's .factory.yml carries exactly
// the approved sandbox: block (by its SHA-256), or none when none was.
func (o *onboarding) sameSandboxBlock(sha string, approved *projectconfig.Sandbox) bool {
	sc := &sandboxCmd{out: o.w, dataDir: o.cfg.DataDir, repoRoot: o.repo, key: o.key}
	got, _, err := sc.blockAt(sha)
	if err != nil {
		return false
	}
	if approved == nil || got == nil {
		return approved == nil && got == nil
	}
	return got.SHA256() == approved.SHA256()
}

// dropFailedCommit removes the onboarding branch at sha (removeFailedBranch)
// and reports whether no onboarding branch is left.
func (o *onboarding) dropFailedCommit(ctx context.Context, sha string) bool {
	_ = o.removeFailedBranch(ctx, sha)
	_, err := o.git(ctx, o.repo, "rev-parse", "--verify", "-q", "refs/heads/"+onboardingBranch)
	return err != nil
}

// dropRepairBranch removes the onboarding branch a repair left at sha, if
// any, and says where things stand.
func (o *onboarding) dropRepairBranch(ctx context.Context, sha string) string {
	if !o.dropFailedCommit(ctx, sha) {
		return o.removeFailedBranch(ctx, sha)
	}
	return fmt.Sprintf("No local %s branch is left; the candidate stays in %s for the next run.", onboardingBranch, o.candidateDir())
}

// approveRevision shows the revised candidate, whose baseline check passed
// on a local commit, and decides whether the operator approves its exact
// bytes: a y at the prompt. Under -approve-onboarding the approved hash is
// the first candidate's, so it prints the new hash for a rerun and reports
// false. The count line is built from numbers only: the host does not check
// that an excluded name is red.
func (o *onboarding) approveRevision(res *repairResult) (bool, error) {
	files, err := o.readCandidate([]string{projectconfig.FileName})
	if err != nil {
		return false, err
	}
	fmt.Fprintf(o.w, "\nThe setup agent changed verify_command/setup, and the baseline check passed on its local commit %s (nothing is pushed). The revised file for %s:\n\n%s\n", res.sha[:12], o.repo, onboardingDiff(files))
	fmt.Fprintf(o.w, "The failed baseline named %d tests; the proposal excludes %d.\ncandidate sha256: %s\n", res.failingCount, len(res.proposal.Excluded), res.hash)
	if o.cfg.ApproveHash != "" || !o.cfg.Interactive {
		return false, nil
	}
	ok, err := o.p.confirm(o.w, "\nPush these revised files on "+onboardingBranch+" and open a pull request? [y/N] ", false)
	if err != nil {
		return false, fmt.Errorf("could not read the answer: %w", err)
	}
	return ok, nil
}

// recordExcluded adds the excluded names of commit sha's .factory.yml to the
// passed baseline record, so doctor and the pull request show them.
func (o *onboarding) recordExcluded(ctx context.Context, sha string, rec *baselineRecord) {
	content, found, err := o.dp.host.blobAtCommit(ctx, o.repo, sha, projectconfig.FileName)
	if err != nil || !found {
		return
	}
	if rec.Excluded = factoryYMLExcluded(content); len(rec.Excluded) == 0 {
		return
	}
	if err := writeBaselineRecord(o.cfg.DataDir, o.repo, rec); err != nil {
		fmt.Fprintf(o.w, "\nThe baseline record could not list the excluded tests: %v\n", err)
	}
}
