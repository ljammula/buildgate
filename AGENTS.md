# AGENTS.md

Instructions for any AI coding agent (Claude Code, GitHub Copilot, Codex,
or similar) working in this repository.

## What this is

`buildgate` is an unattended agent factory: it takes a ticket +
spec and drives a coding agent through a sandboxed build/verify loop to
an accepted, mergeable state — with merge and deploy staying permanently
human-gated by design, not a milestone still to reach. Go orchestration
daemon (`factoryd`, `cmd/factoryd` + `internal/*`), a React + TypeScript
operator console (`console/`), and vendored build scripts
(`agent/pi/`).

Read [`README.md`](README.md) first for the real architecture, what is
live-proven, and the known limits. This file is agent-operating instructions
only — it does not restate that content.

## Current state

- Release tags are `vX.Y.Z` (latest `v0.0.25`); `main` may be ahead of it.
  The status table and known limits are in [`STATUS.md`](STATUS.md),
  summarised in README's "Status" and "Known limits" sections — update both
  in the same PR as a change that alters either.
- Deliberately not built (don't add them): automatic merge/deploy, a
  host-execution path, a second worker launcher selectable by flag or config, runtime plugin loading, backward-compatibility shims
  for retired flags or config keys (delete them and update the docs).

## Before changing anything here

This repo enforces its own safety properties on itself. Two files are
**normative**, not descriptive, and are checked mechanically:

- [`safety-contract.md`](safety-contract.md) — trust boundaries, threat
  model, invariants SC-001–SC-023, the full run state graph. A change
  that weakens an invariant needs a new contract review, not a quiet
  code edit.
- [`CLAIMS.md`](CLAIMS.md) — every normative claim mapped to the test
  that enforces it.

`internal/claims/safety_contract_test.go` and
`internal/claims/claims_test.go` parse both files structurally (required
section headers, exact `SC-NNN —` invariant lines, exact `` `ready ->
slice_running` `` -style transition bullets in the first, the run state
graph's equal to `run.Transitions()` in `internal/run`, every
backtick-wrapped `` `TestXxx` `` name resolving to a real Go test in the
second, every row's status one of Enforced/Partial/Pending, one Invariants
row per `SC-NNN`). `make test` then fails unless every test an Enforced row
names passed in that run: a live-only or skipped test belongs in a Partial
row. If you edit either doc, keep those exact tokens intact — add
prose or diagrams around them, don't reformat the checked lines/rows
themselves. Same story for `containment-matrix.md`
(`internal/claims/containment_matrix_test.go` requires exact
`| Filesystem |`-style table rows).

If a change you're making touches sandboxing, network egress, credential
handling, worker containment, or the release/merge gate, read the
relevant row in `safety-contract.md`'s trust-boundary table and
`containment-matrix.md` first. This is the one part of the repo where
"looks like it works" is not the bar — a regression here is a real
security boundary, not a bug.

## Repo layout

| Path | What it is |
|---|---|
| `cmd/factoryd/` | The daemon's CLI entry points and subcommands (the dispatch table is `subcommands`, `cmd/factoryd/main.go`) |
| `cmd/factoryd-meter/`, `cmd/registry-proxy/`, `cmd/bg-forward/` | The three other binaries, each built into an image: the spend meter the OpenShell supervisor calls, the per-run package-registry proxy, and the forwarder that gives a worker's `localhost` the run's Compose sidecars |
| `internal/` | Go orchestration: run state machine, policy gates, sandbox launcher, Temporal workflows, evidence, release/kill-switch, request pipeline |
| `agent/pi/` | Vendored build-loop scripts (Python) that `factoryd` shells out to, for every harness: each job passes its role's `--harness pi\|codex\|copilot`, which selects the adapter in `scripts/harness_adapters.py`. Has its own `README.md` and test suite |
| `console/` | React + TypeScript operator console (Vite; Node 20+ and npm). Its own `README.md` is the module map and conventions |
| `check/` | The pull request check's GitHub Actions (SC-023): composite actions `checkout`, `run` (with `run.sh`) and `verdict`, the two workflow templates a repository copies, and `README.md`. Its tests are in `internal/prcheck` (`check_files_test.go`), which read these files; every `uses:` here is pinned to a full commit SHA |
| `internal/operatorskill/buildgate/SKILL.md` | The `buildgate` agent skill operators install with `factoryd install-skill`: an allowlist of `factoryd` commands their Copilot/Claude Code/Codex may run. Embedded in the binary, so it must match the CLI of the same commit |
| `doc/designs/` | Living design docs for shipped subsystems (e.g. the progress contract) |
| `scripts/` | What the `Makefile` targets run: the sharded test runner, install steps, and the live checks (`live-smoke.sh`, `live_round.py`). Their own tests are `scripts/tests/` (the `*-test` make targets). `scripts/validation/` has its own `README.md` |
| `testdata/fixtures/` | The small target repositories the live checks and integration tests build in. Not this module's source: the `internal/claims` scans of Go code skip every `testdata` directory. `TestNoPrivateNotesReferences` still reads every tracked file |
| `embed.go`, `docker-compose.openshell.yml`, `openshell-gateway.toml.tmpl` | The OpenShell stack files at the repository root, embedded in the binary (`embed.go`) so `factoryd` can start the gateway and meter from an installed binary. Temporal has none: `internal/hostcontrol/temporal.go` downloads the pinned `temporal` CLI and runs it as a launchd or systemd user service |
| `demo/`, `DEMO.md`, `assets/` | The demo page, recording and script README links to, and the brand images |
| `data/` | **Runtime state, not source.** Queue entries, run records, workspaces, tickets. Mostly gitignored; don't treat files under here as things to "clean up" as code |
| `dist/` | Build output, gitignored |

### Finding the code

Every package says what it is in its package comment, so the module prints
its own index:

```sh
go list -f '{{.ImportPath}}: {{.Doc}}' ./cmd/... ./internal/...   # one line per package
go doc ./internal/<package>                                       # the whole package comment
```

| Looking for | Start at |
|---|---|
| What a `factoryd` verb does | `subcommands` in `cmd/factoryd/main.go`, then its `<verb>Main` |
| A request's states and what moves it | `internal/request` (the record), `internal/requestdriver` (one step), `safety-contract.md`'s state graph |
| A run's steps | `RunWorkflow` in `internal/workflow/workflow.go`, then `activities_<phase>.go` |
| Why a run quarantined, halted or waits in `resume_review` | `internal/policy` (gates), `internal/triage` (the sentence), `internal/unresolved` (no-verdict causes) |
| A sandbox launch | `internal/sandbox` (the request), `internal/openshell` (the gateway), `containment-matrix.md` |
| Which Docker sandboxes run on, and the host's service manager | `internal/dockerbackend` (the backend, its refusals), `internal/hostcontrol/service.go` (launchd, systemd) |
| A session-config or `.factory.yml` key | `internal/sessionconfig`, `internal/projectconfig`, and the key tables in `USAGE_REFERENCE.md` |
| Preparing a target repository for BuildGate | `factoryd doctor -target-repo <repo>` reports root-marker matches and reviewable `.factory.yml` candidates, then runs the baseline check (`factoryd -baseline-check`: verify and full-suite commands in the sandbox, no model call); `factoryd content -show language-profile:<id>` shows compiled profile data. Profiles are advisory; `.factory.yml` remains the execution contract. See `doc/designs/language-profiles.md` for fields, limits, and the extension point |
| A console screen or API route | `console/README.md`'s module layout; the route in `internal/api` |
| A prompt a model job sends | `agent/pi/scripts/*.prompt.md`, and `agent/pi/README.md` |

Dated, closed-out planning/review docs (gap analyses, validation
run summaries, superseded plans) do not live in this repo. If you're
about to write a dated `plan-YYYY-MM-DD-*.md` or a one-off validation
record, keep it out of here. Don't cite such docs from code or docs
either: this repo is synced to places that can't read them, and
`TestNoPrivateNotesReferences` fails on a reference. State the reason
inline instead.

## Build, test, verify

Three separate toolchains, not unified under one command:

```sh
make verify        # Go: fmt-check, vet, go test -race ./...
make console-test   # console: cd console && npm ci && npm run check
python3 -m pytest agent/pi/tests/       # Python, agent/pi (every harness adapter)
```

`make checks` runs the three as one command (`CHECKS_LIVE=1` adds
`make live-smoke`): one after another on a machine the size of a 16 GiB Mac,
all at once when 32 GiB or more is free. `make live-smoke` sizes how many
fixtures it runs at a time the same way. Both read the machine each time;
`CHECKS_PARALLEL=0|1` and `LIVE_SMOKE_JOBS=<n>` in a machine's own environment
override them (`LIVE_SMOKE_JOBS=1` on a single-instance local model route).

Run whichever toolchain(s) your change actually touches. `make verify`
alone does not cover a console or Python change, and vice versa.
`.github/workflows/ci.yml` runs `make verify` (plus the live Docker
sandbox tests) on every pull request to `main`, on ubuntu-latest. It does
not run the console, Python or `scripts/` tests, so running `make ci`
yourself before claiming a change is done is still on you.

Test gotchas that have broken `main` before:

- Judge `go test`/`make verify` by exit status and the full `--- FAIL` list,
  never by a head-truncated grep of the output.
- `make verify` runs the slow packages (`cmd/factoryd`, `internal/sandbox`,
  `internal/workflow`: `SHARDED_PACKAGES` in `scripts/test-sharded.sh`) as
  shards, several processes of one test binary at once. The number of
  processes is read from the machine on each run: 2 on a 16 GiB Mac (both
  `cmd/factoryd`'s), up to half the cores where that much memory is free;
  `TEST_SHARDS=<n>` overrides. In those packages a fixture path, port or
  package global shared across tests needs a per-process name, or tests that
  swap it run sequentially. A test that starts a process waits for it to
  answer (30 s, `waitForServeHealthy`), never a couple of seconds: under many
  shards a start is slow. Processes are dealt to packages, and tests to
  shards, on each run from the measured seconds in `scripts/test-timings.txt`;
  a new test needs no entry, and `TEST_SHARDS_RECORD=1 make test` re-measures.
  The run fails if a test is in zero or two shards. On a memory-tight machine,
  `TEST_SHARDS_SEQUENTIAL=1 make verify` runs the shards one after another
  (slower, peak memory of one race binary).
- `make verify-live` fails loudly without Docker or the `temporal` CLI: it
  starts its own test Temporal server (below). On colima it roots scratch
  dirs under `~/buildgate` so the VM can see them.
- The `internal/claims` guards scan **tracked** files (`git ls-files`):
  `git add` a new file before running them. `TestNoPrivateNotesReferences`
  also rejects finding labels such as a capital letter plus a number unless
  the file is in its `ownLabelFiles`.
- Tests run builds through one test Temporal dev server, never the operator's
  `:7233` or an ambient `TEMPORAL_ADDRESS`. `scripts/test-sharded.sh` and
  `scripts/verify-live.sh` start it and export `FACTORYD_TEST_TEMPORAL_ADDRESS`;
  a bare `go test` of `cmd/factoryd` starts its own on first use
  (`sharedTemporalAddress`, `cmd/factoryd/temporal_testserver_test.go`), and
  one of `internal/workflow` skips its live tests unless that variable names
  a server (`dialTemporal`).
  Both launch it through `scripts/temporal-test-server.sh`, whose stdin is a
  pipe held by the launcher, so the server dies with its owner even on
  SIGKILL. Helpers pass `-temporal-address` explicitly (`factorydCommand`):
  `runTests` sets `FACTORYD_AUTOSTART=0` for every subprocess, under which a
  run with no address is refused. No test starts `worker` or `serve`
  on its own either; `newTestDeps` (`cmd/factoryd/deps_test.go`) gives every test fakes whose Temporal start, worker spawn and serve spawn refuse. A
  script that starts its own processes exports `FACTORYD_AUTOSTART=0` too.
- The integration tests build their `factoryd` with `-tags factorydtest`
  (`runTests`, `cmd/factoryd/integration_test.go`): that binary has no gateway runtime and launches
  workers through each test's fake `docker` script (`sandbox.Run`, kept only
  as this stand-in). No installed binary carries the tag. Code that must work
  in both takes the runtime as a value (`dp.sandbox.runtime()`, nil in the
  tagged build) and never branches on the tag itself. The gateway launch is
  unit-tested against `internal/sandbox/sandboxtest` and proven against the
  real gateway by `OPENSHELL_LIVE=1 OPENSHELL_LIVE_IMAGE=<worker ref> go test
  ./internal/openshell -run Live` (needs the running stack; an OpenShell
  upgrade repeats it with `OPENSHELL_LIVE_RESTART=1`).
- Known flakes that fail only under full-suite load and pass alone: the
  Temporal owner-signal tests (5 s timeouts),
  `TestIntegrationAPIStartedRunUsesServerConfiguredReleasePolicy`,
  `TestIntegrationTemporalTimeoutStillRecoversAttemptsFromCheckpoint`, and
  `TestTemporalLiveRepositoryOwnerWorkflowProcessesRunsInOrder`.
  Rerun the one test alone before calling a failure a flake.

## Where a change goes

| Change | Touch |
|---|---|
| A new harness | One adapter class in `agent/pi/scripts/harness_adapters.py`, one entry in `internal/harness/registry.go`, one image stage in `internal/sandbox/Dockerfile`, its model executables in the registry entry's `ModelBinaries` (the route's network policy admits the union across harnesses), recorded fixtures under `agent/pi/tests/fixtures/`, one `containment-matrix.md` row. No job-launch, sandbox-runtime or config-schema change |
| A reproduction runner (a toolchain whose held test files the factory runs: the challenger's, SC-022) | One `Runner` in `internal/reproduction` (path rule over its language profile's root markers, a host parse of its test IDs, the factory's command with the per-test timeout, the report classifier: for a tool that writes JUnit, `junitxml.Read` and `junitCaseKind` with its own problem reader and test-ID convention), added to its `runners` list, and its fixtures under `internal/reproduction/testdata/<runner>/`, recorded from real runs, with one table in `TestRunnerClassifiesEveryOutcome` (pass, fail, error, timeout, skipped, compile, missing). A helper the command loads is an embedded file under `internal/reproduction/helpers/`. No workflow change |
| A check one repository wants | That repository's `.factory.yml` `gates:` list, with no buildgate change. A fixed built-in gate for every repository is a safety-contract change: ask first |
| A plan-time check (a rule that can refuse a spec or a drafted plan before review) | The check beside `writeAndValidateDraftedTickets` (`internal/requestdriver/request_driver.go`) or in `internal/request`, and it must accept every case of `internal/requestdriver/testdata/plan_corpus` (real approved specs and plans; `TestRealApprovedPlansPassEveryPlanTimeCheck`, `TestRealApprovedPlansPassTheHandoverChecks`). A case it refuses is the check's bug: never edit or drop the case |
| An ecosystem fact a check or a suggestion needs (a root marker, version file, manifest, lockfile or test pattern) | Its profile in `internal/languageprofile` (`profiles`), read from there by the code that needs it: never a literal of its own (`TestEcosystemFactsLiveInLanguageProfile`). A new ecosystem is one profile |
| A toolchain a project can declare (a language, or another file that names its version) | Its detector and its satisfaction rule in `internal/toolchain` (`Detect`), its version line in `imageToolchainsScript` and `parseImageToolchains`, and how an image gets it: a case in `planProjectImage` and a stage before `toolchains` in `internal/sandbox/Dockerfile.project` (`cmd/factoryd/project_toolchains.go`). A build derives that image itself (`toolchainImageFor`, `cmd/factoryd/toolchain_image.go`), so the stage may copy from an official image and must take nothing from the repository. A runtime buildgate's own code runs on in the worker (Python: the build scripts; Node: the coding agents) is replaced only with a proof in the image build that buildgate still works on it. USAGE_REFERENCE's Project toolchains table |
| A command that reads the session config | Resolve it through the shared resolvers (`loadSettingsForConfig`, `resolveDataDirFromSessionConfig`, `resolveEffectiveConfigPath`), which apply `sessionconfig.ResolveArg` (a `-config` profile name) and `sessionconfig.ResolvePath` (`FACTORYD_PROFILE`, `active-profile`, defaults); never read `DefaultPaths` directly |
| A session-config key | `internal/sessionconfig`, validation test, `USAGE_REFERENCE.md`'s session-config table, and `quickstart` if new configs should write it |
| An MCP tool | One entry in `mcpTools` (`internal/api/mcp.go`) naming the `serve` route it replays, its argument type with a `route()` method (the MCP SDK derives the schema from it), the tool tables in `USAGE.md` and `safety-contract.md`'s "MCP endpoint", and `TestMCPToolsAreTheContractSet`. A tool that is not a read, or a route that must honour `mcpCaller`, is a safety-contract change: ask first. Never a tool for a gate decision |
| A CLI verb, flag or request state the operator skill names | `internal/operatorskill/buildgate/SKILL.md` in the same PR |
| A runtime dependency a command should start for itself | `internal/hostcontrol/autostart.go` (probe, start, wait behind `internal/spinner`, one-line reason on failure), honouring `FACTORYD_AUTOSTART`; it reaches the outside through a `deps` boundary method (`cmd/factoryd/deps.go`), whose fake default in `newTestDeps` (`deps_test.go`) must not leave the test process |
| A run input (a value a build needs from a flag or the session config) | Its flag in `newRunFlags` and its resolution in the `ticketRun` stage that owns it (`cmd/factoryd/run_ticket.go`); one field on `runOptions` (`run_options.go`), set in `ticketRun.dispatch` and read in `runOptions.workflowInput()` (`run_temporal.go`) into its `RunWorkflowInput` field (`internal/workflow/workflow_types.go`). If the worker must forward it to a request's ticket build, one argument in `BuildTicketRunArgs` (`internal/requestdriver/config.go`). Add the flag to `runInputGoldenFlags` and regenerate the goldens (`FACTORYD_UPDATE_GOLDEN=1 go test ./cmd/factoryd -run WorkflowInputFromFullFlagSet`): a field that does not reach the workflow leaves the golden unchanged, which is the sign it is mis-wired. `TestWorkerEndToEndRequestReachesAcceptedRun` covers the worker's argv |
| A workflow activity | The method on `Activities` in the `internal/workflow/activities_<phase>.go` file of its phase (prepare, build, verify, review, evidence, rollback, sandbox), its name constant in `workflow.go`, its input and result types in `workflow_types.go`, and its call in `RunWorkflow`. Version-marker rule: a call added to, removed from or reordered in `RunWorkflow` changes workflow history, so it goes behind `GetVersion` with a new change ID (as `requireIsolatedWorkspaceChange` and `keepWorktreeWhenLostChange` do); never reuse or renumber an ID, and add a replay test (`TestHistoryRecordedBeforeTheIsolationGuardReplaysUnchanged` is the pattern). Moving code between files changes nothing |
| A new external dependency (a process, binary or service the code calls) | One method on the boundary interface it belongs to in `cmd/factoryd/deps.go` (`host`, `forge`, `temporal`, `docker`), its real body as a method of `realHost`/`realForge`/`realTemporal`/`realDocker` beside the code that uses it, and its field and method on the fake in `deps_test.go`, with a default in `newTestDeps` that cannot leave the test process. Called from `internal/hostcontrol` or `internal/requestdriver`: also one method on that package's `Deps` interface and its one-line wrapper on `*deps` (`deps_hostcontrol.go`, `deps_requestdriver.go`). Pass `dp` down; never add a package-level function variable |
| An operator-visible behaviour | `USAGE.md` (walkthrough) or `USAGE_REFERENCE.md` (what a command does, keys); `README.md` if it changes what works or a known limit |
| A CLI flag | Its usage string, which is the flag's documentation: one or two plain sentences, at most 200 characters, about what it does for the person passing it, with no function, type or file name and no history (`TestFlagUsageIsShort`). A flag only the worker, `serve` or a test sets has a usage string beginning `internal: `, which keeps it out of `-h`, `factoryd help -json` and the usage docs. `USAGE_REFERENCE.md`'s "The flags used most" table holds at most 25 (`TestUsageReferenceFlagTableIsShortAndReal`): a new flag goes there only by replacing one, and is named in a section only where that section explains what it changes |
| A CLI command | Its entry in `commandCatalog` (`cmd/factoryd/help_catalog.go`: name, arguments, one-line summary, group, FlagSet), beside its line in `subcommands`; `factoryd help`, the command's `-h` and `factoryd help -json` print from the catalog (`TestCommandCatalogIsTheDispatchTable`). Its FlagSet ends with `finishFlags` |

## Module boundaries

`cmd/factoryd` wires, `internal/*` does the work, and no `internal` package
imports `cmd`. `internal/claims/imports_test.go` enforces the rows below
that name an allow-list.

| Package | What it does | Buildgate packages it may import |
|---|---|---|
| `cmd/factoryd` | Flags, session config, the commands, the single-ticket run path (`ticketRun` stages, `runOptions`), the worker; builds the real `deps` in `main` and passes it down | Any `internal/` package |
| `internal/hostcontrol` | Starts, finds and stops Temporal (a pinned `temporal` CLI under launchd or systemd), Colima, the worker and serve | Allow-list: the module root (the embedded OpenShell compose file), `consolelink`, `daemonheartbeat`, `sanitize`, `spinner`. Reaches the machine only through `hostcontrol.Deps` |
| `internal/requestdriver` | Advances a request one step: drafting, planning, ticket builds, corrective rounds, PR review | Allow-list: `api`, `codereview`, `consolelink`, `evidence`, `forge`, `handoff`, `notify`, `pathrule`, `policy`, `projectconfig`, `prorder`, `release`, `request`, `requestsubmit`, `run`, `runner`, `sandbox`, `sanitize`, `sessionconfig`, `ticketspec`, `unresolved`, `workflow`, `workspace`. Never `hostcontrol`. Reaches GitHub, git push and the build entry point only through `requestdriver.Deps` |
| `internal/workflow` | The Temporal workflows and activities of a build | No allow-list. Never `cmd`, and never `requestdriver`, which imports it |
| `internal/meter` | The spend meter the OpenShell supervisor calls for every model request (`cmd/factoryd-meter`): ceilings, sliding windows, pricing, per-format usage parsers, reasoning-effort ranking, each sandbox's usage ledger (`Account`, `Ledger`); also the route host pins and the host-side Copilot model listing and token exchange | Allow-list: its own generated `middlewarepb`. Imports no other buildgate package. `internal/claims/imports_test.go` enforces it |
| `internal/unresolved` | The closed set of causes for a step that ended with no verdict on the work (a lost worker, a sandbox that never started), and the operator's clause for each. A halted run records one as its `HaltReasonCode`, a request as `Resume.Cause`, a round as `Unresolved` | None: a leaf. A new cause is one constant and one table entry here, plus the one place that observes its fact |
| `internal/reproduction` | The decision over a held test file the factory runs (SC-022): the shape rules (`CheckPath`), the runner registry with each toolchain's command and report classifier (`For`, `Runner`), and the verdict over the factory's runs (`Decide`, `Recheck`). Runs no process and reads no file | Allow-list: `policy`, `sandbox`, `languageprofile` (each runner's profile markers and patterns), `junitxml`, `pathrule`. No `os` or `os/exec`: the workflow launches each run in a gate sandbox and passes the report in |
| `internal/pathrule` | The path matchers: a file against `allowed_paths` and `Allowed-Files` patterns, against test-file patterns, and against the CI definition paths | None: a leaf over the standard library, so a small binary can reuse it. `internal/claims/imports_test.go` enforces it |
| `internal/junitxml` | The generic reader of a JUnit XML report's test cases (`Read`) | None: a leaf over the standard library. `internal/claims/imports_test.go` enforces it |
| `internal/prcheck` | The pull request check's verdict (SC-023): reads the two legs' results as data (`ReadLeg`), applies the verdict rules (`Decide`, pure) and renders the evidence record, the comment and the status description | Allow-list: `pathrule`, `junitxml`, `languageprofile`, and the standard library only, so a CI job builds `cmd/prcheck` with no module download. `internal/claims/imports_test.go` enforces it |
| `cmd/prcheck` | The verdict binary of the pull request check: flags, reads the legs and the diff files, writes `evidence.json`, `comment.md`, `conclusion` and `description`; exits non-zero only on a usage error | Allow-list: `prcheck`, and the standard library only. `internal/claims/imports_test.go` enforces it |
| `internal/openshell` | The `sandbox.Runtime` over the OpenShell gateway: turns a `sandbox.SandboxRequest` into the gateway's sandbox spec, workload template and network policy, pushes a route's credential, and reads Docker's view of a sandbox's containers. The only package that imports the OpenShell Go SDK | Allow-list: `sandbox`. Reaches the gateway through the SDK's client interface, plus its own `RouteReadiness` interface for the one call the SDK lacks, and Docker through its own `Containers` interface. Its `Live` tests run only with `OPENSHELL_LIVE=1` against a running gateway |
| `internal/sandbox/sandboxtest` | A worker-like `sandbox.Runtime` for the tests of packages that launch through one | Allow-list: `sandbox`. Imported by tests only (`TestSandboxtestIsATestsOnlyPackage`) |
| `internal/hostcontrol/hostcontroltest` | The fake `docker` and `colima` on disk, a test CA and a worker heartbeat, for the tests of `hostcontrol` and of the commands that call it | Allow-list: `daemonheartbeat`. Never `hostcontrol`, whose in-package tests import it. Imported by tests only |
| `internal/requestdriver/requestdrivertest` | The request, run and resume fixtures (records on disk, stub runners for the model jobs and the ticket build, stand-ins for the resume checks) for the tests of `requestdriver` and of the commands that call it | Allow-list: `forge`, `handoff`, `release`, `request`, `requestdriver`, `run`, `testfixture`, `unresolved`, `workspace`. Never `cmd` or `hostcontrol`. A fixture that needs a `requestdriver.Deps` takes the caller's fake. Imported by tests only (`TestRequestdrivertestIsATestsOnlyPackage`) |

Rules for a new boundary:

- An interface goes where code crosses a process or host boundary (Docker, git, gh, Temporal, launchd, the clock) or where two packages meet. A helper with one implementation and no boundary stays a plain function.
- The consumer defines the interface, beside its use, with only the methods it calls.
- A dependency is passed in (a parameter or a struct field), never reached through a package variable.
- A fake is a small hand-written struct in a `_test.go` file; no mock framework.

`make verify` checks these design rules (`internal/claims`):

| Rule | Test | When it fails |
|---|---|---|
| A Go function has at most 25 decision points | `TestFunctionComplexityStaysWithinLimit` | Split the function. One already over the limit is listed in `internal/claims/testdata/complexity_baseline.txt` and may shrink, never grow |
| An ecosystem fact (a root marker, version file, manifest or test pattern) lives in its `internal/languageprofile` profile, and code elsewhere reads it from there | `TestEcosystemFactsLiveInLanguageProfile` | Read it from `languageprofile`. A file that still spells one is listed in `internal/claims/testdata/ecosystem_baseline.txt`, which may only shrink (`CLAIMS_UPDATE_ECOSYSTEM_BASELINE=1`) |
| No mock framework | `TestNoMockFrameworkIsImported` | Write a fake struct |
| A package's non-test files hold exactly one package comment, beginning `Package <name>` (a command: `Command <name>` or its name) | `TestEveryPackageHasOnePackageComment` | Say what the package does, in the present tense, in the comment above one file's `package` clause; put a blank line after any other file's header comment |
| Only listed packages import `os/exec` | `TestOnlyListedPackagesRunProcesses` | Run the process through an interface the caller declares, then add the package to `processRunningPackages` |
| No function assigns a package-level variable, its own package's or another's (an `init` function and a `sync.Once` body excepted) | `TestNoFunctionAssignsAPackageVariable` | Pass the dependency in as a parameter or a struct field. One already listed in `internal/claims/testdata/package_globals_baseline.txt` may shrink, never grow |
| The pull request check (`check/`, `cmd/prcheck/`, `internal/prcheck/`) holds at most `prcheckSizeCap` non-test lines | `TestPullRequestCheckStaysUnderItsSizeCap` | Make it smaller. A change that needs more raises the cap in the same pull request and says why |

One design rule has no single test, and is checked at review:

| Rule | Where it is kept | What follows from it |
|---|---|---|
| A check that reads prose advises at a review gate; it never refuses, re-drafts or rewrites. Only a check over structure refuses | `request.PlanReviewNotes`, `request.SpecReviewNotes` (`Request.ReviewNotes`); the mutation tests of `internal/requestdriver/plan_corpus_mutation_test.go` require every mutated real plan to reach `plan_review` | A rule that infers meaning from a spec's or a ticket's free text (a word list, a regexp over a sentence) returns a note: one line built from numbers, file names and ticket names, never the prose. A rule that refuses reads headings, header lines, numbers or file lists, and says which in its doc comment |

After splitting or moving a listed function, regenerate the baseline with
`CLAIMS_UPDATE_COMPLEXITY_BASELINE=1 go test ./internal/claims -run TestFunctionComplexityStaysWithinLimit`.
Its diff may only remove lines, lower numbers, or rename a moved function.
The package-variable baseline regenerates the same way, with
`CLAIMS_UPDATE_PACKAGE_GLOBALS_BASELINE=1 go test ./internal/claims -run TestNoFunctionAssignsAPackageVariable`.

`internal/hostcontrol`'s own tests are in the package, on `newFakeDeps` (`internal/hostcontrol/deps_test.go`) and the fixtures of `hostcontroltest`. The tests of it left in `cmd/factoryd` are those of a command on the way to it (`stop`, `doctor`, `service`, `worker`), and those of `QuickstartEnsureServe` and `QuickstartEnsureDaemon`, which need the real `ServeStartToken` and `WorkerServiceState` that `cmd/factoryd` implements.

`internal/requestdriver`'s own tests are in its external test package (`requestdriver_test`), on the `fakeDeps` of `deps_fake_test.go`, whose defaults refuse, and the fixtures of `requestdrivertest`. The tests of it left in `cmd/factoryd` are those of a command, the worker or a model job on the way to it (`retry`, `approve`, `reject`, `cancel`, `worker`, the spec and plan jobs, the real ticket build), which use the same fixtures.

Operator docs describe the current state only: no history, no "used to",
no PR-by-PR changelog (git log has it). Tables and lists over prose; flows as
plain-ASCII diagrams in `text` code blocks; paths as `~/`, never a
user-specific absolute path.

## Live validation

`make verify`, code review, and unit tests all validate logic in
isolation. None of them run inside a real sandbox launched by the
OpenShell gateway, against a real model route, with real git.
Passing review is evidence the *logic* is right; it is not evidence
the *pipeline* works.

**Before merging any change that touches the build loop, a policy gate,
the sandbox runtime (`internal/openshell`, `internal/meter`, the launch
path in `internal/sandbox`), or the request/review pipeline, run:**

```sh
make live-smoke
```

This drives `factoryd`'s real single-ticket run path, on Temporal by default (no drafting, no
human-approval gate — see `scripts/live-smoke.sh`'s own doc comment) end
to end against a small, fixed set of real tickets in fresh, disposable
clones of their target repos, and reports pass/fail — not a defect
count. It needs Docker, the OpenShell gateway and meter (`factoryd doctor
-fix` starts them) and a working model route (the same setup
`factoryd doctor` checks) and takes a few minutes; it is deliberately not
part of `make verify`.

A change to the install or first-run path (`make install`, `configure-images`,
`quickstart`, `doctor -fix`, session-config loading, the OpenShell stack start)
also needs the from-nothing run, because a machine that already works hides
every first-run bug (a retired config key, an image ref a rewrite drops, a
stack nothing started): back up `~/.config/factoryd` and `~/buildgate`, then
`factoryd uninstall -purge` (it clears the gateway's VM state too),
`make install`, and `factoryd quickstart` against a repo under `$HOME` (not
`/tmp`: the gateway sees only the home directory) until its first review gate. Follow
README's "A new Mac, start to finish" literally; anything you had to know that
it does not say is a bug in the docs or the code. Keep that section, USAGE.md's
Quick start and the troubleshooting tables in step with the change.

A change to compose services (`internal/composeservices`, the compose
lifecycle, or the `BG_SERVICE_*` worker wiring) also runs `make
live-compose`: one real todo-kafka-service ticket with its Postgres,
Kafka and Redis sidecars, which `live-smoke` deliberately omits.

A change to the Go module fetch (`cmd/factoryd/go_modules.go`), the registry
proxy's Go route (`internal/registryproxy`, `internal/sandbox/registryproxy*.go`)
or the worker's Go environment also runs `make live-private-module`: one real
ticket on `testdata/fixtures/private-module-go`, whose dependency is a module
only a file `GOPROXY` on the host has. It needs the registry proxy image built
from the same checkout (`make registry-proxy-image`, or `make install`).

A change to the install image or the `sandbox:` block (`internal/sandbox`'s
`install_*.go`, `internal/workflow/activities_install.go`, the restore in the
worker wrapper) also runs `make live-install-cache`: one real ticket four times
on `testdata/fixtures/install-cache-node`, which proves the image is built
once, reused, rebuilt on a lockfile change, and that an unapproved block is
refused before any sandbox.

A change to the PR-review pipeline (`internal/requestdriver/pr_review_driver.go`,
`internal/forge`'s review state, the round's addendum or replies) also runs
`make live-round`: one real pull request on `LIVE_ROUND_REPO`'s origin,
reviewed by a second `gh` account (`LIVE_ROUND_REVIEWER`, in the config's
`pr_trusted_authors`), which passes only when every review comment is
answered by a pushed commit within `max_review_rounds`. A change to the
restack of stacked tickets (`internal/requestdriver/restack.go`, the replay
run) runs it with `LIVE_ROUND_STACKED=1`.
A change to the challenger (SC-022: `internal/workflow/challenge_phase.go`,
`activities_challenge.go`, `internal/requestdriver/challenge_*.go`, the
challenger job) also runs `make live-challenge`: one real request on
`scripts/live-challenge/math-ops` with a worker on `LIVE_CHALLENGE_DATA_DIR`
and `roles.challenger` set. `live-smoke` drives the single-ticket path, where
no challenger exists, so only this fails when no challenger job ran.
`make live-round-results` prints the share of reviewer comments resolved
within the cap over the recorded runs; `scripts/live_round.py`'s doc comment
has the settings.

Track the goal here as **a live one-shot acceptance rate**, not
"spotless": what fraction of real tickets submitted through `factoryd`
reach an accepted, human-reviewable PR with zero manual intervention.
Record dated runs of the broader (not just the fast standing set)
validation set as dated write-ups kept outside this repo — a rising number over
successive runs is the signal this repository's pipeline is improving.

`factoryd stats` prints the same numbers per repository for the data dir
(one-shot acceptance rate, rounds to green, repeated failures, the checks that
quarantined runs; USAGE_REFERENCE's "Is it getting better"). It makes no model
call and gates nothing; run it before and after a change meant to move one of
those numbers, and compare like with like.

## Conventions

- Go 1.26, module `buildgate`. Follow existing package structure
  under `internal/` rather than introducing new top-level packages for a
  small feature.
- Normative docs (`safety-contract.md`, `CLAIMS.md`,
  `containment-matrix.md`) are dense and exact: the rule, its limits, the
  test that enforces it, and no account of how it was found (a `CLAIMS.md`
  row is the claim, its status and its tests; the contract holds the
  mechanism). README-style docs can be lighter.
- Don't add a way to run a coding-agent build outside the Docker sandbox
  (a host-execution mode, an "unsandboxed" flag/config, or similar
  escape hatch) — Docker containment is unconditional across every path
  by deliberate design. See `containment-matrix.md` and
  `safety-contract.md`'s trust-boundary table.
- Merge and deploy are permanently human actions. Don't wire a release
  `Decision` to an actual merge/deploy side effect — SC-001 forbids it by
  standing design, not as a gap to close.
