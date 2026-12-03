package main

import (
	"context"
	"errors"
	"fmt"
	"io"
	"os"
	"os/exec"
	"os/signal"
	"strings"
	"time"

	"buildgate/internal/forge"
	"buildgate/internal/projectconfig"
	"buildgate/internal/run"
	"buildgate/internal/spinner"
)

// onboardingWaitInterval is how often quickstart reads the onboarding pull
// request's state while it waits for the merge; opts.mergeWaitInterval
// overrides it.
const onboardingWaitInterval = 30 * time.Second

// onboardingWaitReadFailures is how many reads of the pull request in a row
// may fail before the wait stops.
const onboardingWaitReadFailures = 5

// quickstartAwaitMerge waits in the foreground until the onboarding pull
// request prURL is merged, then fast-forwards the operator's checkout of
// repoRoot to its base branch and reports whether HEAD now holds AGENTS.md and
// .factory.yml. Anything else (the pull request closed, a dirty tree, another
// branch checked out, a failed fast-forward, an interrupt) returns the reason
// as a one-line string with a false: the caller stops with it. Nothing is
// forced, reset, stashed or switched.
func quickstartAwaitMerge(ctx context.Context, dp *deps, w io.Writer, repoRoot, prURL string, interval time.Duration) (bool, string) {
	if interval <= 0 {
		interval = onboardingWaitInterval
	}
	ctx, stop := signal.NotifyContext(ctx, os.Interrupt)
	defer stop()
	f, isFile := w.(*os.File)
	sp := spinner.New(w, isFile && spinner.IsTerminal(f))
	sp.Start("Waiting for you to merge " + prURL + " (Ctrl-C stops; run quickstart again later)")
	state, reason := awaitPullRequestMerged(ctx, dp, prURL, interval)
	sp.Stop("")
	if reason != "" {
		return false, reason
	}
	if err := dp.forge.fastForwardCheckout(ctx, repoRoot, state.BaseRefName); err != nil {
		return false, err.Error()
	}
	missing, err := onboardingMissingFiles(dp, repoRoot)
	if err != nil {
		return false, "HEAD could not be read after the update: " + err.Error()
	}
	if len(missing) > 0 {
		return false, "HEAD still lacks " + strings.Join(missing, " and ") + " after the merge"
	}
	fmt.Fprintf(w, "Merged: %s is now in %s; continuing with the request.\n", prURL, state.BaseRefName)
	return true, ""
}

// awaitPullRequestMerged polls the pull request until it is merged (its state,
// "" as the reason) or ends otherwise (the reason).
func awaitPullRequestMerged(ctx context.Context, dp *deps, prURL string, interval time.Duration) (forge.ReviewState, string) {
	failures := 0
	for {
		state, err := dp.forge.readReviewState(ctx, prURL, forge.AuthorPolicy{})
		switch {
		case ctx.Err() != nil:
			return state, "the wait was interrupted"
		case err != nil:
			if failures++; failures >= onboardingWaitReadFailures {
				return state, "the pull request could not be read: " + err.Error()
			}
		case strings.EqualFold(state.State, "MERGED") || state.MergedAt != nil:
			if state.BaseRefName == "" {
				return state, "the pull request names no base branch"
			}
			return state, ""
		case strings.EqualFold(state.State, "CLOSED"):
			return state, "the pull request was closed without being merged"
		default:
			failures = 0
		}
		select {
		case <-ctx.Done():
			return state, "the wait was interrupted"
		case <-time.After(interval):
		}
	}
}

// fastForwardCheckout updates the checkout in repoDir to origin's base branch
// once its pull request is merged, and only when that cannot lose work: the
// working tree is clean (ignored files aside), base is the branch checked out,
// and `git pull --ff-only` succeeds. A refusal's message is the reason.
func (impl realForge) fastForwardCheckout(ctx context.Context, repoDir, base string) error {
	git := func(args ...string) (string, error) {
		out, err := exec.CommandContext(ctx, "git", append([]string{"-C", repoDir}, args...)...).CombinedOutput()
		return strings.TrimSpace(string(out)), err
	}
	status, err := git("status", "--porcelain")
	if err != nil {
		return fmt.Errorf("git status failed: %s", status)
	}
	if status != "" {
		return errors.New("the working tree has uncommitted changes, so it was not updated")
	}
	branch, err := git("rev-parse", "--abbrev-ref", "HEAD")
	if err != nil {
		return fmt.Errorf("the checked-out branch could not be read: %s", branch)
	}
	if branch != base {
		return fmt.Errorf("%s is checked out, not %s, so it was not updated", branch, base)
	}
	if err := refuseToOverwriteOwnFiles(git, base); err != nil {
		return err
	}
	if out, err := git("pull", "--ff-only", "origin", base); err != nil {
		line, _, _ := strings.Cut(out, "\n")
		return fmt.Errorf("the fast-forward of %s failed: %s", base, line)
	}
	return nil
}

// refuseToOverwriteOwnFiles stops a fast-forward that would overwrite an
// onboarding file the checkout holds untracked or ignored (`git status
// --porcelain` hides ignored files, and `git pull` replaces them silently):
// origin's base holds the file and the working tree has one of its own.
func refuseToOverwriteOwnFiles(git func(args ...string) (string, error), base string) error {
	paths := []string{projectconfig.FileName, run.RootInstructionFile}
	own, err := git(append([]string{"status", "--porcelain", "--ignored", "--"}, paths...)...)
	if err != nil {
		return fmt.Errorf("git status failed: %s", own)
	}
	if own == "" {
		return nil
	}
	if out, err := git("fetch", "-q", "origin", base); err != nil {
		line, _, _ := strings.Cut(out, "\n")
		return fmt.Errorf("fetch of origin %s failed: %s", base, line)
	}
	for _, path := range paths {
		if _, err := git("cat-file", "-e", "FETCH_HEAD:"+path); err != nil {
			continue
		}
		if line, _ := git("status", "--porcelain", "--ignored", "--", path); strings.HasPrefix(line, "??") || strings.HasPrefix(line, "!!") {
			return fmt.Errorf("%s is an untracked or ignored file here that the update would overwrite, so it was not updated", path)
		}
	}
	return nil
}

// originBranchHasFiles fetches branch from origin and reports whether the
// fetched commit holds every file of files as a blob.
func (impl realForge) originBranchHasFiles(ctx context.Context, repoDir, branch string, files []string) (bool, error) {
	git := func(args ...string) (string, error) {
		out, err := exec.CommandContext(ctx, "git", append([]string{"-C", repoDir}, args...)...).CombinedOutput()
		return strings.TrimSpace(string(out)), err
	}
	if out, err := git("fetch", "-q", "origin", branch); err != nil {
		line, _, _ := strings.Cut(out, "\n")
		return false, fmt.Errorf("fetch of origin %s failed: %s", branch, line)
	}
	for _, f := range files {
		if _, err := git("cat-file", "-e", "FETCH_HEAD:"+f); err != nil {
			return false, nil
		}
	}
	return true, nil
}
