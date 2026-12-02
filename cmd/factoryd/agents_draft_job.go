package main

import (
	"context"
	"crypto/rand"
	"encoding/hex"
	"errors"
	"fmt"
	"io"
	"os"
	"path/filepath"
	"strings"
	"syscall"
	"time"

	"buildgate/internal/modelrole"
	"buildgate/internal/requestdriver"
	"buildgate/internal/requestsubmit"
	"buildgate/internal/run"
	"buildgate/internal/runner"
	"buildgate/internal/sandbox"
	"buildgate/internal/sanitize"
	"buildgate/internal/sessionconfig"
	wsisolation "buildgate/internal/workspace"
)

const (
	agentsDraftScriptName          = "draft_agents.py"
	agentsDraftScratchDirName      = ".factory-agents-draft"
	agentsDraftContainerOutputPath = "/workspace/" + agentsDraftScratchDirName + "/AGENTS.md"
	// agentsDraftContainerProposalPath is where the model writes its
	// factoryProposal, when one is asked for.
	agentsDraftContainerProposalPath = "/workspace/" + agentsDraftScratchDirName + "/" + agentsDraftProposalName
	agentsDraftTimeoutMinutes        = 10
	agentsDraftMaxBytes              = 1 << 20
	agentsDraftInterpreter           = "python3"
)

// agentsDraftJobInput is the doctor-specific subset of WorkerConfig. The
// drafting job remains a model job: the caller supplies the configured
// sandbox runtime, image, route settings and meter ledger root rather than
// giving this path a host-side model or command fallback.
type agentsDraftJobInput struct {
	Workspace string
	// InstallDir is where a successful draft is installed: a directory the
	// caller owns, never the repository.
	InstallDir      string
	DataDir         string
	SandboxImage    string
	MeterLedgerRoot string
	EgressCABundle  string
	Settings        sessionconfig.Settings
	Sandboxes       sandbox.Runtime
	// Propose also asks the model for a factoryProposal: the verify command
	// and setup commands of a .factory.yml that has no detected one.
	Propose bool
	// ProposalOnly drafts no AGENTS.md (the repository has one): the job is
	// run for its proposal alone.
	ProposalOnly bool
	// ProposalFeedback, when set, is why an earlier run of this job left no
	// usable proposal: the prompt then carries it, and asks again.
	ProposalFeedback string
}

type agentsDraftJobResult struct {
	Drafted bool
	// Proposal is the model's validated proposal, nil when none was asked
	// for or none is usable.
	Proposal *factoryProposal
	// ProposalProblem says, in one line, why a proposal asked for is nil.
	ProposalProblem string
}

// agentsDraftRepoRoot is the git top level of the -target-repo path, the
// directory whose HEAD the AGENTS.md check reads, so a subdirectory or a
// symlinked path drafts the root file the check looks for.
func agentsDraftRepoRoot(dp *deps, targetRepo string) (string, error) {
	top, err := dp.forge.gitToplevel(targetRepo)
	if err != nil {
		return "", fmt.Errorf("%s is not inside a git checkout: %w", targetRepo, err)
	}
	return filepath.EvalSymlinks(top)
}

// runAgentsDraftJob drafts the root AGENTS.md of the repository at
// in.Workspace (its git top level) in the sandbox and installs only a
// successful, non-empty draft in in.InstallDir; with in.Propose it also reads
// the model's factoryProposal, which it only parses and returns: nothing
// here runs a proposed command. The model works in a detached worktree
// at HEAD, as the spec draft job does: the committed tree a run reads, with
// no ignored or untracked file (an .env, node_modules) and no write to the
// operator's checkout. It writes to a scratch path in that worktree; the root
// file is created by this process only after the sandbox exits successfully,
// so a failed job leaves no AGENTS.md behind.
func runAgentsDraftJob(ctx context.Context, in agentsDraftJobInput) (agentsDraftJobResult, error) {
	workspace, err := filepath.Abs(in.Workspace)
	if err != nil {
		return agentsDraftJobResult{}, fmt.Errorf("resolve target repository: %w", err)
	}
	if in.InstallDir == "" {
		return agentsDraftJobResult{}, errors.New("no directory to install the AGENTS.md draft in")
	}
	if err := os.MkdirAll(in.InstallDir, 0o750); err != nil {
		return agentsDraftJobResult{}, fmt.Errorf("create %s: %w", in.InstallDir, err)
	}
	root := filepath.Join(in.InstallDir, run.RootInstructionFile)
	draftAgents, err := agentsDraftWanted(root, in.ProposalOnly)
	if err != nil || (!draftAgents && !in.Propose) {
		return agentsDraftJobResult{}, err
	}
	if err := agentsDraftJobReady(in); err != nil {
		return agentsDraftJobResult{}, err
	}
	script, err := resolveHarnessScript("", agentsDraftScriptName)
	if err != nil {
		return agentsDraftJobResult{}, err
	}
	sandboxDataDir, err := requestdriver.SandboxDataDirFor(in.DataDir)
	if err != nil {
		return agentsDraftJobResult{}, err
	}
	cfg := requestdriver.WorkerConfig{
		Sandboxes:       in.Sandboxes,
		MeterLedgerRoot: in.MeterLedgerRoot,
		SandboxImage:    in.SandboxImage,
		EgressCABundle:  in.EgressCABundle,
		Settings:        in.Settings,
	}
	roleOverride, err := resolveRequestJobRole(cfg, modelrole.StagePlanning, "AGENTS.md drafting", "", "")
	if err != nil {
		return agentsDraftJobResult{}, err
	}
	runID, err := agentsDraftRunID()
	if err != nil {
		return agentsDraftJobResult{}, err
	}
	relaySpec, err := resolveRequestJobRelaySpec(cfg, "AGENTS.md drafting", runID, sandboxDataDir, roleOverride)
	if err != nil {
		return agentsDraftJobResult{}, err
	}
	if err := os.MkdirAll(filepath.Join(in.DataDir, "logs"), 0o750); err != nil {
		return agentsDraftJobResult{}, fmt.Errorf("create AGENTS.md draft log directory: %w", err)
	}
	jobDir := filepath.Join(in.DataDir, "doctor", runID)
	if err := os.MkdirAll(jobDir, 0o750); err != nil {
		return agentsDraftJobResult{}, fmt.Errorf("create AGENTS.md draft staging directory: %w", err)
	}
	defer os.RemoveAll(jobDir)
	defer os.RemoveAll(run.Dir(in.DataDir, runID))
	draftWorkspace := filepath.Join(jobDir, "worktree")
	if err := addAgentsDraftWorktree(workspace, draftWorkspace); err != nil {
		return agentsDraftJobResult{}, err
	}
	defer func() { _ = wsisolation.RemoveWorktreeOnly(workspace, draftWorkspace) }()
	promptPath := filepath.Join(jobDir, "instructions.txt")
	if err := os.WriteFile(promptPath, []byte(requestsubmit.AgentsFilePrompt+"\n"), 0o600); err != nil {
		return agentsDraftJobResult{}, fmt.Errorf("stage AGENTS.md draft instructions: %w", err)
	}
	logPath := func(attempt int) string {
		name := "agents_draft.log"
		if attempt > 1 {
			name = fmt.Sprintf("agents_draft.attempt%d.log", attempt)
		}
		return filepath.Join(in.DataDir, "logs", runID+"-"+name)
	}
	outPath, proposalPath := "", ""
	if draftAgents {
		outPath = agentsDraftContainerOutputPath
	}
	if in.Propose {
		proposalPath = agentsDraftContainerProposalPath
	}
	args := agentsDraftArgs(script, draftWorkspace, promptPath, outPath, proposalPath, agentsDraftTimeoutMinutes, roleOverride.Thinking, roleOverride.Harness, in.ProposalFeedback)
	sandboxCtx, cancel := context.WithTimeout(ctx, requestJobContainerDeadline(time.Duration(agentsDraftTimeoutMinutes)*time.Minute, false, 0))
	defer cancel()
	sandboxUser, workerUID := requestJobSandboxIdentity(cfg)
	res, err := runSandboxWithRetriesVia(
		in.Sandboxes, in.Settings.ModelHostConcurrency, in.MeterLedgerRoot, sandboxCtx, draftWorkspace, promptPath, "", script, logPath, 1,
		in.SandboxImage, in.Settings.SandboxDocker, sandboxUser, workerUID, runID, sandboxDataDir,
		in.Settings.SandboxMemory, in.Settings.SandboxCPUs, in.Settings.SandboxTmpfsSize,
		nil, relaySpec, nil, sandbox.RegistryProxyHooks{}, nil, sandbox.ComposeServicesHooks{},
		roleOverride.WorkerEnv, roleOverride.Skills, agentsDraftInterpreter, args[1:]...,
	)
	if err != nil {
		return agentsDraftJobResult{}, fmt.Errorf("AGENTS.md draft job failed: %s", oneLineAgentsDraftError(err))
	}
	if res.ExitCode != 0 {
		return agentsDraftJobResult{}, requestJobExitError(agentsDraftScriptName, res, res.ExitCode, "")
	}
	var result agentsDraftJobResult
	if draftAgents {
		if result.Drafted, err = installAgentsDraftFrom(draftWorkspace, root, res); err != nil {
			return agentsDraftJobResult{}, err
		}
	}
	if in.Propose {
		result.Proposal, result.ProposalProblem = readFactoryProposal(draftWorkspace)
	}
	return result, nil
}

// addAgentsDraftWorktree adds the job's detached worktree of workspace at HEAD
// and empties its scratch directory: the model's outputs are read from there,
// and a file the repository tracks there must not stand in for one the model
// wrote. On an error after the add the worktree is removed.
func addAgentsDraftWorktree(workspace, worktree string) error {
	// Through the workspace mutators, not bare git: worktree add/remove write
	// shared Git metadata that the git metadata lock serializes.
	if err := wsisolation.AddDetachedWorktree(workspace, worktree, "HEAD"); err != nil {
		return fmt.Errorf("create AGENTS.md draft worktree at HEAD: %w", err)
	}
	if err := os.RemoveAll(filepath.Join(worktree, agentsDraftScratchDirName)); err != nil {
		_ = wsisolation.RemoveWorktreeOnly(workspace, worktree)
		return fmt.Errorf("empty the AGENTS.md draft scratch directory: %w", err)
	}
	return nil
}

// agentsDraftJobReady refuses a job with no sandbox image or runtime, and
// creates its data directory.
func agentsDraftJobReady(in agentsDraftJobInput) error {
	if in.SandboxImage == "" {
		return errors.New("no sandbox image configured for the AGENTS.md draft job")
	}
	if in.Sandboxes == nil {
		return errors.New("no sandbox runtime configured for the AGENTS.md draft job")
	}
	if err := os.MkdirAll(in.DataDir, 0o750); err != nil {
		return fmt.Errorf("create doctor data directory: %w", err)
	}
	return nil
}

// agentsDraftWanted reports whether the job drafts AGENTS.md: not when
// proposalOnly, nor when root, the installed draft, already exists.
func agentsDraftWanted(root string, proposalOnly bool) (bool, error) {
	if proposalOnly {
		return false, nil
	}
	if _, err := os.Lstat(root); err == nil {
		return false, nil
	} else if !errors.Is(err, os.ErrNotExist) {
		return false, fmt.Errorf("inspect %s: %w", run.RootInstructionFile, err)
	}
	return true, nil
}

// installAgentsDraftFrom installs the AGENTS.md draft the job left in its
// worktree at root, reporting false when a file appeared at root meanwhile.
func installAgentsDraftFrom(worktree, root string, res runner.Result) (bool, error) {
	draft, err := readAgentsDraft(worktree, filepath.Join(agentsDraftScratchDirName, run.RootInstructionFile))
	if err != nil {
		return false, requestJobExitError(agentsDraftScriptName, res, 0, "but wrote no readable AGENTS.md draft: "+oneLineAgentsDraftError(err))
	}
	if strings.TrimSpace(string(draft)) == "" {
		return false, requestJobExitError(agentsDraftScriptName, res, 0, "but wrote an empty AGENTS.md draft")
	}
	if err := installAgentsDraft(root, draft); err != nil {
		if errors.Is(err, os.ErrExist) {
			return false, nil
		}
		return false, fmt.Errorf("install the AGENTS.md draft: %w", err)
	}
	return true, nil
}

// readFactoryProposal reads and parses the proposal the job left in its
// worktree, through readAgentsDraft (no link out, a regular file, no
// blocking). A missing or unusable one is nil with the reason in one line.
func readFactoryProposal(worktree string) (*factoryProposal, string) {
	data, err := readAgentsDraft(worktree, filepath.Join(agentsDraftScratchDirName, agentsDraftProposalName))
	if errors.Is(err, os.ErrNotExist) {
		return nil, "the drafting model proposed no verify command"
	}
	if err != nil {
		return nil, "the drafting model's proposal could not be read: " + oneLineAgentsDraftError(err)
	}
	p, err := parseFactoryProposal(data)
	if err != nil {
		return nil, "the drafting model's proposal is not used: " + oneLineAgentsDraftError(err)
	}
	return p, ""
}

// agentsDraftArgs is the drafting script's command line: --out when it drafts
// AGENTS.md, --proposal-out when it writes a proposal, --proposal-feedback
// when it asks for one again.
func agentsDraftArgs(script, workspace, instructionsPath, outputPath, proposalPath string, timeoutMinutes int, thinking, harness, proposalFeedback string) []string {
	args := []string{
		script,
		"--workspace", workspace,
		"--instructions", instructionsPath,
		"--timeout-minutes", fmt.Sprint(timeoutMinutes),
	}
	if outputPath != "" {
		args = append(args, "--out", outputPath)
	}
	if proposalPath != "" {
		args = append(args, "--proposal-out", proposalPath)
	}
	if proposalFeedback != "" {
		args = append(args, "--proposal-feedback", proposalFeedback)
	}
	if thinking != "" {
		args = append(args, "--thinking", thinking)
	}
	return append(args, "--harness", harness)
}

func agentsDraftRunID() (string, error) {
	var raw [8]byte
	if _, err := rand.Read(raw[:]); err != nil {
		return "", fmt.Errorf("generate AGENTS.md draft run id: %w", err)
	}
	return "doctor-agents-" + hex.EncodeToString(raw[:]), nil
}

// readAgentsDraft reads the model's draft at name inside the sandbox's
// worktree. The sandbox wrote that tree, so the read goes through an os.Root
// (no component may be a symlink out of it) and opens with O_NONBLOCK (a FIFO
// put in its place cannot hang doctor).
func readAgentsDraft(worktree, name string) ([]byte, error) {
	root, err := os.OpenRoot(worktree)
	if err != nil {
		return nil, err
	}
	defer root.Close()
	file, err := root.OpenFile(name, os.O_RDONLY|syscall.O_NOFOLLOW|syscall.O_NONBLOCK, 0)
	if err != nil {
		return nil, err
	}
	defer file.Close()
	info, err := file.Stat()
	if err != nil {
		return nil, err
	}
	if !info.Mode().IsRegular() {
		return nil, errors.New("draft is not a regular file")
	}
	content, err := io.ReadAll(io.LimitReader(file, agentsDraftMaxBytes+1))
	if err != nil {
		return nil, err
	}
	if len(content) > agentsDraftMaxBytes {
		return nil, fmt.Errorf("draft exceeds %d bytes", agentsDraftMaxBytes)
	}
	return content, nil
}

// installAgentsDraft writes content to a temporary file beside path and links
// it into place, so a failed write leaves no partial AGENTS.md and a file
// that appeared meanwhile is never replaced (os.ErrExist).
func installAgentsDraft(path string, content []byte) error {
	tmp, err := os.CreateTemp(filepath.Dir(path), "."+filepath.Base(path)+".draft-*")
	if err != nil {
		return err
	}
	defer os.Remove(tmp.Name())
	if _, err := tmp.Write(content); err != nil {
		_ = tmp.Close()
		return err
	}
	if err := tmp.Chmod(0o644); err != nil {
		_ = tmp.Close()
		return err
	}
	if err := tmp.Close(); err != nil {
		return err
	}
	return os.Link(tmp.Name(), path)
}

func oneLineAgentsDraftError(err error) string {
	if err == nil {
		return "unknown error"
	}
	return sanitize.Line(err.Error())
}
