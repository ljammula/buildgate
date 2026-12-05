package main

import (
	"bytes"
	"context"
	"crypto/sha256"
	"encoding/hex"
	"errors"
	"flag"
	"fmt"
	"io"
	"os"
	"os/exec"
	"path/filepath"
	"slices"
	"sort"
	"strconv"
	"strings"
	"syscall"
	"unicode"
	"unicode/utf8"

	"buildgate/internal/daemonheartbeat"
	"buildgate/internal/languageprofile"
	"buildgate/internal/memory"
	"buildgate/internal/projectconfig"
	"buildgate/internal/release"
	"buildgate/internal/requestdriver"
	"buildgate/internal/run"
	"buildgate/internal/sanitize"
	"buildgate/internal/sessionconfig"
	wsisolation "buildgate/internal/workspace"
)

const (
	// onboardingBranch is the branch the onboarding commit is made on.
	onboardingBranch = "buildgate/onboarding"
	// onboardingPRTitle is the onboarding pull request's title and the commit's message.
	onboardingPRTitle = "Add buildgate onboarding files"
	// onboardingDirName is the directory of a data dir that holds one
	// subdirectory per repository key: its candidate files and its worktree.
	onboardingDirName = "onboarding"
	// onboardingFallbackName and onboardingFallbackEmail are the commit author when the repository's
	// git configuration names none.
	onboardingFallbackName  = "buildgate"
	onboardingFallbackEmail = "buildgate@localhost"
)

// doctorRegisterApproveOnboardingFlag registers -approve-onboarding directly on
// flags, as doctorRegisterYesFlag does.
func doctorRegisterApproveOnboardingFlag(flags *flag.FlagSet) *string {
	return flags.String("approve-onboarding", "", "With -fix, approve the onboarding files whose SHA-256 a first -fix run printed: commit them on buildgate/onboarding and open a pull request. -yes does not approve them.")
}

// onboardingFile is one file of the candidate set.
type onboardingFile struct {
	Path    string
	Content []byte
}

// onboardingHash is the SHA-256 the operator approves: over the files in path
// order, each as its path, a NUL, its length in decimal, a NUL and its bytes.
func onboardingHash(files []onboardingFile) string {
	sorted := append([]onboardingFile(nil), files...)
	sort.Slice(sorted, func(i, j int) bool { return sorted[i].Path < sorted[j].Path })
	h := sha256.New()
	for _, f := range sorted {
		fmt.Fprintf(h, "%s\x00%d\x00", f.Path, len(f.Content))
		h.Write(f.Content)
	}
	return hex.EncodeToString(h.Sum(nil))
}

// onboardingDiff is each file as a unified diff against /dev/null. A byte that
// would act on the operator's terminal is shown as an escape, so what is read
// is what the hash covers.
func onboardingDiff(files []onboardingFile) string {
	sorted := append([]onboardingFile(nil), files...)
	sort.Slice(sorted, func(i, j int) bool { return sorted[i].Path < sorted[j].Path })
	var b strings.Builder
	for _, f := range sorted {
		lines := strings.SplitAfter(string(f.Content), "\n")
		if len(lines) > 0 && lines[len(lines)-1] == "" {
			lines = lines[:len(lines)-1]
		}
		fmt.Fprintf(&b, "diff --git a/%s b/%s\nnew file mode 100644\n--- /dev/null\n+++ b/%s\n@@ -0,0 +1,%d @@\n", f.Path, f.Path, f.Path, len(lines))
		for _, line := range lines {
			b.WriteString("+" + displaySafe(strings.TrimSuffix(line, "\n")) + "\n")
			if !strings.HasSuffix(line, "\n") {
				b.WriteString("\\ No newline at end of file\n")
			}
		}
	}
	return b.String()
}

// displaySafe shows s with every control character other than a tab, and
// every byte that is not UTF-8, as a Go-style escape.
func displaySafe(s string) string {
	var b strings.Builder
	for len(s) > 0 {
		r, n := utf8.DecodeRuneInString(s)
		switch {
		case r == utf8.RuneError && n == 1:
			fmt.Fprintf(&b, "\\x%02x", s[0])
		case r != '\t' && (unicode.IsControl(r) || r == ' ' || r == ' '):
			fmt.Fprintf(&b, "\\u%04x", r)
		default:
			b.WriteString(s[:n])
		}
		s = s[n:]
	}
	return b.String()
}

// onboardingConfig is what an onboarding takes from the command that runs it.
type onboardingConfig struct {
	// Repo is the repository checkout; its git top level is onboarded.
	Repo    string
	DataDir string
	// VerifyCommand is the verify_command of the drafted .factory.yml ("" omits it).
	VerifyCommand string
	// VerifyOverride is a verify command the operator gave explicitly. A
	// .factory.yml this flow drafts carries it (a candidate naming another
	// command is drafted again); with .factory.yml already at HEAD the
	// baseline check runs it over that file's verify_command, as the later
	// runs do.
	VerifyOverride string
	// ApproveHash is -approve-onboarding: the candidate hash the operator approves.
	ApproveHash string
	// Interactive is whether the operator can be asked.
	Interactive bool
	// Agents is the AGENTS.md draft job's configuration but for the paths.
	Agents agentsDraftJobInput
	// ConfigPath and TemporalAddress are the baseline check's.
	ConfigPath      string
	TemporalAddress string
	// VerifyFlag is whether the command running the onboarding takes
	// -verify-command (quickstart does, doctor does not), so a refusal names
	// it as a way out only there.
	VerifyFlag bool
	// CommandName is the command the operator reruns with -approve-onboarding,
	// as printed ("factoryd doctor -target-repo <repo> -fix").
	CommandName string
}

// onboardingOutcome is how an onboarding ended without an error.
type onboardingOutcome struct {
	// Needed is whether a file was missing at HEAD; false means nothing was done.
	Needed bool
	// Approved is whether the operator approved the candidate; false leaves it
	// in place and commits nothing.
	Approved bool
	// PRURL is the pull request that was opened.
	PRURL string
	// Commit is the onboarding commit whose baseline check passed.
	Commit string
	// RepairTries is how many revisions the setup agent made before the
	// baseline check passed; 0 when the approved candidate passed as drafted.
	RepairTries int
}

// onboarding is one run of the flow that ends in a pull request adding the
// repository's AGENTS.md and .factory.yml.
type onboarding struct {
	dp  *deps
	cfg onboardingConfig
	p   *quickstartPrompter
	w   io.Writer
	// afterApproval, set by a test, runs once the operator approved and
	// before the commit, with the candidate directory.
	afterApproval func(candidateDir string)

	repo    string
	key     string
	dir     string
	base    string
	headSHA string
	// passedCommit is the onboarding commit once its baseline check passed.
	passedCommit string
	// draftedConfig is whether this run drafted the .factory.yml candidate,
	// rather than reusing one an earlier run left.
	draftedConfig bool
	// repairTries is how many revisions the setup agent made before the
	// baseline check passed (onboardingOutcome.RepairTries).
	repairTries int
	// revisionPending is set when the setup agent's revision passed the
	// baseline check and the operator has not approved its bytes yet.
	revisionPending bool
	// repairLogs is the directory of each failed baseline check of a repair,
	// and repairCommit the last commit a repair made.
	repairLogs   []string
	repairCommit string
	// approvedYML is the .factory.yml candidate the operator approved, which
	// a repair revises in place, and lastRevision the last revision written.
	approvedYML, lastRevision []byte
}

func newOnboarding(dp *deps, cfg onboardingConfig, p *quickstartPrompter, w io.Writer) *onboarding {
	return &onboarding{dp: dp, cfg: cfg, p: p, w: w}
}

func (o *onboarding) candidateDir() string { return filepath.Join(o.dir, "candidate") }
func (o *onboarding) worktreeDir() string  { return filepath.Join(o.dir, "worktree") }

// onboardingMissing is each of the two files that HEAD of repo does not hold
// and the working tree has no file for: an untracked or ignored file of the
// operator's is kept, never drafted over, and said so in one line.
func (o *onboarding) missing(ctx context.Context) ([]string, error) {
	head, err := o.dp.host.headCommit(ctx, o.repo)
	if err != nil {
		return nil, nil // no commit: nothing to add to, and the caller says so
	}
	var out []string
	for _, path := range []string{projectconfig.FileName, run.RootInstructionFile} {
		_, found, err := o.dp.host.blobAtCommit(ctx, o.repo, head, path)
		if errors.Is(err, errNotRegularBlob) || errors.Is(err, errBlobTooLarge) {
			continue // there is a file; it is not this flow's to replace
		}
		if err != nil {
			return nil, fmt.Errorf("read %s at HEAD of %s: %w", path, o.repo, err)
		}
		if found {
			continue
		}
		if _, statErr := os.Lstat(filepath.Join(o.repo, path)); statErr == nil {
			if o.w != nil {
				fmt.Fprintf(o.w, "Keeping your untracked or ignored %s; onboarding does not draft it.\n", path)
			}
			continue
		}
		out = append(out, path)
	}
	return out, nil
}

// git runs one hardened git command in dir (no hook, no file-system monitor,
// no user or system configuration) and returns its trimmed output.
func (o *onboarding) git(ctx context.Context, dir string, args ...string) (string, error) {
	out, err := wsisolation.HostGit(ctx, dir, args...)
	text := strings.TrimSpace(string(out))
	if err != nil {
		return text, fmt.Errorf("git %s: %w: %s", args[0], err, sanitize.Line(text))
	}
	return text, nil
}

// requireReady refuses an onboarding that cannot end in a pull request, with
// one line, before anything is drafted: tracked changes in the checkout, a
// detached HEAD, a gh that is not signed in, or a buildgate/onboarding branch
// that already exists here or on origin.
func (o *onboarding) requireReady(ctx context.Context) error {
	if _, err := o.git(ctx, o.repo, "rev-parse", "--verify", "-q", "HEAD^{commit}"); err != nil {
		return fmt.Errorf("onboarding refused: %s has no commit at HEAD", o.repo)
	}
	if status, err := o.git(ctx, o.repo, "status", "--porcelain", "--untracked-files=no"); err != nil {
		return err
	} else if status != "" {
		return fmt.Errorf("onboarding refused: %s has uncommitted changes to tracked files; commit or stash them first, so the onboarding branch starts from exactly what is checked out", o.repo)
	}
	branch, err := o.git(ctx, o.repo, "symbolic-ref", "-q", "--short", "HEAD")
	if err != nil || branch == "" {
		return fmt.Errorf("onboarding refused: HEAD of %s is detached; check out the branch the onboarding pull request should target", o.repo)
	}
	o.base = branch
	if o.dp.forge.githubLogin(ctx) != daemonheartbeat.GitHubLoginUsable {
		return errors.New("onboarding refused: gh is not signed in; run `gh auth login`, then run this again")
	}
	return o.requireNoBranch(ctx)
}

// requireNoBranch refuses when buildgate/onboarding exists locally or on origin.
func (o *onboarding) requireNoBranch(ctx context.Context) error {
	if _, err := o.git(ctx, o.repo, "rev-parse", "--verify", "-q", "refs/heads/"+onboardingBranch); err == nil {
		return fmt.Errorf("onboarding refused: branch %s already exists in %s; delete it with `git -C %s branch -D %s` (or merge or close its pull request) and run this again", onboardingBranch, o.repo, o.repo, onboardingBranch)
	}
	_, err := o.dp.forge.remoteBranchHeadSHA(ctx, o.repo, onboardingBranch)
	switch {
	case err == nil:
		return fmt.Errorf("onboarding refused: branch %s already exists on origin; delete it with `git -C %s push origin --delete %s` (or merge or close its pull request) and run this again; if its pull request is merged, run `git -C %s pull --ff-only` instead", onboardingBranch, o.repo, onboardingBranch, o.repo)
	case errors.Is(err, requestdriver.ErrRemoteBranchNotFound):
		return nil
	default:
		return fmt.Errorf("onboarding refused: could not check origin of %s for an existing %s branch: %w", o.repo, onboardingBranch, err)
	}
}

// draft puts a candidate of each missing file in the candidate directory: the
// AGENTS.md from the sandboxed model job, the .factory.yml from the shared
// writer detecting from the repository. When that .factory.yml has no verify
// command to write (none given or detected), the same job, run for that alone
// when AGENTS.md is not missing, also proposes one and its setup commands
// (draftJob), which head the candidate. A candidate an earlier, unapproved run
// left there is the one the operator is asked about, so the hash it printed
// stays valid, except a .factory.yml candidate whose verify_command is not the
// operator's explicit one, which is drafted again
// (dropCandidateWithOtherVerify); a file that is not missing any more is
// removed.
func (o *onboarding) draft(ctx context.Context, missing []string) error {
	dir := o.candidateDir()
	if err := os.MkdirAll(dir, 0o750); err != nil {
		return fmt.Errorf("create %s: %w", dir, err)
	}
	want := map[string]bool{}
	for _, p := range missing {
		want[p] = true
	}
	for _, p := range []string{projectconfig.FileName, run.RootInstructionFile} {
		if !want[p] {
			if err := os.Remove(filepath.Join(dir, p)); err != nil && !os.IsNotExist(err) {
				return fmt.Errorf("remove stale candidate %s: %w", p, err)
			}
		}
	}
	draftConfig := false
	if want[projectconfig.FileName] {
		if err := o.dropCandidateWithOtherVerify(); err != nil {
			return err
		}
		_, err := os.Lstat(filepath.Join(dir, projectconfig.FileName))
		draftConfig = os.IsNotExist(err)
	}
	_, err := os.Lstat(filepath.Join(dir, run.RootInstructionFile))
	draftAgents := want[run.RootInstructionFile] && os.IsNotExist(err)
	proposal, err := o.draftJob(ctx, draftAgents, draftConfig && o.cfg.VerifyCommand == "")
	if err != nil || !draftConfig {
		return err
	}
	if err := writeDraftedFactoryYML(o.repo, dir, o.cfg.VerifyCommand, proposal); err != nil {
		return fmt.Errorf("draft %s: %w", projectconfig.FileName, err)
	}
	o.draftedConfig = true
	return nil
}

// draftJob runs the AGENTS.md drafting job when agents (the job drafts
// AGENTS.md: missing at HEAD, with no candidate kept) or propose (the .factory.yml to draft has no verify command), and returns
// the model's proposal, nil when none was asked for or none is usable. A
// failed job is an error only when it was to draft AGENTS.md; for a proposal
// alone it is said, and the candidate is drafted without one. A job that
// succeeded with no usable proposal is run once more for the proposal alone.
func (o *onboarding) draftJob(ctx context.Context, agents, propose bool) (*factoryProposal, error) {
	if !agents && !propose {
		return nil, nil
	}
	in := o.cfg.Agents
	in.Workspace, in.InstallDir = o.repo, o.candidateDir()
	in.Propose, in.ProposalOnly = propose, !agents
	res, err := o.runDraftJob(ctx, in, nil)
	if err == nil && propose && res.Proposal == nil {
		// The job ran and left no usable proposal: ask once more, for the
		// proposal alone (AGENTS.md is already installed in the candidate),
		// with the reason. A failed, timed-out or unrouted job is not asked
		// again, and the second result is final.
		fmt.Fprintf(o.w, "Asking again for a verify command for %s: %s\n", projectconfig.FileName, res.ProposalProblem)
		retry := in
		retry.ProposalOnly, retry.ProposalFeedback = true, res.ProposalProblem
		res, err = o.runDraftJob(ctx, retry, nil)
		agents = false // AGENTS.md is drafted: only the proposal can fail now
	}
	switch {
	case err != nil && agents:
		return nil, fmt.Errorf("draft %s: %s", run.RootInstructionFile, oneLineAgentsDraftError(err))
	case err != nil:
		fmt.Fprintf(o.w, "No verify command was proposed for %s: %s\n", projectconfig.FileName, oneLineAgentsDraftError(err))
	case propose && res.Proposal == nil:
		fmt.Fprintf(o.w, "No verify command was proposed for %s: %s\n", projectconfig.FileName, res.ProposalProblem)
	}
	return res.Proposal, nil
}

// requireVerifyCommand refuses, before anything is committed, a .factory.yml
// candidate that does not parse, or that names no verify_command in a
// repository with no Makefile verify target, the command a run falls back
// to. It reads the candidate's keys and the Makefile's targets, never prose.
// A candidate this run drafted is removed when refused, so the next run asks
// the drafting model again; one an earlier run left is kept for the operator
// to edit.
func (o *onboarding) requireVerifyCommand(files []onboardingFile) error {
	for _, f := range files {
		if f.Path != projectconfig.FileName {
			continue
		}
		path := filepath.Join(o.candidateDir(), f.Path)
		cfg, err := projectconfig.Parse(f.Content)
		if err != nil {
			return fmt.Errorf("onboarding refused: the candidate %s does not parse (%s); fix it there, or delete it to draft it again, and run this again", path, oneLineAgentsDraftError(err))
		}
		if cfg.VerifyCommand != "" || languageprofile.HasMakefileVerifyTarget(o.repo) {
			return nil
		}
		flag := ""
		if o.cfg.VerifyFlag {
			flag = ", or pass the command with -verify-command"
		}
		if !o.draftedConfig {
			return fmt.Errorf("onboarding refused: the candidate %s names no verify_command and the repository has no Makefile verify target, so a run could not test it; add a verify_command line (the command that runs its tests) to that file, or delete it to ask the drafting model again%s", path, flag)
		}
		if err := os.Remove(path); err != nil {
			return fmt.Errorf("remove the refused candidate %s: %w", path, err)
		}
		return fmt.Errorf("onboarding refused: no verify command was given or detected, the drafting model proposed none that can be used, and the repository has no Makefile verify target, so a run could not test it; run this again to ask the model again, or commit a %s that names one%s", projectconfig.FileName, flag)
	}
	return nil
}

// dropCandidateWithOtherVerify removes a .factory.yml candidate an earlier run
// left whose verify_command is not the operator's explicit one, so it is
// drafted again with theirs: the committed file is what the baseline check
// and every later run read. A candidate that does not parse is kept for the
// operator to read.
func (o *onboarding) dropCandidateWithOtherVerify() error {
	if o.cfg.VerifyOverride == "" {
		return nil
	}
	content, err := readAgentsDraft(o.candidateDir(), projectconfig.FileName)
	if err != nil {
		return nil // none, or not a file the flow would read: drafting decides
	}
	cfg, err := projectconfig.Parse(content)
	if err != nil || cfg.VerifyCommand == o.cfg.VerifyOverride {
		return nil
	}
	fmt.Fprintf(o.w, "The kept %s candidate runs %q, not %q; drafting it again (other edits to that file are discarded).\n", projectconfig.FileName, cfg.VerifyCommand, o.cfg.VerifyOverride)
	if err := os.Remove(filepath.Join(o.candidateDir(), projectconfig.FileName)); err != nil {
		return fmt.Errorf("remove the %s candidate: %w", projectconfig.FileName, err)
	}
	return nil
}

// readCandidate reads every candidate file of missing from the candidate
// directory (readAgentsDraft: no symlink, a regular file, at most 1 MiB).
func (o *onboarding) readCandidate(missing []string) ([]onboardingFile, error) {
	var files []onboardingFile
	for _, p := range missing {
		content, err := readAgentsDraft(o.candidateDir(), p)
		if err != nil {
			return nil, fmt.Errorf("read the candidate %s: %w", p, err)
		}
		if strings.TrimSpace(string(content)) == "" {
			return nil, fmt.Errorf("the candidate %s is empty", p)
		}
		files = append(files, onboardingFile{Path: p, Content: content})
	}
	sort.Slice(files, func(i, j int) bool { return files[i].Path < files[j].Path })
	return files, nil
}

// approve prints the candidate and decides whether the operator approved it:
// -approve-onboarding equal to the printed hash, else a y at the prompt. With
// neither it prints the command to run and reports false.
func (o *onboarding) approve(files []onboardingFile) (bool, string, error) {
	hash := onboardingHash(files)
	fmt.Fprintf(o.w, "\nOnboarding files for %s, new at HEAD (%s):\n\n%s\ncandidate sha256: %s\n", o.repo, o.base, onboardingDiff(files), hash)
	switch {
	case o.cfg.ApproveHash != "":
		if o.cfg.ApproveHash != hash {
			return false, hash, fmt.Errorf("-approve-onboarding %s is not the candidate's hash %s; read the files above and pass the hash printed with them", o.cfg.ApproveHash, hash)
		}
		return true, hash, nil
	case o.cfg.Interactive:
		ok, err := o.p.confirm(o.w, "\nCommit these files on "+onboardingBranch+" and open a pull request? [y/N] ", false)
		if err != nil {
			return false, hash, fmt.Errorf("could not read the answer: %w", err)
		}
		return ok, hash, nil
	}
	return false, hash, nil
}

// printNotApproved says that nothing was committed and how to approve.
func (o *onboarding) printNotApproved(hash string) {
	fmt.Fprintf(o.w, "\nNothing was committed or pushed. The candidate is kept in %s (delete it to draft again). To approve exactly these files:\n  %s -approve-onboarding %s\n", o.candidateDir(), o.cfg.CommandName, hash)
}

// run is the whole flow.
func (o *onboarding) run(ctx context.Context) (onboardingOutcome, error) {
	top, err := agentsDraftRepoRoot(o.dp, o.cfg.Repo)
	if err != nil {
		return onboardingOutcome{}, err
	}
	o.repo = release.RepositoryRoot(top)
	o.key = memory.StoreKey(filepath.Base(o.repo), o.repo)
	o.dir = filepath.Join(o.cfg.DataDir, onboardingDirName, o.key)
	missing, err := o.missing(ctx)
	if err != nil || len(missing) == 0 {
		return onboardingOutcome{}, err
	}
	out := onboardingOutcome{Needed: true}
	if err := o.requireReady(ctx); err != nil {
		return out, err
	}
	if err := o.draft(ctx, missing); err != nil {
		return out, err
	}
	files, err := o.readCandidate(missing)
	if err != nil {
		return out, err
	}
	if err := o.requireVerifyCommand(files); err != nil {
		return out, err
	}
	approved, hash, err := o.approve(files)
	if err != nil || !approved {
		if err == nil {
			o.printNotApproved(hash)
		}
		return out, err
	}
	out.Approved = true
	if o.afterApproval != nil {
		o.afterApproval(o.candidateDir())
	}
	out.PRURL, err = o.commitAndPropose(ctx, missing, hash)
	out.Commit, out.RepairTries = o.passedCommit, o.repairTries
	out.Approved = !o.revisionPending
	return out, err
}

// commitAndPropose commits the approved files on the onboarding branch,
// proves the commit holds them, records the sandbox approval, runs the
// baseline check on the commit and, only if it passed, opens the pull request.
// A failed check may be repaired by the setup agent (afterFailedBaseline):
// the pull request then opens for its revision only once the operator
// approved the revised bytes.
func (o *onboarding) commitAndPropose(ctx context.Context, missing []string, hash string) (string, error) {
	sha, err := o.commit(ctx, missing, hash)
	if err != nil {
		return "", err
	}
	block, err := o.approveSandboxBlock(sha)
	if err != nil {
		return "", err
	}
	fmt.Fprintf(o.w, "\nChecking that the repository's verify and full-suite commands pass in the sandbox on %s (no model call)...\n", sha[:12])
	if err := o.baseline(sha, missing); err != nil {
		var proceed bool
		if sha, hash, proceed, err = o.afterFailedBaseline(ctx, missing, sha, block, err); !proceed {
			return "", err
		}
	}
	rec, err := readBaselineRecord(o.cfg.DataDir, o.repo)
	if err != nil || rec.Commit != sha {
		return "", fmt.Errorf("the baseline check passed but left no record for %s: %v", sha, err)
	}
	o.recordExcluded(ctx, sha, rec)
	o.passedCommit = sha
	url, err := o.dp.forge.pullRequestOpener().OpenPullRequest(ctx, o.repo, onboardingBranch, o.base, sha, onboardingPRTitle, o.prBody(missing, hash, block, rec))
	if err != nil {
		fmt.Fprintf(o.w, "\nThe pull request was not opened; the branch %s stays in %s.\n", onboardingBranch, o.repo)
		return "", fmt.Errorf("open the onboarding pull request: %w", err)
	}
	// The pull request holds the branch on origin now. The local copy would
	// only block the next onboarding once the pull request is merged.
	if err := wsisolation.DeleteBranch(ctx, o.repo, onboardingBranch); err != nil {
		fmt.Fprintf(o.w, "\nThe local branch %s could not be removed (%v); delete it once the pull request is merged.\n", onboardingBranch, err)
	}
	fmt.Fprintf(o.w, "\nOpened %s\nMerging it is yours: merge it, then run quickstart (or submit) again.\n", url)
	return url, nil
}

// removeFailedBranch deletes the local onboarding branch after its commit
// failed the baseline check, so the next run can commit again, and says what
// it did. Only a branch still at sha, the commit this run made, is deleted:
// one the operator moved or checked out is kept and named.
func (o *onboarding) removeFailedBranch(ctx context.Context, sha string) string {
	keep := fmt.Sprintf("The branch %s stays in %s; delete it with `git -C %s branch -D %s` before running this again.", onboardingBranch, o.repo, o.repo, onboardingBranch)
	tip, err := o.git(ctx, o.repo, "rev-parse", "--verify", "-q", "refs/heads/"+onboardingBranch)
	if err != nil || tip != sha {
		return keep
	}
	if err := wsisolation.DeleteBranch(ctx, o.repo, onboardingBranch); err != nil {
		if wt := o.worktreeOfBranch(ctx); wt == o.repo {
			return fmt.Sprintf("The branch %s stays in %s: it is checked out there. Check out another branch, then delete it with `git -C %s branch -D %s`, before running this again.", onboardingBranch, o.repo, o.repo, onboardingBranch)
		} else if wt != "" {
			return fmt.Sprintf("The branch %s stays in %s: it is checked out in the worktree %s. Remove that with `git -C %s worktree remove --force %s` (`git -C %s worktree prune` if the directory is gone), then delete the branch with `git -C %s branch -D %s`, before running this again.", onboardingBranch, o.repo, wt, o.repo, wt, o.repo, o.repo, onboardingBranch)
		}
		return keep
	}
	return fmt.Sprintf("The branch %s it made is removed; the candidate stays in %s for the next run.", onboardingBranch, o.candidateDir())
}

// worktreeOfBranch is the worktree of repo that has the onboarding branch
// checked out, "" when none does or the list cannot be read.
func (o *onboarding) worktreeOfBranch(ctx context.Context) string {
	list, err := o.git(ctx, o.repo, "worktree", "list", "--porcelain")
	if err != nil {
		return ""
	}
	var path string
	for _, line := range strings.Split(list, "\n") {
		if p, ok := strings.CutPrefix(line, "worktree "); ok {
			path = p
		}
		if line == "branch refs/heads/"+onboardingBranch {
			return path
		}
	}
	return ""
}

// committerIdentity is the operator's git identity in repo, which a hardened
// git cannot read for itself.
func committerIdentity(repo string) (name, email string) {
	read := func(key, fallback string) string {
		out, err := exec.Command("git", "-C", repo, "config", key).Output()
		if v := strings.TrimSpace(string(out)); err == nil && v != "" {
			return v
		}
		return fallback
	}
	return read("user.name", onboardingFallbackName), read("user.email", onboardingFallbackEmail)
}

// commit makes the onboarding commit: it reads the candidate again, refuses it
// if it is no longer the approved bytes, writes those bytes into a linked
// worktree of the data dir on a new branch from HEAD and commits them there,
// then reads every file back from the commit and the commit's own change
// list. A commit that differs removes the branch. The worktree is removed in
// every case.
func (o *onboarding) commit(ctx context.Context, missing []string, hash string) (string, error) {
	files, err := o.readCandidate(missing)
	if err != nil {
		return "", err
	}
	if got := onboardingHash(files); got != hash {
		return "", fmt.Errorf("the candidate files changed after you approved them (sha256 %s, approved %s); nothing was committed", got, hash)
	}
	name, email := committerIdentity(o.repo)
	o.headSHA, err = o.git(ctx, o.repo, "rev-parse", "--verify", "HEAD^{commit}")
	if err != nil {
		return "", err
	}
	wt := o.worktreeDir()
	_ = wsisolation.RemoveScratchWorktree(ctx, o.repo, wt)
	if err := os.RemoveAll(wt); err != nil {
		return "", fmt.Errorf("remove a leftover %s: %w", wt, err)
	}
	if err := wsisolation.AddBranchWorktree(ctx, o.repo, wt, onboardingBranch, o.headSHA); err != nil {
		return "", err
	}
	defer func() { _ = wsisolation.RemoveScratchWorktree(context.Background(), o.repo, wt) }()
	sha, err := o.commitFiles(ctx, wt, files, name, email)
	if err == nil {
		err = o.verifyCommit(ctx, sha, files, hash)
	}
	if err != nil {
		_ = wsisolation.RemoveScratchWorktree(context.Background(), o.repo, wt)
		if delErr := wsisolation.DeleteBranch(context.Background(), o.repo, onboardingBranch); delErr != nil {
			err = fmt.Errorf("%w (and the branch %s could not be removed: %v)", err, onboardingBranch, delErr)
		}
		return "", err
	}
	return sha, nil
}

// commitFiles writes files into the worktree, stages them and commits.
func (o *onboarding) commitFiles(ctx context.Context, wt string, files []onboardingFile, name, email string) (string, error) {
	paths := make([]string, 0, len(files))
	for _, f := range files {
		file, err := os.OpenFile(filepath.Join(wt, f.Path), os.O_CREATE|os.O_EXCL|os.O_WRONLY|syscall.O_NOFOLLOW, 0o644)
		if err != nil {
			return "", fmt.Errorf("write %s into the onboarding worktree: %w", f.Path, err)
		}
		_, err = file.Write(f.Content)
		if closeErr := file.Close(); err == nil {
			err = closeErr
		}
		if err != nil {
			return "", fmt.Errorf("write %s into the onboarding worktree: %w", f.Path, err)
		}
		paths = append(paths, f.Path)
	}
	// -f: a repository's own .gitignore may list a file onboarding writes
	// (AGENTS.md); exactly these paths are staged, never a pattern.
	if _, err := o.git(ctx, wt, append([]string{"add", "-f", "--"}, paths...)...); err != nil {
		return "", err
	}
	if _, err := o.git(ctx, wt, "-c", "user.name="+name, "-c", "user.email="+email, "-c", "commit.gpgsign=false", "commit", "-q", "--no-verify", "-m", onboardingPRTitle); err != nil {
		return "", err
	}
	return o.git(ctx, wt, "rev-parse", "--verify", "HEAD^{commit}")
}

// verifyCommit proves commit sha is HEAD plus exactly files, byte for byte: its
// parent, the files it adds and the hash of what each holds.
func (o *onboarding) verifyCommit(ctx context.Context, sha string, files []onboardingFile, hash string) error {
	const differs = "the committed files differ from what you approved"
	parent, err := o.git(ctx, o.repo, "rev-parse", "--verify", sha+"^")
	if err != nil || parent != o.headSHA {
		return fmt.Errorf("%s: the commit is not directly on %s", differs, o.headSHA)
	}
	changes, err := o.git(ctx, o.repo, "diff-tree", "-r", "--no-renames", "--name-status", o.headSHA, sha)
	if err != nil {
		return err
	}
	var got []string
	for _, line := range strings.Split(changes, "\n") {
		if line != "" {
			got = append(got, line)
		}
	}
	var want []string
	for _, f := range files {
		want = append(want, "A\t"+f.Path)
	}
	sort.Strings(got)
	sort.Strings(want)
	if strings.Join(got, "\n") != strings.Join(want, "\n") {
		return fmt.Errorf("%s: the commit changes %q, not %q", differs, got, want)
	}
	committed := make([]onboardingFile, 0, len(files))
	for _, f := range files {
		content, found, err := o.dp.host.blobAtCommit(ctx, o.repo, sha, f.Path)
		if err != nil || !found || !bytes.Equal(content, f.Content) {
			return fmt.Errorf("%s: %s", differs, f.Path)
		}
		committed = append(committed, onboardingFile{Path: f.Path, Content: content})
	}
	if onboardingHash(committed) != hash {
		return errors.New(differs)
	}
	return nil
}

// approveSandboxBlock records the sandbox approval of the onboarding commit's
// .factory.yml block, if it has one: the operator read it in the diff they
// approved. It returns the block, nil when there is none.
func (o *onboarding) approveSandboxBlock(sha string) (*projectconfig.Sandbox, error) {
	sc := &sandboxCmd{out: o.w, dataDir: o.cfg.DataDir, repoRoot: o.repo, key: o.key}
	block, commit, err := sc.blockAt(sha)
	if err != nil || block == nil {
		return nil, err
	}
	fmt.Fprintf(o.w, "\nThe approved .factory.yml has a sandbox: block (%s); recording your approval of it from the onboarding commit.", block.SHA256()[:12])
	return block, sc.recordApproval(block, commit)
}

// baseline runs the baseline check on the onboarding commit: in the repository,
// on the branch that is at the commit, reading its files from the commit,
// with the verify command of baselineVerifyFlag.
func (o *onboarding) baseline(sha string, missing []string) error {
	extra := []string{"-on-branch", onboardingBranch, "-baseline-commit", sha}
	if verify := o.baselineVerifyFlag(sha, missing); verify != "" {
		extra = append(extra, "-verify-command", verify)
	}
	return doctorBaselineCheckRunner(o.dp, o.cfg.ConfigPath, o.cfg.DataDir, o.cfg.TemporalAddress, extra...)(o.repo)
}

// baselineVerifyFlag is the -verify-command the baseline check on commit sha
// is given, "" for none: the operator's explicit command when .factory.yml was
// already at HEAD (as the later runs give it); none when the commit's
// .factory.yml names a verify_command, which the check then reads (a file this
// flow committed is the contract the operator approved); else the drafted or
// detected one, so a file without verify_command does not fall back to the
// run's built-in default.
func (o *onboarding) baselineVerifyFlag(sha string, missing []string) string {
	if o.cfg.VerifyOverride != "" && !slices.Contains(missing, projectconfig.FileName) {
		return o.cfg.VerifyOverride
	}
	if cfg, found, err := projectconfig.LoadAt(o.repo, sha); err == nil && found && cfg.VerifyCommand != "" {
		return ""
	}
	return o.cfg.VerifyCommand
}

// prBody is the pull request's description: the files, the approved hash, the
// sandbox block's hash when there is one, the baseline result and who merges.
func (o *onboarding) prBody(missing []string, hash string, block *projectconfig.Sandbox, rec *baselineRecord) string {
	var b strings.Builder
	b.WriteString("This pull request adds the files buildgate needs in this repository:\n\n")
	sorted := append([]string(nil), missing...)
	sort.Strings(sorted)
	for _, p := range sorted {
		fmt.Fprintf(&b, "- `%s`\n", p)
	}
	fmt.Fprintf(&b, "\nCandidate SHA-256 (the operator approved exactly these bytes): `%s`\n", hash)
	if block != nil {
		fmt.Fprintf(&b, "\nSandbox block SHA-256 (its install commands run in the repository's sandboxes; approved by the operator from this commit): `%s`\n", block.SHA256())
	}
	b.WriteString("\nBaseline check on this commit, in the sandbox, with no model call:\n\n")
	fmt.Fprintf(&b, "- verify: %s\n", firstNonEmptyString(rec.VerifyResult, "passed"))
	if rec.FullSuiteResult != "" {
		fmt.Fprintf(&b, "- full suite: %s\n", rec.FullSuiteResult)
	}
	if o.repairTries > 0 {
		fmt.Fprintf(&b, "\nverify_command and setup were revised %d time(s) by the setup agent after the baseline failed; the operator approved the revised bytes above.\n", o.repairTries)
	}
	if len(rec.Excluded) > 0 {
		b.WriteString("\nExcluded by verify_command, failing on the base commit in the sandbox (listed in `.factory.yml`):\n\n")
		for _, name := range rec.Excluded {
			fmt.Fprintf(&b, "- `%s`\n", name)
		}
	}
	b.WriteString("\nBuildgate never merges: merging this pull request is the operator's.\n")
	return b.String()
}

// doctorOnboardTargetRepo is `doctor -fix`'s onboarding of its repository:
// the flow of onboarding, then the AGENTS.md row of checks says where the file
// stands. Nothing is written into the repository's working tree.
func doctorOnboardTargetRepo(dp *deps, in doctorInputs, repo, approveHash string, checks []doctorCheck, stdin io.Reader, w io.Writer) []doctorCheck {
	if repo == "" {
		return checks
	}
	interactive := false
	if f, ok := stdin.(*os.File); ok {
		interactive = quickstartStdinIsInteractive(f)
	}
	verifyCommand, _ := detectVerifyCommand(repo)
	agents := agentsDraftJobInput{
		DataDir: in.dataDir, SandboxImage: in.sandboxImage, MeterLedgerRoot: meterLedgerRoot(),
		EgressCABundle: in.egressCABundle, Settings: in.settings, Sandboxes: dp.sandbox.runtime(),
	}
	flow := newOnboarding(dp, onboardingConfig{
		Repo: repo, DataDir: in.dataDir, VerifyCommand: verifyCommand, ApproveHash: approveHash, Interactive: interactive,
		Agents: agents, ConfigPath: in.configPath, TemporalAddress: in.temporalAddress,
		CommandName: "factoryd doctor -target-repo " + strconv.Quote(repo) + " -fix",
	}, newQuickstartPrompter(stdin), w)
	out, err := flow.run(context.Background())
	if err != nil {
		fmt.Fprintf(w, "%v\n", err)
	}
	checks = doctorOnboardingRow(checks, in.targetRepo, out, err)
	if out.Commit != "" && err == nil {
		// The same row name, so it replaces the skipped HEAD row.
		checks = doctorReplaceCheck(checks, doctorCheck{Name: "baseline check: the verify and full-suite commands pass in the sandbox on " + in.targetRepo})
	}
	return checks
}

// doctorOnboardingRow updates the AGENTS.md row of a -target-repo's checks to
// say where an onboarding left the file, when that row is failing.
func doctorOnboardingRow(checks []doctorCheck, targetRepo string, out onboardingOutcome, err error) []doctorCheck {
	name := run.RootInstructionFile + " for " + targetRepo
	failing := false
	for _, c := range checks {
		failing = failing || (c.Name == name && c.Err != nil)
	}
	if !failing {
		return checks
	}
	switch {
	case err != nil:
		return doctorReplaceCheck(checks, doctorCheck{Name: name, Err: errors.New(oneLineAgentsDraftError(err)),
			Fix: "fix the named reason, then rerun `factoryd doctor -target-repo <repo> -fix`"})
	case out.PRURL != "":
		return doctorReplaceCheck(checks, doctorCheck{Name: name, Err: fmt.Errorf("not on HEAD yet: the onboarding pull request %s adds it", out.PRURL),
			Fix: "merge the onboarding pull request, then run doctor again"})
	case out.Needed:
		return doctorReplaceCheck(checks, doctorCheck{Name: name, Err: errors.New("not committed: the onboarding candidate is waiting for your approval"),
			Fix: "read the files above and rerun with the -approve-onboarding command printed with them"})
	}
	return checks
}

// doctorOnboardingPending reports whether doctor -fix (fix) will onboard repo:
// its HEAD lacks AGENTS.md or .factory.yml. An unreadable HEAD is false.
func doctorOnboardingPending(dp *deps, fix bool, repo string) bool {
	if !fix || repo == "" {
		return false
	}
	missing, err := onboardingMissingFiles(dp, release.RepositoryRoot(repo))
	return err == nil && len(missing) > 0
}

// onboardingMissingFiles is the files of .factory.yml and AGENTS.md that HEAD of
// repoRoot does not hold, in the order onboarding drafts them.
func onboardingMissingFiles(dp *deps, repoRoot string) ([]string, error) {
	o := &onboarding{dp: dp, repo: repoRoot}
	return o.missing(context.Background())
}

// quickstartOnboard is quickstart's onboarding of a repository that lacks
// AGENTS.md or .factory.yml at HEAD, run once its own setup is done: the flow
// of onboarding. Interactively it then waits for the pull request to be merged
// and reports true: the caller goes on to the request on the updated checkout.
// Otherwise it prints the stop and reports false (the operator merges the pull
// request and runs quickstart again); it never goes on on the unmerged files.
// verifyCommand is drafted into .factory.yml; an explicit one (verifyExplicit)
// also replaces a kept candidate's, and overrides a .factory.yml already at
// HEAD in the baseline check.
func quickstartOnboard(dp *deps, opts *quickstartOptions, p *quickstartPrompter, stdin io.Reader, w io.Writer, settings sessionconfig.Settings, configPath, dataDir, temporalAddress, repoRoot, verifyCommand string, verifyExplicit bool) (bool, error) {
	egress := opts.EgressCABundle
	defaultEgressCABundle(&egress)
	command := "factoryd doctor -target-repo " + strconv.Quote(repoRoot) + " -fix"
	if configPath != "" {
		command += " -config " + strconv.Quote(configPath)
	}
	interactive := false
	if f, ok := stdin.(*os.File); ok {
		interactive = !opts.NonInteractive && quickstartStdinIsInteractive(f)
	}
	override := ""
	if verifyExplicit {
		override = verifyCommand
	}
	flow := newOnboarding(dp, onboardingConfig{
		Repo: repoRoot, DataDir: dataDir, VerifyCommand: verifyCommand, VerifyOverride: override, VerifyFlag: true, Interactive: interactive,
		Agents: agentsDraftJobInput{
			DataDir: dataDir, SandboxImage: settings.SandboxImage, MeterLedgerRoot: meterLedgerRoot(),
			EgressCABundle: egress, Settings: settings, Sandboxes: dp.sandbox.runtime(),
		},
		ConfigPath: configPath, TemporalAddress: temporalAddress, CommandName: command,
	}, p, w)
	out, err := flow.run(context.Background())
	switch {
	case err != nil:
		return false, err
	case out.PRURL != "":
		if interactive {
			ok, reason := quickstartAwaitMerge(context.Background(), dp, w, repoRoot, out.PRURL, opts.mergeWaitInterval)
			if ok {
				return true, nil
			}
			fmt.Fprintf(w, "Not continuing: %s.\n", reason)
		}
		fmt.Fprintln(w, "Merge the onboarding pull request, then run quickstart again.")
		return false, nil
	}
	return false, errors.New("the onboarding files were not approved, so nothing was committed; approve them with the command above, merge the pull request it opens, then run quickstart again")
}
