# The pull request check

A GitHub Actions check for any repository on GitHub-hosted runners. For each
pull request into the default branch it runs the repository's verify command
twice, on the pull request's merge commit (the head leg) and on that commit's
first parent (the base leg), and compares the two per test. A job the pull
request did not define then posts one comment and the commit status
`buildgate/check`. No model takes part.

The status is `failure` when:

- a changed path is a CI definition path, `.factory.yml`, under `.factory/` or
  `.buildgate/`, or matches a pattern you list;
- a test failed in both launches of the head leg and did not fail on the base;
- a test that passed on the base is absent or skipped on the head;
- the head leg's verify exited non-zero twice where the base's exited zero; or
- the head leg left no result where the base left one.

Tests are compared by ID. A base test the head lacks is paired with the one
head test the base lacks whose ID differs only in runs of six or more digits,
when each side has exactly one such test, so a test whose name carries a
temporary directory or a timestamp is the same test on both legs. A removed
test and a new one whose IDs differ only there count as one test.

It is `error`, never `success`, when the run job was cancelled or timed out,
when the base leg left no result, when more
than one open pull request has the head commit, or when the check could not
run. Change size, changed dependency files, edits to test files, flaky tests
and failures the base shares are notes in the comment and change no status.

Every verdict has a record, `evidence.json`, uploaded as the artifact
`buildgate-evidence` and attested where the forge allows it. Check an attested
record with `gh attestation verify evidence.json -R <owner>/<repo>`.

## Install

1. Copy `workflow-templates/buildgate-check.yml` and
   `workflow-templates/buildgate-verdict.yml` to `.github/workflows/` of your
   repository.
2. In both files replace `<sha>` with a full commit SHA of
   `ljammula/buildgate`. A tag or branch name would let the action change
   under you, so the templates ask for a commit; the actions themselves pin
   every action they use to a commit too.
3. In `buildgate-check.yml` add your own setup steps (toolchain, dependency
   install) between the two `buildgate` steps, and set `verify` to your test
   command. It runs with `bash -e -o pipefail -c`, with `BG_REPORT_DIR` set to
   an empty directory outside the workspace. Write JUnit XML or
   `go test -json` reports there (or name more report globs in `reports`).
   Give the run job no secret and no cache write: `actions/setup-go` caches
   by default, so set `cache: false` on it, and leave `cache` unset on the
   other `setup-*` actions.
4. If your default branch is not `main`, change `branches: [main]`.
5. Add `protected-paths` to the verdict step for the paths a pull request may
   never change: one pattern per line; a name such as `tests/acceptance/`
   protects everything under it, a pattern with a glob character matches
   within one directory level. `**` and a leading `/` are not supported, and
   the verdict is `error` when a pattern cannot be honoured.
6. Require the status `buildgate/check` on the default branch with
   `enforce_admins` on, so `gh pr merge --admin` is not a way around it.
7. Set the repository's default workflow token to read-only (Settings,
   Actions, General, Workflow permissions). The verdict job cannot read that
   setting, so it cannot check it for you.

The verdict file must keep the `workflow_run.path` condition of the template.
`workflows:` matches by name, and a pull request can add a workflow with that
name.

## Inputs of the verdict action

| Input | Default | Meaning |
|---|---|---|
| `protected-paths` | empty | Patterns, one per line, as above |
| `status-token` | the job's token | The token that posts the status; see the GitHub App setup below |
| `attest` | `auto` | `auto` attests the record when the job has `id-token: write` and `attestations: write` and the forge accepts it, and says why not in the comment otherwise; `off` never attests; `required` makes a passing verdict an `error` when no attestation was made |
| `comment` | `true` | `false` posts the status and the record only |

There is no input that turns a rule off.

## Limits

These three are in every comment and record, and are the reason a green status
is not evidence for an unattended merge.

- Pull request code controls everything the run job records, on both legs: exit status, reports, whether a second launch repeats a failure, and, through the artifacts and caches of the workflow run the legs share, the base leg's result. A forged result is not detected.
- Any workflow of the repository that runs pull request code with a token that can write statuses can post a status under the check's name from the same app as the verdict job's: one the pull request adds (red under the protected-path rule, and still able to post) or an existing one left unchanged. Only a status posted by a separate GitHub App identity that the branch rule names as its expected source tells the verdict from a forgery.
- When the base leg wrote no per-test report, a removed test, or any other change to what verify runs, is not detected.

The check posts a status and a comment and holds no `contents: write`. It
merges nothing.

## The stronger setup: a GitHub App posts the status

| Piece | Setting |
|---|---|
| A GitHub App owned by the repository's owner and installed on the repository, with `statuses: write` only | Its installation token is passed as `status-token` (for example from `actions/create-github-app-token`, pinned to a commit) |
| The App's key | A secret of an environment limited to the default branch, named by the verdict job (`environment:`). A `pull_request` job runs on `refs/pull/<n>/merge` and cannot use it |
| The branch rule | Requires `buildgate/check` with that App as the expected source |

Then a status posted by any workflow's own token does not satisfy the rule.
Without it the required status is a convenience for a person who reads the
comment before merging, and no more.

## Attestation

Attestation uses `actions/attest-build-provenance`. GitHub offers it only on
public repositories and on repositories owned by an organisation. On a
user-owned private repository it is refused ("Feature not available for
user-owned private repositories"): under `attest: auto` the comment records
that the record is not attested and why, and under `attest: required` the
status is `error`.

## Files

| Path | What it is |
|---|---|
| `checkout/action.yml` | Checks out the merge commit (`side: head`) or its first parent (`side: base`), keeping no credential |
| `run/action.yml`, `run/run.sh` | Runs verify, records exit status and reports as data, uploads `bg-result-<side>`; always succeeds |
| `verdict/action.yml` | The trusted job: finds the pull request from the forge, downloads both legs as data, builds `cmd/prcheck`, comments, and posts the status last |
| `workflow-templates/` | The two files to copy |
