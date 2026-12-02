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
	// onboardingLastRevisionName is the file, in the candidate directory,
	// that keeps the setup agent's last revision after a repair that did not
	// pass, beside the approved candidate.
	onboardingLastRevisionName = projectconfig.FileName + ".last-revision"

	onboardingRepairMaxTries      = 3
	onboardingRepairBudget        = 15 * time.Minute
	onboardingRepairBaselineFloor = 2 * time.Minute
)

// now is the real hostBoundary.now.
func (realHost) now() time.Time { return time.Now() }

// runDraftJob runs the drafting job with in; a job that proposes runs on the
// image the repository's declared toolchains need, with the session's
// registry proxy narrowed to block's registries (proposeJobInput).
func (o *onboarding) runDraftJob(ctx context.Context, in agentsDraftJobInput, block *projectconfig.Sandbox) (agentsDraftJobResult, error) {
	if in.Propose {
		var err error
		if in, err = o.proposeJobInput(ctx, in, block); err != nil {
			return agentsDraftJobResult{}, err
		}
	}
	return runAgentsDraftJob(ctx, in)
}

// proposeJobInput is in for a job that proposes commands it runs to confirm
// them: on the image a run of the repository uses (toolchainImageFor), with
// the registry proxy built from the session settings as a run's is
// (registryProxyPolicyFor), narrowed to the approved sandbox: block's
// registries when there is one, as the baseline check's is. When the session
// has no usable proxy (registry_proxy off, or no digest-pinned
// registry_proxy_image) the job runs without one, and one line says so.
func (o *onboarding) proposeJobInput(ctx context.Context, in agentsDraftJobInput, block *projectconfig.Sandbox) (agentsDraftJobInput, error) {
	image, err := toolchainImageFor(o.dp, ctx, o.w, o.repo, in.SandboxImage, in.Settings.SandboxDocker)
	if err != nil {
		return in, err
	}
	in.SandboxImage = image
	if in.Settings.RegistryProxyConfigured && !in.Settings.RegistryProxy {
		fmt.Fprintln(o.w, "The proposing job runs without the registry proxy: registry_proxy is off in the session config.")
		return in, nil
	}
	policy, err := registryProxyPolicyFor(in.Settings, in.Settings.RegistryProxyImage, block)
	if err != nil {
		fmt.Fprintf(o.w, "The proposing job runs without the registry proxy: %s.\n", oneLineAgentsDraftError(err))
		return in, nil
	}
	in.RegistryProxy, in.RegistryProxyHooks = policy, o.dp.docker.registryProxyHooks()
	return in, nil
}

// afterFailedBaseline is commitAndPropose's step after the baseline check
// failed on sha. A failure the setup agent may repair (repairable) is
// repaired (repairUntilGreen); a revision that passed is the operator's to
// approve (approveRevision) before anything is pushed. It reports the commit
// and hash to propose and whether to go on to the pull request; otherwise
// the error to return (nil when a revision waits for approval). Every stop
// leaves no local branch it made. A repair that did not pass puts the
// approved candidate back and keeps its last revision beside it; a revision
// waiting for approval is the candidate.
func (o *onboarding) afterFailedBaseline(ctx context.Context, missing []string, sha string, block *projectconfig.Sandbox, baselineErr error) (string, string, bool, error) {
	failure := fmt.Errorf("%s", baselineCheckSentence(baselineErr))
	failed, ok := o.repairable(missing, sha)
	if !ok {
		fmt.Fprintf(o.w, "\nThe baseline check failed on the onboarding commit, so nothing was pushed and no pull request was opened. Its logs are in the directory it names above, under %s. %s\n", filepath.Join(o.cfg.DataDir, baselineChecksDir), o.removeFailedBranch(ctx, sha))
		return "", "", false, failure
	}
	res, why := o.repairUntilGreen(ctx, missing, sha, block, failed)
	if res == nil {
		branch := o.dropRepairBranch(ctx, o.repairCommit)
		fmt.Fprintf(o.w, "\nThe setup agent did not make the baseline check pass (%s), so nothing was pushed and no pull request was opened. The failed checks' logs: %s. %s %s\n", why, strings.Join(o.repairLogs, ", "), branch, o.keepApprovedCandidate())
		return "", "", false, failure
	}
	approved, err := o.approveRevision(ctx, missing, res)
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

// keepApprovedCandidate puts the approved .factory.yml candidate back after a
// repair that did not pass, keeps the last revision beside it
// (onboardingLastRevisionName), and says so.
func (o *onboarding) keepApprovedCandidate() string {
	if o.approvedYML == nil {
		return ""
	}
	if err := o.restoreCandidate(o.approvedYML); err != nil {
		return fmt.Sprintf("The approved candidate could not be put back (%v).", err)
	}
	if o.lastRevision == nil {
		return "The candidate is the one you approved."
	}
	path := filepath.Join(o.candidateDir(), onboardingLastRevisionName)
	if err := os.WriteFile(path, o.lastRevision, 0o644); err != nil {
		return fmt.Sprintf("The candidate is the one you approved; the last revision could not be kept (%v).", err)
	}
	return fmt.Sprintf("The candidate is the one you approved; the setup agent's last revision is in %s.", path)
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
// check: each is written into the approved candidate's bytes
// (rewriteFactoryYML: every other line kept), committed locally on the
// onboarding branch (never pushed) and checked. It stops, with the reason,
// after onboardingRepairMaxTries, when under onboardingRepairBaselineFloor of
// the budget is left before a job or a check would start, on a revision whose
// file equals one already tried (the approved candidate included), on a job
// with no usable proposal, on a revision that would change any other key, on
// a commit whose sandbox: block is not the approved one, or on a check that
// did not finish.
func (o *onboarding) repairUntilGreen(ctx context.Context, missing []string, sha string, block *projectconfig.Sandbox, failed *failedBaselineRecord) (*repairResult, string) {
	start := o.dp.host.now()
	left := func() time.Duration { return onboardingRepairBudget - o.dp.host.now().Sub(start) }
	o.repairCommit = sha
	rev, why := o.newRevisions()
	if rev == nil {
		return nil, why
	}
	for try := 1; try <= onboardingRepairMaxTries; try++ {
		o.repairLogs = append(o.repairLogs, failed.CheckDir)
		if left() < onboardingRepairBaselineFloor {
			return nil, "under 2 minutes of its 15-minute budget were left"
		}
		if !o.dropFailedCommit(ctx, sha) {
			return nil, o.removeFailedBranch(ctx, sha)
		}
		p, why := o.repairProposal(ctx, try, rev.current, failed, block, min(agentsRepairTimeoutMinutes, int(left()/time.Minute)))
		if p == nil {
			return nil, why
		}
		hash, why := o.writeRevision(missing, rev, p, try)
		if hash == "" {
			return nil, why
		}
		var err error
		if sha, err = o.commit(ctx, missing, hash); err != nil {
			return nil, "its revision could not be committed: " + oneLineAgentsDraftError(err)
		}
		o.repairCommit = sha
		if !o.sameSandboxBlock(sha, block) {
			return nil, "its revision's commit does not carry the approved sandbox: block"
		}
		if left() < onboardingRepairBaselineFloor {
			return nil, "under 2 minutes of its 15-minute budget were left for another baseline check"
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

// revisions is what a repair's revisions are written against: the approved
// candidate's bytes, the setup command the language profile's workspaces
// install puts first when the approved setup has it, the current proposal,
// and the key (repeatKey) of every file already tried.
type revisions struct {
	approved []byte
	extra    []string
	current  *factoryProposal
	seen     map[string]bool
}

// newRevisions reads the approved .factory.yml candidate, or says why it
// cannot be revised.
func (o *onboarding) newRevisions() (*revisions, string) {
	approved, err := readAgentsDraft(o.candidateDir(), projectconfig.FileName)
	if err != nil {
		return nil, "the approved candidate could not be read: " + oneLineAgentsDraftError(err)
	}
	cfg, err := projectconfig.Parse(approved)
	if err != nil {
		return nil, "the approved candidate does not parse: " + oneLineAgentsDraftError(err)
	}
	o.approvedYML = approved
	r := &revisions{approved: approved, seen: map[string]bool{}}
	if install, _ := sandboxDraft(o.repo); install != "" && slices.Contains(cfg.Setup, install) {
		r.extra = []string{install}
	}
	r.current = &factoryProposal{VerifyCommand: cfg.VerifyCommand, Setup: cfg.Setup, Excluded: factoryYMLExcluded(approved)}
	key, err := r.repeatKey(r.current)
	if err != nil {
		return nil, "the approved candidate cannot be revised in place: " + oneLineAgentsDraftError(err)
	}
	r.seen[key] = true
	return r, ""
}

// repeatKey is the SHA-256 of the file p would make of the approved bytes,
// with the revision number left out, so two revisions that write the same
// file are one.
func (r *revisions) repeatKey(p *factoryProposal) (string, error) {
	q := *p
	q.revision = 1
	content, err := rewriteFactoryYML(r.approved, &q, r.extra)
	if err != nil {
		return "", err
	}
	return onboardingHash([]onboardingFile{{Path: projectconfig.FileName, Content: content}}), nil
}

// repairProposal runs the setup agent once: the proposing job, for the
// proposal alone, given the failed check (repair.json), with the registry
// proxy narrowed to block's registries and at most minutes of model time. It
// returns the revision, or nil and why there is none.
func (o *onboarding) repairProposal(ctx context.Context, try int, current *factoryProposal, failed *failedBaselineRecord, block *projectconfig.Sandbox, minutes int) (*factoryProposal, string) {
	fmt.Fprintf(o.w, "\nThe baseline check failed; asking the setup agent for a revised verify_command and setup (revision %d of at most %d)...\n", try, onboardingRepairMaxTries)
	in := o.cfg.Agents
	in.Workspace, in.InstallDir = o.repo, o.candidateDir()
	in.Propose, in.ProposalOnly, in.TimeoutMinutes = true, true, minutes
	in.Repair = newProposalRepair(current.VerifyCommand, current.Setup, failed.Verify)
	res, err := o.runDraftJob(ctx, in, block)
	switch {
	case err != nil:
		return nil, "its job failed: " + oneLineAgentsDraftError(err)
	case res.Proposal == nil:
		return nil, res.ProposalProblem
	}
	return res.Proposal, ""
}

// writeRevision writes revision try of p into the .factory.yml candidate:
// the approved bytes with p's lines alone changed (rewriteFactoryYML). It
// returns the candidate's new hash, or "" and why: the revision would change
// another key, or makes a file already tried.
func (o *onboarding) writeRevision(missing []string, r *revisions, p *factoryProposal, try int) (string, string) {
	key, err := r.repeatKey(p)
	if err != nil {
		return "", "its revision is not used: " + oneLineAgentsDraftError(err)
	}
	if r.seen[key] {
		return "", "it proposed what was already tried"
	}
	r.seen[key], r.current = true, p
	p.revision = try
	content, err := rewriteFactoryYML(r.approved, p, r.extra)
	if err == nil {
		o.lastRevision = content
		err = o.restoreCandidate(content)
	}
	var files []onboardingFile
	if err == nil {
		files, err = o.readCandidate(missing)
	}
	if err != nil {
		return "", "its revision could not be written: " + oneLineAgentsDraftError(err)
	}
	return onboardingHash(files), ""
}

// restoreCandidate writes content as the .factory.yml candidate.
func (o *onboarding) restoreCandidate(content []byte) error {
	path := filepath.Join(o.candidateDir(), projectconfig.FileName)
	if err := os.Remove(path); err != nil && !errors.Is(err, os.ErrNotExist) {
		return err
	}
	return writeFactoryYMLExclusive(path, string(content))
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

// approveRevision shows the revision commit's files, as a diff of the
// .factory.yml against the bytes the operator approved, and decides whether
// the operator approves exactly those bytes: their hash must be res.hash,
// and a y at the prompt approves them. Under -approve-onboarding the
// approved hash is the first candidate's, so it prints the new hash for a
// rerun and reports false. The count line is built from numbers only: the
// host does not check that an excluded name is red.
func (o *onboarding) approveRevision(ctx context.Context, missing []string, res *repairResult) (bool, error) {
	var files []onboardingFile
	var revised []byte
	for _, path := range missing {
		content, found, err := o.dp.host.blobAtCommit(ctx, o.repo, res.sha, path)
		if err != nil || !found {
			return false, fmt.Errorf("read %s from the revision's commit %s: %v", path, res.sha, err)
		}
		files = append(files, onboardingFile{Path: path, Content: content})
		if path == projectconfig.FileName {
			revised = content
		}
	}
	if hash := onboardingHash(files); hash != res.hash {
		return false, fmt.Errorf("the revision's commit holds files whose sha256 %s is not the checked candidate's %s; nothing was pushed", hash, res.hash)
	}
	fmt.Fprintf(o.w, "\nThe setup agent changed verify_command/setup, and the baseline check passed on its local commit %s (nothing is pushed). Its change to the %s you approved, for %s:\n\n%s\n", res.sha[:12], projectconfig.FileName, o.repo, lineDiff(projectconfig.FileName, o.approvedYML, revised))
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

// lineDiff is a unified-style diff of old and new, line by line (a longest
// common subsequence), every line shown, with bytes that would act on a
// terminal escaped (displaySafe).
func lineDiff(path string, old, new []byte) string {
	a, b := diffLines(old), diffLines(new)
	lcs := make([][]int, len(a)+1)
	for i := range lcs {
		lcs[i] = make([]int, len(b)+1)
	}
	for i := len(a) - 1; i >= 0; i-- {
		for j := len(b) - 1; j >= 0; j-- {
			if a[i] == b[j] {
				lcs[i][j] = lcs[i+1][j+1] + 1
			} else {
				lcs[i][j] = max(lcs[i+1][j], lcs[i][j+1])
			}
		}
	}
	var out strings.Builder
	fmt.Fprintf(&out, "--- a/%s (approved)\n+++ b/%s (revised)\n", path, path)
	i, j := 0, 0
	for i < len(a) || j < len(b) {
		switch {
		case i < len(a) && j < len(b) && a[i] == b[j]:
			out.WriteString(" " + displaySafe(a[i]) + "\n")
			i, j = i+1, j+1
		case j < len(b) && (i == len(a) || lcs[i][j+1] >= lcs[i+1][j]):
			out.WriteString("+" + displaySafe(b[j]) + "\n")
			j++
		default:
			out.WriteString("-" + displaySafe(a[i]) + "\n")
			i++
		}
	}
	return out.String()
}

// diffLines is content's lines without their newlines.
func diffLines(content []byte) []string {
	text := strings.TrimSuffix(string(content), "\n")
	if text == "" {
		return nil
	}
	return strings.Split(text, "\n")
}

// recordExcluded adds the excluded names of commit sha's .factory.yml to the
// passed baseline record, so doctor and the pull request show them, and
// takes the revision count from its revised header line when this run made
// no revision itself (a rerun with the revision's hash).
func (o *onboarding) recordExcluded(ctx context.Context, sha string, rec *baselineRecord) {
	content, found, err := o.dp.host.blobAtCommit(ctx, o.repo, sha, projectconfig.FileName)
	if err != nil || !found {
		return
	}
	if o.repairTries == 0 {
		o.repairTries = factoryYMLRevision(content)
	}
	if rec.Excluded = factoryYMLExcluded(content); len(rec.Excluded) == 0 {
		return
	}
	if err := writeBaselineRecord(o.cfg.DataDir, o.repo, rec); err != nil {
		fmt.Fprintf(o.w, "\nThe baseline record could not list the excluded tests: %v\n", err)
	}
}
