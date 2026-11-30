package main

import (
	"bytes"
	"context"
	"errors"
	"os"
	"path/filepath"
	"strings"
	"testing"
	"time"

	"buildgate/internal/forge"
)

// waitFixture is an onboarded repository (main lacks both files, the
// onboarding branch has them) with a fake pull request whose state a test sets.
type waitFixture struct {
	dp     *deps
	repo   string
	out    *bytes.Buffer
	state  forge.ReviewState
	reads  int
	ffArgs []string
}

func newWaitFixture(t *testing.T) *waitFixture {
	t.Helper()
	repo, _ := onboardedRepo(t)
	f := &waitFixture{dp: newTestDeps(t), repo: repo, out: &bytes.Buffer{}}
	ff := fakeForgeOf(f.dp)
	ff.readReviewStateFn = func(context.Context, string, forge.AuthorPolicy) (forge.ReviewState, error) {
		f.reads++
		return f.state, nil
	}
	// A merge of the pull request: main takes the onboarding branch.
	ff.fastForwardCheckoutFn = func(_ context.Context, dir, base string) error {
		f.ffArgs = []string{dir, base}
		if out, err := runGit(t, dir, "merge", "--ff-only", onboardingBranch); err != nil {
			t.Fatalf("merge: %v: %s", err, out)
		}
		return nil
	}
	return f
}

func (f *waitFixture) await() (bool, string) {
	return quickstartAwaitMerge(context.Background(), f.dp, f.out, f.repo, "https://github.com/acme/widgets/pull/7", time.Millisecond)
}

func TestQuickstartAwaitMergeContinuesOnceMerged(t *testing.T) {
	f := newWaitFixture(t)
	ff := fakeForgeOf(f.dp)
	ff.readReviewStateFn = func(context.Context, string, forge.AuthorPolicy) (forge.ReviewState, error) {
		f.reads++
		if f.reads >= 3 {
			return forge.ReviewState{State: "MERGED", BaseRefName: "main"}, nil
		}
		return forge.ReviewState{State: "OPEN"}, nil
	}
	ok, reason := f.await()
	if !ok || reason != "" {
		t.Fatalf("await = %v, %q; want to continue", ok, reason)
	}
	if f.reads != 3 || len(f.ffArgs) != 2 || f.ffArgs[1] != "main" {
		t.Errorf("reads = %d, fast-forward args = %v", f.reads, f.ffArgs)
	}
	if missing, err := onboardingMissingFiles(f.dp, f.repo); err != nil || len(missing) != 0 {
		t.Errorf("missing after merge = %v, %v", missing, err)
	}
	if !strings.Contains(f.out.String(), "continuing with the request") {
		t.Errorf("output = %q", f.out)
	}
}

func TestQuickstartAwaitMergeStopsWhenThePullRequestIsClosed(t *testing.T) {
	f := newWaitFixture(t)
	f.state = forge.ReviewState{State: "CLOSED", BaseRefName: "main"}
	ok, reason := f.await()
	if ok || !strings.Contains(reason, "closed without being merged") {
		t.Fatalf("await = %v, %q", ok, reason)
	}
	if f.ffArgs != nil {
		t.Error("the checkout was updated for a closed pull request")
	}
}

func TestQuickstartAwaitMergeStopsWhenTheCheckoutCannotBeUpdated(t *testing.T) {
	f := newWaitFixture(t)
	f.state = forge.ReviewState{State: "MERGED", BaseRefName: "main"}
	fakeForgeOf(f.dp).fastForwardCheckoutFn = func(context.Context, string, string) error {
		return errors.New("the working tree has uncommitted changes, so it was not updated")
	}
	ok, reason := f.await()
	if ok || !strings.Contains(reason, "uncommitted changes") {
		t.Fatalf("await = %v, %q", ok, reason)
	}
}

func TestQuickstartAwaitMergeStopsWhenHeadStillLacksTheFiles(t *testing.T) {
	f := newWaitFixture(t)
	f.state = forge.ReviewState{State: "MERGED", BaseRefName: "main"}
	fakeForgeOf(f.dp).fastForwardCheckoutFn = func(context.Context, string, string) error { return nil }
	ok, reason := f.await()
	if ok || !strings.Contains(reason, "still lacks") {
		t.Fatalf("await = %v, %q", ok, reason)
	}
}

func TestQuickstartAwaitMergeStopsOnCancelAndRepeatedReadFailures(t *testing.T) {
	f := newWaitFixture(t)
	f.state = forge.ReviewState{State: "OPEN"}
	ctx, cancel := context.WithCancel(context.Background())
	cancel()
	if ok, reason := quickstartAwaitMerge(ctx, f.dp, f.out, f.repo, "u", time.Millisecond); ok || !strings.Contains(reason, "interrupted") {
		t.Errorf("cancelled await = %v, %q", ok, reason)
	}
	fakeForgeOf(f.dp).readReviewStateFn = func(context.Context, string, forge.AuthorPolicy) (forge.ReviewState, error) {
		return forge.ReviewState{}, errors.New("gh: offline")
	}
	if ok, reason := f.await(); ok || !strings.Contains(reason, "could not be read") {
		t.Errorf("failing await = %v, %q", ok, reason)
	}
}

// The real fast-forward, against a local bare origin.
func TestFastForwardCheckoutUpdatesOnlyACleanCheckoutOfTheBase(t *testing.T) {
	src := commitFiles(t, map[string]string{"a.txt": "a\n"})
	origin := filepath.Join(t.TempDir(), "origin.git")
	if out, err := runGit(t, src, "clone", "-q", "--bare", src, origin); err != nil {
		t.Fatalf("%v: %s", err, out)
	}
	clone := filepath.Join(t.TempDir(), "clone")
	if out, err := runGit(t, src, "clone", "-q", origin, clone); err != nil {
		t.Fatalf("%v: %s", err, out)
	}
	// origin advances: the merge.
	if err := os.WriteFile(filepath.Join(src, "AGENTS.md"), []byte("x\n"), 0o644); err != nil {
		t.Fatal(err)
	}
	runGit(t, src, "add", "-A")
	if out, err := runGit(t, src, "-c", "user.name=t", "-c", "user.email=t@example.com", "commit", "-q", "-m", "onboard"); err != nil {
		t.Fatalf("%v: %s", err, out)
	}
	if out, err := runGit(t, src, "push", "-q", origin, "main"); err != nil {
		t.Fatalf("%v: %s", err, out)
	}
	head := func() string { s, _ := runGit(t, clone, "rev-parse", "HEAD"); return s }
	before := head()
	impl := realForge{dp: newTestDeps(t)}
	ctx := context.Background()

	if err := os.WriteFile(filepath.Join(clone, "scratch.txt"), []byte("u\n"), 0o644); err != nil {
		t.Fatal(err)
	}
	if err := impl.fastForwardCheckout(ctx, clone, "main"); err == nil || !strings.Contains(err.Error(), "uncommitted") {
		t.Errorf("dirty tree: err = %v", err)
	}
	if head() != before {
		t.Error("a dirty tree was updated")
	}
	os.Remove(filepath.Join(clone, "scratch.txt"))

	runGit(t, clone, "checkout", "-q", "-b", "other")
	if err := impl.fastForwardCheckout(ctx, clone, "main"); err == nil || !strings.Contains(err.Error(), "other is checked out") {
		t.Errorf("other branch: err = %v", err)
	}
	if head() != before {
		t.Error("another branch was updated")
	}
	runGit(t, clone, "checkout", "-q", "main")

	if err := impl.fastForwardCheckout(ctx, clone, "main"); err != nil {
		t.Fatalf("clean checkout of main: %v", err)
	}
	if _, err := os.Stat(filepath.Join(clone, "AGENTS.md")); err != nil {
		t.Errorf("AGENTS.md missing after the fast-forward: %v", err)
	}
}

// A rerun after the pull request merged on GitHub, with the checkout behind.
func TestQuickstartCatchUpFastForwardsWhenOriginHoldsTheFiles(t *testing.T) {
	f := newWaitFixture(t)
	ff := fakeForgeOf(f.dp)
	var asked []string
	ff.originBranchHasFilesFn = func(_ context.Context, dir, branch string, files []string) (bool, error) {
		asked = append([]string{dir, branch}, files...)
		return true, nil
	}
	missing, err := onboardingMissingFiles(f.dp, f.repo)
	if err != nil || len(missing) != 2 {
		t.Fatalf("missing = %v, %v", missing, err)
	}
	got, err := quickstartCatchUpWithOrigin(context.Background(), f.dp, f.out, f.repo, missing)
	if err != nil || len(got) != 0 {
		t.Fatalf("catch up = %v, %v", got, err)
	}
	if strings.Join(f.ffArgs, ",") != f.repo+",main" || asked[1] != "main" {
		t.Errorf("ff args = %v, asked = %v", f.ffArgs, asked)
	}
	if !strings.Contains(f.out.String(), "origin/main already holds .factory.yml and AGENTS.md (the onboarding pull request was merged); updated the checkout.") {
		t.Errorf("output = %q", f.out.String())
	}
}

func TestQuickstartCatchUpStopsWhenTheFastForwardRefuses(t *testing.T) {
	f := newWaitFixture(t)
	ff := fakeForgeOf(f.dp)
	ff.originBranchHasFilesFn = func(context.Context, string, string, []string) (bool, error) { return true, nil }
	ff.fastForwardCheckoutFn = func(context.Context, string, string) error {
		return errors.New("the working tree has uncommitted changes, so it was not updated")
	}
	_, err := quickstartCatchUpWithOrigin(context.Background(), f.dp, f.out, f.repo, []string{"AGENTS.md"})
	if err == nil || !strings.Contains(err.Error(), "uncommitted") || !strings.Contains(err.Error(), "pull --ff-only") {
		t.Errorf("err = %v", err)
	}
}

func TestQuickstartCatchUpLeavesOnboardingWhenOriginLacksTheFiles(t *testing.T) {
	f := newWaitFixture(t)
	ff := fakeForgeOf(f.dp)
	ff.fastForwardCheckoutFn = func(context.Context, string, string) error { t.Error("fast-forwarded"); return nil }
	for _, c := range []struct {
		held bool
		err  error
	}{{false, nil}, {true, errors.New("no origin")}} {
		ff.originBranchHasFilesFn = func(context.Context, string, string, []string) (bool, error) { return c.held, c.err }
		got, err := quickstartCatchUpWithOrigin(context.Background(), f.dp, f.out, f.repo, []string{"AGENTS.md"})
		if err != nil || len(got) != 1 {
			t.Errorf("held=%v err=%v: got %v, %v", c.held, c.err, got, err)
		}
	}
}

func TestOriginBranchHasFilesFetchesAndChecksEveryFile(t *testing.T) {
	src := commitFiles(t, map[string]string{"a.txt": "a\n"})
	origin := filepath.Join(t.TempDir(), "origin.git")
	if out, err := runGit(t, src, "clone", "-q", "--bare", src, origin); err != nil {
		t.Fatalf("%v: %s", err, out)
	}
	clone := filepath.Join(t.TempDir(), "clone")
	if out, err := runGit(t, src, "clone", "-q", origin, clone); err != nil {
		t.Fatalf("%v: %s", err, out)
	}
	impl := realForge{dp: newTestDeps(t)}
	ctx := context.Background()
	if ok, err := impl.originBranchHasFiles(ctx, clone, "main", []string{"AGENTS.md"}); err != nil || ok {
		t.Errorf("before the push: %v, %v", ok, err)
	}
	if err := os.WriteFile(filepath.Join(src, "AGENTS.md"), []byte("x\n"), 0o644); err != nil {
		t.Fatal(err)
	}
	runGit(t, src, "add", "-A")
	if out, err := runGit(t, src, "-c", "user.name=t", "-c", "user.email=t@example.com", "commit", "-q", "-m", "onboard"); err != nil {
		t.Fatalf("%v: %s", err, out)
	}
	if out, err := runGit(t, src, "push", "-q", origin, "main"); err != nil {
		t.Fatalf("%v: %s", err, out)
	}
	if ok, err := impl.originBranchHasFiles(ctx, clone, "main", []string{"AGENTS.md"}); err != nil || !ok {
		t.Errorf("after the push: %v, %v", ok, err)
	}
	if ok, err := impl.originBranchHasFiles(ctx, clone, "main", []string{"AGENTS.md", ".factory.yml"}); err != nil || ok {
		t.Errorf("one file missing: %v, %v", ok, err)
	}
	if _, err := impl.originBranchHasFiles(ctx, clone, "nope", []string{"AGENTS.md"}); err == nil {
		t.Error("an unknown branch fetched")
	}
}
