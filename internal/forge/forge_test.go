package forge

import (
	"context"
	"os"
	"path/filepath"
	"strconv"
	"strings"
	"testing"
	"time"
)

// writeFakeExecutable writes a shell script at dir/name and returns its
// path, chmod'd executable -- the same fake-binary-injection pattern
// cmd/factoryd's own testdata/fake_build_app.sh establishes, kept inline
// here since each test's own fake behavior is small and specific to it.
func writeFakeExecutable(t *testing.T, dir, name, script string) string {
	t.Helper()
	path := filepath.Join(dir, name)
	prefix := ""
	if name == "fake-git" {
		prefix = `if [ "$1" = "remote" ] && [ "$2" = "get-url" ] && [ "$3" = "origin" ]; then
echo "https://github.com/acme/widgets.git"
exit 0
fi
`
	}
	if err := os.WriteFile(path, []byte("#!/bin/sh\n"+prefix+script), 0o755); err != nil {
		t.Fatalf("write fake %s: %v", name, err)
	}
	return path
}

// TestOpenDraftPullRequestPushesThenCreates proves the real sequence and
// argv shape: git push origin <branch> first, then gh pr create
// --draft with the given head/title/body, and the PR URL is read back
// from gh's own stdout.
func TestOpenDraftPullRequestPushesThenCreates(t *testing.T) {
	dir := t.TempDir()
	pushLog := filepath.Join(dir, "push.log")
	prLog := filepath.Join(dir, "pr.log")
	gitBinary := writeFakeExecutable(t, dir, "fake-git", `echo "$@" > `+pushLog+`
exit 0
`)
	ghBinary := writeFakeExecutable(t, dir, "fake-gh", `echo "$@" > `+prLog+`
echo "https://github.com/acme/widgets/pull/42"
exit 0
`)

	opener := GHPullRequestOpener{GitBinary: gitBinary, GHBinary: ghBinary}
	url, err := opener.OpenDraftPullRequest(context.Background(), dir, "factoryd/run-1", "", "deadbeef1234", "ticket(001): fixture", "evidence body")
	if err != nil {
		t.Fatalf("OpenDraftPullRequest: %v", err)
	}
	if url != "https://github.com/acme/widgets/pull/42" {
		t.Errorf("url = %q, want the PR URL from gh's own stdout", url)
	}

	// An explicit "<headSHA>:refs/heads/<branch>" refspec, not a bare
	// branch push -- pins exactly the commit a caller already verified,
	// not whatever the branch ref happens to point at the moment this
	// push actually runs.
	pushArgs, err := os.ReadFile(pushLog)
	if err != nil {
		t.Fatalf("read push log: %v", err)
	}
	if got := strings.TrimSpace(string(pushArgs)); got != "push origin deadbeef1234:refs/heads/factoryd/run-1" {
		t.Errorf("git argv = %q, want %q", got, "push origin deadbeef1234:refs/heads/factoryd/run-1")
	}

	prArgs, err := os.ReadFile(prLog)
	if err != nil {
		t.Fatalf("read pr log: %v", err)
	}
	got := strings.TrimSpace(string(prArgs))
	for _, want := range []string{"pr create", "--repo github.com/acme/widgets", "--draft", "--head factoryd/run-1", "--title ticket(001): fixture", "--body evidence body"} {
		if !strings.Contains(got, want) {
			t.Errorf("gh argv = %q, want it to contain %q", got, want)
		}
	}
}

// TestOpenPullRequestIsNotADraft proves the ready pull request pushes the
// same way and runs gh pr create without --draft.
func TestOpenPullRequestIsNotADraft(t *testing.T) {
	dir := t.TempDir()
	prLog := filepath.Join(dir, "pr.log")
	gitBinary := writeFakeExecutable(t, dir, "fake-git", "exit 0\n")
	ghBinary := writeFakeExecutable(t, dir, "fake-gh", `echo "$@" > `+prLog+`
echo "https://github.com/acme/widgets/pull/43"
`)
	opener := GHPullRequestOpener{GitBinary: gitBinary, GHBinary: ghBinary}
	if _, err := opener.OpenPullRequest(context.Background(), dir, "buildgate/onboarding", "", "deadbeef", "title", "body"); err != nil {
		t.Fatalf("OpenPullRequest: %v", err)
	}
	args, err := os.ReadFile(prLog)
	if err != nil {
		t.Fatal(err)
	}
	if got := string(args); strings.Contains(got, "--draft") || !strings.Contains(got, "--head buildgate/onboarding") {
		t.Errorf("gh argv = %q, want a --head and no --draft", got)
	}
}

func TestOriginRepositorySupportsHTTPSAndSSHRemotes(t *testing.T) {
	for _, test := range []struct {
		name string
		url  string
	}{
		{name: "https", url: "https://github.com/acme/widgets.git"},
		{name: "ssh uri", url: "ssh://git@github.com/acme/widgets.git"},
		{name: "scp style", url: "git@github.com:acme/widgets.git"},
	} {
		t.Run(test.name, func(t *testing.T) {
			dir := t.TempDir()
			gitBinary := writeFakeExecutable(t, dir, "fake-origin-git", "echo \""+test.url+"\"\n")
			got, err := originRepository(context.Background(), gitBinary, dir)
			if err != nil {
				t.Fatalf("originRepository: %v", err)
			}
			if got != "github.com/acme/widgets" {
				t.Errorf("originRepository = %q, want github.com/acme/widgets", got)
			}
		})
	}
}

// TestOpenDraftPullRequestEmptyHeadSHAFallsBackToBareBranchPush covers a
// caller with no specific commit to pin (e.g. reconcileReclaimedRun's own
// nil-policy call shape) -- OpenDraftPullRequest must still push the
// plain branch name, not an empty-SHA refspec.
func TestOpenDraftPullRequestEmptyHeadSHAFallsBackToBareBranchPush(t *testing.T) {
	dir := t.TempDir()
	pushLog := filepath.Join(dir, "push.log")
	gitBinary := writeFakeExecutable(t, dir, "fake-git", `echo "$@" > `+pushLog+`
exit 0
`)
	ghBinary := writeFakeExecutable(t, dir, "fake-gh", `echo "https://github.com/acme/widgets/pull/42"
exit 0
`)

	opener := GHPullRequestOpener{GitBinary: gitBinary, GHBinary: ghBinary}
	if _, err := opener.OpenDraftPullRequest(context.Background(), dir, "factoryd/run-1", "", "", "title", "body"); err != nil {
		t.Fatalf("OpenDraftPullRequest: %v", err)
	}
	pushArgs, err := os.ReadFile(pushLog)
	if err != nil {
		t.Fatalf("read push log: %v", err)
	}
	if got := strings.TrimSpace(string(pushArgs)); got != "push origin factoryd/run-1" {
		t.Errorf("git argv = %q, want the bare branch push %q", got, "push origin factoryd/run-1")
	}
}

// TestOpenDraftPullRequestFailsClosedWhenPushFails proves a failed push
// never reaches gh pr create at all -- no PR against a branch that was
// never actually pushed.
func TestOpenDraftPullRequestFailsClosedWhenPushFails(t *testing.T) {
	dir := t.TempDir()
	ghCalledMarker := filepath.Join(dir, "gh-was-called")
	gitBinary := writeFakeExecutable(t, dir, "fake-git", `echo "fatal: remote rejected" >&2
exit 1
`)
	ghBinary := writeFakeExecutable(t, dir, "fake-gh", `touch `+ghCalledMarker+`
echo "https://github.com/acme/widgets/pull/42"
`)

	opener := GHPullRequestOpener{GitBinary: gitBinary, GHBinary: ghBinary, PushRetryWaits: []time.Duration{0, 0}}
	_, err := opener.OpenDraftPullRequest(context.Background(), dir, "factoryd/run-1", "", "", "title", "body")
	if err == nil {
		t.Fatal("OpenDraftPullRequest succeeded despite a failed push, want an error")
	}
	if !strings.Contains(err.Error(), "remote rejected") {
		t.Errorf("err = %v, want it to name the real push failure", err)
	}
	if _, statErr := os.Stat(ghCalledMarker); statErr == nil {
		t.Error("gh pr create ran despite the push having failed")
	}
}

// TestOpenDraftPullRequestFailsClosedWhenGHFails proves a gh failure (not
// authenticated, no such repo, ...) is reported with gh's own real error
// text, not swallowed.
func TestOpenDraftPullRequestFailsClosedWhenGHFails(t *testing.T) {
	dir := t.TempDir()
	gitBinary := writeFakeExecutable(t, dir, "fake-git", "exit 0\n")
	ghBinary := writeFakeExecutable(t, dir, "fake-gh", `echo "gh: not logged in to any hosts" >&2
exit 1
`)

	opener := GHPullRequestOpener{GitBinary: gitBinary, GHBinary: ghBinary, PushRetryWaits: []time.Duration{0, 0}}
	_, err := opener.OpenDraftPullRequest(context.Background(), dir, "factoryd/run-1", "", "", "title", "body")
	if err == nil {
		t.Fatal("OpenDraftPullRequest succeeded despite gh failing, want an error")
	}
	if !strings.Contains(err.Error(), "not logged in") {
		t.Errorf("err = %v, want gh's own real error text", err)
	}
}

// TestOpenDraftPullRequestFailsClosedOnEmptyGHOutput proves a gh process
// that exits 0 but prints nothing (a gh version whose output shape
// changed, or a genuinely empty response) is reported as an error rather
// than returning a blank, unusable URL.
func TestOpenDraftPullRequestFailsClosedOnEmptyGHOutput(t *testing.T) {
	dir := t.TempDir()
	gitBinary := writeFakeExecutable(t, dir, "fake-git", "exit 0\n")
	ghBinary := writeFakeExecutable(t, dir, "fake-gh", "exit 0\n")

	opener := GHPullRequestOpener{GitBinary: gitBinary, GHBinary: ghBinary}
	_, err := opener.OpenDraftPullRequest(context.Background(), dir, "factoryd/run-1", "", "", "title", "body")
	if err == nil {
		t.Fatal("OpenDraftPullRequest succeeded with no PR URL in gh's output, want an error")
	}
}

// TestOpenDraftPullRequestWithBaseExistingOnOriginPassesBaseFlag proves a
// non-empty base that `git ls-remote --exit-code --heads origin <base>`
// confirms still exists is passed to `gh pr create` as --base -- the
// stacked-PR case (run.Run.PRBase set, and its named branch not yet
// deleted).
func TestOpenDraftPullRequestWithBaseExistingOnOriginPassesBaseFlag(t *testing.T) {
	dir := t.TempDir()
	callLog := filepath.Join(dir, "git-calls.log")
	prLog := filepath.Join(dir, "pr.log")
	gitBinary := writeFakeExecutable(t, dir, "fake-git", `echo "$@" >> `+callLog+`
exit 0
`)
	ghBinary := writeFakeExecutable(t, dir, "fake-gh", `echo "$@" > `+prLog+`
echo "https://github.com/acme/widgets/pull/42"
exit 0
`)

	opener := GHPullRequestOpener{GitBinary: gitBinary, GHBinary: ghBinary}
	if _, err := opener.OpenDraftPullRequest(context.Background(), dir, "factoryd/run-2", "factoryd/run-1", "", "title", "body"); err != nil {
		t.Fatalf("OpenDraftPullRequest: %v", err)
	}

	calls, err := os.ReadFile(callLog)
	if err != nil {
		t.Fatalf("read git call log: %v", err)
	}
	if !strings.Contains(string(calls), "ls-remote --exit-code --heads origin factoryd/run-1") {
		t.Errorf("git calls = %q, want an ls-remote check of the base branch", string(calls))
	}

	prArgs, err := os.ReadFile(prLog)
	if err != nil {
		t.Fatalf("read pr log: %v", err)
	}
	if got := strings.TrimSpace(string(prArgs)); !strings.Contains(got, "--base factoryd/run-1") {
		t.Errorf("gh argv = %q, want it to contain --base factoryd/run-1", got)
	}
}

// TestOpenDraftPullRequestWithBaseMissingFromOriginOmitsBaseFlag proves a
// base branch ls-remote no longer finds (e.g. deleted after ticket N-1
// merged) falls back to opening against the default branch instead of
// failing the whole call.
func TestOpenDraftPullRequestWithBaseMissingFromOriginOmitsBaseFlag(t *testing.T) {
	dir := t.TempDir()
	prLog := filepath.Join(dir, "pr.log")
	gitBinary := writeFakeExecutable(t, dir, "fake-git", `if [ "$1" = "ls-remote" ]; then exit 2; fi
exit 0
`)
	ghBinary := writeFakeExecutable(t, dir, "fake-gh", `echo "$@" > `+prLog+`
echo "https://github.com/acme/widgets/pull/42"
exit 0
`)

	opener := GHPullRequestOpener{GitBinary: gitBinary, GHBinary: ghBinary}
	if _, err := opener.OpenDraftPullRequest(context.Background(), dir, "factoryd/run-2", "factoryd/run-1", "", "title", "body"); err != nil {
		t.Fatalf("OpenDraftPullRequest: %v", err)
	}

	prArgs, err := os.ReadFile(prLog)
	if err != nil {
		t.Fatalf("read pr log: %v", err)
	}
	if got := strings.TrimSpace(string(prArgs)); strings.Contains(got, "--base") {
		t.Errorf("gh argv = %q, want no --base once the named branch is gone from origin", got)
	}
}

// TestOpenDraftPullRequestFailsWhenOriginCannotBeChecked: a network or
// auth failure (exit 128) is not "the base branch is gone". Falling back
// to the default branch would open a PR carrying the lower ticket's
// unmerged commits, so the open fails and no PR is created.
func TestOpenDraftPullRequestFailsWhenOriginCannotBeChecked(t *testing.T) {
	dir := t.TempDir()
	prLog := filepath.Join(dir, "pr.log")
	gitBinary := writeFakeExecutable(t, dir, "fake-git", `if [ "$1" = "ls-remote" ]; then echo "fatal: unable to access origin" >&2; exit 128; fi
exit 0
`)
	ghBinary := writeFakeExecutable(t, dir, "fake-gh", `echo "$@" > `+prLog+`
echo "https://github.com/acme/widgets/pull/42"
exit 0
`)

	opener := GHPullRequestOpener{GitBinary: gitBinary, GHBinary: ghBinary}
	if _, err := opener.OpenDraftPullRequest(context.Background(), dir, "factoryd/run-2", "factoryd/run-1", "", "title", "body"); err == nil {
		t.Fatal("OpenDraftPullRequest succeeded, want an error when origin can't be checked")
	}
	if _, err := os.Stat(prLog); err == nil {
		t.Error("gh pr create ran; want no PR opened when the base can't be confirmed")
	}
}

// TestOpenDraftPullRequestEmptyBaseSkipsOriginCheck proves an empty base
// (the ordinary, non-stacked case) makes no ls-remote call at all, not
// just an ls-remote call that happens to come back negative -- a caller
// with nothing to check shouldn't pay for the extra round-trip.
func TestOpenDraftPullRequestEmptyBaseSkipsOriginCheck(t *testing.T) {
	dir := t.TempDir()
	callLog := filepath.Join(dir, "git-calls.log")
	gitBinary := writeFakeExecutable(t, dir, "fake-git", `echo "$@" >> `+callLog+`
exit 0
`)
	ghBinary := writeFakeExecutable(t, dir, "fake-gh", `echo "https://github.com/acme/widgets/pull/42"
exit 0
`)

	opener := GHPullRequestOpener{GitBinary: gitBinary, GHBinary: ghBinary}
	if _, err := opener.OpenDraftPullRequest(context.Background(), dir, "factoryd/run-1", "", "", "title", "body"); err != nil {
		t.Fatalf("OpenDraftPullRequest: %v", err)
	}

	calls, err := os.ReadFile(callLog)
	if err != nil {
		t.Fatalf("read git call log: %v", err)
	}
	if strings.Contains(string(calls), "ls-remote") {
		t.Errorf("git calls = %q, want no ls-remote call for an empty base", string(calls))
	}
}

// pushCountingGit is a fake git whose push fails until it has been called
// failures times, counting every push in dir/push-count.
func pushCountingGit(t *testing.T, dir string, failures int) string {
	t.Helper()
	count := filepath.Join(dir, "push-count")
	return writeFakeExecutable(t, dir, "fake-git", `if [ "$1" = "push" ]; then
n=$(cat `+count+` 2>/dev/null || echo 0)
n=$((n+1))
echo $n > `+count+`
if [ $n -le `+strconv.Itoa(failures)+` ]; then
echo "remote: fatal error in commit_refs" >&2
exit 1
fi
fi
exit 0
`)
}

func pushCount(t *testing.T, dir string) string {
	t.Helper()
	b, err := os.ReadFile(filepath.Join(dir, "push-count"))
	if err != nil {
		t.Fatalf("read push count: %v", err)
	}
	return strings.TrimSpace(string(b))
}

// TestOpenDraftPullRequestRetriesAFailedPush proves a push that fails and then
// succeeds (a forge's transient server error) still opens the pull request.
func TestOpenDraftPullRequestRetriesAFailedPush(t *testing.T) {
	dir := t.TempDir()
	gitBinary := pushCountingGit(t, dir, 2)
	ghBinary := writeFakeExecutable(t, dir, "fake-gh", `echo "https://github.com/acme/widgets/pull/42"
`)
	opener := GHPullRequestOpener{GitBinary: gitBinary, GHBinary: ghBinary, PushRetryWaits: []time.Duration{0, 0}}
	url, err := opener.OpenDraftPullRequest(context.Background(), dir, "factoryd/run-1", "", "deadbeef", "title", "body")
	if err != nil {
		t.Fatalf("OpenDraftPullRequest: %v, want the third push to succeed", err)
	}
	if url != "https://github.com/acme/widgets/pull/42" {
		t.Errorf("url = %q", url)
	}
	if got := pushCount(t, dir); got != "3" {
		t.Errorf("pushes = %s, want 3", got)
	}
}

// TestOpenDraftPullRequestGivesUpAfterTheLastRetry proves the retries are
// bounded: one push plus one per wait, then the last failure is returned and
// no pull request is created.
func TestOpenDraftPullRequestGivesUpAfterTheLastRetry(t *testing.T) {
	dir := t.TempDir()
	ghCalledMarker := filepath.Join(dir, "gh-was-called")
	gitBinary := pushCountingGit(t, dir, 100)
	ghBinary := writeFakeExecutable(t, dir, "fake-gh", `touch `+ghCalledMarker+`
`)
	opener := GHPullRequestOpener{GitBinary: gitBinary, GHBinary: ghBinary, PushRetryWaits: []time.Duration{0, 0}}
	_, err := opener.OpenDraftPullRequest(context.Background(), dir, "factoryd/run-1", "", "deadbeef", "title", "body")
	if err == nil || !strings.Contains(err.Error(), "commit_refs") {
		t.Fatalf("err = %v, want the push failure", err)
	}
	if got := pushCount(t, dir); got != "3" {
		t.Errorf("pushes = %s, want 3", got)
	}
	if _, statErr := os.Stat(ghCalledMarker); statErr == nil {
		t.Error("gh pr create ran although every push failed")
	}
}

// TestOpenDraftPullRequestStopsRetryingWhenContextEnds proves a wait does not
// outlive the caller's deadline.
func TestOpenDraftPullRequestStopsRetryingWhenContextEnds(t *testing.T) {
	dir := t.TempDir()
	gitBinary := pushCountingGit(t, dir, 100)
	ghBinary := writeFakeExecutable(t, dir, "fake-gh", "")
	opener := GHPullRequestOpener{GitBinary: gitBinary, GHBinary: ghBinary, PushRetryWaits: []time.Duration{time.Hour}}
	ctx, cancel := context.WithTimeout(context.Background(), 3*time.Second)
	defer cancel()
	start := time.Now()
	if _, err := opener.OpenDraftPullRequest(ctx, dir, "factoryd/run-1", "", "deadbeef", "title", "body"); err == nil {
		t.Fatal("OpenDraftPullRequest succeeded, want the push failure")
	}
	if elapsed := time.Since(start); elapsed > 20*time.Second {
		t.Errorf("returned after %s, want soon after the context ended", elapsed)
	}
	if got := pushCount(t, dir); got != "1" {
		t.Errorf("pushes = %s, want 1", got)
	}
}

// An origin that names no GitHub repository is refused before the push, so
// no branch is left on it for a pull request that can never open.
func TestOpenPullRequestPushesNothingToANonGitHubOrigin(t *testing.T) {
	dir := t.TempDir()
	pushLog := filepath.Join(dir, "push.log")
	gitBinary := writeFakeExecutable(t, dir, "fake-local-origin-git", `case "$*" in
*push*) echo "$@" >> `+pushLog+` ;;
*) echo "/srv/git/widgets.git" ;;
esac
`)
	ghBinary := writeFakeExecutable(t, dir, "fake-gh", "exit 0\n")
	opener := GHPullRequestOpener{GitBinary: gitBinary, GHBinary: ghBinary}
	if _, err := opener.OpenPullRequest(context.Background(), dir, "buildgate/onboarding", "", "deadbeef", "title", "body"); err == nil || !strings.Contains(err.Error(), "does not name a GitHub repository") {
		t.Fatalf("OpenPullRequest = %v, want the origin refused", err)
	}
	if _, err := os.Stat(pushLog); !os.IsNotExist(err) {
		pushed, _ := os.ReadFile(pushLog)
		t.Fatalf("pushed before the origin was checked: %s", pushed)
	}
}

// countingGH is a fake gh that appends one line per call to gh-calls and runs
// body with $n set to the call number.
func countingGH(t *testing.T, dir, body string) string {
	t.Helper()
	return writeFakeExecutable(t, dir, "fake-gh", `echo x >> `+filepath.Join(dir, "gh-calls")+`
n=$(wc -l < `+filepath.Join(dir, "gh-calls")+` | tr -d ' ')
`+body)
}

func ghCallCount(t *testing.T, dir string) int {
	t.Helper()
	b, err := os.ReadFile(filepath.Join(dir, "gh-calls"))
	if err != nil {
		t.Fatalf("read gh calls: %v", err)
	}
	return strings.Count(string(b), "\n")
}

const prCreateTimeout = `HTTP 504: 504 Gateway Timeout (https://api.github.com/graphql)`

// TestOpenDraftPullRequestRetriesAFailedCreate proves a gh pr create that
// fails once (a GitHub 504) and then succeeds still returns the URL.
func TestOpenDraftPullRequestRetriesAFailedCreate(t *testing.T) {
	dir := t.TempDir()
	gitBinary := writeFakeExecutable(t, dir, "fake-git", "exit 0\n")
	ghBinary := countingGH(t, dir, `if [ "$n" = 1 ]; then
echo "`+prCreateTimeout+`" >&2
exit 1
fi
echo "https://github.com/acme/widgets/pull/42"
`)
	opener := GHPullRequestOpener{GitBinary: gitBinary, GHBinary: ghBinary, PushRetryWaits: []time.Duration{0, 0}}
	url, err := opener.OpenDraftPullRequest(context.Background(), dir, "factoryd/run-1", "", "deadbeef", "title", "body")
	if err != nil || url != "https://github.com/acme/widgets/pull/42" {
		t.Fatalf("url, err = %q, %v", url, err)
	}
	if got := ghCallCount(t, dir); got != 2 {
		t.Errorf("gh calls = %d, want 2", got)
	}
}

// TestOpenDraftPullRequestGivesUpAfterTheLastCreateRetry proves the create
// retries are bounded and the last failure's text is returned.
func TestOpenDraftPullRequestGivesUpAfterTheLastCreateRetry(t *testing.T) {
	dir := t.TempDir()
	gitBinary := writeFakeExecutable(t, dir, "fake-git", "exit 0\n")
	ghBinary := countingGH(t, dir, `echo "failure $n" >&2
exit 1
`)
	opener := GHPullRequestOpener{GitBinary: gitBinary, GHBinary: ghBinary, PushRetryWaits: []time.Duration{0, 0}}
	_, err := opener.OpenDraftPullRequest(context.Background(), dir, "factoryd/run-1", "", "deadbeef", "title", "body")
	if err == nil || !strings.Contains(err.Error(), "failure 3") {
		t.Fatalf("err = %v, want the third failure", err)
	}
	if got := ghCallCount(t, dir); got != 3 {
		t.Errorf("gh calls = %d, want 3", got)
	}
}

// existsAfterTimeout is a gh that times out once, then reports the pull
// request it made anyway as already existing; pr view reports it at viewHead.
func existsAfterTimeout(t *testing.T, dir, viewHead string) string {
	t.Helper()
	return countingGH(t, dir, `if [ "$1" = "pr" ] && [ "$2" = "view" ]; then
echo '{"url":"https://github.com/o/r/pull/7","state":"OPEN","headRefOid":"`+viewHead+`","isCrossRepository":false}'
exit 0
fi
if [ "$n" = 1 ]; then
echo "`+prCreateTimeout+`" >&2
exit 1
fi
echo "a pull request for branch \"factoryd/run-1\" into branch \"main\" already exists:" >&2
echo "https://github.com/o/r/pull/7" >&2
exit 1
`)
}

// TestOpenDraftPullRequestAcceptsAPullRequestACreateTimeoutMade proves an
// "already exists" after a failed attempt is accepted when the pull request
// is open, in this repository and at the pushed commit.
func TestOpenDraftPullRequestAcceptsAPullRequestACreateTimeoutMade(t *testing.T) {
	dir := t.TempDir()
	gitBinary := writeFakeExecutable(t, dir, "fake-git", "exit 0\n")
	ghBinary := existsAfterTimeout(t, dir, "deadbeef")
	opener := GHPullRequestOpener{GitBinary: gitBinary, GHBinary: ghBinary, PushRetryWaits: []time.Duration{0, 0}}
	url, err := opener.OpenDraftPullRequest(context.Background(), dir, "factoryd/run-1", "", "deadbeef", "title", "body")
	if err != nil || url != "https://github.com/o/r/pull/7" {
		t.Fatalf("url, err = %q, %v", url, err)
	}
}

// TestOpenDraftPullRequestRefusesAnExistingPullRequestAtAnotherCommit proves
// the same case fails when the pull request's head is not the pushed commit.
func TestOpenDraftPullRequestRefusesAnExistingPullRequestAtAnotherCommit(t *testing.T) {
	dir := t.TempDir()
	gitBinary := writeFakeExecutable(t, dir, "fake-git", "exit 0\n")
	ghBinary := existsAfterTimeout(t, dir, "cafef00d")
	opener := GHPullRequestOpener{GitBinary: gitBinary, GHBinary: ghBinary, PushRetryWaits: []time.Duration{0, 0}}
	url, err := opener.OpenDraftPullRequest(context.Background(), dir, "factoryd/run-1", "", "deadbeef", "title", "body")
	if err == nil || !strings.Contains(err.Error(), "already exists") {
		t.Fatalf("url, err = %q, %v, want the already-exists failure", url, err)
	}
}
