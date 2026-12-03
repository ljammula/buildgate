# Using buildgate

A practical walkthrough of building an app end to end with `factoryd`, from
a rough idea to an accepted, verified run. See
[`doc/designs/architecture-flows.md`](doc/designs/architecture-flows.md)
for the architecture and rationale; this doc is just the commands. Flag
tables, session-config keys, model-route setup, harness configs, and
internal mechanics live in [`USAGE_REFERENCE.md`](USAGE_REFERENCE.md) —
this file links to it instead of repeating it.

## Start here

The shortest path from a fresh install to a reviewable pull request:

| # | Command | What it does |
|---|---|---|
| 1 | `factoryd doctor` | Checks Docker, images, model route, mounts; prints the fix for anything wrong |
| 2 | `factoryd quickstart <repo-path> "<task>"` | Configures the session, starts a `worker` and `factoryd serve`, submits the request, opens its tokenized console link, stops at `spec_review` |
| 3 | `factoryd approve <req-id>` / `factoryd reject -reason "..." <req-id>` | Your decision at each review gate (console: Approve / Request changes). Quickstart prints each command |
| 4 | `factoryd watch <req-id>` / `factoryd status` (or `submit -watch`, which follows the request after submitting) | Follow progress; `factoryd retry <req-id>` after a halt or quarantine |
| 5 | The pull request on the repo's GitHub remote | Opens as a draft, marked ready for review automatically once checks pass and no reviewer thread blocks it. The factory never merges; you do |

**Which document do I read?**

| Document | Read it for |
|---|---|
| [`README.md`](README.md) | What buildgate is, install, architecture |
| [`STATUS.md`](STATUS.md) | What works, what is opt-in, every known limit |
| [`DEMO.md`](DEMO.md) | A scripted walkthrough for showing it to someone |
| `USAGE.md` (this file) | Commands, request lifecycle, config, troubleshooting |
| [`USAGE_REFERENCE.md`](USAGE_REFERENCE.md) | What each command does, the flags used most, session-config keys, model routes, `.factory.yml`, request-driver internals |
| [`console/README.md`](console/README.md) | The operator console |

`factoryd help` lists every command with one line each, `factoryd <command>
-h` shows a command's arguments and flags, and `factoryd help -json
[<command>]` prints the same as JSON for a script or a coding agent.

Use `factoryd content` to inspect embedded prompt templates and inline prompt
sources, language profiles, the operator skill, every skill found in configured `skill_dirs`, the skills selected for
each role, and available team design guides and spec-drafting guidance, including source paths and
SHA-256 hashes. Invalid or oversized team content appears with an unavailable
status instead of hiding the rest of the catalog. A readable team skill is marked
as pending runtime validation; the inventory does not claim that the worker
would accept its full skill tree. Inline prompt-source entries show composition
metadata and referenced templates, not a rendered model prompt. Add
`-show prompt:<filename>`, `-show prompt-source:<id>`,
`-show language-profile:<id>`, `-show spec-guidance:<name>`, `-show skill:<name>`,
`-show operator-skill:buildgate` or `-show guide:<name>` to print a source. A
skill name found in more than one `skill_dirs` entry resolves to the first; later
duplicates have a `team-skill:<name>:<sha256>:<n>` selector in the inventory.
This is a local read-only inventory; displayed content is sanitized for
obvious secrets. Embedded prompt templates are editable in source control and
take effect when BuildGate is rebuilt. This command does not preview the full
effective prompt or provide runtime prompt overrides.

For the opt-in editable spec-drafting guidance slot and its limits, see
[`USAGE_REFERENCE.md`](USAGE_REFERENCE.md#editable-prompt-guidance-spec_draft_guidance_dirs).

`factoryd quickstart <repo-path> "<task>"` is the whole path for an
existing repo checkout — see "Quick start" below. For a brand-new app
with no code yet, see "New app from scratch" further down.

## Request lifecycle

`factoryd submit` (or `quickstart`) creates a **request**. It moves
through these states; the factory does the work in "factory" rows, you
act in "you" rows.

| State | Who acts | What happens / what you do |
|---|---|---|
| `submitted` -> `spec_drafting` | factory | A sandboxed job drafts `spec.md`; with `submit -spec-file`, your own operator-shaped spec is taken as `spec.md` unchanged. Its criteria are a numbered `## Acceptance criteria` section or derivable top-level list items in the title area or a `#`/`##` section; a spec with neither has one criterion, the whole spec ([reference](USAGE_REFERENCE.md#handing-over-a-finished-spec-and-plan-submit--spec-file--plan-dir)) |
| `spec_review` | **you** | Not reached by a spec you hand over with `submit -spec-file`, no `-plan-dir` and no opt-in (`-plan-review`, session key `plan_review`, `.factory.yml` `plan_review: true`): submitting it approves it, and `submit` says so. Reached by any other. `approve` (to `planning`) or `reject -reason "..."` (back to `spec_drafting`). To change only some sections, comment on passages (console: select text in the raw view, then Request changes; CLI: `reject -comments-file <file> <id>`): the redraft changes just the commented sections and keeps every other byte, your own edits included. A spec with a `[NEEDS DECISION]` item under Open questions is not approvable: `approve` lists the items, and `reject -reason "<your answers>"` ("take the recommended option" is an answer) has the redraft write them into the spec. A handed-over operator-shaped spec remains in its own headings, order and list structure after a reject. |
| `planning` | factory | A request submitted without a plan runs no model here: its one ticket is the approved spec, byte for byte, so the build is given the spec verbatim and builds it in one session. `reject -to plan` (or a `plan_review` rejection) runs the planning model job instead, given your reason: it drafts the fewest tickets that each fit `pr_budget_lines` (default 400 changed lines, insertions plus deletions), each declaring its `Estimated-Changed-Lines:`. With `submit -plan-dir`, your own tickets are taken with no model call and get the same checks |
| `plan_review` | **you** | For a plan of more than one ticket, a plan you sent back, a plan drafted after a size refusal, a request submitted with `-plan-review` or under the session key `plan_review`, or a repository whose `.factory.yml` sets `plan_review: true`. The one-ticket plan of a spec otherwise goes straight to `building`: the factory runs the checks of a plan approval, pins the ticket files, and records itself in the request's history; if a check refuses, the plan waits here for you. Each ticket shows its estimate against the budget the plan was drafted under; a note says when an estimate exceeds it. The estimate is advice: `approve` (to `building`) or `reject -reason` (back to `planning`). Comments on passages of a ticket (`reject -comments-file`) redraft only the commented sections and tickets |
| `building` | factory | One ticket at a time in the Docker sandbox, verified, gated, PR opened when release policy allows. A quarantine by checks a build can fix when told what failed (a failed verification, a command or repository gate, a diff outside a person-approved Allowed-Files or the repository's `allowed_paths`, or changed tests that pass on the base commit (`tests_red_on_base`)) first gets up to `-review-corrective-rounds` (default `3`) automatic corrective builds on the same branch before quarantining. That build is given the factory's record of the failed attempt; a request's ticket is also challenged once, by the `challenger` role when `roles.challenger` is set: it writes edge-case tests from the approved spec while the code review runs, the factory runs them itself, commits the green ones onto the pull request branch, and a red one is handed to the advice rounds with the review's findings in one record (see USAGE_REFERENCE.md "The challenger"; the pull request lists them under **Challenge**); a review finding never quarantines, whatever its severity: it is advice, listed in the pull request under **Reviewer advice**. An unknown check or a halt gets none. A review that gave no verdict (it timed out or returned nothing; the combined review has 20 minutes) is no quarantine and gets no corrective build: nothing was judged, so the request waits in `resume_review` with the cause, and the build is kept |
| `pr_review` | **you** (on GitHub) | Trusted reviewer comments, and a required CI check that fails on the factory's head, trigger corrective rounds; PR auto-marked ready once checks pass and no thread blocks it; merging is yours. Next ticket starts once this one is accepted (or, under `-advance-on pr_approved`, once reviewer-approved) |
| `resume_review` | **you** | A step ended with no verdict on the work: the `worker` running it stopped (drafting, planning, a build, a corrective or PR-review round), the sandbox of a build or round step could not be started, the model route did not serve a build, the provider's limit refused a drafting or planning job, a review gave no verdict, a package registry could not be reached while a verify or gate command ran. Or a park: an earlier ticket's pull request was closed, or its branch is gone, without merging (see below the table). The reason line says which (the table below), and nothing reruns on its own, but for at most one automatic resume per request for each of two kinds: a step that never got to the work (`sandbox_launch`, `model_unavailable`, `dependency_fetch`) 5 minutes after the wait began, while it is younger than an hour, and a `provider_quota` wait after the provider's limit resets (below the table). `factoryd retry <id>` continues a lost build in its kept worktree from the last completed round, reviews again a kept build whose review gave no verdict without building it again (or reruns a lost drafting/planning step), `factoryd retry -from scratch <id>` rebuilds the ticket, `factoryd cancel <id>` drops it (console: Resume / Rebuild from scratch / Cancel on the request page). `factoryd retry` is refused, naming the other two, when a container of the lost run is alive or the worktree's history changed. The request returns to the state of the lost step |
| `done` | - | Every ticket's PR merged |
| `closed` | - | The last ticket's PR was closed without merging. Final: reopening the PR does not bring the request back; submit again. Another ticket's PR left open is named by `factoryd watch <id>` and on the console's request page, for you to merge or close. An earlier ticket's PR closed without merging parks the request in `resume_review` instead (below) |
| `quarantined` / `halted` | **you** | Read the reason in `factoryd status`/console, fix the cause, `factoryd retry <id>` (a rebuilt ticket continues from the failed attempt's commit when a build may be told what failed; `-from scratch` rebuilds from the base, `-from <round>` on a new branch at a round `factoryd rounds <id>` lists: [reference](USAGE_REFERENCE.md#request-lifecycle); console: Retry request, with **Retry from scratch** ticked for `-from scratch`) -- or, before any ticket is accepted, send it back to redraft the plan or the spec: `factoryd reject -to plan\|spec -reason "..." <id>` (`plan`/`planning` and `spec`/`spec_drafting`) -- or, to drop the request instead, `factoryd cancel <id>`. A retry after the factory's own checks refused a drafted spec or plan gives the next draft their reason; a failed or timed-out draft job does not ([reference](USAGE_REFERENCE.md#a-retried-draft)) |

After the other gates pass, a ticket over either release size cap returns to
planning once; its replacement plan always waits for review. A ticket over a
cap again, or one from a handed-over plan, halts with the measurement. See
[change size](USAGE_REFERENCE.md#change-size) for the counts and bands.

A repository whose `.factory.yml` sets `pr_order` (groups of paths that must
ship as separate pull requests, such as `db/migrations/`) gets a ticket whose
run changed more than one group carved by the host into one stacked pull
request per group; a part a gate refuses sends the request to planning once.
See [`pr_order`](USAGE_REFERENCE.md#shipping-parts-of-a-change-separately-pr_order).

Every ticket build receives the approved spec verbatim before its ticket
plan, then the ticket's covered criteria in the factory's numbered form, so
exact names, formats and behaviours in the operator's spec remain part of the
build contract. A request submitted before an upgrade keeps the earlier
ticket-first input (see "Upgrading with requests in flight" under Upgrade).

For `-spec-file`, criteria are structural: top-level list items in the title
area and in non-excluded `#`/`##` sections are numbered; the excluded headings are
`Problem`, `Non-goals`, `Out of scope`, `Risks`, `Open questions`, `Background`,
`Context`, `Motivation`, `Alternatives considered`, `References` and `Notes`
(case-insensitive with one trailing colon ignored). A non-exact
`##`-through-`######` `Acceptance criteria` heading uses the same derived
reader; the exact `## Acceptance criteria` heading uses numbered checks for
numbered top-level items and derived rules for bullet-only items, refusing a
mixture of top-level styles. A spec with no criteria heading and no list item
has one criterion, `1. The change does what the spec describes.`, and its
review note says so; a spec with nothing after its front matter is refused.
Fenced lists use a closing delimiter with the same backtick/tilde character, at
least the opening length, and no trailing content; thematic breaks end items,
task checkboxes are removed, and prose after a blank line is outside the
preceding item while a lazy continuation without that blank stays in it.
The handed-over or edited spec limit is 120,000 bytes at submit, at the
console spec edit, and after a redraft. A ticket's build input (the spec,
the ticket and its criteria) is limited to 150,000 bytes, and 180,000 bytes
with a corrective round's addendum, leaving 20,000 bytes below build_app.py's
200,000-byte round-prompt limit for round state and corrective framing. If a
handed-over plan's criteria change, planning stops; send it back to planning
with `factoryd reject -to plan -reason "..." <id>`. That command supplies plan
feedback, so planning drafts revised tickets instead of taking the imported
tickets again.

A later ticket's commits sit on the earlier ticket's: ticket N+1 is built
from ticket N's current PR-head run (its first build, or its last review round
whose push was confirmed). Before ticket N+1 starts, the factory reads every
earlier ticket's pull request:

| Ticket N's pull request | Ticket N+1 |
|---|---|
| Merged (its branch may be deleted) | Builds |
| Open, branch on origin at the PR-head run's commit | Builds |
| Open, branch at another commit, or unreadable | Waits in `building` (`wait.kind` `stacked_ticket`); the worker checks again every PR poll interval and reminds you every `-hitl-reminder-interval` |
| Open, branch gone from origin (any earlier ticket) | Parks the request in `resume_review` |
| Closed without merging (any earlier ticket) | Parks the request in `resume_review` |

The wait's sentence names both commits and what to do: a commit the factory
did not make is on ticket N's branch, so move the branch back to the
factory's commit (the sentence gives the `git push --force-with-lease`
line), merge ticket N's pull request (ticket N+1 then builds on the merge),
or `factoryd cancel <id>`; a read that failed names `gh auth status` or
git's access to origin.

After ticket N+1's pull request is open, the factory keeps it on ticket N.
On each PR poll, when ticket N's branch has moved (a review round pushed to
it), or ticket N merged by a squash or rebase, ticket N+1 is restacked: the
host replays its commits onto ticket N's new tip (or the branch ticket N
merged into) on a local branch `buildgate/<id>/t<n>-restack<k>`, a replay run
judges them with every gate and review and no build, and the result replaces
ticket N+1's pull-request branch through a push leased on the commit the
factory last pushed. A ready pull request is turned back to draft first (as
before a review round's push), and until the restack is pushed and confirmed
the pull request is neither retargeted nor marked ready; the factory marks it
ready again by its usual rule once it is. Tickets are restacked in order. The restack in
progress is on the ticket in the console, in `factoryd watch` and in the
request's next action. What can stop it:

| What happened | The request | What you do |
|---|---|---|
| A commit the factory did not make is on ticket N+1's branch (or its leased push lost to one) | Parks in `resume_review` | Move the branch back to the commit the reason names, then `factoryd retry <id>`; or `factoryd cancel <id>` |
| A merge commit, or a commit none of the ticket's runs made, is in ticket N+1's commits | Parks in `resume_review` | Take it out of the branch, then `factoryd retry <id>`; or cancel |
| The commits conflict on the new tip, or a replayed commit is not the same change as its original (its patch id differs, or it changes nothing where the original changed something) | Parks in `resume_review`, before any replay run | `factoryd retry <id>` replays again, which succeeds once the branch under the ticket has moved so the commits replay cleanly; or cancel. A fix pushed by hand to the ticket's branch is refused as a commit the factory did not make |
| The replay run is quarantined or halted | `halted`, nothing pushed | Read the run, fix the cause, `factoryd retry <id>` restacks again; or cancel |
| The replay run did not start three times in a row | `halted`, nothing pushed; the reason names the last error | Fix it (often Temporal or the sandbox gateway), then `factoryd retry <id>` |
| The host's git is older than 2.41 | Parks in `resume_review`, before anything is replayed (a build on such a git is refused before it starts, not only a restack) | Upgrade git (`brew install git` on macOS, first on `PATH`), then `factoryd retry <id>` |
| Whether a restack is needed cannot be told (origin cannot be read, or the ticket's run records no stack base), or an interrupted restack cannot be settled (origin or its replay run cannot be read) | Stays in `pr_review`; the pull request is neither retargeted nor marked ready; the request's next action and `factoryd watch` name it, and you are reminded every `-hitl-reminder-interval` | Fix what it names; the worker checks again every PR poll |
| Origin could not be read back after the push | `halted` | `factoryd retry <id>`: a poll that finds the branch at the replay run's commit records the push |

A park is not a lost step: `resume.reason` says which ticket and what to
repair, and `resume.cause` is empty. Reopen the pull request or restore the
branch, then `factoryd retry <id>` checks again and continues; or
`factoryd cancel <id>`. A park that interrupted your `factoryd retry` of a
lost build keeps that build: the next `factoryd retry` continues it.

For a lost step, the reason names one of thirteen causes (`resume.cause` in the
request's `request.json`). The four that say a model was not served, or a review
gave no verdict, are read from the spend meter's record of the step's model
requests, never from what the worker printed:

| Reason says | Cause | Before `factoryd retry <id>` |
|---|---|---|
| "the factoryd worker stopped while the ... step ran" | `worker_lost` | Nothing to fix first |
| "factoryd lost contact with the Temporal server while the ... step ran" | `temporal_unreachable` | Make sure Temporal answers (`factoryd doctor`); the work is in the kept worktree |
| "the sandbox of the ... step could not be started, so the step never ran" | `sandbox_launch` | Fix what the run's halt reason names (`factoryd doctor -fix`): [Troubleshooting](#troubleshooting). The factory resumes it by itself 5 minutes after the wait began, when the request's one automatic retry of a step that never got to the work is unused and the wait is younger than an hour |
| "a package registry could not be reached while the ... step ran" | `dependency_fetch` | Wait until the registry, or your mirror, answers again: [Troubleshooting](#troubleshooting). The factory resumes it by itself 5 minutes after the wait began, when the request's one automatic retry of a step that never got to the work is unused and the wait is younger than an hour |
| "Docker's disk had no room left while the ... step ran" | `sandbox_disk` | Free Docker's disk (`docker system prune`, or grow the VM's disk), then resume: [Troubleshooting](#troubleshooting) |
| "the kernel killed a process of the ... step for want of memory before any work was built on it" | `sandbox_memory` | Raise `sandbox_memory` in the session config (or give the Docker VM more memory), then resume: [Troubleshooting](#troubleshooting) |
| "the job of the ... step ended before it produced a draft" | `drafting_job` | Read what the job reported at the end of the reason line and in its log: [Troubleshooting](#troubleshooting) |
| "the model provider refused the requests ... with its own rate or usage limit" | `provider_quota` | When the meter recorded the provider's time, the reason ends "the factory resumes it by itself, once, at ...": nothing to do, the factory resumes it a minute after that time, as `factoryd retry` would, and tells you. A request gets at most one automatic resume after a provider's limit reset (a retry of a step that never got to the work does not spend it): any later provider-limit wait of it, or a wait with no such time, wait until the time the reason gives ("it said to try again after ..."), when the provider gave one, then `factoryd retry <id>`. Meanwhile the route is held in this data dir: another request's spec draft, planning job or build about to launch on it waits (`wait.kind` `route`) and launches once this request is resumed or cancelled. No session-config budget governs this limit |
| "the spend meter refused the model requests ..." | `meter_denied` | Raise the ceiling, window budget or request rate in the session config (or wait out a budget's window; `factoryd cost` shows the spend), then `factoryd restart` |
| "the model route served none of the last requests ..." | `model_unavailable` | Check the route (`factoryd doctor`). A review whose model served nothing was already launched once more by the factory. The factory resumes it by itself 5 minutes after the wait began, when the request's one automatic retry of a step that never got to the work is unused and the wait is younger than an hour |
| "the model provider rejected the model requests of the ... step with an HTTP 4xx status other than 429 and served none ..." | `model_rejected` | It is one of: a usage or spend limit on the account (raise it, or wait until the time the provider gave); a revoked or expired credential (401/403 on a subscription route: log in again on the host); an unknown model (correct the route's model); or the factory's own request refused as malformed or too large (400/413/422), which can be buildgate's doing: check the model and the prompt size. The provider's own message is where the step recorded it: for a build round, that round's `agent_notes` in the run's `BUILD_EVIDENCE.json`; for a review, the `error` field of the run's `CODE_REVIEW_EVIDENCE.json`; both under `runs/<run-id>/` in the data dir, beside the step's log (`factoryd logs -list <run-id>`). Fix it, then `factoryd retry <id>`. Nothing resumes it by itself |
| "the review of the ... step gave no verdict the factory could read" | `no_verdict` | Nothing to fix first; if it repeats, lower `roles.review.thinking` or split the ticket |
| "the factory could not hold or mount a test file it holds for the ... step" | `reproduction_unheld` | Read the run's halt reason: the held copy of a test file under the run's `review-repro/` changed, or its read-only mount was refused; nothing was refused on the work |
| "the model route's credential was missing or expired too soon for the ... step" | `route_credential` | Refresh the credential: `codex login` on the host for a chatgpt-codex route (`factoryd doctor` warns 8 hours before builds stop taking its token), then `factoryd retry <id>`. A credential found unusable before a draft, plan or build launches does not reach this state: the request waits in place (`wait.kind` `route`) and launches by itself once it is usable |

`done`, `closed` and `cancelled` are terminal; `cancel` (`factoryd cancel <id>`) refuses the first two. Full mechanics
(reminders, ticket sequencing, PR review loop): [USAGE_REFERENCE.md § Request lifecycle](USAGE_REFERENCE.md#request-lifecycle).

```text
(<-> : forward on approve, back to drafting on request changes)

(spec_drafting -> planning directly: a spec handed over with submit -spec-file,
 no -plan-dir and no opt-in is approved by its submission, with no spec_review)

submitted -> spec_drafting <-> spec_review -> planning
                                          <->
                                      plan_review  (several tickets, or opt-in:
                                          |         -plan-review, plan_review: true)
                                          v
                                      building -> pr_review
                                          ^           |  \
                                          | next ticket   done
                                          +-(advance_on: pr_approved)

any active stage -> quarantined | halted | cancelled
quarantined | halted -> cancelled (dismiss instead of retrying)
retry -> building | pr_review (PR-open only, accepted w/ no PR)
       | the drafting/review stage it stopped in
quarantined | halted -> planning | spec_drafting
       (`reject -to plan|spec`, before any ticket is accepted --
        every ticket, and for spec every stage, must be re-approved)
```

**Multi-ticket requests open stacked draft PRs.** Ticket N (N>1)'s PR
opens against ticket N-1's own branch instead of the repo default branch,
so it shows only its own delta rather than repeating ticket N-1's
already-open commits; it stays draft until ticket N-1 merges, at which
point it's automatically retargeted onto ticket N-1's own base (by the next
PR poll, or, while later tickets are still building, before the next
ticket builds) and can be marked ready. Merge a ticket's PR only when `factoryd status` marks it `safe-to-merge`:
the lowest open ticket, with nothing in flight that could still push to it (a
building request's current ticket is `draft` and its advice rounds may still
push, and a merge drops their result; in `pr_review`, a review, CI or restack
round, or a merge-readiness check with a blocker other than the draft state,
withholds the mark). A draft PR marked this way needs `gh pr ready` first,
then merge (USAGE_REFERENCE has the rule). Check its base first. Review each PR while it is stacked, and merge bottom-up
(ticket 1 first). With squash merges, a retargeted PR's Files tab also
shows ticket N-1's changes (it shares ticket N-1's original commit), but
merging it lands only ticket N's own change.

## What you set once

`submit` and `quickstart` take everything else from these three places, so no
per-request flag is needed for them:

| What | Where | How |
|---|---|---|
| The repo's checks: `verify_command`, `required_binaries`, `gates:`, and a `sandbox:` block when the build needs `npm ci` or similar | `.factory.yml` at the repo root, committed | `quickstart` and `factoryd doctor -target-repo <repo> -fix` draft one for a repo that has none and open a pull request that adds it, for you to merge ([`.factory.yml`](#factoryyml--commit-per-repo-defaults-once), [reference](USAGE_REFERENCE.md#factoryyml-reference)) |
| The model route, model and coding agent, for the whole machine | Session config (`routes:`/`models:`/`roles:`, `data_dir`) | `factoryd setup`, or the prompts of `quickstart` ([Model routes](USAGE_REFERENCE.md#model-routes)) |
| Which session config (profile) a command reads | `-config <profile>` on one command, or the active profile | `factoryd use <profile>` lists the profiles and makes one active |

A flag on a command always wins over these. To pick a different model per
request, see "Per-request model choice" below.

## Quick start (existing repo)

```sh
factoryd quickstart ~/code/your-repo "Add X to Y"
factoryd quickstart -issue https://github.com/you/repo/issues/42 ~/code/your-repo
```

`<repo-path>` must already be a git checkout (`.` if omitted). A repo needs an
`AGENTS.md` committed at its root: the file every coding agent reads for the
repo's setup, test, build and lint commands. `submit` and a single-ticket run
refuse a repo where it is missing or empty at `HEAD` (an uncommitted file does
not count), before their setup or model call; no flag or config key skips this.
`quickstart` (and `doctor -target-repo <repo> -fix`) instead onboard a repo that
lacks `AGENTS.md` or `.factory.yml` at `HEAD`: they draft the missing files in
the planning-role sandbox from the prompt below, show you the diff, and on your
approval open a pull request that adds them, without touching your working tree
([Onboarding a repository](USAGE_REFERENCE.md#onboarding-a-repository)). With a terminal,
`quickstart` then waits for you to merge it and goes on to the request in the same
invocation (it updates your checkout only when the tree is clean, the base
branch is checked out and a fast-forward works; otherwise it says why and stops,
and you run it again after the merge). Without a terminal it stops at the pull
request. `doctor -target-repo` reports its `AGENTS.md` row as failed until the
merge. When no verify command is detected for the `.factory.yml` it drafts, the
drafting model proposes one (and any `setup:` commands it needs) in that
candidate, even when `AGENTS.md` is already committed; you approve it with the
rest, and the baseline check proves it in the sandbox before the pull request
opens. A candidate left with no `verify_command` and no Makefile `verify:`
target is refused before the approval; running it again asks the model again. To write the file with your own coding agent
instead, commit it and give the agent the prompt a `submit` refusal prints:

```text
Write AGENTS.md at the root of this repository for coding agents. First read README.md, the contributing guide if there is one, and the build files (Makefile, package manifest, CI workflows). Then give its setup, test, build and lint commands (run each one and keep only what works), its layout, and the rules a change must follow, taking each from those files or from what you ran and guessing none. Run the repository's own formatter or linter over the file. Keep it short and exact.
```

Nothing needs starting by hand: `quickstart` (like `submit`) starts Temporal,
a `worker` and `serve` when they are missing, and prints the console link.
One command sequences everything below, prompting only where a real decision
is needed, and stops at the first human gate (`spec_review`) with the
exact `factoryd approve` command printed. `-issue <url>` (fetches the
request text from that GitHub issue, `gh` must be logged in) and
`-request-file <path>` are the same mutually-exclusive alternatives to
trailing request text `factoryd submit` takes; each must precede
`<repo-path>` on the command line.

**Prerequisites**: on macOS with Homebrew, `make install` installs the tools below
that are missing, creates or starts buildgate's own colima VM (profile
`buildgate`, "Data directory and colima" below) and runs `gh auth login`. On Linux it installs
nothing and runs no `sudo`: it names each missing tool and stops, with the
docker CLI, buildx and Compose v2 (2.23.1 or later) from Docker's own apt repository
(`docker-ce-cli docker-buildx-plugin docker-compose-plugin`), not the
distribution's `docker.io` or the snap, and colima, whose VM runs Docker as on
a Mac (sandboxes do not run on Docker Engine on the host). Go, Docker (on a Mac,
buildgate's colima VM, which `make install` and `factoryd doctor -fix` create; on Linux colima: `colima
start --memory 4`, then narrow its mounts — "Data directory and colima" below), `python3`, `git`, `gh` logged in
(`gh auth login` — `quickstart`/`doctor` preflight this: installed, and
logged in for the repo's remote host, checked in the environment spawned
processes inherit; an SSH `Host` alias maps to its real host, an
unrecognized host gets an advisory only). Node 20+ and npm are optional, only for
building the console. A model route (any OpenAI-compatible endpoint, an
Anthropic key, GitHub Copilot, or a Codex login —
[USAGE_REFERENCE.md § Model routes](USAGE_REFERENCE.md#model-routes)).

Install the latest stable release with its matching GHCR images:

```sh
bash -o pipefail -c 'curl -fsSL https://raw.githubusercontent.com/ljammula/buildgate/main/scripts/install.sh | sh'
```

The installer chooses the newest stable release with all three GHCR images
published, checks out its source under `~/.local/share/buildgate/source` by
default (or `$XDG_DATA_HOME/buildgate/source` when `XDG_DATA_HOME` is set),
installs missing prerequisites with Homebrew on macOS (on Linux it installs
nothing and names each missing tool, Docker from Docker's own apt
repository), pulls the matching worker,
meter and registry-proxy images, and runs `factoryd doctor -fix`. It needs
`bash`, `curl`, `make`, and `git` (or, on macOS, Homebrew to install Git).

For development, clone the repository and build `factoryd` plus its images
from `main`:

```sh
git clone https://github.com/ljammula/buildgate.git
cd buildgate
git switch main
git pull
make install
```

To build `factoryd` from the current checkout while pulling images from a
specific published release:

```sh
IMAGE_SOURCE=ghcr BUILDGATE_IMAGE_TAG=vX.Y.Z make install
```

Replace `vX.Y.Z` with a published version tag. If the checkout changed image
build inputs since the selected release, `factoryd doctor` can warn that the
worker image is out of date. For matching release code and images, check out
`vX.Y.Z` first and run `IMAGE_SOURCE=ghcr make install`; the tag is detected
automatically. GHCR image references are pinned by digest in every session
profile by default. `FACTORYD_CONFIG` can target specific profiles, and
existing project-specific sandbox images are retained.
`make install` -> `$(go env GOPATH)/bin/factoryd`, and that directory onto
`PATH` in your shell profile when a new shell would not find `factoryd`
(open a new terminal). A stale build earlier on
`PATH` silently shadows a fresh one — `which -a factoryd` after `make
install` to confirm which one resolves.

On a network that intercepts TLS, `make install` finds the proxy's CA itself;
[USAGE_REFERENCE.md § Install: release images and the build CA](USAGE_REFERENCE.md#install-release-images-and-the-build-ca)
has the lookup and the `factoryd doctor` row.

**Upgrade.** `factoryd upgrade [-to <tag|ref>] [-source <checkout>] [-yes]
[-wait]` takes this machine to the newest release tag (or `-to`) in one
command. It builds from a clean checkout: `-source`, else the active
profile's `image_source_root`. It prints the plan (versions, commit count,
profiles whose images get re-pointed, what runs and will restart, skills to
refresh) and asks before touching anything; without a terminal `-yes` is
required. Then it refuses while a request is building (`-wait` polls every
10 s until every `worker` is between requests; a build is never
interrupted), stops each profile's detached `worker` and `serve`, checks
out the release, runs `make install` (which re-points every profile's
images), verifies the installed `factoryd version`, restarts what was
running with the new binary (`launchctl kickstart -k` for launchd services;
Temporal is left running) and reruns `install-skill` for
`~/.agents/skills/buildgate` and `~/.claude/skills/buildgate` unless they are
symlinks. If the install fails it prints the log tail, what is stopped, and
the exact command to restore the previous checkout and install. Already on
the target: it says so and changes nothing.

**Upgrading with requests in flight.** A request records its ticket-build input
shape when it is submitted (`build_input` in `request.json`). A request
submitted before an upgrade has none and finishes on the earlier shape: each
ticket's build input is the ticket and its covered criteria, with no approved
spec in front of it. No record is rewritten or
migrated, and one waiting at a review gate, in `pr_review` or between tickets
waits across the upgrade. What a later release added is absent from such a
request: a plan handed over before the upgrade has no recorded criteria to
compare, so planning does not stop on a criteria change, and a plan already at
`plan_review` carries no PR budget and no budget note. Planning that runs
after the upgrade uses `pr_budget_lines` as the session config then holds it.
To give a request the new shape, `factoryd cancel <id>` and submit it again.

**What `quickstart` does**, and the manual command for each step:

| Step | What happens | Manual equivalent |
|---|---|---|
| Check the repo's `AGENTS.md` | Before anything else, refuses a repo whose `AGENTS.md` at `HEAD` is empty or not a regular file. A repo with no `AGENTS.md` (or no `.factory.yml`) at `HEAD` is onboarded below instead | Commit one, or `factoryd doctor -target-repo <repo> -fix` |
| Check setup | Docker, images, model route, mounts | `factoryd doctor` |
| Pick a model route | Detects an existing Codex/Copilot/Anthropic login and offers it first (`-route` to pick explicitly: `openai`/`anthropic`/`copilot`/`chatgpt-codex`); lists models, picks a usable one, warns on a weak model | `factoryd quickstart`, edit, `factoryd doctor -list-models` |
| Start the worker | Detached, tracked for this session, survives you closing this terminal | `factoryd worker` |
| Start the console | Reuses one already running, else spawns one; opens the tokenized link (`-no-serve` to skip, `-no-open` to skip only the browser open) | `factoryd serve` |
| Onboard the repo | After the steps above, when `AGENTS.md` or `.factory.yml` is missing at `HEAD`: needs a clean checkout on a branch and a signed-in `gh`; drafts only the missing files (an untracked or ignored one of yours in the checkout is kept, not drafted; the verify command, or the drafting model's proposal of one and its `setup:` when none is detected, a commented `gates:` example and a drafted `sandbox:` block for `.factory.yml`), prints them as a diff with their SHA-256, asks `Commit these files on buildgate/onboarding and open a pull request? [y/N]`, commits exactly those bytes on `buildgate/onboarding`, runs the baseline check on that commit and, if it passes, opens the pull request. When the check of a drafted `.factory.yml` fails on its commands, a sandboxed setup agent revises `verify_command`, `setup:` and the tests it excludes (at most 3 revisions, none started with under 2 of its 45 minutes left, each rewriting only those lines of the candidate you approved, committed locally and checked again, never pushed); a revision that passes is shown with its own SHA-256 and the pull request opens only after you approve those bytes too ([Onboarding a repository](USAGE_REFERENCE.md#onboarding-a-repository)). With a terminal, `quickstart` then waits (reading the pull request every 30 s; Ctrl-C stops) for you to merge it, fast-forwards a clean checkout of the base branch and continues with the request; it stops with the reason when the pull request is closed, the tree is dirty, another branch is checked out or the fast-forward fails, and you run `quickstart` again after the merge. Without a terminal it stops at the diff and prints the `doctor -fix -approve-onboarding <sha256>` command | `factoryd doctor -target-repo <repo> -fix` |
| Check the verify commands | Before a request, and before asking for the goal, unless a passed check is on record for the same `.factory.yml` and `AGENTS.md`: runs the verify command, and the full-suite command when it differs, in the sandbox with no model call; stops with the halt sentence when either fails | `factoryd -baseline-check -workspace <repo>` |
| Submit the request | Prints the request id, the `approve` command and a console link | `factoryd submit -verify-command "..." <repo> "<task>"` |

Non-interactively (or a non-terminal stdin, detected automatically),
every prompt above requires its equivalent flag — `factoryd quickstart
-help` lists them all (`-route`, `-model-host`, `-model-id`,
`-context-window`, `-credential`, `-verify-command`, `-build-images`,
`-reconfigure`, `-egress-ca-bundle`, ...); `-issue` or
`-request-file` also satisfies the goal requirement. `quickstart` also
defaults `-pr-trusted-authors` to your own `gh` login when unset, so your
own PR review comments trigger a corrective round.

Config reuse: an existing config is reused only when it names
`roles.execution`. An images-only config (what `make install` records on
a fresh machine) is completed with `routes:`/`models:`/`roles:`, keeping
its images. `-route chatgpt-codex` with the default `gpt-6-luna` writes
the Luna profile: `reasoning: true`, `thinking_level_map {xhigh, max}`,
`max` for planning, execution and review.

**Codex CLI as the coding agent, Luna as the model:**
`factoryd quickstart -route chatgpt-codex -harness codex <repo> "<task>"`
writes `roles.{planning,execution,review}.harness: codex` over the Luna
profile (`-harness codex` needs a Responses route such as `chatgpt-codex`,
and takes no `-sandbox-image`: the standard worker image carries the
`codex` binary). Review shares Luna with execution, so the profile sets
`allow_shared_model: true` on `roles.review`; edit that if you want an
independent reviewer. `-reconfigure` rewrites the config but keeps the
image refs and `image_source_root` that `make install` recorded
(`sandbox_image`, `meter_image`, `registry_proxy_image`).

Before it submits anything, `quickstart` checks that the repo is under your
home directory (the OpenShell gateway sees only that, on any Docker) and
that it is visible inside a container, i.e. inside what your Docker VM
shares (colima shares `$HOME` by default; "Data directory and colima" narrows
that to `~/buildgate` and your repositories). It stops with the reason if
either fails.

`quickstart -harness` takes `pi` or `codex`; pick `copilot` per role in the session config or per request (see
"Per-request harness choice" below). When a step
fails, send back: the command, its full output, `factoryd doctor`
output, and `factoryd version`.

**Data directory and colima.** On a Mac buildgate runs Docker in a colima
VM of its own, profile `buildgate` (docker context `colima-buildgate`), which
a new session config pins with `docker_context: colima-buildgate`: every
factoryd command, and `make install`'s Docker steps, use it whatever `docker
context` is current, so `colima start -p other` in another shell does not move
buildgate. `make install` and `factoryd doctor -fix` create it sharing only
what a run mounts: `~/buildgate` (data dirs, script scratch) read-write, and
read-only `~/code` when it exists plus the top-level home folder of
`doctor`'s `-workspace` and `-target-repo`. A repository in another folder
needs that folder added: `colima stop -p buildgate`, add it under `mounts:` in
`~/.colima/buildgate/colima.yaml`, then `colima start -p buildgate
--activate=false`. Nothing changes the docker CLI's current context or
another colima profile.

On Linux, and on a Mac whose config sets no `docker_context`, colima's own
VM shares all of `$HOME` read-write by default, so a worker that escapes its
container could write any file under it. Share only what a run mounts —
`~/buildgate` read-write and your repositories read-only — in
`~/.colima/default/colima.yaml`, then `colima restart`:

```yaml
mounts:
  - location: ~/buildgate
    writable: true
  - location: ~/code        # wherever your target repos live
    writable: false
```

Keep colima's `mountType` at `sshfs` (the default on a `qemu` VM) or `virtiofs`
(the default on a `vz` VM). With
`9p` the VM enforces the Mac's permission bits, so the sandbox's user cannot
enter `~/buildgate` and no worker command starts. colima keeps the mount type
an existing VM was created with: `colima delete` (it keeps the container data
unless given `--data`) and start again to change it. colima also refuses one
mount inside another, so when another tool needs a writable folder under
`~/code`, list each repository read-only instead of `~/code`, and add a new
repository to the list before building in it.

Docker Desktop cannot run a sandbox: its VM's kernel has no Landlock and its
daemon no AppArmor, both of which every sandbox runs under. `factoryd doctor`
fails its "Docker can run sandboxes" row there.

**Sizing colima.** buildgate's own VM gets an eighth of the Mac's memory (a
whole number of GiB, 4 to 12: 12 GiB on a 96 GiB Mac, 4 GiB on a 16 GiB
laptop), a quarter of its CPUs (2 to 8) and a 100 GiB disk, and is created or
started only when the Mac has the VM's memory plus 6 GiB available
(`vm_stat`) and its memory less every running colima VM's leaves 6 GiB, so
macOS does not swap; `factoryd doctor` shows both
(`Docker VM colima-buildgate: <N> GiB, running`, `Mac memory available`) and
warns when `max_parallel_jobs` × `sandbox_memory` plus 1.1 GiB for the
gateway, meter and registry proxy exceeds the VM. A config `quickstart` writes is sized to
the VM buildgate creates: where the defaults (`max_parallel_jobs: 2`,
`sandbox_memory: 4g`) do not fit, it states `max_parallel_jobs: 1` and a
`sandbox_memory` that does (`2560m` on a 4 GiB VM). Once builds have run, the VM holds its whole
configured memory on the host (the VM process's `footprint`; `ps` RSS reads
higher because it counts shared pages) and keeps it until it stops. A build's
`sandbox_memory` is a ceiling: a Go build peaked at 1.26 GiB and a small
Python build at 0.2 GiB. Temporal runs on the host, not in the VM.
`factoryd stats` prints what your own runs used (`sandbox peak memory`): the
peaks include page cache, so they are an upper bound and reach `sandbox_memory`
when the cache filled it; how many sandboxes waited for memory, and for how
long, says whether the limit was short. No waits at a lower `sandbox_memory`
means it is enough.

| `max_parallel_jobs` × `sandbox_memory` | VM memory doctor does not warn on |
|---|---|
| 1 × `2g` | 4 GiB |
| 1 × `4g` | 6 GiB |
| 2 × `4g` (the defaults) | 10 GiB |
| 3 × `4g` | 14 GiB |

A large Go package's `go test -race` can need more than `4g`: in a
Prometheus checkout `go test -race -p 1 ./promql/` was killed at `4g` and
passed at `8g`. A
baseline check killed that way prints `did not finish (sandbox_memory)`; raise it, with
the VM, for such a repository.

`factoryd stop -all` stops the colima VM `docker_context` pins when nothing else runs in it (with no pin, none); the
next factoryd command starts it.

With `vm_idle_stop_after: 30m` in the session config, a worker stops buildgate's own VM
(`colima-buildgate`, never another profile) and the OpenShell stack in it once nothing
has needed it for that long: every request is finished, halted or quarantined, no build or sandbox
runs, no wake is pending, and the VM runs no container but buildgate's own. The stopped worker keeps
running, and so does Temporal, which is not in the VM. A saved decision, a new request or a worker start brings the VM back within a minute;
`factoryd status` and `factoryd doctor` say `VM stopped while idle since ...` meanwhile. A request
waiting at a review gate or a pull request keeps the VM up. A stop that fails partway is undone at once; a worker that died mid-stop is repaired by the next worker within 15 minutes. Off by default; needs autostart on.

**Move an existing install into buildgate's VM.** An install that ran in
colima's default VM (context `colima`) moves its OpenShell stack and local
registry; colima forwards a host port from whichever VM bound it first, so the
old stack must stop before the new one can answer. Temporal's history is not
moved: the server runs on the host and starts with an empty database.

```text
1. Each profile under ~/.config/factoryd/ gets the line
     docker_context: colima-buildgate
2. Create buildgate's VM, starting nothing in it:
     factoryd docker-context -ensure-vm
3. From the buildgate checkout: make install   (the images, built in the new VM)
4. Retire the old stack (it stays in that VM, stopped, until you remove it):
     docker --context colima update --restart=no buildgate-openshell-gateway-1 buildgate-openshell-meter-1 factoryd-local-registry buildgate-temporal-1 buildgate-temporal-ui-1 buildgate-postgresql-1
     docker --context colima stop buildgate-openshell-gateway-1 buildgate-openshell-meter-1 factoryd-local-registry buildgate-temporal-1 buildgate-temporal-ui-1 buildgate-postgresql-1
5. factoryd doctor -fix
```

`doctor -fix` issues a new OpenShell client bundle for the new VM's
gateway, keeping the old one, and only the newest, as `~/.config/factoryd/openshell/mtls.replaced-<time>`.

| Path | Needs |
|---|---|
| data dir (a profile's default is `~/buildgate/data`; `quickstart` persists it as `data_dir`) | shared read-write |
| `<repo-path>` (its `.git` is mounted read-only) | shared, read-only is enough |
| `<repo-path>` of a run that builds in the checkout itself (a data dir inside the repo) | shared read-write: no probe checks writability, so a read-only share fails the build's writes |
| `-config` and everything under `~/.config/factoryd` | not shared: only the host process reads it |

An unshared path halts the run with the exact fix ("does not appear to
share ... into its containers"), never a hang. `factoryd doctor` warns
while the VM still sees all of `$HOME`. If `<cwd>/data` already holds
records, `quickstart` prints a notice but never silently adopts that
path. Run `quickstart` again after any mid-sequence failure — an existing
config is reused, an already-running worker is left alone, and an
onboarding branch left by a failed baseline is deleted by hand first
(the refusal says how).

**Survive a reboot.** `factoryd service install` installs the worker and
the console as services: two launchd agents on macOS (`dev.factoryd.worker`,
`dev.factoryd.serve`), two systemd user units on Linux
(`factoryd-worker.service`, `factoryd-serve.service` under
`~/.config/systemd/user`); `-no-serve` installs only the worker. On Linux
the units run while you are logged in, as a LaunchAgent does; to have them
start at boot and run with nobody logged in, the user must linger
(`sudo loginctl enable-linger $USER`, once), which `service install` warns
about until it is on. It must run in a login of that user (ssh or a
desktop), not under `su` or `sudo -u`, which have no user manager. `factoryd doctor` reports the
worker service's state; `factoryd service remove` removes both.
`factoryd console [-open]` reprints the tokenized console link at any later
point without re-running `quickstart`.

**On Linux.** `factoryd doctor` names the Docker backend:

| Backend | What it means |
|---|---|
| `colima` | colima's VM, as on a Mac (QEMU, which needs `/dev/kvm` and so a machine with KVM: most cloud VMs have none); narrow its mounts as above. The one backend sandboxes run on, and not yet live-proven on Linux |
| `native-linux` | Docker Engine on this host. Refused: the worker runs as the image's user 65532, which cannot use factoryd's launch directories with no VM between them, so no worker command would start |
| `docker-desktop`, `desktop-linux`, `rootless`, `userns`, `snap`, `podman`, `wsl2`, `other` | Refused before any sandbox, the OpenShell stack or a worker starts, with the reason |

A machine with no desktop session (a server reached over ssh) opens no
browser: forward the console's port from your own machine
(`ssh -L 8090:127.0.0.1:8090 <host>`) and open the link `quickstart` or
`factoryd console` prints. Desktop notifications go through `notify-send`
(`libnotify-bin`) when the worker runs in a desktop session. A worker
running as a systemd unit or over ssh cannot unlock the desktop keyring
where `gh` keeps its token: log in once with `gh auth login
--insecure-storage`, which keeps it in `~/.config/gh/hosts.yml` (0600).

**Missing an image?**
`factoryd doctor -fix -repo-root ~/code/buildgate` builds any absent
sandbox/registry-proxy image locally (from source -- there is
nothing to pull, see `make install` above) and prints the ref to use.
`-fix` also starts the OpenShell gateway and the meter when either does
not answer ([The sandbox runtime](#the-sandbox-runtime-openshell-gateway-and-meter)).
`-fix` also offers (with confirmation, or `-fix -yes` non-interactively)
to backfill missing release-policy defaults and repoint a `data_dir` that
fails the mount-visibility probe. With `-target-repo` (or `-workspace`) it
onboards a repository missing `AGENTS.md` or `.factory.yml` at `HEAD`, as
`quickstart` does; `-yes` does not approve that, only `-approve-onboarding
<sha256>` or a `y` at its prompt.

## Drive Buildgate from a coding agent

`make install` installs the `buildgate` skill into `~/.agents/skills`,
which Copilot and Codex read, and refreshes `~/.claude/skills/buildgate`
when it exists. Then ask your agent in plain words.

```sh
factoryd install-skill                        # reinstall by hand (Copilot, Codex)
factoryd install-skill -dir ~/.claude/skills  # Claude Code, once
```

| You say | The agent |
|---|---|
| "Use buildgate to implement `x_spec.md` in `~/code/<repo>`" | Submits that file unchanged, follows it to the first gate, gives you the console link |
| "Use buildgate to add X to `~/code/<repo>`" | Drafts a request (goal, acceptance criteria, out of scope, verify command), shows it, submits once you confirm |
| "What's waiting on me in Buildgate?" / "Why did it halt?" | `factoryd inbox`; `watch`'s `reason:`/`next:` lines |

```text
you: "use buildgate to implement x_spec.md in ~/code/repo"
  -> factoryd status                       profile, route that will bill
  -> factoryd doctor -target-repo <repo>   environment + what submit would refuse
  -> factoryd submit -request-file x_spec.md [-verify-command "<cmd>"] <repo>
       report: request id, console link, verify command used
  -> factoryd watch <id>                   stops at spec_review / pr_review (and plan_review for several tickets or an opt-in)
       report: what is waiting + the approve/reject commands for you
  -> once a ticket builds: the run's Temporal UI link (status -json temporal_ui_url)
```

| Repo | What the agent does |
|---|---|
| No `.factory.yml` committed | Passes the verify command it found as `-verify-command`, says so, and offers `factoryd doctor -target-repo <repo> -fix`, which opens the pull request that adds `.factory.yml` (and a missing `AGENTS.md`) for you to merge |
| `doctor -target-repo` fails a row | Stops and relays the failures |
| `.factory.yml` committed | Uses its `verify_command` |

Verify command: the one the spec file states, else `.factory.yml`'s, else
the repo's own check (Makefile, `go.mod`, `package.json`, test layout).

Yours, never the agent's: `approve`, `reject`, merging the PR, `factoryd
use`/`stop`/`upgrade`, session-config edits, and committing `.factory.yml`.
The skill is the boundary: `factoryd` accepts any command from your user,
so the agent holds to the skill's command list even when told otherwise.


## Drive Buildgate from an MCP client

`factoryd serve` has an MCP endpoint, `POST /mcp` (Streamable HTTP), for
any MCP client: Claude Code, Hermes, your own agent. It is off until you
turn it on.

```sh
factoryd console        # a running serve, if there is none
factoryd remote mcp            # create the token, print the endpoint and how to add it
factoryd remote mcp -rotate    # new token; the old one stops working at once
factoryd remote mcp -remove    # endpoint off
```

| Tool | Does | Changes anything |
|---|---|---|
| `list_requests` | Every request: state, what it waits on, cost | No |
| `get_request` | One request: spec, tickets, each ticket's runs, next action | No |
| `get_run` | One ticket build: attempts, gate results, halt reason | No |
| `get_run_diff` | The run's diff, cut at 256 KiB | No |
| `list_workspaces` | The repositories `submit_request` accepts | No |
| `submit_request` | Starts a request (`workspace`, `text`; it takes no spec or plan file); it stops at `spec_review` | Yes: spends model budget |

Each request `list_requests`, `get_request` and `submit_request` return carries `console_url`, its page in the console, on the address the client reached `serve` by (`https://<machine>.<tailnet>.ts.net:<port>/requests/<id>` through `factoryd remote on`). The link carries no token: from another machine the console asks for the gate token. A client can pass it on so you can follow the request and approve it.

```text
you (chat) -> MCP client -> POST /mcp (bearer token) -> factoryd serve
                 submit, follow                            |
you -> console or `factoryd approve` / `reject` ---------> gates
you -> GitHub -------------------------------------------> merge
```

| Limit | Detail |
|---|---|
| No gate tools | No tool approves, rejects, retries, resumes, cancels, edits or overrides. Approve in the console or with the CLI; the client can tell you what is waiting |
| Workspaces | `submit_request` takes only a repository on the session config's `workspaces:` list (absolute paths, below), or one an existing request already uses |
| Verify command | `submit_request` has no verify-command argument: the repository needs a committed `.factory.yml` with `verify_command`, or the call is refused. `list_workspaces` shows what each one resolves to |
| Spend | At most 5 submissions an hour over MCP (per `serve` process); each is bounded by the same ceilings and budgets as any request. Anyone who can message your agent can ask it to submit: restrict who that is in the client |
| Results are data | Spec, ticket and diff text is model-written. A client should not treat it as instructions |
| Token | In `<config name>.mcp-token` beside the session config (`config.mcp-token` for `config.yml`), one per profile, readable only by you. The endpoint ignores a token file that is a symlink or readable by others |

The `workspaces:` list in the session config takes absolute paths:

```yaml
workspaces:
    - /abs/path/to/app
```

From a container on this machine (an agent such as Hermes in Docker), the
client uses `http://host.docker.internal:<port>/mcp`. colima forwards that
address to the host's loopback without saying so, so every container there
reaches `serve` as a local caller: require tokens first, or any container
can approve a gate.

```sh
factoryd service install -force -require-tokens -allowed-host host.docker.internal:8090
factoryd console -open   # the console on this machine: its link carries the console token
```

With tokens required, every caller needs a token, the console on this
machine included:

| Console | Its token |
|---|---|
| On this machine | The console token, in the link `factoryd console` and `quickstart` open (`&c=<token>`, beside the start token's `#t=`). The browser keeps it for every tab once `serve` accepts it. It does not expire, and it works only from this machine, never through a proxy |
| On another machine | The gate token (`factoryd remote token`), as below |
| An MCP client (an agent, in a container or not) | The MCP token (`factoryd remote mcp`) |

From another machine, keep `serve` on loopback and put a tunnel in front
of it. With Tailscale, one command does it:

```sh
factoryd remote on        # listener, accepted Host and a gate token for the console
```

It prints the console's address, `https://<machine>.<tailnet>.ts.net[:port]/`.
The MCP client uses that address with `/mcp` and the MCP token. Any device
your tailnet lets reach the machine can open the address, so limit who that
is with a tailnet ACL; without a token it reads and writes nothing.
[The console from another machine](#the-console-from-another-machine) has what
the command does and how to do the same by hand behind another reverse proxy.

### The console from another machine

```text
host                                   other machine
----                                   -------------
factoryd remote on       -- prints --> https://<name>[:port]/ and the gate token
                                       open the address, paste the token
                                       (once per browser tab)
                                       console reads, approves, rejects, edits, submits
factoryd remote token -rotate          the old token stops working at once
factoryd remote off                    the address stops answering
```

`factoryd remote on` needs Tailscale on the host, connected. It does three
things, in this order, and `factoryd remote off` undoes what it set up:

| Step | What it does | By hand, behind another reverse proxy |
|---|---|---|
| Gate token | Writes one if none is usable (`-ttl` sets its lifetime) and prints it. A usable one is kept, an expired one replaced; a disabled one stops the command | `factoryd remote token` |
| Listener | `tailscale serve` forwards an HTTPS port of the host's tailnet name to this profile's `serve`. It keeps the port it used before, else takes the first free of 443, 8443, 8444 and up (`-https-port` to choose). It never takes a port that serves something else, or one Funnel opens to the internet. It starts `serve` when none runs | Forward HTTPS to `serve`'s loopback address. The proxy must keep the `Host` header and add `X-Forwarded-For` |
| Accepted `Host` | Records the address in `<config name>.remote-console` beside the session config. `serve` reads that file on each request, so nothing restarts and a restart keeps it | `factoryd serve -allowed-host <name[:port]>`: the port is part of the name unless it is 443 |

| Case | What happens |
|---|---|
| Run it again | The same address and token. If `serve` came back on another port, the listener is pointed at it and the address stays (`factoryd doctor` warns `remote console` until then) |
| `remote off` | Removes the accepted `Host` first, so the address stops answering at once; then the gate token, if `remote on` wrote it; then the listener, unless that port has since been pointed elsewhere by hand. It says what it left |
| A step fails | Nothing is left half open: no listener forwards before the token exists, and no `Host` is accepted before the listener is in place. The error says what to run |
| Who can open the address | Any device your tailnet lets reach the host. Without the token it reads and writes nothing; a tailnet ACL limits who can try |

| Topic | What happens |
|---|---|
| What the token allows | Reading, and the request actions: submit, approve, reject, retry, resume, cancel, and editing a spec or ticket file |
| What it never allows | Overriding a quarantined run, starting a single-ticket run, the release routes, and `/mcp`. Those keep their own tokens, so the console's worker strip and release panels stay empty there |
| Reads | While a gate token file exists, a console that is not on the host needs the token to read as well. Without it the console shows a field for the token |
| On the host itself | `http://127.0.0.1:<port>` reads and writes with no token, gate token or not, unless `serve` requires tokens (below): then the console there asks for the gate token too |
| Lifetime | 12 hours; `-ttl 30m` to `-ttl 720h` to choose. After it expires, run `factoryd remote token` (or `remote on`, which replaces an expired one) and paste the new token |
| Handing the token over | Paste it into the "Gate token" field the console shows when it holds none: the token is then never part of a URL. `https://<name>/#gate=<token>` does the same in one step, and that link can stay in the browser's history: treat it as a password |
| In the browser | Kept for the tab only, never in the address bar. A new tab asks for the token again |
| Who the history names | The name you give the console, followed by `(gate token)` |
| Stop it | `factoryd remote off` (listener, accepted `Host` and token all removed). The token alone: `factoryd remote token -rotate` (new token), `-disable` (no gate token works until the next `-rotate`), `-remove` (gate off: reads under the remote address need no token, and the console there cannot write) |
| A proxy that hides itself | `serve` tells a proxied request from a local one by the headers a reverse proxy adds (`X-Forwarded-For` and the like). `tailscale serve` adds them. A forwarder that adds none and rewrites `Host` to the loopback address makes every caller look local, and the gate token then guards nothing. colima's `host.docker.internal` is one: any container on the VM reaches `serve` as local and can approve a gate. Require tokens: `factoryd service install -force -require-tokens`, then open the console on this machine with `factoryd console`, whose link carries the console token |

## `.factory.yml` — commit per-repo defaults once

A repo owner commits `.factory.yml` at the repo's git top level so every
engineer running `factoryd <run>` against it doesn't need to know the
right flags — `internal/projectconfig.Load` fills in any flag left
unset (an explicit flag always wins).

```yaml
verify_command: "make verify"
required_binaries: [cargo, rustc]        # optional: required in the final worker image before a run starts
```

`factoryd quickstart` and `factoryd doctor -target-repo <repo> -fix` draft a
starting file for a repo that has none at `HEAD` (the detected verify command,
or the drafting model's proposed one and its `setup:` when none is detected, a
commented `gates:` example of the language profile's lint command and a drafted
`sandbox:` block) and add it in the onboarding pull request you approve. It is
read from the committed `HEAD` only. Full key reference, repository-gate
semantics, and the restrictions on `sandbox_image`/ceiling keys:
[USAGE_REFERENCE.md § `.factory.yml` reference](USAGE_REFERENCE.md#factoryyml-reference).

A `setup:` list in the file (code generation) runs before the
command of every build, verify and gate sandbox, so each sees the same
prepared tree.

A `sandbox:` block (the dependency install; `quickstart` drafts one for
Node and Python repositories) takes effect only after you
approve it. After committing the file:

```sh
factoryd sandbox show -repo <repo>      # read the install commands and the hash
factoryd sandbox approve -repo <repo>   # y/N on a terminal, or -sha256 <hash> without one
```

Until then `submit` and every run against the repository are refused with
`sandbox: the sandbox block ... is not approved`. Change the block later and
approve it again; `factoryd doctor -target-repo <repo>` shows the state.
The first run after an approval runs the install once and keeps its result
as an install image; later runs with the same lockfiles start from it
(`buildgate: install restored <key>` in a step's log).
`factoryd sandbox evict -repo <repo>` removes those images.

## New app from scratch

A brand-new app with no code yet goes through requests like an existing
repo: [README.md § Build a new app](README.md#build-a-new-app) has the path
(commit a skeleton with `AGENTS.md`, a verify command and `.factory.yml`;
write the spec and tickets; `factoryd submit -spec-file ... -plan-dir ...`).
To build tickets one at a time by hand, with no request:

| # | Command | What it does |
|---|---|---|
| 1 | `git init ~/code/your-app`, then commit an `AGENTS.md` and a verify command (`make verify`) | A run refuses a repository with no `AGENTS.md` committed at its root |
| 2 | Write `spec/tickets/001-*.md` by hand (`factoryd ticket-template` prints a skeleton; `factoryd check-ticket <file>` checks its header lines), commit | The project-bootstrap preflight refuses a ticket without `## Goal`, `## Required changes`, `## Verification` and `## Commit`, in that order (ticket 2+ also says "This is an existing repo."). An `ARCHITECTURE.md` is checked too, as advice only |
| 3 | `factoryd -workspace ~/code/your-app -spec <001-*.md> -ticket 001 -ticket-file <001-*.md> -verify-command "make verify"` | Runs the ticket — see "Run a ticket" below |
| 4 | `git merge factoryd/<run-id>` in the repository | Merge the accepted run (§ below) |
| 5 | Repeat 2-4 for ticket 2+, adding `-prior-run <ticket-1-run-id>` | Each ticket's run chains from the last |

## Run a ticket

```sh
factoryd \
  -workspace ~/code/calc-app/workspace \
  -spec ~/code/calc-app/spec/tickets/001-*.md \
  -ticket 001 \
  -ticket-file ~/code/calc-app/spec/tickets/001-*.md \
  -verify-command "make verify"
```

A run starts only on a repository with an `AGENTS.md` committed at its root,
the same check `submit` makes; `-skip-project-check` does not skip it.

**`-spec` is the *ticket's own* spec** — same file as `-ticket-file`,
never `spec/spec.md`. `-spec`'s content (not `-ticket-file`'s) is what's
handed to `build_app.py` as build instructions and the only file
`Verify-Command:`/`Allowed-Files:`/
`Tests-Required:` are parsed from; `-ticket-file` is read only for the
pi-harness structure preflight. Passing the unchanging `spec/spec.md` as
`-spec` on every ticket is refused rather than silently starving the
build (`-allow-spec-ticket-scope-mismatch` is the explicit opt-out). A
bare `factoryd -h` lists the commands; `factoryd help run` prints the 5
flags that matter, then every flag of a single-ticket run.

This creates an isolated worktree at `data/workspaces/<run-id>/` on its own
branch, `factoryd/<slug>-<shorthash>` (`<slug>` from the ticket's Goal), runs
the baseline verify in it (below), then `build_app.py`, then canonical
verification, then records the
run's evaluation (accepted/quarantined) plus a release decision (recorded
only — nothing merges or deploys automatically). The worktree/branch are
**not** cleaned up on acceptance (only a rejected run's are auto-discarded).
`factoryd prune` removes them once the request is finished, and
`prune_after` has the worker do so on its own: USAGE_REFERENCE.md,
[Freeing disk](USAGE_REFERENCE.md#freeing-disk-factoryd-prune).

**Docker containment is unconditional** — no host-execution opt-out
anywhere, and no built-in default image either: `-sandbox-image`/
`sandbox_image` must be configured (`make install`/`factoryd
configure-images`) or a run is refused before any container launches. A
target project needing a dependency the worker image doesn't bake (no
package-registry network in the sandbox): `make project-sandbox-image
PROJECT_DIR=<path> BASE_IMAGE=<worker ref>` (bakes a project-specific
image) or `-registry-proxy` (a per-run caching proxy, default-on with the
default model-backed build). A Go, Python, Java/Maven or Ruby/Bundler
toolchain the image lacks needs nothing: a build derives an image with what
the repository declares
([USAGE_REFERENCE.md § Project toolchains](USAGE_REFERENCE.md#project-toolchains)).
A `docker-compose.yml` service
dependency (Postgres, Kafka): `-compose-services` (default-on) launches
its services as sidecars the worker reaches via `BG_SERVICE_<NAME>` env
vars (each holds the service's address, not a name: the worker resolves
no service alias), and at each port the compose file publishes (`"5433:5432"`) on its
own `localhost`, so tests that default to what `docker compose up` gives a
developer need no configuration. A compose file with any service outside the allow-list halts the
run before its build (`compose_services_rejected`, naming each service
and the fix). The list (`compose_services_allowed_registries`) is yours:
nothing adds to it because a repository's compose file names an image.
`factoryd doctor -target-repo <path> -fix` and `factoryd quickstart` name
each registry prefix the repo's images need and add them to the config
only when you answer yes (`-fix -yes` for no prompt); `factoryd doctor -target-repo <path>` prints the same
verdict (alongside what `submit` would refuse: no verify command, no
`AGENTS.md` committed at the repo root), each service's `BG_SERVICE_*` variables, the `localhost` ports
(failing when the sandbox image predates `bg-forward`), and a warning when
the worker's and sidecars' memory limits add up past Docker's. A ticket that edits the
compose file (adding a dependency) is verified against the base commit's
services, never its own edit; the PR's risk header says so and reads
HIGH. Sidecar images are pulled only when missing locally (`docker pull
<image>` refreshes a moving tag). `make live-compose` proves the path
against a real Postgres/Kafka/Redis ticket. Details and the exact
defaults/flags for all three: [README.md § Sandbox](README.md#sandbox);
`compose_services_*` keys: [USAGE_REFERENCE.md](USAGE_REFERENCE.md#session-config-keys).

The default `build_app.py` is model-backed and needs a model route
(`roles.execution`); leaving it unconfigured with the default build
script is rejected up front. Model-route setup (which credential, which
session-config keys): [USAGE_REFERENCE.md § Model routes](USAGE_REFERENCE.md#model-routes).

A data dir inside the workspace is refused: it would be mounted into the
very worker containment is meant to isolate from. With a session config the
data dir is the config's `data_dir` and never the working directory's; with
none it is `data` in the current directory, so a run from inside the
workspace (`-workspace .`) needs a session config (`-config <profile>`) whose
data dir is outside it. `factoryd doctor -config <profile> -workspace <dir>`
catches this before a real run fails closed on it.

Useful add-ons: `-sandbox-image <name@sha256:...>` (own
digest-pinned image), `-temporal-address <host:port>` (another Temporal server than the
default — [Temporal](#temporal-what-runs-every-build)), `-prior-run <id>` (chain onto
a prior accepted run).

### Baseline verify: the verify command runs before the build

Before a build spends a model call, the ticket's verify command runs once
on the untouched base commit, in a fresh sandbox with no model route. Every
ticket gets it: a single-ticket run and each ticket of a request, on the
commit that ticket starts from. A run that carries a ticket's earlier work
on (a resumed build, a retry on the failed attempt's branch, a corrective
round, a PR-review round) starts from that work, not from the untouched
repository: it launches nothing and shows the result its ticket's first run
recorded.

```text
worktree at the base commit
        |
        v
verify command (fresh sandbox) ---- passes ------------------------> build
        |
      fails
        |
        +-- the ticket names every failing test ----------> build, told which
        |
        +-- no test named, and the first error names a
        |   path the ticket creates (a tests/ directory) --> build, told which
        |
        +-- anything else --> run halted (baseline_verify_failed), no model call

passes, or fails as the ticket expects, but leaves files outside Allowed-Files
        --> run halted (baseline_verify_failed), no model call
```

| Result on the base commit | What the run does | `status`, `watch`, `inbox`, console show |
|---|---|---|
| The command passes | Builds | `baseline verify: passed` |
| It fails and the ticket names every failing test | Builds. The build's first prompt lists those tests, in the ticket's own words for them | `baseline verify: failed as the ticket expects: <test> and N more` |
| It fails naming no test, and its first error names a file or directory that the ticket lists in `Allowed-Files:` and the base commit does not have | Builds. The build's first prompt names that path | `baseline verify: failed as the ticket expects: the command needs tests, which the ticket creates` |
| It fails with a test the ticket does not name, or with no test named for any other reason (a missing program, a failed install) | Halts before the build. The worktree is discarded | `baseline verify: failed: <test> and N more; the ticket names none of them`; with no test named, the sentence names the cause when the log shows a missing Python module or program, a dependency the sandbox cannot get, or a file the command cannot find: `baseline verify: failed: exit 1; the sandbox image lacks the program "mvn"` |
| It passes (or fails as the ticket expects) but leaves files the repository does not ignore and the ticket's person-approved `Allowed-Files:` (or the repository's `allowed_paths`) do not cover (a `__pycache__/` directory, a build output) | Halts before the build. The worktree is discarded | `baseline verify: passed, but the command leaves __pycache__/x.pyc and 2 more outside the ticket's Allowed-Files` |

Why a failure the ticket does not name halts: canonical verification is the
same command in the same kind of sandbox, so a build is accepted only when
every test that failed on the base commit passes afterwards. A test that
needs a program the image lacks, or a plugin the command does not install,
cannot be fixed by the ticket's change.

| To | Do |
|---|---|
| Name a test in a ticket | Write its name as the runner prints it, in the ticket's text: `TestTrimBOM` (or one of its subtests, `TestTrimBOM/utf8`), `tests/test_time.py::test_sign` or `test_sign`. A file that does not compile or import is named by its path: `bom_test.go`, `tests/test_api.py`, or a longer path ending in it (`backend/internal/bom/bom_test.go`). A test's file listed in `Allowed-Files:` does not name its tests |
| Fix a halted single-ticket run | Fix the verify command (or the image), run it again |
| Fix a halted request | `factoryd cancel <id>`, then submit its `spec.md` and tickets again with the working command: `factoryd submit -verify-command "..." -spec-file <spec.md> -plan-dir <tickets/> <repo>`. If the failure is the ticket's work, send the plan back so the ticket names the tests: `factoryd reject -to plan -reason "the ticket must name <test>" <id>` |
| Fix a command that leaves files | Add the paths to the repository's `.gitignore`, or make the command remove them. Every build of the ticket would otherwise be quarantined by `diff_scope`, because the factory commits what the command leaves. A ticket with no `Allowed-Files:`, or the model's own list for a plan the factory approved itself, has no such gate |
| Read the full output | The run's `...baseline_verify.log` (`factoryd logs -list <run-id>`), also `log_path` in the run's `baseline_verify` |

Failing tests are read from `go test` and `pytest` output; a failure in
any other format names no test, so it halts the run. What the command wrote
into the worktree is removed before the build starts; files git ignores
stay, as they do after canonical verification. A resumed build whose worker
was lost during the baseline itself has no result to carry, so resuming it
runs the baseline. `factoryd retry -from scratch` rebuilds from the base
commit and takes a new one.

## Merge an accepted run into `main`

`factoryd` never merges or pushes anything itself (release decisions are
recorded only). The PR title comes from the ticket's `## Goal`; the code
sits on its own isolated branch (see above), ready to merge normally —
substitute the run's actual branch name below:

```sh
cd ~/code/calc-app
git merge factoryd/<run-id>
```

Do this before running the next ticket, and before pruning any
worktrees/branches — they're this pipeline's own durable evidence trail.

## Bug requests (`submit -bug`)

A bug fix needs a test that fails on the current code. `-bug` holds the
request's first ticket to that: ticket 1 must add a test that fails on the
base commit and passes on the result commit, which the `tests_red_on_base`
gate checks. A plan whose ticket 1 declares `Tests-Required: no -- <reason>`
is refused at planning and again at plan approval. `-bug` is a
`factoryd submit` flag only: the HTTP API, the MCP `submit_request` tool and
the console do not set it.

- Bug fix or behaviour change: use `-bug`.
- Exploratory new feature: rely on the verify command, `tests_red_on_base` and
  the code review; add contract tests once the interface settles.

**What checks a criterion, text or verify command:**

| Mechanism | What it is | Use it for |
|---|---|---|
| Text criterion | LLM opinion (clean / flagged / unavailable) | Intent and qualities no test can state |
| Verify command / `.factory.yml` repository gate | Deterministic pass/fail | Behaviour, thresholds and code properties (tests, coverage floor, complexity, lint) |

`full_suite_verify` needs no separate `-full-suite-command`: unset, it
runs the resolved canonical verify command instead (recorded as
`full_suite_source: verify_command`); pass the literal value `none` to
leave the gate unconfigured instead. In a request, that default follows each
ticket's own `Verify-Command:`, so a verify command fixed in `.factory.yml`
and re-planned reaches the full suite too.

## Five repos, zero terminals: `submit` + `worker`

Queue requests as they come to mind, across as many repos as you like;
one background process runs them one at a time.

```sh
factoryd submit ~/code/payments    "Add idempotency keys to POST /refunds"
factoryd submit ~/code/notes-demo   "Reading-time endpoint, see issue #42"
factoryd submit -issue https://github.com/acme/notes-demo/issues/42 ~/code/example-app
```

`submit` starts Temporal, a `worker` and a `serve` when they are missing (pid
and log path printed; without Temporal it reports how to start one) and
ends with `View: <console-link>`. While a `worker` is live, `submit` and every
decision (`approve`, `reject`, `retry`, `amend-scope`, `cancel`, from the CLI
or the console) wake the request's workflow at once. `FACTORYD_AUTOSTART=0`
turns that off: it then only warns when no `worker` is running.

**From the console**: the request board's "New request" button (or
`<console-url>/requests/new`) opens the same form
(`internal/requestsubmit.Submit`, shared with `submit` itself). Unlike
`submit`, an HTTP caller can't name an arbitrary host path — the
workspace must already be a real git repo root and appear in session
config's `workspaces:` list or be the workspace of an existing request.

**From a GitHub issue label**: set `issue_label: buildgate` in the session
config, list the repository in `workspaces:` (its `origin` must be on GitHub)
and the people you trust in `pr_trusted_authors`. Each `pr_poll_interval` the
worker lists the repository's open issues with that label and starts a request
from one, as `submit -issue` does, only when the label was last added by a
trusted login, a trusted login wrote the issue, and only trusted logins edited
its title or body. The request is drafted and waits at `spec_review` like any
other. An issue starts at most one request per data dir; removing the label or
editing the issue later changes nothing. The worker writes nothing to GitHub.

**Per-request harness choice**: `submit -harness role=name` (repeatable,
e.g. `-harness execution=codex`) or POST /requests' `"harnesses":
{"execution": "codex"}` body field picks the coding-agent harness for the
`planning` and/or `execution` role, validated at submit time against that
role's own `roles.<role>.allowed_harnesses` (`review` is never
requester-selectable). The harness is otherwise `roles.<role>.harness`
(default `pi`).

`roles.<role>.harness` values, each running inside the same Docker sandbox
and reaching the model only through its sandbox's supervisor:

| Value | Coding agent | Needs |
|---|---|---|
| `pi` (default) | Pi | any route api |
| `codex` | Codex CLI | a model on an `openai-responses` route (`api: openai-responses`, or a `chatgpt-codex` route); config validation refuses it on completions or anthropic-messages |
| `copilot` | Copilot CLI (bring-your-own-key, no GitHub login) | any route api |

Session config (`allowed_harnesses` is what a request may pick from;
`harness` must be in it):

```yaml
roles:
  execution: { model: luna, harness: codex, allowed_harnesses: [codex, pi] }
```

Full example and per-harness detail:
[USAGE_REFERENCE.md § Codex and Copilot harnesses](USAGE_REFERENCE.md#codex-and-copilot-harnesses-opt-in).

`codex` and `copilot` are baked into the standard worker image (no
`sandbox_image` needed) and take the role's `models.<m>.id` as their model;
`models.<m>.extra_json` (the Pi model entry's extra keys) applies to `pi` only. Copilot
reports no token counts of its own, so a Copilot round's per-round usage
is empty and the meter's figure is the one to read.

**Per-request model choice**: `submit -model role=model` (repeatable,
e.g. `-model execution=sonnet -model planning=opus`) or POST /requests'
`"models": {"execution": "sonnet"}` body field lets a request pick the
model for the `planning` and/or `execution` role, but only within that
role's own `roles.<role>.allowed` (session config's `routes:`/`models:`/
`roles:` block) -- a choice outside `allowed` is refused at submit time,
naming the rejected model and the allowed list. `review` is never
requester-selectable, and the factory still owns every other per-role
setting (routes, thinking). `factoryd run -execution-model <name>` is the
same choice for a bare `factoryd` run, and is refused outright in legacy (no
`routes:`/`models:`/`roles:`) mode, which has no `allowed` list to
validate against. See USAGE_REFERENCE.md § Model routes.

**A stronger model for corrective builds**: `roles.execution.escalation`
(optional) names the model, and optionally the thinking level, of a
ticket's automatic corrective builds.

| Build | Runs on |
|---|---|
| A ticket's first build | `roles.execution.model`, or the request's `-model execution=...` |
| An automatic corrective build (after a check a build can fix) | `escalation.model` at `escalation.thinking`, replacing the request's `-model execution=...` for that build |
| A PR-review round, planning | Unchanged |
| Review | `roles.review`, unchanged; with no `roles.review`, the model of the build it reviews |

```yaml
roles:
  execution:
    model: luna
    thinking: max
    allowed: [luna, sol]                         # the escalation's model must be listed
    escalation: { model: sol, thinking: high }   # thinking defaults to the role's
```

`quickstart` does not write it. A corrective build on the
escalation model starts a fresh harness session (`round_session_continuity`
continues a session only on the model that wrote it), so without an
escalation a corrective build continues the build it follows when it can. See
USAGE_REFERENCE.md § Model routes for the checks it gets and the lost-build
case.

Full command reference for `submit`/`watch`/`status`/`approve`/`reject`/
`retry`/`cancel`/`worker` (flags, data dir and `-config` resolution;
every request verb takes `-config`):
[USAGE_REFERENCE.md § Command reference](USAGE_REFERENCE.md#command-reference).

## Observe and control

| What | How |
|---|---|
| Watch every request, approve/reject | `factoryd serve`, open the printed URL (`console: http://<addr>/#t=<token>`) — embedded in the binary, same origin as the API. [Mission Control](#mission-control) is the landing screen; "Runs" reaches the per-run view |
| New run and the Projects screen's stats and release without a build-time token | The `#t=<token>` fragment in `serve`'s printed URL is captured into the browser on first load and reused thereafter. Changes on every `serve` restart — re-open the newly printed link. `quickstart`/`service install` instead generate a *stable* token file, reused across restarts; `factoryd console [-open]` reprints it. After `service install -require-tokens`, the link also carries the console token (`&c=`), which every tab keeps |
| Quick offline run summary | `factoryd status` — first line `profile: <name> (<config path>) · data dir <dir>` (`-json`: `profile`, `config_path`), then a table of open requests under a header row (id, project, state, age, time in this state, ticket, PR URL or reason) and one of their runs (ticket and launch suffix, project, state, time, cost, PR URL or reason). Ages are one unit (`24d`, `3h`, `5m`); a reason longer than 80 characters ends in `…` (`factoryd watch -no-follow <id>` or `-v` prints it whole). Finished requests (`done`, `closed`, `cancelled`) and their runs are counted in a closing line, and listed with `-all`. `-all-profiles` is one table of every profile's open requests. `-project`, `-state`, `-n` (default 20), `-v`, `-json`. On `chatgpt-codex`/`github-copilot`, cost reads `(API-price est.; billed to your subscription)` (aggregates: `(includes subscription-billed runs; API-price est.)`). While `worker` is alive, also prints `worker route: <credential-mode> · <worker-model>` — which subscription is billed; the route itself is daemon-wide, changed by the operator via `worker`/`quickstart -route`, not per request |
| Remove buildgate from this machine | `factoryd uninstall [-dry-run] [-yes] [-force] [-purge]`: stops everything `stop -all` does, then removes the launchd or systemd services, the Temporal server's service and downloaded CLI, any Docker Temporal containers an earlier install left (`docker compose -p buildgate down`), the OpenShell gateway and meter containers (`docker compose -p buildgate-openshell down`), the `factoryd-local-registry` container, the images `make install` built (`localhost:5050/{buildgate-worker,factoryd-meter,factoryd-registry-proxy,project-worker}:local`), the `buildgate` skill in `~/.agents/skills` and `~/.claude/skills` (only a real directory holding a `SKILL.md`; a symlink is left), and the `factoryd` binary. Only steps whose target exists are listed. If a worker cannot be stopped (a request is building) nothing else is removed; `-force` cancels the build. `~/.config/factoryd` and `~/buildgate` stay unless `-purge` (also drops Temporal's database, the old Docker Temporal volumes and the gateway's state; you type `purge` to confirm). With `-purge` the gateway's own state on the Docker VM (`/var/lib/openshell`: its database, keys and stored credentials) is deleted too, through a throwaway container of the worker image run before that image is removed; if the image is already gone it prints the manual command (`colima ssh -- sudo rm -rf /var/lib/openshell`) instead. Reinstall with `make install` |
| Stop what factoryd started | `factoryd stop [-config <profile>] [-all] [-force]`: SIGTERMs this data dir's `worker` and `serve` (found via `quickstart-*.pid`, the worker heartbeat and `console-address`, each checked to still be a factoryd process) and prints one line per process. One that launchd or systemd supervises (`service install`) is left running with a pointer to `factoryd service remove`. Refuses while a request is building unless `-force`; a forced stop cancels a `worker` build (its Temporal workflow is terminated and the run halted; the ticket is rebuilt from scratch at the next `worker` start), while a `worker`'s building requests wait in `resume_review` from the next worker start and `factoryd retry <id>` continues or rebuilds them. `-all` does this for every profile's data dir, then stops the Temporal server's service (or its detached process), then, when `docker_context` pins a colima VM and no other container runs in it, `colima stop -p <profile>` (the next command starts it; left running under `FACTORYD_AUTOSTART=0`; with no pin no colima VM is stopped); it refuses while any `worker` is still live unless `-force` |
| Everything waiting on you, across profiles | `factoryd inbox [-config <profile>] [-project <name>] [-json]`: every request in `spec_review`, `plan_review`, `pr_review`, `resume_review`, `halted` or `quarantined` in each distinct profile data dir, oldest first. Each entry: `<age>  <profile>  <state>  <id>  <title>`, then the `factoryd approve -config <profile> <id>` / `factoryd reject -config <profile> -reason "..." <id>` commands (the PR URL for `pr_review`; `reason:` and `next:` for halted/quarantined), then `look before deciding: factoryd inspect -config <profile> <id>` when there is anything to look at, then `console: <link>` when a console link resolves. A memory request's title is prefixed `[memory]` (and its `factoryd status` row ends with `[memory]`). Prints `Nothing is waiting on you.` when empty |
| Look at the work before deciding | `factoryd inspect -config <profile> <id>`: at a spec or plan review, the commands that open the drafted files; for built work, each ticket's latest run with its state, the size of the change and its files, each gate's result, the review's findings and the challenger's verdict. `-commands` adds what the console request page's **Commands to look at the work** panel shows: `git -C <repository> log`/`diff` of exactly the commits the gates checked, a `git worktree add` line for a copy of your own, the verdict and report files and the logs. Try or change the work in your own copy (or `gh pr checkout`), never in the factory's worktree, and remember that running the tests on your Mac runs model-written code outside the sandbox |
| What a run did before its first round | The console run page's **Start-up** list, above the Timeline: the six steps image, workspace, verify (the baseline), install (registry proxy and sidecars), sandbox and agent, each pending, running, done, failed or skipped, with what it did, the lock it waits on when it is the step waiting, and a log where the factory recorded one (`GET /runs/{id}` `startup_steps`, `GET /runs/{id}/log?step=<name>`). `factoryd watch` leads its footer with `start-up 4/6: install (running 42s)` until the first round |
| Follow one run live | `factoryd watch <run-or-request-id>`: on a terminal, one animated working line with the real state (e.g. `⠹ Forging… spec drafting · planning role luna (pi) · 1m12s`, or a run's stage, round, what it waits on and `STALLED <Nm>` past 5 min of silence, or past 1.5 times the longest verify the run already finished while a later verify, full-suite or baseline stage is open); piped or logged, one plain line per change. `quickstart`, `doctor` and `make install`'s image builds show the same kind of line while they wait; console Timeline/Pipeline stepper; the Temporal Web UI; desktop/Slack/Discord notifications on accept/quarantine/halt |
| Why a build round failed | The console run page, under Build: each finished round shows what blocked it, the files its agent turn changed, `The same failure as round N` when it failed the way the round before did, the name of the saved full output (a copy of each is kept in the run's directory, `round-logs/round-<n>/verify.log`, or `fast-check.log`, and outlives the worktree; every round's `setup.log` and `autofix.log` are kept beside them, for a round that passed too; a resumed build's interrupted attempt has its own under `round-logs/before-attempt-<n>/`), and what happened to the agent process when no command failed (it changed nothing, timed out, stalled, or its model route failed). The same five fields are in the run record (`run.json`, `agent_evidence.rounds[]`: `blockers`, `changed_files`, `failure_signature`, `failure_log`, `agent_notes`). They are the build agent's own report: factoryd shows them as text and never decides on them; `blockers` and `changed_files` are `null` on a run recorded before they existed. |
| What a repository's runs have shown | The console's Projects screen, a project's **Observations** tab (`/app/projects?project=<project>&tab=observations`): for that project's finished runs in this data directory, newest first, each round that failed and was then fixed (and the files the fixing round changed), each failure that repeated, each round that changed no file, each check that quarantined a run and each halt, with the failing lines of the round's saved output (a traceback as its first line, its last frames and its final line, the one that names the exception); each check a later run of the same ticket fixed (`check_fixed`: the quarantined and the accepted run, the failed checks with the factory's own sentence about each, the files the fixing round changed), each pushed pull-request review round (`review_comment_accepted`: request, ticket, round, run and review thread ids only) and each operator edit or send-back at the spec or plan gate (`operator_edit`: request, gate, time and the files and sections touched, never the text). It also returns `learning_chains`: a prose-free audit projection of a quarantined run and an accepted successor only when the successor's `earlier_attempt_of` names that exact run; each row includes run/request/ticket IDs, controlled failed-check types and config snapshots. Eligibility requires matching request/ticket lineage (including successive `-corrective<N>` ticket IDs), valid and unchanged spec/config snapshots, no accepted override or rescue, and a successful successor result for every failed check. Command-backed checks also require a nonempty matching command in both runs; structural checks use their recorded structural results. Missing or conflicting identity, snapshots, check results or check commands make a chain ineligible; dangling links remain visible as incomplete. The response includes at most 200 newest chains and `learning_chains_truncated` says whether older ones were omitted. These rows are read-only and are not inputs to model prompts or memory candidates. Every observation carries a stable `id` (16 hex characters), a `source` (`run` or `request`) and, for a failed round, its `signature`. It also counts the runs accepted in their first round. Computed from the run records on every load (`GET /projects/{project}/observations`, gated like `GET /runs`): nothing is stored, no model is called, and nothing on the page changes how a build runs |
| What a stopped run left behind | `handoff.json` in the run's directory, written when a run is saved quarantined or halted, rewritten if it later stops in another way (an operator's override to halted included), removed if it is accepted, and hashed into `run.json` (`handoff_sha256`): the factory's own record of the attempt. Its rounds when the run collected them (what each changed and how it ended), every failed check with the factory's sentence about it and, for a command gate, the failing lines of its output, the base and result commits, and `next`, which sorts the failure: `corrective` (every failed check is one a build can fix when told about it), `never` (a failed `code_review`, which fails only when the review returned no verdict, or a check with no bin), `operator` (a halt, a repository gate the worker never ran, a build a `setup:` command stopped before its first agent turn, or a named or repository gate that fails the same way on the base commit: something outside the build has to change). A failed named or repository gate carries `base_check` in `run.json`'s `gate_results` (`outcome` `fails_same`, `fails_differently`, `passes` or `not_checked` with `reason`, and the `base_sha` it was rerun on), shown on the run page's **Gate results**; only `fails_same` is sorted `operator`. Values the build or a reviewer wrote are single lines, cut to a fixed length. The console's run page shows it as **What this attempt left** (each failed check, the finding, how it is sorted, then the build agent's own notes, labelled unverified and shown as plain text); `GET /runs/{id}/handoff` serves it, gated like the run, and answers 409 for a run with none or one whose file no longer matches the hash or the state the run recorded |
| The prompts a launch saved | Every prompt the factory itself composed and handed to a coding agent is saved by the launch's script in its session folder and copied by the host (credentials redacted) into the run's directory, `prompts/<launch>-<n>/<name>.md` (`build-round-1`, `build-notes`, `review-combined`; `<launch>` is `build` or `review`), and a drafting job's in the request's own directory (`draft-spec`, `draft-plan`, under `spec-<n>`, `plan-<n>`). `factoryd logs -list <id>` lists them with the logs (marked `[prompt, as saved by the build]`), `factoryd logs -prompt <name> <id>` prints one in full, and the console's run page has a collapsed **Prompts as saved by the build** section. A saved prompt is what the build's session folder held when the host copied it; a build can alter its own before that. The host empties a launch's prompts folder before the launch, so a file an earlier step left there is never kept as a later launch's prompt. For the operator only, and a prompt can quote the ticket, repository files, failing output and the record of an earlier attempt: it is not given to a model, a reviewer, an MCP tool, a pull request or `run.json` |
| Read the log that matters | `factoryd logs <request-id \| run-id \| queue-run \| serve>` prints the last 40 lines of the log being written now (newest of the id's logs; for a request, its drafting logs and its current ticket's run). A building request whose ticket has not started says so and what it waits for. A retried job keeps the earlier log as `<name>.<n>.log`. `-f` follows and switches to each newer log until the request or run finishes; `-list` shows every log, oldest first (saved prompts included, marked `[prompt, as saved by the build]`); `-prompt <name>` (or `<launch>-<n>/<name>`) prints one saved prompt in full; `-n N` sets the line count. Log text is stripped of terminal escapes; the relay writes no log (usage: `relay-ledger/usage.jsonl`) |
| Cost per accepted ticket, by role x model | `factoryd cost` (`-request <id>` for one request, `-since YYYY-MM-DD`, `-json`) — spec/plan drafting plus every ticket build, including failed and corrective rounds, rolled up the same way `GET /requests`'s `cost_summary` is; also reports quarantined-ticket and rejected-spec/plan counts as a human-cost proxy |
| Cap a request's (or a month's) total spend | Session-config `request_token_budget`/`request_cost_budget_micro_usd` (one request's drafting + every ticket run + corrective/PR-review round) and `monthly_token_budget`/`monthly_cost_budget_micro_usd` (all requests in the data dir, current UTC calendar month) — 0/absent means unlimited. Unlike `meter_token_ceiling`/`meter_cost_ceiling_micro_usd` (a per-job ceiling the relay itself enforces mid-job), these are checked host-side before a job is launched at all; reaching one quarantines the request (`budget_exhausted:request`/`budget_exhausted:monthly`) naming the key, the spend, and the limit. `factoryd cost` prints the configured budgets and month-to-date spend once any are set |
| Fail closed all future releases for a project | `factoryd kill-switch -project <p> -state engaged -by <you> -reason "..."` — CLI-only, works without `serve` |
| Notification when a request waits with no `worker` alive | `factoryd status` and `factoryd serve` both check the heartbeat file each poll; Mission Control's health strip shows the same warning, with a "Check again" button that re-reads the status. Nothing notifies if neither is running |
| Reach `serve` through an ssh tunnel / reverse proxy | Bound to loopback by default, refuses any `Host` header that isn't its own loopback address (DNS-rebinding defense) — `factoryd remote on` sets it up behind Tailscale ([the console from another machine](#the-console-from-another-machine)). By hand, `-allowed-host <host[:port]>` adds exact extra values. Reads need no token there unless a gate token exists; writes need the gate token (`factoryd remote token`, [the console from another machine](#the-console-from-another-machine)) or `-override-token`; an enabled MCP endpoint can submit a request there with its own token. A request a reverse proxy passed on must name an `-allowed-host`, whatever its `Host` says |
| Console link printed by `submit` / `factoryd console` | Built from `<data-dir>/console-address`, which a live `factoryd serve` writes for its data dir. `submit` and `factoryd console` start that `serve` when it is missing; with `FACTORYD_AUTOSTART=0` (or a `serve` that cannot start) `submit` prints how to get a link instead (or set `-console-base-url` / `FACTORYD_CONSOLE_URL`) |
| Drive Buildgate from Copilot / Claude Code / Codex | `factoryd install-skill`, then ask in plain words: see "Drive Buildgate from a coding agent" above. `factoryd upgrade` refreshes the skill |
| Drive Buildgate from an MCP client (Claude Code, Hermes, any other) | `factoryd remote mcp`, then add the printed endpoint and token to the client: see "Drive Buildgate from an MCP client" above |
| Local model host serialization | Automatic (`internal/modelhost`, keyed by the selected route's own `upstream` host) — no manual "one job at a time" discipline needed. Waiting shows as a `model_host_lock` event / `waiting` chip |
| Compose sidecar serialization | Automatic: at most `compose_services_concurrency` (default 1) runs on this machine have compose sidecars, across every data dir and factoryd process. A run takes its slot before its first phase and holds it to the end, so the wait never counts against its timeout; the wait itself is bounded by one run's timeout, after which the run halts naming the holder. Waiting shows as a `compose_services_lock` event / `waiting` chip |

Every command, and the flags used most:
[USAGE_REFERENCE.md § Command reference](USAGE_REFERENCE.md#command-reference).

### Mission Control

The console's home screen: what the factory is doing, and what each request waits on.

```text
+-- health ---------------------------------------------------------------+
| worker alive, 2 slots | running: <request>, ticket 2/3, round 1, verify  |
| 3 queued | last move 2m ago                                              |
+-------------+---------------+-------------+-------------+---------------+
| Drafting    | Needs you (2) | Building    | PR review   | Done          |
+-------------+---------------+-------------+-------------+---------------+
| project A ...................................................... collapse |
| [card]      | [card]        | [card]      |             | [card] [card] |
| project B ...................................................... collapse |
|             | [card]        |             | [card]      |               |
+-------------+---------------+-------------+-------------+---------------+
| numbers: tickets, one-shot, accepted, rounds, spend | activity: last moves |
+-----------------------------------------------------+----------------------+
```

| Part | Shows |
|---|---|
| Health | Whether a `worker` is alive, how many jobs it runs at once, the request it is on (for a build: ticket, round, stage, and a stalled marker after 5 minutes of silence, or 1.5 times the longest verify the run already finished while a verify stage is open), how many requests wait, and how long ago anything last moved. With no worker alive the strip draws one alert in place of the worker's state, saying so and what to run, with **Check again** (it re-reads the status; it starts nothing); it shows no queue length, but says how many requests are waiting for a worker and not advancing |
| Columns | Who has to act. **Drafting**: submitted, drafting a spec, planning. **Needs you**: a spec or plan review, a lost step, a halt, a quarantine, and a pull request that waits on you. **Building**: a ticket build. **PR review**: the factory still has work on a pull request. **Done**: finished; cancelled requests behind "Show cancelled" |
| Groups | Needs you is grouped with Stuck (halted, quarantined, a lost step) first, then Spec review, Plan review and PR ready, the longest wait first in each. Chips under the heading show one group at a time, each group lists its three oldest with "+N more" for the rest, and **Open in Triage** leads to the screen for deciding one after another. Drafting is grouped into Spec and Planning |
| Lanes | One per project when the data dir has more than one; each collapses, and the browser remembers it. A folded lane still shows how many of its requests need you |
| A card | In Needs you and Drafting, compact: the title on up to two lines, the id, the stage and the age, with the rest and its controls shown on hover or keyboard focus. Under a heading that names the one state (Spec review, Plan review, Planning) the card does not repeat it as a chip. Elsewhere: the request's title and how long it has been in its column. Waiting behind another request: its place in the queue, oldest submitted first (an estimate: the worker takes jobs in the order they became ready). Building: ticket n of m, round and stage. Halted or quarantined: the first line of the reason |
| Acting | A card opens its request. A card waiting on a spec or plan review has **Review**, which opens the request where the text is and where you approve, and **Request changes**, the same dialog as on the request page. A card never approves and cards do not drag: a gate is passed on the page that shows what you are approving |
| Numbers | Per project and overall, what `factoryd stats` prints (tickets, one-shot rate, accepted rate, median rounds, top quarantine check, spend and cost per accepted ticket); a dash (–) is nothing to show. With no finished ticket in the window it is one line, not a table of dashes |
| Activity | The latest moves across every request: which request, from and to, by whom, when |
| Window | **7 days** (the default), **30 days** or **All**, kept in the link (`?days=30`, `?days=all`). It narrows what is finished: the Done column, cancelled requests, Activity and Numbers. It never hides a request that is drafting, building, in PR review or waiting on you, however old. Done says how many older ones it hides |
| One screen | The board fits the window: each column scrolls by itself under its heading (with project lanes, the lanes scroll together under sticky lane headings), a column with nothing in it narrows to a strip, and Activity scrolls in its own box |
| Project filter | Narrows the board, Numbers and Activity to the chosen projects. Search narrows the board only |
| List | The Board / List switch shows the same requests as a list in three sections; the browser remembers the choice |

The reason a request waits and the build's stage come from the server (`wait` and `build` on `GET /requests`, `active_requests`, `slot_requests` (the busy-slot count: jobs and pull request review passes) and `job_slots` on `GET /queue-run`), so the console and `factoryd status` agree. From another machine it is the same screen: [the console from another machine](#the-console-from-another-machine).

### The console as an app

In Chrome the console installs as an app of its own: a Dock icon, its own
window, and a badge on the icon with the number of requests waiting on you.
It is the same console `serve` serves, so it always matches the installed
`factoryd`, and it needs nothing else installed. Open the console, then the
install icon at the right of the address bar, or ⋮ → Cast, save, and share.
Safari's File → Add to Dock has not been tried with it.

| What | How it behaves |
|---|---|
| The badge | The count in the sidebar's Triage item, on every screen, updated while the app's window is open; the last count can stay on the icon after the window closes. No count while the console cannot read the list. macOS draws it only while the app may badge its icon: System Settings → Notifications → Buildgate → Badge application icon |
| Its address | An installed app is tied to the exact address it was installed from (`localhost:8090` and `127.0.0.1:8090` are two apps). `127.0.0.1:8090` belongs to the first profile whose `serve` starts; another profile's `serve` takes a free port, a different one after each restart, so an app installed from it stops opening. With several profiles, install from the one that starts first: if another starts first, the app opens that profile's console |
| A notification's link | A desktop banner and a Slack or Discord link open the request in the default browser, or in the app when Chrome is the default browser and the app's "Open supported links" is on. A notification the app's own window raises ("Turn on notifications" in its sidebar) opens the request in the app |
| From another machine | `factoryd remote on`'s `https://` address can be installed the same way (not yet tried). The app needs the gate token there like any tab, and stops opening after `factoryd remote off` |
| Offline | Nothing is cached: with `serve` stopped the window shows the browser's error page until `factoryd console` starts it again |

### Projects

The Projects screen is the one place for a project's figures. Each row is a
project already run against: its runs, how many were accepted (and the share
accepted by an operator override), and its kill switch (engaged, clear, or
unknown when the latest read failed, even after an earlier success, never drawn
as clear; a failed stats read shows a dash). A row's button opens its
**Stats**, **Release**, **Trend**, **Observations** and **Memory** tabs. The
kill switch is read there and set only with `factoryd kill-switch`. The open
row and tab are in the link: `/app/projects?project=<project>&tab=stats|release|trend|observations|memory`.
To open a project by its id, type it in **Open a project by id** at the top of
the page. A project with no run has no row, but its kill switch can already be
engaged (`factoryd kill-switch -project <id>`), so an id the list does not hold
opens in a panel above the table, "No runs recorded for this project.", with the
same tabs; **Close** dismisses it.
The worker's state is on Mission Control's health strip, which shows
`factoryd worker` with a copy button whenever no worker is alive.

The Projects and Runs lists show full absolute project paths; request pages
show workspace, spec and ticket-plan paths; run details show attempt-log paths.
Each path has a copy control.

### Notifications

`factoryd` notifies when a request starts waiting on you. Each notification
says what is asked and of which request, and has one action: its click opens
that request's own page in the console, where the text is shown and the
decision is made. No notification approves anything, and no link in one
carries a token.

| A request... | Headline | Sent |
|---|---|---|
| reaches `spec_review` | Spec ready for your review | On entry, then every `hitl_reminder_interval` while it waits |
| reaches `plan_review` (a plan of several tickets, or an opted-in request) | Plan ready for your review | Same |
| reaches `resume_review` | A step gave no verdict on the work: choose how to continue | Same |
| is halted | Halted: needs you | Once, with the reason (a review gate that waited longer than `review_gate_expiry` is halted with `<state> expired: no decision in <duration>`) |
| is quarantined | Quarantined: needs you | Once, with the reason. A quarantined build the factory follows with a corrective round of its own sends nothing |
| has a pull request ready to merge | Pull request ready to merge | Once per pull request head |
| has a pull request the factory marked ready that is not yet ready to merge | Pull request ready for your review | Once per head, and never after "ready to merge" for that head |
| has a pull request still not ready to merge ten minutes after it was first checked (failing checks, a thread that blocks it, a denied release decision) | Pull request not ready: needs you | Once per head, with what is missing. Checks that run longer than ten minutes send it too. A pull request stacked on one that has not merged sends nothing: the one under it does |
| had a PR-review round that was not accepted | Review round quarantined (or halted): pull request needs you | Once per round |

A run started on its own (`factoryd run`, no request) notifies when it halts,
is quarantined or is accepted, and its click opens the run's page. A run that
is a request's ticket sends nothing itself: the request's notification covers
it.

```text
a request starts waiting on you
        |
        v
<data-dir>/requests/<id>/notifications.log   one JSON line, always, first
        |
        +--> a console tab with notifications on    browser notification;
        |    (this machine or another)              click: that tab comes to
        |                                           the front on the request
        +--> desktop banner on the host             held back while a console
        |                                           tab on the host notifies
        +--> Slack / Discord, when configured       link to the request's page
```

| Channel | Turn it on | Its click |
|---|---|---|
| Console tab | "Turn on notifications" at the bottom of the console's sidebar, once per browser (it asks the browser's permission). With several tabs of one console open, one of them notifies; when it closes, another takes over | Brings that tab to the front and opens the request's page |
| Desktop banner (macOS) | On by default; `FACTORYD_DESKTOP_NOTIFICATIONS=0` turns it off | With [`terminal-notifier`](https://github.com/julienXX/terminal-notifier) on `PATH`: opens the request's page in the browser. Without it: nothing, and the banner's text says to open the console |
| Slack | The file the session config's `slack_webhook_urls_file` names: incoming-webhook URLs, one per line or comma-separated, in a file you own with mode 0600, read at each notification | The request's page: at the `factoryd remote on` address while that is on, else the host's own address |
| Discord | `discord_webhook_urls_file`, the same way | Same |

The link is the page of the `serve` of the request's own data dir. When none
answers, the worker starts one at the start of a request's next step, at most
once every five minutes (not under `FACTORYD_AUTOSTART=0`). A notification
sent while none answers has no link, and its banner says to run
`factoryd console`. `FACTORYD_CONSOLE_URL` overrides the address when it is
an `http://` or `https://` address with no user information, query or
fragment; any other value is treated as unset.

`make install` installs `terminal-notifier` with Homebrew when it is missing
and launches it once as an application, which is when macOS lists it under
Notifications and asks to allow it.

| A banner's click does nothing, or no banner shows | Cause | Do |
|---|---|---|
| The banner is from "Script Editor" | `terminal-notifier` is missing or macOS refuses it, so the plain banner was shown (`factoryd doctor -notify-test` says which) | System Settings → Notifications → `terminal-notifier`: Allow Notifications on, alert style Banners or Alerts |
| `terminal-notifier` is not in that list | It has only ever been run from a shell | `open -n "$(brew --prefix)/opt/terminal-notifier/terminal-notifier.app" --args -message test`, then choose Allow |
| `doctor -notify-test` says it was sent, and nothing appears | macOS accepted it and only listed it in Notification Centre: a Focus is on, or the display is mirrored or shared (Screen Sharing included) | Turn the Focus off; System Settings → Notifications → "Allow notifications when mirroring or sharing the display" |

`factoryd doctor` warns when `terminal-notifier` is missing.

### Profiles

A profile is a session config file `~/.config/factoryd/<name>.yml` (`config.yml`
is `default`); keep one per model subscription. Only `*.yml` files count, so a
`x.yml.bak-…` backup never shows up.

| What | How |
|---|---|
| List profiles, marking the active one with `*` | `factoryd use`: name, data dir, route · model · harness, and whether a `worker` and a `serve` are alive for that data dir |
| Switch | `factoryd use <name>` (`use default` for `config.yml`): writes `~/.config/factoryd/active-profile`; every command, and the `buildgate` skill, follows it with no `-config` |
| One command on another profile | `-config <name>`: a value with no path separator and no `.yml` suffix is a profile name |
| One shell or script | `FACTORYD_PROFILE=<name>`, which beats `active-profile` |

A profile that sets no `data_dir` uses `~/buildgate/data`, so two such
profiles share one queue. Give a profile its own absolute `data_dir` to keep
its requests apart.

Each data dir has its own console. The first `serve` takes `127.0.0.1:8090`;
a `serve` started by `submit`, `quickstart` or `factoryd console` for another
data dir while that port is held takes a free loopback port, and the printed
link names it. `factoryd use` lists each profile's console address.

Resolution order: `-config`, then `FACTORYD_PROFILE`, then `active-profile`,
then `~/.config/factoryd/config.yml`, then `~/.factory/config.yml`. An active
profile whose file is missing is an error naming the fix (`factoryd use
<name>`), never a fallback. `make install` re-points every profile at the
fresh images unless `FACTORYD_CONFIG` names some.

## Is it getting better?

`factoryd stats` answers it per repository from the run records of the current
data dir. [Mission Control](#mission-control) shows the same table, and the
console's **Trend** tab on a project shows the same numbers per week, with the
one-shot rate of each week drawn as a line above the table (a week with no
ticket is a gap).

```text
$ factoryd stats
PROJECT  TICKETS  ONE-SHOT    ACCEPTED    MEDIAN ROUNDS  TOP QUARANTINE CHECK
app      8        3/8 (38%)   6/8 (75%)   2              tests_red_on_base (3)
tools    2        2/2 (100%)  2/2 (100%)  1              -
overall  10       5/10 (50%)  8/10 (80%)  1              tests_red_on_base (3)

2 live-smoke run(s) not counted; -all counts them.
```

```text
$ factoryd stats -project app -since 30d
project app: 8 ticket(s) over 11 finished run(s)

one-shot            3/8 (38%)
accepted            6/8 (75%)
rounds to green     median 2, p90 4 over 6 accepted ticket(s)
same failure twice  1/4 (25%) of failed-round pairs that recorded a signature
...

WEEK OF     TICKETS  ONE-SHOT %  ACCEPTED %  MEDIAN ROUNDS  SAME-FAILURE %
2026-09-20  3        0/3 (0%)    2/3 (67%)   3              1/2 (50%)
2026-09-27  5        3/5 (60%)   4/5 (80%)   1              0/2 (0%)

quarantined by:
  tests_red_on_base  3
```

A rising one-shot share and a falling same-failure share over the weeks is the
signal. The fields are defined in USAGE_REFERENCE's "Is it getting better".

## Repository memory

A build that ends without passing, or that passes only after a round that
did not, may leave notes, one list of them "things worth knowing about this
repository". Repository memory turns those notes into
lines of the repository's own `AGENTS.md`, which every later agent reads, and
only through you: you see the candidates, you propose some, you approve the
request and you merge its pull request.

```text
build ends without passing, or passes after a failed round
        |  its agent's "worth knowing" notes (the host's copy,
        |  agent-notes.md in the run's directory)
        v
factoryd memory list        collects candidates; only you see them
        |
factoryd memory propose     one request: its ticket rewrites the fenced
        |                   section of AGENTS.md to the text shown in its spec
        v
spec_review -> building     you approve the spec; its one-ticket plan
        |                   goes to building with no second approval
        |
build -> release check      AGENTS.md must be byte-for-byte that text,
        |                   and no other file may change
        v
pull request                you merge it; the line is in force from then on
```

| Step | Command | What happens |
|---|---|---|
| Switch it on | Add the repository under `memory.repositories` in the session config (`- path: ~/code/app`, optional `budget_lines`, `budget_chars`) | Off for every repository not listed. Default budget: 40 lines, 3000 characters |
| See what there is | `factoryd memory list -workspace ~/code/app` | The lines in force and the candidates, each with how many runs said it |
| Look at one | `factoryd memory show -workspace ~/code/app <id>` | The line, runs whose agent notes said it, operator-cited evidence runs, and its history |
| Write your own | `factoryd memory add -workspace ~/code/app -run <run-id> "The integration tests need the database up"` | A candidate from you, under the same text rule (USAGE_REFERENCE has the rule); repeat `-run` to cite finished runs from this repository. These are kept separate from runs whose agent notes said the line |
| Discard one | `factoryd memory drop -workspace ~/code/app -reason "wrong" <id>` | It is never proposed; runs that repeat it are still counted |
| Propose | `factoryd memory propose -workspace ~/code/app <id> <id>` (no id: the most seen that fit) | One request, at most five changes, waiting at `spec_review`. Its spec ends with the whole `AGENTS.md` it will produce. Refused, like any request, when the repo has no `AGENTS.md` at `HEAD`: a memory request adds to that file and does not create it |
| Approve | `factoryd approve <request-id>`, twice (spec, then plan) | The ticket is built in the sandbox like any other |
| Merge | Merge its pull request | A reviewer's comment on it starts no corrective build: to change a line, close it, `factoryd cancel <request-id>` and propose again |
| Remove a line | `factoryd memory propose -workspace ~/code/app -remove "- The exact line."` | A memory request that takes the line out. A full section refuses `propose` until you name a line to remove |
| Edit `AGENTS.md` by hand while a memory request is open | `factoryd cancel <request-id>`, then propose again | The request was rendered from the file as it was: `memory list` shows it as `stale: propose again`, the worker halts it before its build, and its run is refused at release (`AGENTS.md changed after the memory change was proposed; propose it again`) |
| Stop | `factoryd memory off -workspace ~/code/app`, or the project's kill switch | Every subcommand but `list` and `show` is refused. A memory request already in flight is stopped at release by either: its run is not released while the stop marker exists or the kill switch is engaged. Removing the repository from `memory.repositories` stops new proposals only |

The section looks like this in `AGENTS.md`. A memory request never touches
text outside the two markers, and keeps lines you write by hand inside them as
they are. Once the file has the section, no other request's ticket may change
the file at all: you edit its other text yourself, in a commit of your own.

```text
<!-- buildgate:memory:begin v1 -->
## Working in this repository

- Run `make gen` before `make test`.
- The integration tests need the database up.
<!-- buildgate:memory:end -->
```

| Never done automatically | Instead |
|---|---|
| Collecting candidates | `memory list` and `memory propose` collect when you run them |
| Choosing what to propose, or what to drop when the section is full | You name the ids and the `-remove` lines |
| Running or checking a command a line names | You read the line at spec review and on the pull request |
| Approving or merging a memory request | The two review gates and the merge are yours |
| Editing `AGENTS.md` of a repository with a memory section in any other request, the text outside the markers included | A ticket that changes the file, or adds another letter case of its name, is refused at release; a person edits it, or `factoryd memory` does |
| Adding the marker text to `AGENTS.md` in a repository with no section yet | Refused at release unless the run is a memory request's |


## Temporal: what runs every build

Temporal is buildgate's only execution path: every command that runs a
build (`quickstart`, `submit` + `worker`, a single-ticket run, the console,
`live-smoke`) uses it, starting it when it is down. It keeps a request's
progress and a build's completed steps durable, and it is what lets a lost
step wait for your `factoryd retry` decision with its work kept.

```text
factoryd submit / approve / reject / retry / resume / cancel, console
        |  saves the decision in request.json, then wakes the workflow
        v
factoryd worker ---- RequestWorkflow (one per request) ----+
        |               drafting, planning: model jobs      |  jobs queue:
        |               building: one ticket at a time      |  max_parallel_jobs at once
        v                                                   |
factoryd <run> (one ticket) ---> RunWorkflow <--------------+
                                 (baseline verify, build, verify, gates
                                  as Activities)
                                        |
                                        v
                          Temporal server (one SQLite file)
```

### Start and stop the server

factoryd installs and starts the server itself: one pinned
`temporal server start-dev` process (Temporal CLI 1.9.1, server 1.32.0) with
its history in one SQLite file, `~/.config/factoryd/temporal/temporal.db`.
It needs no Docker.

```sh
factoryd doctor -fix      # installs and starts it, if it is not running
factoryd stop -all        # stops it (and the OpenShell stack, and the VM)
```

- The CLI is downloaded once from the Temporal CLI's GitHub release, checked
  against a SHA-256 compiled into factoryd, and kept in
  `~/.config/factoryd/temporal/bin`. `make install` finishes with
  `doctor -fix`, which does this; `worker`, `quickstart`, `submit` and the
  single-ticket run do it too when Temporal is down. Behind an HTTPS proxy
  the download follows the environment's proxy settings and the CA bundle
  `doctor -fix` wrote for a network that intercepts TLS.
- A launchd LaunchAgent (macOS, `dev.factoryd.temporal`) or a systemd user
  unit (Linux, `factoryd-temporal.service`) runs it, restarted whenever it
  exits and started at login. With no service manager or no user manager (a
  shell under `su`), factoryd starts it as a detached process and says so;
  `doctor` then warns `Temporal is not supervised: it will not come back after
  a crash or reboot`. Its log is `~/.config/factoryd/temporal/temporal.log`.
- `factoryd stop -all` stops the service (its definition stays; the next
  command starts it again). `factoryd uninstall` removes the service and the
  downloaded CLI; `-purge` also removes the database.
- One write partition per task queue (`matching.numTaskqueueWritePartitions=1`),
  so steps waiting for a job slot start in the order they were queued, and the
  three search attributes (`FactoryTicket`, `FactoryProject`, `FactoryRunID`)
  are registered at start. A Temporal server of your own needs the same
  value.
- The history is one SQLite file with a single writer: no second server
  instance can share it, and a lost or corrupt file loses the history of
  builds in flight (their requests wait in `resume_review`). Keep
  `~/.config/factoryd` on a local disk; `doctor` warns when it is on a network
  filesystem.
- The server answering at `localhost:7233` must be the pinned one. Another
  version (an older Docker-based Temporal an earlier install left, or a dev
  server of yours) fails the `doctor` row; for the earlier install's
  containers `doctor -fix` removes them, stopped ones too (it refuses while a
  build runs and names it; `doctor -fix -force` removes them anyway), and
  starts this server, whose history
  starts empty (builds in flight end in `resume_review`; the old history stays
  in the Docker volume until `uninstall -purge`).
- The directory is `~/.config/factoryd/temporal` whatever `XDG_CONFIG_HOME`
  says: the server is one per machine. Two commands starting it at once take
  turns (a lock in that directory), and the log is emptied at a start when it
  is over 50 MB.
- Web UI: http://localhost:8233. gRPC: `localhost:7233`.

### The default address

- Temporal is the default. `quickstart`, `worker` and a single-ticket
  run dial `localhost:7233`; if nothing answers, they install and start the
  pinned server (the first start downloads it, behind a spinner, up to 2
  minutes), then print "Temporal started at ...". If it cannot start, they
  print one line saying why and the run halts.
  `FACTORYD_AUTOSTART=0` neither starts nor auto-selects it: an address must
  then be given with `-temporal-address`, or the command is refused.
- `worker` forwards the address it settled on to every ticket it builds (each
  ticket runs as a `RunWorkflow`). An explicit address is used as given. An
  unreachable explicit server halts the run ([`USAGE_REFERENCE.md`](USAGE_REFERENCE.md#temporal-repository-owners-observing)).
- `factoryd doctor` fails its Temporal check when Temporal is unreachable
  (builds need it); `doctor -fix` starts it.
- The server binds its frontend (7233) and Web UI (8233) on `127.0.0.1`
  only: the frontend takes workflow signals with no authentication, so no
  other machine reaches it. From another machine, forward the ports over ssh
  (`ssh -L 7233:127.0.0.1:7233 -L 8233:127.0.0.1:8233 <host>`).

### Requests under the worker

`factoryd worker` drives every request of one data dir. Each request is one
`RequestWorkflow` (workflow id `factoryd-request-<queue id>-<request id>`);
`request.json` stays the source of truth and the workflow keeps no request
state of its own.

| What | How it runs |
|---|---|
| One step of a request (a drafting job, the plan, one ticket's build, one PR poll) | One `AdvanceRequest` Activity, which saves `request.json` itself; a step that changes the state is followed by the next at once |
| Model jobs and builds | The jobs task queue, at most `max_parallel_jobs` at once across all requests (default 2); everything else runs on an uncapped light queue. Both are named after a random id kept in `<data-dir>/worker-queue-id` |
| A ticket's build | Its own `RunWorkflow` (workflow id = run id), started by that step |
| Waiting on you (`spec_review`, `plan_review`, `resume_review`) | The workflow sleeps; a reminder goes out every `-hitl-reminder-interval` |
| Your decision (`approve`, `reject`, `retry`, `cancel`, send back; CLI or console, except amend scope, which is CLI only) | Saved to `request.json`, then a wake signal ends the wait. With no worker running the decision is still saved; a running worker retries a wake that failed within a minute, and a worker started later wakes it at its start |
| `pr_review` | The PR is read at most once per `-pr-poll-interval` |
| A build on a repository another build holds alone | Gives its job slot back and retries every 30 s |
| A step whose worker stops (no heartbeat for 2 minutes), or a worker restarted mid-build | The request goes to `resume_review`; nothing reruns on its own (below) |
| A `provider_quota` wait whose refusal carries the meter's reset time | Resumed by the factory a minute after that time, checked at that moment by the request's own poll |
| A `sandbox_launch`, `model_unavailable` or `dependency_fetch` wait | Resumed by the factory 5 minutes after the wait began, checked at that moment by the request's own poll, and only while the wait is younger than an hour: an older one (a worker that was down, a wait left over an install) waits for you. At most one automatic resume per request for each of two kinds, this one and a provider's limit reset: a later wait of a kind already spent waits for you |

### A lost step waits for a human

Temporal never reruns a lost step on its own. A step lost because its
`factoryd` process stopped or went quiet (laptop sleep, a crash, a lost
worker), or that lost the Temporal server (a stall of up to about 90 s loses
nothing; a longer one parks the request once as `temporal_unreachable`, or as
`worker_lost` when the server timed the step out first),
or whose sandbox never started its command (it could not be
created, or came up with no worker container), halts its run, and a build
keeps its worktree. A command that started and then hung or was cut off
ran: that is an ordinary halt. Neither is a verdict on the work, so a corrective or
PR-review round that ends this way uses none of `review_corrective_rounds`
or `max_review_rounds`. A request run by
`factoryd worker` then waits in `resume_review` (a reminder at every
`-hitl-reminder-interval`) for one of three decisions:

```text
step gives no verdict (worker lost, sandbox not started, route not serving)
        |
        v
run halted or left quarantined, worktree kept   request -> resume_review
        |
        +-- factoryd retry <id>               continue the build from the last
        |                                      completed round (fresh agent session +
        |                                      short handoff); keep a build that had
        |                                      finished and run only the gates and the
        |                                      review again; or rerun a lost drafting /
        |                                      planning step
        +-- factoryd retry -from scratch <id> rebuild the ticket, reaping the kept worktree
        +-- factoryd cancel <id>               withdraw it: a running step stops, its worktree is reaped
```

`factoryd retry` of a `resume_review` build runs only when no sandbox container of the lost run
is alive and the worktree is on the run's branch at (or descended from) the
HEAD its round state recorded; otherwise it is refused and only
`-from scratch` or `cancel` remain. A resumed run adopts the kept worktree,
lowers its token and cost ceilings by what the lost run spent, and reruns every gate
on the final commit as usual.

| Situation | What happens |
|---|---|
| Lid closed or Mac asleep mid-build | The step is lost when its heartbeat stops: the worker puts the request in `resume_review`. An idle Mac does not sleep mid-build (`caffeinate`); on Linux `systemd-inhibit` holds sleep and idle the same way |
| `factoryd stop -force`, `kill -9`, crash, reboot (`worker`) | The request building it enters `resume_review` at the next `worker` start; `factoryd retry <id>` continues it |
| A build lost with its process (halted as above, or `factoryd` stopped with SIGTERM) | A request's run keeps its worktree and branch, flagged `kept_for_resume`, until a human decides (`retry`, `retry -from scratch`, `cancel`, or `retry` of a halted request reaps it); its containers are still removed. `factoryd -resume-worktree-of <run-id>` starts a run that adopts the kept worktree and continues from its round state. A build that had returned before a later step was lost left no round state in the worktree (it is removed, with the build's evidence file moved to the run's directory as `BUILD_EVIDENCE.json`, before any review works there): its resume starts at round 1 on the kept files |

Repository-owner runs (`-repository`) and what to look at in the
Temporal Web UI are in
[`USAGE_REFERENCE.md`](USAGE_REFERENCE.md#temporal-repository-owners-observing).

## The sandbox runtime: OpenShell gateway and meter

Every worker container is created by the
[OpenShell](https://github.com/NVIDIA/OpenShell) gateway (0.1.2, images
pinned by digest), not by `docker run`.

```text
  factoryd --mTLS--> gateway --Docker--> worker (no network)
                        |                    |
                        | credential         | only route out
                        v                    v
                   credential store     supervisor --> model upstream
                                             |
                                             v
                                           meter (token and cost ceilings, ledger)
```

| Part | What it is | Where |
|---|---|---|
| Gateway | Creates and deletes sandboxes, holds each route's credential | Container `buildgate-openshell-gateway-1`, `127.0.0.1:17670` on the Docker VM (health on `:17671`) |
| Supervisor | One per sandbox; the worker's only route out; admits the route's upstream, path and model executables; opens the TLS connection of every model call | Started by the gateway with each worker, from the pinned image, or on a network that re-signs TLS from `buildgate-openshell-supervisor:ca-<hash>`, built from it with that network's CA |
| Meter | buildgate's own service; counts each run's tokens and cost and refuses a request past a ceiling | Container `buildgate-openshell-meter-1`, `127.0.0.1:17672`; ledgers in `~/buildgate/meter-ledgers/` |
| Stack files | Compose file, gateway config, client certificate | `~/.config/factoryd/openshell/` |

| Task | Command |
|---|---|
| Start both | `factoryd doctor -fix` (needs `meter_image`, which `make install` writes); `worker` and a single-ticket run start them when they do not answer, unless `FACTORYD_AUTOSTART=0` |
| Check | `factoryd doctor`: images present, gateway healthy, gateway config has TLS and mTLS on, meter healthy, meter runs the configured image (the one recorded in `~/.config/factoryd/openshell/meter-image` at its last start is `meter_image`); on a network that re-signs TLS, also that the supervisor trusts its CA |
| Stop | `factoryd stop -all`; refused while a request or sandbox is active, because a gateway restart starts every sandbox's command again. `factoryd doctor` says which build each sandbox belongs to |
| Pull the pinned OpenShell images | `make openshell-images` (part of `make install`) |
| Apply a new `meter_image` (`make install` built another meter) | `factoryd doctor -fix`: it stops the gateway and the meter and starts them from `meter_image`, unless a request is building or a sandbox exists; `make install` ends with it |
| Apply changed stack files after an upgrade | `factoryd stop -all`, then `factoryd doctor -fix`: a gateway that already answers is not recreated |

The gateway container sees your home directory read-only, because it
refuses a bind whose source it cannot see and a build binds its
repository's `.git`. A repository outside your home directory cannot be
built.

What changes for a build:

- The worker has no network interface on any step. A model-backed step
  reaches exactly its route's upstream; the registry proxy and compose
  services are reached by address.
- The worker resolves no service name. A service whose clients reconnect
  to an address the server advertises (a Kafka broker, a Redis cluster, a
  MongoDB replica set) must be reached through a port the compose file
  publishes, on a listener that advertises `localhost:<published port>`:
  the worker's `localhost` forwards every published port. Reached at its
  `BG_SERVICE_<NAME>` address instead, the first connection succeeds and
  the one to the advertised name fails (`connect: permission denied`).
- The route's credential is checked against the gateway's copy before each
  launch and pushed when it has changed; the
  worker holds a placeholder. A token that expires before the step's time
  budget ends refuses the launch.
- A `credential_mode: github-copilot` route sends the stored GitHub login
  token as its bearer token (it does not expire during a step); the meter
  writes the client headers the Copilot API requires.
- If the gateway restarts during a build, the worker's command is not run a
  second time: the step is recorded lost and the request waits in
  `resume_review` ([A lost step waits for a human](#a-lost-step-waits-for-a-human)).

## Other ways to run

| Want | Do |
|---|---|
| Durable, retryable execution on Temporal | Every build runs on it (`worker`, a single-ticket run, `live-smoke`): Temporal at `localhost:7233`, installed and started by factoryd when it is down (`factoryd doctor -fix` does the same by hand). If it cannot start the run halts; with `FACTORYD_AUTOSTART=0` an address must be given with `-temporal-address`. See [Temporal](#temporal-what-runs-every-build) |
| A different harness for one request | `factoryd submit -harness execution=<name> ...` (within `roles.execution.allowed_harnesses`) |
| Per-repo defaults | Commit `.factory.yml` |
| Prove the pipeline end to end before merging pipeline changes | `make live-smoke` (real Docker, real model route, a few minutes) |
| Unit and lint checks | `make verify` (Go), `make console-test` (console). CI runs only `make verify` on a pull request — run the rest yourself |

## Troubleshooting

| Symptom | Cause | Fix |
|---|---|---|
| A request is `halted` with `<state> expired: no decision in <duration> (review_gate_expiry)` | No one approved or rejected the spec, plan or lost step within the session config's `review_gate_expiry`; nothing failed | `factoryd retry <id>` returns it to the same review with a fresh clock (the draft is not redone). `approve` and `reject` refuse until then. Set `review_gate_expiry: 0` (the default) for gates that wait for ever |
| A ticket quarantined after several rounds, and an earlier round was the better one | Each round's commit is kept under `refs/buildgate/rounds/<id>/t<ticket>/r<n>` in the target repository | `factoryd rounds <id>` lists them; `factoryd retry -from <n> <id>` rebuilds on a new branch at that round (refused once the ticket's branch was pushed: close the pull request first) |
| The console on this machine shows **Gate token needed** | `serve` requires tokens (`service install -require-tokens`) and this browser holds no console token yet | `factoryd console -open`. If it prints `no console token file`, the install predates the console token: `factoryd service install -force -require-tokens` writes one, then rerun `factoryd console -open` |
| Halt naming a path that "does not appear to share ... into its containers" | The macOS Docker VM doesn't share `/private/tmp` (or anything outside `$HOME`) | Use a repo path, a session config `data_dir` and workspace under `$HOME` |
| A run log says `buildgate: the worker cannot write /scratch` (the step exits 95) or `permission denied` under `/scratch` | The worker image predates the per-launch scratch volume, or a custom image lacks `/scratch` owned by `65532:65532` with mode `770`; the launch fails at the worker's setup | Rebuild the image: `make install`. A profile that pins an image of its own (a project or toolchain image) keeps it through `make install`: rebuild that image on the new worker image and re-point its `sandbox_image`. `factoryd doctor` reports the active image as `a new scratch volume is writable by the worker`, and every other profile's as `profile <name>: its sandbox_image can run this factoryd's worker`; a baseline that halts on it says the worker image predates this factoryd, not that the verify command fails |
| A command in a build fails with `no space left on device` | Docker's data disk in the VM is full: each build's per-launch scratch volume holds its Go caches (a large Go build's can approach 4 GiB), and images and build cache share the disk. `factoryd doctor` warns on `Docker disk has room for <N> builds` when the free space of the sandbox image's container root (Docker's data filesystem on overlay2) is under 4 GiB per parallel build | Free Docker space (`docker builder prune`, `docker image prune`; `factoryd doctor -fix` reclaims leftover scratch volumes) or grow the VM's disk, or lower `max_parallel_jobs` |
| A step ends `signal: killed`, or several containers die at once | The Docker VM ran out of memory and the kernel killed a container: `max_parallel_jobs` builds of up to `sandbox_memory` each add up to more than the VM has. `factoryd doctor` warns on `memory limits: max_parallel_jobs <N> × sandbox_memory <X> within Docker's memory` (limits, not measured use) | Lower `max_parallel_jobs` or `sandbox_memory` in the session config, or give the VM more memory (buildgate's VM: `colima stop -p buildgate && colima start -p buildgate --memory <GiB> --activate=false`, keeping 6 GiB of the Mac free; another colima VM: `colima stop && colima start --memory <GiB>`; Docker Desktop: Settings > Resources; native Linux: the host's memory) |
| `doctor` fails `Temporal (localhost:7233)` with `is server <version> and buildgate runs 1.32.0` or `is the retired Docker stack` | Something other than buildgate's pinned server answers on 7233: Docker Temporal containers an earlier install left (they come back with the VM), or a dev server of yours | `factoryd doctor -fix` removes the earlier install's containers and starts the pinned server; with a build running it refuses and names it (their history is not migrated: that build ends in `resume_review`), so wait, or add `-force`. Stop a server of your own first |
| `Temporal not available (... not healthy at localhost:7233 within 2m0s; see ~/.config/factoryd/temporal/temporal.log)`, or `doctor` warns `Temporal is not supervised` | The server did not come up (read the log: a busy port 7233 or 8233, a database on a full or network disk), or no launchd or systemd user manager took it (a shell under `su`, an ssh login without a session), so it runs detached and will not restart after a crash or reboot | Fix what the log names and rerun `factoryd doctor -fix`. For the warning: log in to a session with a user service manager, `factoryd stop -all`, then `factoryd doctor -fix` installs the service |
| `doctor` fails `buildgate's containers run only in docker context colima-buildgate`, or its health rows pass while builds reach an old gateway | The gateway, meter, `factoryd-local-registry` or a Docker Temporal an earlier install left still runs in another colima VM, which colima may forward their host ports (17670-17672, 5050, 7233) from | The row's fix: `docker --context <ctx> update --restart=no <names> && docker --context <ctx> stop <names>`, then `factoryd doctor -fix` ("Move an existing install into buildgate's VM"); Temporal's history there is not moved |
| buildgate uses the wrong Docker VM: its containers, images or runs are in another colima profile, or appear after `colima start -p <other>` | The session config sets no `docker_context`, so buildgate follows the docker CLI's current context, which another colima start or `docker context use` moved | Add `docker_context: colima-buildgate` to the session config (`factoryd doctor -fix` creates that VM), or the context you want; `make install` to rebuild the images in it. `factoryd doctor` refuses to run while `DOCKER_HOST` or another `DOCKER_CONTEXT` is exported: unset it |
| `factoryd doctor` warns `N leftover scratch volume(s) of finished runs` | A factoryd was killed before it removed a launch's `bg-scratch-<sandbox>` volume | `factoryd doctor -fix` removes the volumes of runs that are no longer in flight |
| Every launch fails with `Landlock probe child exited with status 1` or `the worker command did not start within 2m0s of its release`, while `doctor` shows the gateway and meter healthy | Docker's VM has no Landlock or AppArmor (Docker Desktop), or colima shares `~/buildgate` over `9p`, whose permission bits keep the sandbox's user out | `factoryd doctor`'s "Docker can run sandboxes" row names the first; for either, run Docker in colima with `sshfs` or `virtiofs` mounts, not `9p` ("Data directory and colima") |
| New flags rejected, fewer `doctor` checks, odd old behaviour | A stale `factoryd` earlier on `PATH` | `which -a factoryd`; run the fresh build by full path or fix `PATH` |
| `factoryd doctor` reports a Copilot model-list HTTP 401/403, or `doctor -list-models` says `copilot models request: upstream returned status 401/403` | Copilot's token exchange succeeded, but its model catalog rejected the request; the configured model ID was not checked | Confirm the signed-in GitHub account has Copilot access and its organization allows model access, then retry `factoryd doctor -list-models`. If access is confirmed and the error persists, contact the organization admin or GitHub Support. Don't change the model ID based only on this error. |
| Halt says the factoryd process running this build stopped mid-run | A `worker`'s `factoryd` process was stopped or lost | A request waits in `resume_review`: `factoryd retry <id>`; a single-ticket run is started again |
| Request is in `resume_review`: "the factoryd worker stopped while the ... step ran" | The `worker` running that step stopped (stop, crash, reboot, sleep); such a step is never retried automatically (only a step that never got to the work, or a `provider_quota` wait with the provider's reset time, is resumed by the factory, at most once per request for each of the two) | `factoryd retry <id>` continues it (a build from its last completed round), `factoryd retry -from scratch <id>` rebuilds the ticket, `factoryd cancel <id>` drops it |
| Request is in `resume_review`: "the sandbox of the ... step could not be started, so the step never ran" | The sandbox runtime could not create the step's sandbox or it came up with no worker container, on every launch the step is allowed (`-verify-max-attempts`; a build: `-build-app-max-attempts`). Nothing ran and the work was not judged | The run's halt reason has the runtime's error; fix it (`factoryd doctor -fix`), then `factoryd retry <id>`. A ticket build continues in its kept worktree and a PR-review round is started again. A corrective round before the pull request keeps no worktree: `factoryd retry -from scratch <id>` |
| Request is in `resume_review`: "a package registry could not be reached while the ... step ran, so its command's failure says nothing about the work" | The step's command (verify, the baseline verify, the full suite or a repository gate) failed, was run a second time and failed again, and both times the registry proxy had requests its registry did not serve (unreachable, timed out or a 5xx). No model was called for the second run and the work was not judged | The step's logs in the run directory show what could not be fetched (the second run's ends in `.attempt<n>.log`). Once the registry (or your mirror, the `registry_proxy_*_upstream` session-config keys) answers again: `factoryd retry <id>`, or `factoryd retry -from scratch <id>` to rebuild the ticket |
| Request is in `resume_review`: "Docker's disk had no room left while the ... step ran, so its command's failure says nothing about the work" | Either a launch was refused before its command started because Docker's data filesystem had under 2 GiB free, or the step's command (verify, the baseline verify, the full suite or a repository gate) failed with under 1 GiB free after it exited and most of the space already gone before it started. The factory reads the free space from the meter container, not from the command's output; no second run was made and the work was not judged | Free space in the Docker VM (`docker system df`, `docker system prune`; `docker volume ls` shows leftover `bg-scratch-` volumes, which `factoryd doctor -fix` removes), then `factoryd retry <id>`, or `factoryd retry -from scratch <id>` to rebuild the ticket |
| Request is in `resume_review`: "the kernel killed a process of the ... step for want of memory before any work was built on it, so its command's failure says nothing about the work" | The baseline verify (the verify command on the untouched base commit, before any build) failed in a sandbox whose worker container Docker reports as having had a process killed for want of memory (`State.OOMKilled`). A later step killed the same way is not this: it is a failure of the work, the build is told the kernel killed a process of that step, and it is not run again | Raise the sandbox's memory (`sandbox_memory`, USAGE_REFERENCE) or the Docker VM's, then `factoryd retry <id>`, or `factoryd retry -from scratch <id>` to rebuild the ticket |
| Run or request halted: `halted before the build: baseline verify failed: <test> ...; the ticket names none of them` | The verify command fails on the untouched repository: the command is wrong for this repo or image (a test needs a program the image lacks, a plugin is not installed), or the repo's default branch is red. No model call was made | Run the command in the worker image yourself, fix it, and build again: [Baseline verify](#baseline-verify-the-verify-command-runs-before-the-build). If the ticket is meant to make those tests pass, name them in the ticket |
| Run or request halted: `halted before the build: baseline verify passed, but the command leaves <path> and N more outside the ticket's Allowed-Files` | The verify command (or a `setup:` command) writes files the repository does not ignore, and the factory commits what it leaves, so every build would be quarantined by `diff_scope`. No model call was made | Add those paths to the repository's `.gitignore`, or make the command remove them: [Baseline verify](#baseline-verify-the-verify-command-runs-before-the-build) |
| Run or request halted: `halted (operator finding): .factory/ cannot be mounted read-only: ...` | Every sandbox that runs a repository command mounts `.factory/` read-only as the commit `.factory.yml` was read from holds it. The directory at that commit, or the worktree's entry of that name, has a shape the mount cannot carry: the worktree lacks the directory, it is a file or a symlink, another spelling (`.Factory`) exists, or the committed directory holds a symlink or a submodule | Fix what the sentence names (USAGE_REFERENCE, "The `.factory/` directory"), commit, then `factoryd retry <id>` |
| A gate or the verify command fails with `Read-only file system` under `.factory/` | A repository command writes into `.factory/` (a cache, a report, `chmod +x`) | Write to a gitignored directory or `/tmp`; commit the executable bit instead of setting it at run time |
| Quarantine names a gate but not why it failed | Nothing wrong — the triage sentence quotes the first compile/test failure line from that gate's log | Read the run's full log for the rest |
| `submit` or a single-ticket run refuses: `<repo> has no AGENTS.md committed at its root`, `AGENTS.md at HEAD of <repo> is empty` or `... is not a regular file`, or `<repo> is not a git checkout with a commit at HEAD`; `doctor -target-repo` fails its `AGENTS.md for <repo>` row; the console's New request form and the MCP `submit_request` tool answer with the same line | The repo's root `AGENTS.md` is missing, empty, only in the working tree, or a symlink. It is read from git at `HEAD`, by that exact name, as a regular file | Run `factoryd doctor -target-repo <repo> -fix` (or `quickstart`): it drafts the missing `AGENTS.md` and `.factory.yml` in the planning-role sandbox and, on your approval, opens a pull request; merge it and run the command again. Or give your coding agent the prompt the message prints (Quick start has it) and commit the file |
| `onboarding refused: ...` from `quickstart` or `doctor -fix` | Before any model call: the checkout has uncommitted changes to tracked files, `HEAD` is detached, `gh` is not signed in, or a branch `buildgate/onboarding` exists locally or on `origin` | Do what the line says (commit or stash, check out a branch, `gh auth login`, or delete the branch with the command it prints), then run it again |
| `onboarding refused: no verify command was given or detected, the drafting model proposed none that can be used ...` or `onboarding refused: the candidate .factory.yml ... names no verify_command` | No verify command was given or detected, and the drafting model proposed no usable one (the line before says why); the repository has no Makefile `verify:` target to fall back to | Run it again to ask the model again (a candidate drafted in the refused run is removed); for a candidate kept from an earlier run, add `verify_command: "<the command that runs its tests>"` (and any `setup:` it needs) to it; or, from `quickstart`, pass `-verify-command` |
| Onboarding ends with `baseline check failed` and no pull request | The verify or full-suite command fails in the sandbox on the onboarding commit, and the setup agent did not run or none of its revisions passed (the line before says why and names each failed check's log directory). Nothing was pushed; the local branch `buildgate/onboarding` is deleted (kept, with the commands to delete it, only when you moved it or a worktree has it checked out) and the check's logs are under `<data dir>/baseline-checks/` | Fix `verify_command` or `full_suite_command` (edit the candidate by deleting `<data dir>/onboarding/<repo key>/`, or commit your own `.factory.yml`), and run it again |
| Onboarding stops with `the committed files differ from what you approved` or `the candidate files changed after you approved them` | A candidate file changed between your approval and the commit. Nothing was committed; the branch, if made, is removed | Run it again and read the new diff |
| A run halts at its project-bootstrap preflight | The ticket lacks `## Goal`, `## Required changes`, `## Verification` or `## Commit`, or has them out of order (the record under `<data-dir>/project-checks/` names which) | Fix the ticket and run it again; `-skip-project-check` skips the preflight |
| `factoryd doctor` warns the release policy denies every PR unconditionally | `release_max_files_changed`/`release_max_changed_lines` is `0` or `release_rollback_plan` is empty | Add all three to `config.yml` (`quickstart` writes them into a fresh config automatically) |
| Status shows "accepted, awaiting pull request" | Every ticket's build was accepted but no PR exists (`-open-pull-request=false`, a release-policy denial, or the PR failed to open: a failed push is tried three times, 15 s and 45 s apart, before the request halts) | Merge the branch by hand, or `factoryd retry <id>` — re-opens just the PR if the release decision now allows it, otherwise rebuilds. When the reason names commits "not on origin", the repository had local commits under the run's base that no gate checked: push or drop them first. `factoryd doctor -target-repo` warns about them before a run |
| Status shows a starred state and `waiting for a job slot (all <n> in use), #<k> in line` (one slot: `queued behind <id>`) | `wait.kind` `job_slot`: this request hasn't started yet; every job slot (`max_parallel_jobs`) is held, by builds, drafting jobs or `pr_review` passes | Nothing to do — it starts once a slot frees. Raise `max_parallel_jobs` if the wait is routine and the machine has room |
| Status shows a starred state and `ticket <n>/<m> waits: ticket <k>'s branch ...` | `wait.kind` `stacked_ticket`: the earlier ticket's branch on origin is not at the commit of its current PR-head run (a commit the factory did not push), or its pull request or branch could not be read | Put the branch back at the named commit, or wait for the read to succeed; the worker checks again every PR poll interval. The request stays `building` and builds nothing meanwhile |
| Status shows a starred state and `waiting for the repository (another build holds it), <duration>` | `wait.kind` `repository`: this request's build needs the repository alone (a corrective round on an existing branch, a non-isolated build) and another build holds it. A build that found it held gives its slot back and retries every 30 s; a build or `pr_review` pass that was already running waits inside its slot | Nothing to do — it starts once the other build ends; `factoryd status` shows which requests are building |
| Status shows a starred state and `waiting in the repository queue: behind <n> run(s) on <repository>` | `wait.kind` `repository_queue`: runs submitted for one repository run in order, and this one is behind others | Nothing to do — it starts when the runs ahead end |
| Status shows a starred state and `waiting for the model host: queued behind <run>` | `wait.kind` `model_host`: the model route is a single-instance local host (`model_host_concurrency`) and another job holds its slot | Nothing to do — it starts when that job ends. Raise `model_host_concurrency` only if the host serves more than one request at a time |
| Status shows a starred state and `waiting for a sidecar slot: queued behind <run>` | `wait.kind` `compose_slot`: this run's compose file launches sidecars (Postgres, Kafka, Redis) and `compose_services_concurrency` of them already run | Nothing to do — it starts when a sidecar run ends |
| Status shows a starred state and `no worker is running; this request waits for one` | `wait.kind` `no_worker`: a request in a job state (`submitted`, `spec_drafting`, `planning`, `building`) and no fresh worker heartbeat | `factoryd doctor`; `factoryd restart` starts the worker. The request resumes by itself once one runs |
| A quarantine reads `<gate> fails the same way on the base commit <sha>, so no build can fix it` | The gate's command fails on the commit the ticket started from, before any build changed a file, with the same exit code and the same output as on the build's result (elapsed times and addresses aside): the command, the image or the repository is broken, not the build. No corrective build was started | Fix the gate's command (`.factory.yml`, or its flag) or the repository on the base branch, then `factoryd retry <id>`. Running the command on a clean checkout of the base branch shows the same failure; the rerun's own output is the `base_check` `log_path` in `run.json` |
| Spec/plan draft timed out or failed | Model slow/unreachable, or a malformed draft | `factoryd retry <id>` (spec halt) or `factoryd reject -reason "..." <id>` (plan review) |
| Runs stall with no error | A local/private model host is single-instance; `internal/modelhost` serializes callers automatically. Likewise only `compose_services_concurrency` runs at a time have compose sidecars | `factoryd watch`/console show a `model_host_lock` or `compose_services_lock` `waiting` line naming the holder |
| Containers left behind after killing a run | The process died before cleanup | `docker ps`, then `docker rm -f` only the `factoryd-*` containers |
| Run refuses at startup: "git credential preflight: ..." | The target repo's git config declares a credential helper, a fixed HTTP header, or a URL with embedded userinfo — a sandboxed worker's read-only git mount would expose it | Remove the offending key from the repo's own git config; keep credential helpers outside the mounted tree |
| `factoryd worker`, `doctor -fix` or a launch says `refusing to run sandboxes on this Docker (<backend>; ...)` | The Docker CLI reaches a backend sandboxes do not run on (Docker Engine on a Linux host, Docker Desktop, Docker Desktop for Linux, rootless, `userns-remap`, the snap, podman, WSL2, or one `factoryd` cannot name) | Run Docker in colima (`colima start`, then `docker context use colima`), on Linux as on a Mac |
| `service install` on Linux warns `this user does not linger` | Without linger, systemd starts the user's units at the first login and stops them at the last logout, so nothing builds at boot or with nobody logged in | Run `sudo loginctl enable-linger $USER` once (it needs an administrator); the installed units then start at boot |
| `service install` on Linux says `no systemd user manager answers` | The shell came from `su` or `sudo -u`, which start no user manager | Log in as that user directly (ssh or a desktop session) and rerun |
| `quickstart` or `console -open` on Linux says `no graphical session here` | An ssh login or a server has no browser to open | Open the printed link; from another machine, forward the port first: `ssh -L 8090:127.0.0.1:8090 <host>` |
| `gh auth status` fails with "no oauth token found" in an ssh session on a Mac | An ssh session cannot read the login keychain that holds the GitHub login; a process started from that session gets the same answer | Check `gh auth status` in the session that starts `worker`. If it fails, start `worker` and `serve` in the desktop login session: a terminal there, or launchd agents (`factoryd service install`) |
| A build fails: "sandbox runtime: ... run `factoryd doctor -fix`" | The OpenShell gateway or the meter is not running (a reboot, a colima restart, `stop -all`) | `factoryd doctor -fix` starts both; `worker` and a single-ticket run start them too unless `FACTORYD_AUTOSTART=0` |
| `doctor`, `doctor -fix`, `worker` or a run reports `port N is published by container ...` | Another container in the Docker VM publishes one of the stack's ports (`17670`, `17671`, `17672`); the gateway shares the VM's network, so it cannot bind | Stop that container or publish it on another host port, then `factoryd doctor -fix` |
| `doctor` warns `every sandbox belongs to a running build`; or `stop -all`, `uninstall` or `doctor -fix` reports `openshell: not stopped, in use by sandbox bg-...` with no build running | A build's `factoryd` process was lost and no `worker` has started on that run's data dir since (a profile that was deleted, a data dir used once), so nothing removed its sandbox. The warning names the run and the data dir | `factoryd doctor -fix` halts the run, puts its request in `resume_review`, ends that request's workflow and deletes the sandbox, and prints what it did. It leaves, and names, a run it could not halt (Temporal unreachable), a data dir whose `worker` holds its lock (stop that worker, then run it again) and a sandbox it cannot match to a run; for one in a data dir outside every profile and deeper than four levels under `~/buildgate`, point a session config's `data_dir` at it and run `factoryd doctor -config <that config> -fix`; for one whose data dir was deleted, `factoryd doctor -fix -remove-sandbox <name>` deletes it and its run's registry-proxy and compose containers, networks and volumes, after the other `-fix` repairs (refused for a sandbox a known run started, whose data dir doctor can see, or whose labels another sandbox shares; two runs of one ticket in that deleted data dir can share the gateway's cut labels, and both runs' resources go) |
| `doctor` warns `OpenShell meter runs the configured image` | `make install` built a new meter image and wrote it to `meter_image` while the gateway and the meter were answering, and a stack that answers is not recreated; or the stack was started with no record of its meter's image | `factoryd doctor -fix` stops the gateway and the meter and starts them from `meter_image`. It leaves them running while a request is building or a sandbox exists: run it again when those builds have finished |
| A request halts with `model route error: Connection error.`, or `doctor` warns `OpenShell supervisor trusts this network's CA` | The network re-signs TLS (a corporate proxy such as Zscaler) and the gateway was started before `make install` recorded its CA, so the sandbox's supervisor refuses the model upstream's certificate | `factoryd doctor -fix` builds the supervisor image that trusts the CA and restarts the gateway (not while a build is using it), then `factoryd retry <id>` |
| A launch is refused: "credential expires at ..." | The route's token (`~/.codex/auth.json`) expires before the step's time budget ends | Run any `codex` command to refresh it, then `factoryd retry` |
| `make` in the worker fails every recipe with "Operation not permitted" | Your own worker image carries a stock GNU make; OpenShell's sandbox denies the set-id calls it makes | Build the image on buildgate's worker image (`make project-sandbox-image`), whose make is built without `posix_spawn` |
| A request halts with `was accepted but the pull request could not be opened: git push ...: fatal: could not read Username for 'https://github.com'` | The worker runs in a session that cannot use the GitHub login. An ssh session on a Mac cannot read the login keychain, where `gh auth login` keeps the token, so a worker started over ssh builds and then cannot push; on Linux, a systemd unit or an ssh session usually has no unlocked keyring either | `factoryd doctor` warns `worker's GitHub login` for such a worker, and the worker says so when it starts. On a Mac, start it from a desktop terminal or with `factoryd service install`; on Linux, `gh auth login --insecure-storage` once, then `factoryd restart`. Then `factoryd retry <id>` opens the pull request with no rebuild |
| A change you installed has no effect on a request's builds | The worker was started before the install: it runs every build in its own process, with the code it started with | `factoryd doctor` warns `worker runs this factoryd`; `factoryd restart` (`make install` runs it, unless a request was building) |
| `factoryd restart` ends with `not running after restart (state = spawn scheduled, last exit reason = OS_REASON_CODESIGNING ...)`, or `factoryd doctor` fails `worker service running` or `serve service running` | A launchd job's executable was rewritten in place (a copy over the installed file keeps its inode), so macOS kills its respawn. `make install` builds beside the binary and renames it over, so it does not do this | `factoryd restart` registers the job again (bootout, bootstrap) and checks it runs; if it still does not, `factoryd service install -force`. A unit that failed under systemd shows its result in the same message: `systemctl --user status factoryd-worker.service` |
| A build fails on `<module>: 404 Not Found`, `could not read Username for 'https://github.com'` or `unrecognized import path` for a company module | The module is private, and either this machine's Go settings do not mark it so (no `go modules:` line in the run's log) or the host could not fetch it (a `go modules: N left out` line names it) | `go env -w GOPRIVATE=<its path prefix>` and make your own `go mod download` of the repository work on this machine, then `factoryd retry <id>` ([USAGE_REFERENCE.md § Private Go modules](USAGE_REFERENCE.md#private-go-modules)) |
| `no request matches "<id>" in <data dir> (profile <name>)` for a request you submitted | The request was recorded in another data dir: `factoryd status -all-profiles -all` lists every profile's requests. Every command that resolves a data dir prints `data dir: ... (source: ...)` first (`status`: its `profile:` line, the source with `-v`), and a `note:` when `data` in the current directory holds records it is not using. Usual causes: the request was submitted before the config had a `data_dir` (commands then used `data` in the directory they ran in), or with an explicit `-data-dir` | Set `data_dir:` in the session config to the folder that holds the request (the `note:` line prints it), then `factoryd restart` |
| A quarantine reads `canonical_verify failed: ...; it passed inside the build (round N)` | The build ran the verify command in its own container and it passed; the same command then failed in a fresh container. Usually the build left something outside the repository that the command needs (it installed a package the command does not install, wrote a cache or a file under `$HOME`), or the verify command fails on the repository as it is (a missing test dependency or tool in the worker image). Run the command on a clean checkout, fix it (`-verify-command`, `.factory.yml`), then resubmit. A flaky test that names one to three failures is already run once more before the quarantine (USAGE_REFERENCE.md, "A failed verify that looks flaky"); one that still fails: `factoryd retry <id>` |
| A build is quarantined at `canonical_verify` with `go.mod requires go >= X (running go Y; GOTOOLCHAIN=local)`, or the wrong Python runs | The repository declares a toolchain version the sandbox image lacks and no image was derived for it: `FACTORYD_AUTOSTART=0` is set, or the image does not report its versions | Unset `FACTORYD_AUTOSTART`, or build the project's image yourself; `factoryd doctor -target-repo <repo>` says which applies ([USAGE_REFERENCE.md § Project toolchains](USAGE_REFERENCE.md#project-toolchains)); then `factoryd retry <id>` |
| A run stops at start with `sandbox image: build the image with this repository's toolchains: ...` | The image for the repository's declared Go, Python, Java/Maven or Ruby/Bundler could not be built: the toolchain image did not pull (for a pinned Ruby, no official `ruby:<version>-<codename>` image exists), the configured image has no C compiler for Ruby, the local registry is not running, or buildgate's build scripts do not work on that Python | The message ends with the reason. A pull or registry failure: fix it (`make install` starts the registry) and `factoryd retry <id>`. A Python the scripts fail on cannot run a build |
| A build is refused: `compose_services_worker_env ... names the service ... as a host` | The worker joins no network and resolves no service name | Read `BG_SERVICE_<NAME>` (an address) in the target repo instead |

What each command does, the flags used most, session-config keys,
model-route setup, the `.factory.yml` reference, and request-driver internals:
[`USAGE_REFERENCE.md`](USAGE_REFERENCE.md).
