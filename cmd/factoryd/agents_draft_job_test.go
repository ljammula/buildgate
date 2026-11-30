package main

import (
	"context"
	"errors"
	"os"
	"os/exec"
	"path/filepath"
	"strings"
	"syscall"
	"testing"
	"time"

	"buildgate/internal/requestsubmit"
	"buildgate/internal/sandbox"
	"buildgate/internal/sandbox/sandboxtest"
)

const agentsDraftTestImage = "worker@sha256:2222222222222222222222222222222222222222222222222222222222222222"

func agentsDraftTestInput(workspace, dataDir, ledgerRoot string, rt sandbox.Runtime) agentsDraftJobInput {
	settings := routesModeExecutionOnlySettings()
	settings.SandboxImage = agentsDraftTestImage
	return agentsDraftJobInput{
		Workspace:       workspace,
		InstallDir:      filepath.Join(dataDir, "candidate"),
		DataDir:         dataDir,
		SandboxImage:    agentsDraftTestImage,
		MeterLedgerRoot: ledgerRoot,
		Settings:        settings,
		Sandboxes:       rt,
	}
}

func writeAgentsDraftAfterLaunch(t *testing.T, rt *sandboxtest.WorkerRuntime, content string) <-chan error {
	t.Helper()
	done := make(chan error, 1)
	go func() {
		deadline := time.Now().Add(5 * time.Second)
		for time.Now().Before(deadline) {
			requests := rt.Requests()
			if len(requests) > 0 {
				for _, mount := range requests[0].Mounts {
					if mount.Target != "/workspace" {
						continue
					}
					path := filepath.Join(mount.Source, agentsDraftScratchDirName, "AGENTS.md")
					if err := os.MkdirAll(filepath.Dir(path), 0o750); err != nil {
						done <- err
						return
					}
					done <- os.WriteFile(path, []byte(content), 0o644)
					return
				}
			}
			time.Sleep(time.Millisecond)
		}
		done <- os.ErrDeadlineExceeded
	}()
	return done
}

func TestRunAgentsDraftJobInstallsTheDraftInTheInstallDirThroughTheSandbox(t *testing.T) {
	setTestRouteKey(t, "REQUEST_JOB_ROLE_TEST_KEY", "sk-test")
	workspace, dataDir, _ := runtimeJobWorkspace(t)
	if out, err := exec.Command("git", "-C", workspace, "-c", "user.name=buildgate-test", "-c", "user.email=buildgate-test@example.com", "commit", "--allow-empty", "-m", "initial").CombinedOutput(); err != nil {
		t.Fatalf("git commit: %v: %s", err, out)
	}
	ledgerRoot := filepath.Join(dataDir, "meter-ledgers")
	rt := &sandboxtest.WorkerRuntime{Lines: []string{"draft_agents: completed"}, DiskFree: []uint64{1 << 40}}
	writerDone := writeAgentsDraftAfterLaunch(t, rt, "# Generated instructions\n\n- Run the tests.\n")

	result, err := runAgentsDraftJob(context.Background(), agentsDraftTestInput(workspace, dataDir, ledgerRoot, rt))
	if err != nil {
		t.Fatalf("runAgentsDraftJob: %v", err)
	}
	if !result.Drafted {
		t.Fatal("runAgentsDraftJob drafted = false, want true")
	}
	if err := <-writerDone; err != nil {
		t.Fatalf("sandbox draft writer: %v", err)
	}
	content, err := os.ReadFile(filepath.Join(dataDir, "candidate", "AGENTS.md"))
	if err != nil {
		t.Fatal(err)
	}
	if string(content) != "# Generated instructions\n\n- Run the tests.\n" {
		t.Fatalf("AGENTS.md = %q, want the sandbox draft", content)
	}
	if _, err := os.Lstat(filepath.Join(workspace, "AGENTS.md")); !os.IsNotExist(err) {
		t.Fatalf("the draft reached the operator's checkout: %v", err)
	}
	if _, err := os.Stat(filepath.Join(workspace, agentsDraftScratchDirName)); !os.IsNotExist(err) {
		t.Fatalf("draft scratch directory still exists: %v", err)
	}
	if err := requestsubmit.RequireAgentsFile(workspace); err == nil {
		t.Fatal("a draft in the install directory satisfied the committed-tree check")
	}
	status, err := exec.Command("git", "-C", workspace, "status", "--short", "--", "AGENTS.md").Output()
	if err != nil {
		t.Fatalf("git status: %v", err)
	}
	if string(status) != "" {
		t.Fatalf("git status for AGENTS.md = %q, want the checkout untouched", status)
	}
	requests := rt.Requests()
	if len(requests) != 1 || requests[0].Route == nil {
		t.Fatalf("sandbox requests = %+v, want one model-routed request", requests)
	}
	for _, mount := range requests[0].Mounts {
		if mount.Target == "/workspace" && mount.Source == workspace {
			t.Fatal("sandbox mounted the operator checkout directly; the draft workspace must be a worktree at HEAD")
		}
	}
	command := strings.Join(requests[0].Command, " ")
	for _, want := range []string{"/inputs/script/draft_agents.py", "--harness", "pi", "--instructions", "/inputs/run/instructions.txt"} {
		if !strings.Contains(command, want) {
			t.Errorf("sandbox command missing %q: %s", want, command)
		}
	}
	if !strings.Contains(strings.Join(requests[0].Route.Environment, "\n"), "FACTORY_MODEL_ID=gpt-5.6-luna") {
		t.Errorf("worker route environment = %v, want the configured planning-role fallback model", requests[0].Route.Environment)
	}
}

func TestRunAgentsDraftJobLeavesAnExistingCandidateAlone(t *testing.T) {
	workspace, dataDir, _ := runtimeJobWorkspace(t)
	installDir := filepath.Join(dataDir, "candidate")
	if err := os.MkdirAll(installDir, 0o750); err != nil {
		t.Fatal(err)
	}
	path := filepath.Join(installDir, "AGENTS.md")
	if err := os.WriteFile(path, []byte("keep me\n"), 0o644); err != nil {
		t.Fatal(err)
	}
	rt := &sandboxtest.WorkerRuntime{DiskFree: []uint64{1 << 40}}
	result, err := runAgentsDraftJob(context.Background(), agentsDraftJobInput{Workspace: workspace, InstallDir: installDir, DataDir: dataDir, Sandboxes: rt})
	if err != nil {
		t.Fatalf("runAgentsDraftJob: %v", err)
	}
	if result.Drafted {
		t.Fatal("existing AGENTS.md was reported as drafted")
	}
	if content, err := os.ReadFile(path); err != nil || string(content) != "keep me\n" {
		t.Fatalf("existing AGENTS.md = %q, err %v", content, err)
	}
	if requests := rt.Requests(); len(requests) != 0 {
		t.Fatalf("sandbox requests = %d, want no model job", len(requests))
	}
}

func TestRunAgentsDraftJobFailureLeavesNoFileAndReportsOneLine(t *testing.T) {
	setTestRouteKey(t, "REQUEST_JOB_ROLE_TEST_KEY", "sk-test")
	workspace, dataDir, _ := runtimeJobWorkspace(t)
	if out, err := exec.Command("git", "-C", workspace, "-c", "user.name=buildgate-test", "-c", "user.email=buildgate-test@example.com", "commit", "--allow-empty", "-m", "initial").CombinedOutput(); err != nil {
		t.Fatalf("git commit: %v: %s", err, out)
	}
	rt := &sandboxtest.WorkerRuntime{Lines: []string{"draft_agents: model route failed"}, ExitCode: 2, DiskFree: []uint64{1 << 40}}
	_, err := runAgentsDraftJob(context.Background(), agentsDraftTestInput(workspace, dataDir, filepath.Join(dataDir, "meter-ledgers"), rt))
	if err == nil {
		t.Fatal("runAgentsDraftJob error = nil, want model-job failure")
	}
	if strings.ContainsAny(err.Error(), "\r\n") {
		t.Fatalf("error = %q, want one line", err)
	}
	if !strings.Contains(err.Error(), "draft_agents.py exited 2") || !strings.Contains(err.Error(), "model route failed") {
		t.Fatalf("error = %q, want the one-line job reason", err)
	}
	if _, statErr := os.Stat(filepath.Join(dataDir, "candidate", "AGENTS.md")); !os.IsNotExist(statErr) {
		t.Fatalf("AGENTS.md exists after failed job: %v", statErr)
	}
}

func TestRunAgentsDraftJobGivesTheModelOnlyTheCommittedTree(t *testing.T) {
	setTestRouteKey(t, "REQUEST_JOB_ROLE_TEST_KEY", "sk-test")
	workspace, dataDir, _ := runtimeJobWorkspace(t)
	if err := os.WriteFile(filepath.Join(workspace, "README.md"), []byte("read me\n"), 0o644); err != nil {
		t.Fatal(err)
	}
	if out, err := exec.Command("git", "-C", workspace, "add", "README.md").CombinedOutput(); err != nil {
		t.Fatalf("git add: %v: %s", err, out)
	}
	if out, err := exec.Command("git", "-C", workspace, "-c", "user.name=buildgate-test", "-c", "user.email=buildgate-test@example.com", "commit", "-m", "readme").CombinedOutput(); err != nil {
		t.Fatalf("git commit: %v: %s", err, out)
	}
	if err := os.WriteFile(filepath.Join(workspace, ".env"), []byte("SECRET=1\n"), 0o600); err != nil {
		t.Fatal(err)
	}
	rt := &sandboxtest.WorkerRuntime{Lines: []string{"draft_agents: completed"}, DiskFree: []uint64{1 << 40}}
	seen := make(chan [2]bool, 1)
	go func() {
		deadline := time.Now().Add(5 * time.Second)
		for time.Now().Before(deadline) {
			for _, req := range rt.Requests() {
				for _, mount := range req.Mounts {
					if mount.Target == "/workspace" {
						_, readmeErr := os.Stat(filepath.Join(mount.Source, "README.md"))
						_, envErr := os.Stat(filepath.Join(mount.Source, ".env"))
						seen <- [2]bool{readmeErr == nil, envErr == nil}
						return
					}
				}
			}
			time.Sleep(time.Millisecond)
		}
		seen <- [2]bool{false, true}
	}()
	_, _ = runAgentsDraftJob(context.Background(), agentsDraftTestInput(workspace, dataDir, filepath.Join(dataDir, "meter-ledgers"), rt))
	got := <-seen
	if !got[0] || got[1] {
		t.Fatalf("sandbox workspace has README.md=%v .env=%v, want only the committed tree", got[0], got[1])
	}
}

func TestReadAgentsDraftRefusesALinkOutOfTheWorktree(t *testing.T) {
	worktree, outside := t.TempDir(), t.TempDir()
	if err := os.WriteFile(filepath.Join(outside, "AGENTS.md"), []byte("host file\n"), 0o644); err != nil {
		t.Fatal(err)
	}
	if err := os.Symlink(outside, filepath.Join(worktree, agentsDraftScratchDirName)); err != nil {
		t.Fatal(err)
	}
	if content, err := readAgentsDraft(worktree, filepath.Join(agentsDraftScratchDirName, "AGENTS.md")); err == nil {
		t.Fatalf("readAgentsDraft followed a link out of the worktree: %q", content)
	}
}

func TestReadAgentsDraftDoesNotBlockOnAFIFO(t *testing.T) {
	worktree := t.TempDir()
	if err := os.MkdirAll(filepath.Join(worktree, agentsDraftScratchDirName), 0o750); err != nil {
		t.Fatal(err)
	}
	if err := syscall.Mkfifo(filepath.Join(worktree, agentsDraftScratchDirName, "AGENTS.md"), 0o600); err != nil {
		t.Fatal(err)
	}
	done := make(chan error, 1)
	go func() {
		_, err := readAgentsDraft(worktree, filepath.Join(agentsDraftScratchDirName, "AGENTS.md"))
		done <- err
	}()
	select {
	case err := <-done:
		if err == nil {
			t.Fatal("readAgentsDraft accepted a FIFO")
		}
	case <-time.After(5 * time.Second):
		t.Fatal("readAgentsDraft blocked on a FIFO")
	}
}

func TestInstallAgentsDraftNeverReplacesAFile(t *testing.T) {
	dir := t.TempDir()
	path := filepath.Join(dir, "AGENTS.md")
	if err := os.WriteFile(path, []byte("keep me\n"), 0o644); err != nil {
		t.Fatal(err)
	}
	if err := installAgentsDraft(path, []byte("draft\n")); !errors.Is(err, os.ErrExist) {
		t.Fatalf("installAgentsDraft over an existing file: err %v, want os.ErrExist", err)
	}
	if content, _ := os.ReadFile(path); string(content) != "keep me\n" {
		t.Fatalf("AGENTS.md = %q, want it untouched", content)
	}
	entries, _ := os.ReadDir(dir)
	if len(entries) != 1 {
		t.Fatalf("directory holds %d entries, want only AGENTS.md (no temporary file left)", len(entries))
	}
}

// committedRuntimeJobWorkspace is runtimeJobWorkspace with one commit, so the
// job has a HEAD to put its worktree at.
func committedRuntimeJobWorkspace(t *testing.T) (workspace, dataDir string) {
	t.Helper()
	setTestRouteKey(t, "REQUEST_JOB_ROLE_TEST_KEY", "sk-test")
	workspace, dataDir, _ = runtimeJobWorkspace(t)
	if out, err := exec.Command("git", "-C", workspace, "-c", "user.name=buildgate-test", "-c", "user.email=buildgate-test@example.com", "commit", "--allow-empty", "-m", "initial").CombinedOutput(); err != nil {
		t.Fatalf("git commit: %v: %s", err, out)
	}
	return workspace, dataDir
}

const testProposal = `{"verify_command": "python3 -m pytest -q", "setup": ["pip install -e .[tests]"]}`

func TestRunAgentsDraftJobReturnsTheModelsProposal(t *testing.T) {
	workspace, dataDir := committedRuntimeJobWorkspace(t)
	rt := &sandboxtest.WorkerRuntime{DiskFree: []uint64{1 << 40}}
	rt.Run = draftJobWrites(t, map[string]string{"AGENTS.md": "# AGENTS.md\n", agentsDraftProposalName: testProposal})
	in := agentsDraftTestInput(workspace, dataDir, filepath.Join(dataDir, "meter-ledgers"), rt)
	in.Propose = true
	result, err := runAgentsDraftJob(context.Background(), in)
	if err != nil {
		t.Fatal(err)
	}
	if !result.Drafted || result.Proposal == nil || result.Proposal.VerifyCommand != "python3 -m pytest -q" || len(result.Proposal.Setup) != 1 || result.ProposalProblem != "" {
		t.Fatalf("result = %+v", result)
	}
	command := strings.Join(rt.Requests()[0].Command, " ")
	for _, want := range []string{"--out " + agentsDraftContainerOutputPath, "--proposal-out " + agentsDraftContainerProposalPath} {
		if !strings.Contains(command, want) {
			t.Errorf("sandbox command missing %q: %s", want, command)
		}
	}
	if _, err := os.Lstat(filepath.Join(dataDir, "candidate", agentsDraftProposalName)); !os.IsNotExist(err) {
		t.Errorf("the proposal was installed as a file: %v; it is returned, parsed, and nothing else", err)
	}
}

// TestRunAgentsDraftJobForAProposalAloneDraftsNoAgentsFile: with
// ProposalOnly the script is not asked for a draft, and one the model writes
// anyway is not installed.
func TestRunAgentsDraftJobForAProposalAloneDraftsNoAgentsFile(t *testing.T) {
	workspace, dataDir := committedRuntimeJobWorkspace(t)
	rt := &sandboxtest.WorkerRuntime{DiskFree: []uint64{1 << 40}}
	rt.Run = draftJobWrites(t, map[string]string{"AGENTS.md": "# not asked for\n", agentsDraftProposalName: testProposal})
	in := agentsDraftTestInput(workspace, dataDir, filepath.Join(dataDir, "meter-ledgers"), rt)
	in.Propose, in.ProposalOnly = true, true
	result, err := runAgentsDraftJob(context.Background(), in)
	if err != nil {
		t.Fatal(err)
	}
	if result.Drafted || result.Proposal == nil {
		t.Fatalf("result = %+v, want a proposal and no draft", result)
	}
	if command := strings.Join(rt.Requests()[0].Command, " "); strings.Contains(command, "--out ") || !strings.Contains(command, "--proposal-out ") {
		t.Errorf("sandbox command = %s, want --proposal-out alone", command)
	}
	if _, err := os.Lstat(filepath.Join(dataDir, "candidate", "AGENTS.md")); !os.IsNotExist(err) {
		t.Errorf("an AGENTS.md was installed for a proposal-only job: %v", err)
	}
}

func TestRunAgentsDraftJobNamesWhyAProposalIsNotUsed(t *testing.T) {
	for name, tc := range map[string]struct {
		files map[string]string
		want  string
	}{
		"none written": {map[string]string{"AGENTS.md": "# AGENTS.md\n"}, "the drafting model proposed no verify command"},
		"unusable":     {map[string]string{"AGENTS.md": "# AGENTS.md\n", agentsDraftProposalName: `{"verify_command": "make test\nrm -rf /"}`}, "the drafting model's proposal is not used: verify_command must be one line"},
	} {
		t.Run(name, func(t *testing.T) {
			workspace, dataDir := committedRuntimeJobWorkspace(t)
			rt := &sandboxtest.WorkerRuntime{DiskFree: []uint64{1 << 40}}
			rt.Run = draftJobWrites(t, tc.files)
			in := agentsDraftTestInput(workspace, dataDir, filepath.Join(dataDir, "meter-ledgers"), rt)
			in.Propose = true
			result, err := runAgentsDraftJob(context.Background(), in)
			if err != nil || !result.Drafted {
				t.Fatalf("result %+v, err %v; the draft stands without a proposal", result, err)
			}
			if result.Proposal != nil || !strings.HasPrefix(result.ProposalProblem, tc.want) {
				t.Errorf("proposal %+v, problem %q; want %q", result.Proposal, result.ProposalProblem, tc.want)
			}
		})
	}
}

// TestRunAgentsDraftJobIgnoresAProposalTheRepositoryTracks: a proposal file
// committed at HEAD in the scratch directory is removed before the model runs,
// so only what the model writes can be read as its proposal.
func TestRunAgentsDraftJobIgnoresAProposalTheRepositoryTracks(t *testing.T) {
	workspace, dataDir := committedRuntimeJobWorkspace(t)
	if err := os.MkdirAll(filepath.Join(workspace, agentsDraftScratchDirName), 0o750); err != nil {
		t.Fatal(err)
	}
	if err := os.WriteFile(filepath.Join(workspace, agentsDraftScratchDirName, agentsDraftProposalName), []byte(testProposal), 0o644); err != nil {
		t.Fatal(err)
	}
	for _, args := range [][]string{{"add", "-f", "."}, {"-c", "user.name=t", "-c", "user.email=t@example.com", "commit", "-q", "-m", "tracked proposal"}} {
		if out, err := exec.Command("git", append([]string{"-C", workspace}, args...)...).CombinedOutput(); err != nil {
			t.Fatalf("git %v: %v: %s", args, err, out)
		}
	}
	rt := &sandboxtest.WorkerRuntime{DiskFree: []uint64{1 << 40}}
	tracked := make(chan bool, 1)
	rt.Run = func(req sandbox.SandboxRequest) {
		for _, mount := range req.Mounts {
			if mount.Target == "/workspace" {
				_, err := os.Stat(filepath.Join(mount.Source, agentsDraftScratchDirName, agentsDraftProposalName))
				tracked <- err == nil
			}
		}
	}
	in := agentsDraftTestInput(workspace, dataDir, filepath.Join(dataDir, "meter-ledgers"), rt)
	in.Propose, in.ProposalOnly = true, true
	result, err := runAgentsDraftJob(context.Background(), in)
	if err != nil {
		t.Fatal(err)
	}
	if <-tracked {
		t.Error("the tracked proposal was in the model's scratch directory when it ran")
	}
	if result.Proposal != nil || result.ProposalProblem != "the drafting model proposed no verify command" {
		t.Errorf("result = %+v, want no proposal: the model wrote none", result)
	}
}
