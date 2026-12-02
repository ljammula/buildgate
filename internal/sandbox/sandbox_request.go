package sandbox

import (
	"errors"
	"fmt"
	"os"
	"path/filepath"
	"regexp"
	"strconv"
	"strings"

	"buildgate/internal/run"
)

// Container paths a sandbox launched through a Runtime adds to the worker's
// own (/workspace, /inputs, /scratch).
const (
	// WorkerGuardMount is a read-only directory only the factory writes. The
	// worker command waits for WorkerGuardGoFile, then refuses to run when
	// WorkerGuardStartedFile exists: the factory writes "go" once it has
	// recorded the worker container's start time and "started" once the
	// command is running, so a command the runtime starts a second time
	// exits before it touches the worktree.
	WorkerGuardMount       = "/guard"
	WorkerGuardGoFile      = "go"
	WorkerGuardStartedFile = "started"
	// WorkerOutputMount is a writable directory holding WorkerOutputFile,
	// the command's combined stdout and stderr, which the factory tails
	// from the host. The file appears when the command has passed the guard.
	WorkerOutputMount = "/worker-log"
	WorkerOutputFile  = "output.log"
)

// Exit codes of the worker command's wrapper, which no worker output
// accompanies: the wrapper exits before it redirects output. The exceptions
// are WorkerExitNoGitIgnore, which the wrapper logs a line for and the
// runtime reports as ErrSandboxNotStarted, and WorkerExitSetupFailed, which is the step's own script's exit, after the
// wrapper redirected output, and leaves a line in the output naming the command.
const (
	// WorkerExitNoGitIgnore: the per-user git ignore file (LaunchSpec.UserGitIgnore)
	// could not be installed; the command never ran.
	WorkerExitNoGitIgnore = 94
	// WorkerExitNoScratch: the worker cannot create its directories in /scratch.
	WorkerExitNoScratch = 95
	// WorkerExitNoGo: the factory never released the command.
	WorkerExitNoGo = 96
	// WorkerExitRerun: the runtime started the command a second time.
	WorkerExitRerun = 97
	// WorkerExitNoWorkspace: the worktree is not at /workspace.
	WorkerExitNoWorkspace = 98
	// WorkerExitSetupFailed: a repository setup command failed (its
	// `.factory.yml` setup: list) in a step's own script, so the step's
	// command never ran. The step's log, not a wrapper, names the command.
	WorkerExitSetupFailed = run.SetupFailedExitCode
)

// workerGuardWaitTries bounds the wait for the "go" file at 0.2 s a try.
const workerGuardWaitTries = 1500

// SandboxLaunch is what a Runtime launch adds to a LaunchSpec.
type SandboxLaunch struct {
	// Name is the sandbox name the run recorded (SandboxName, RecordSandbox).
	Name string
	// GuardDir and OutputDir are empty host directories of this one launch,
	// below a path the sandbox VM shares.
	GuardDir  string
	OutputDir string
}

// SandboxRequest turns a worker launch into a request for a Runtime. It
// applies the same checks as Run (withResolvedMounts) and carries the same
// mounts, environment and command; the differences are the runtime's:
//
//   - the worker has no network of its own, so a spec naming one is refused;
//   - the user is the image's, and --read-only, --memory-swap, --pids-limit
//     and the nproc limit have no per-sandbox equivalent;
//   - the image's working directory is not /workspace, so the command's
//     wrapper changes to it;
//   - output goes to WorkerOutputFile, and the command runs behind the guard.
//
// The wrapper needs /bin/sh in the image whether or not WorkerUmask is set.
func (s LaunchSpec) SandboxRequest(launch SandboxLaunch) (SandboxRequest, error) {
	if s.Network != "none" || s.ComposeNetwork != "" {
		return SandboxRequest{}, fmt.Errorf("sandbox runtime: the worker joins no network (got network %q, compose network %q)", s.Network, s.ComposeNetwork)
	}
	if len(launch.Name) > maxSandboxNameLength || !sandboxNamePattern.MatchString(launch.Name) {
		return SandboxRequest{}, fmt.Errorf("sandbox runtime: invalid sandbox name %q", launch.Name)
	}
	if s.RestoreInstall && !s.Scratch {
		return SandboxRequest{}, errors.New("sandbox runtime: RestoreInstall copies the install tree to the scratch volume, so it needs Scratch")
	}
	var err error
	if launch.GuardDir, err = resolvedLaunchDir("guard", launch.GuardDir); err != nil {
		return SandboxRequest{}, err
	}
	if launch.OutputDir, err = resolvedLaunchDir("output", launch.OutputDir); err != nil {
		return SandboxRequest{}, err
	}
	tmpfsBytes, err := ParseByteSize(s.TmpfsSize)
	if err == nil && tmpfsBytes < 1 {
		err = errors.New("must be positive")
	}
	if err != nil {
		return SandboxRequest{}, fmt.Errorf("sandbox tmpfs size: %w", err)
	}
	if s, err = s.withResolvedMounts(); err != nil {
		return SandboxRequest{}, err
	}
	mounts, readOnly, readWrite := s.sandboxMounts(launch, tmpfsBytes)
	environment := append([]string(nil), s.UnrecordedEnvironment...)
	environment = append(environment, workerFixedEnvironment...)
	environment = append(environment, s.Environment...)
	return SandboxRequest{
		Name:           launch.Name,
		DataDir:        s.DataDir,
		RunID:          s.RunID,
		Image:          s.Image,
		Command:        s.sandboxCommand(),
		Environment:    environment,
		Memory:         s.Memory,
		CPUs:           s.CPUs,
		Mounts:         mounts,
		ReadOnlyPaths:  readOnly,
		ReadWritePaths: readWrite,
		GuardDir:       launch.GuardDir,
		OutputDir:      launch.OutputDir,
		Timeout:        s.Timeout,
		Sidecars:       append([]SidecarEndpoint(nil), s.Sidecars...),
		Scratch:        s.Scratch,
	}, nil
}

// workerFixedEnvironment is what every worker gets whatever the spec says.
// WorkerPath is the PATH used by every launched worker. The image directories
// come first, so a file a setup command or an agent drops in a user directory
// never shadows an image tool; the user directories (all per-launch) follow so
// a tool a setup command installs is found.
const WorkerPath = "/usr/local/bin:/usr/bin:/bin" +
	":" + workerHome + "/.local/bin" + // pip --user, pipx, uv tool
	":" + workerHome + "/go/bin" + // go install (GOPATH defaults to $HOME/go)
	":" + WorkerScratchMount + "/gems/bin" // gem install under GEM_HOME=/scratch/gems

var workerFixedEnvironment = []string{
	"PATH=" + WorkerPath,
	"GIT_CONFIG_COUNT=1",
	"GIT_CONFIG_KEY_0=safe.directory",
	"GIT_CONFIG_VALUE_0=/workspace",
}

// workerHome is the worker's home directory in every worker image, mounted
// as a tmpfs.
const workerHome = "/home/worker"

// workerSystemPaths are the image's own directories the worker may read and
// execute from. The filesystem policy denies every path it does not name, so
// without these not even /bin/sh starts. /bin, /sbin and /lib are symlinks
// into /usr in the worker images.
var workerSystemPaths = []string{"/usr", "/etc", "/opt", "/proc", "/dev"}

// resolvedLaunchDir checks one of SandboxLaunch's directories and resolves
// it through symlinks.
func resolvedLaunchDir(what, dir string) (string, error) {
	if dir == "" {
		return "", fmt.Errorf("sandbox runtime: %s directory is required", what)
	}
	resolved, err := filepath.EvalSymlinks(dir)
	if err != nil {
		return "", fmt.Errorf("sandbox runtime: resolve %s directory: %w", what, err)
	}
	if err := validateMountPath(resolved, false); err != nil {
		return "", fmt.Errorf("sandbox runtime: %s directory: %w", what, err)
	}
	return resolved, nil
}

// sandboxMounts lists the mounts of s, whose sources withResolvedMounts has
// resolved, in the order docker run takes them, and the container paths the
// filesystem policy opens. A read-only bind below /workspace (.git)
// needs no policy entry of its own: the policy opens
// /workspace and the mount itself refuses writes.
func (s LaunchSpec) sandboxMounts(launch SandboxLaunch, tmpfsBytes int64) (mounts []SandboxMount, readOnly, readWrite []string) {
	bind := func(source, target string, ro bool) {
		mounts = append(mounts, SandboxMount{Source: source, Target: target, ReadOnly: ro})
	}
	mounts = append(mounts,
		// Docker's mount API refuses "nosuid" as a tmpfs option: a tmpfs
		// mounted through it is always nosuid and nodev, and noexec unless
		// "exec" is given. /home/worker needs exec: `go test` runs the
		// binary it links under GOTMPDIR there.
		SandboxMount{Tmpfs: true, Target: "/tmp", SizeBytes: tmpfsBytes, Mode: 0o1777, Options: []string{"noexec"}},
		SandboxMount{Tmpfs: true, Target: workerHome, SizeBytes: tmpfsBytes, Mode: 0o1777, Options: []string{"exec"}},
	)
	readWrite = []string{workerContainerWorkDir, "/tmp", workerHome, WorkerOutputMount, "/dev/null"}
	readOnly = append(append([]string(nil), workerSystemPaths...), WorkerGuardMount)

	bind(s.WorkDir, workerContainerWorkDir, false)
	gitPath := filepath.Join(s.WorkDir, ".git")
	if s.gitCommonDir != "" {
		bind(gitPath, workerContainerWorkDir+"/.git", true)
		bind(s.gitCommonDir, s.gitCommonDirTarget, true)
		readOnly = append(readOnly, s.gitCommonDirTarget)
	} else if info, err := os.Stat(gitPath); err == nil && info.IsDir() {
		bind(gitPath, workerContainerWorkDir+"/.git", true)
	}
	for _, mask := range s.WorkspaceMasks {
		bind(mask.Source, workerContainerWorkDir+"/"+mask.Target, true)
	}
	if s.InputDir != "" {
		bind(s.InputDir, "/inputs", true)
	}
	if s.Scratch {
		// A per-launch volume (SandboxRequest.Scratch), not a bind.
		readWrite = append(readWrite, WorkerScratchMount)
	}
	for _, mount := range s.Inputs {
		bind(mount.Source, "/inputs/"+mount.Target, true)
	}
	if s.InputDir != "" || len(s.Inputs) > 0 {
		readOnly = append(readOnly, "/inputs")
	}
	bind(launch.GuardDir, WorkerGuardMount, true)
	bind(launch.OutputDir, WorkerOutputMount, false)
	return mounts, readOnly, readWrite
}

// sandboxCommand wraps s.Command in workerWrapperScript.
func (s LaunchSpec) sandboxCommand() []string {
	script := workerWrapperScript(workerWrapper{
		GuardDir:   WorkerGuardMount,
		OutputDir:  WorkerOutputMount,
		WorkDir:    workerContainerWorkDir,
		Umask:      s.WorkerUmask,
		GuardTries: workerGuardWaitTries,
		Restore:    s.RestoreInstall,
		GitIgnore:  s.UserGitIgnore,
	}, s.Scratch)
	return append([]string{"/bin/sh", "-c", script, "--"}, s.Command...)
}

// workerWrapper is the paths and settings of the worker command's wrapper,
// as the worker sees them.
type workerWrapper struct {
	GuardDir   string
	OutputDir  string
	WorkDir    string
	Umask      string
	GuardTries int
	// Restore runs installRestorePrelude before the command.
	Restore bool
	// GitIgnore, when set, is copied to the worker's per-user git ignore file
	// (gitIgnoreInstall) before the command.
	GitIgnore string
}

// gitIgnoreInstall is the shell step that copies src to git's per-user ignore
// file, ${XDG_CONFIG_HOME:-$HOME/.config}/git/ignore, in the worker's fresh
// tmpfs home, and exits WorkerExitNoGitIgnore when it cannot. A copy, not a
// bind mount, so ~/.config stays the worker's own. home is the HOME the step
// runs under (a fixed path, never quoted).
func gitIgnoreInstall(src, home string) string {
	dir := `"${XDG_CONFIG_HOME:-` + home + `/.config}/git`
	return "{ mkdir -p " + dir + "\" && cp -- " + shSingleQuote(src) + " " + dir + "/ignore\"; } || { echo " + shSingleQuote("could not install the git ignore file "+src) + "; exit " + strconv.Itoa(WorkerExitNoGitIgnore) + "; }"
}

// scratchCheck is the wrapper step that makes the worker's directories in the
// scratch volume mounted at mount and exits WorkerExitNoScratch with the cause
// when the image's /scratch is not writable by the worker (an image built
// before the volume).
func scratchCheck(mount string) string {
	quoted := shSingleQuote(mount)
	dirs := shSingleQuote(mount+"/go-build") + " " + shSingleQuote(mount+"/go-tmp") + " " + shSingleQuote(mount+"/"+workerJavaTmpDir) + " " + shSingleQuote(mount+"/gomodcache")
	return "mkdir -p " + dirs + " || { echo \"" + run.WorkerNoScratchPrefix + mount +
		" (uid $(id -u), $(stat -c %u:%g:%a " + quoted + " 2>/dev/null)): the worker image predates the scratch volume; rebuild the worker image with make install (Pi) or make pifork-image (pifork)\"; exit " + strconv.Itoa(WorkerExitNoScratch) + "; }"
}

// workerWrapperScript is the `sh -c` script that runs the worker command
// ("$@"): the guard, the output redirect, the change to the worktree, the
// core and open-file limits and, when Umask is set, the same umask and
// group-write reclaim as DockerCommand. Stdin is closed: a harness given an
// open stdin waits on it.
func workerWrapperScript(w workerWrapper, scratch bool) string {
	guard := shSingleQuote(w.GuardDir + "/" + WorkerGuardGoFile)
	started := shSingleQuote(w.GuardDir + "/" + WorkerGuardStartedFile)
	output := shSingleQuote(w.OutputDir + "/" + WorkerOutputFile)
	workDir := shSingleQuote(w.WorkDir)
	script := []string{
		"n=0",
		"while [ ! -e " + guard + " ]; do n=$((n+1)); if [ \"$n\" -gt " + strconv.Itoa(w.GuardTries) + " ]; then exit " + strconv.Itoa(WorkerExitNoGo) + "; fi; sleep 0.2; done",
		"if [ -e " + started + " ]; then exit " + strconv.Itoa(WorkerExitRerun) + "; fi",
		"exec </dev/null >>" + output + " 2>&1",
		"cd " + workDir + " || exit " + strconv.Itoa(WorkerExitNoWorkspace),
		// The runtime points HOME at the image's working directory, which
		// the worker cannot write; the image's own HOME is the tmpfs.
		"export HOME=" + shSingleQuote(workerHome),
		"ulimit -c 0",
		"ulimit -n 4096",
	}
	if scratch {
		script = append(script, scratchCheck(WorkerScratchMount))
	}
	if w.GitIgnore != "" {
		script = append(script, gitIgnoreInstall(w.GitIgnore, workerHome))
	}
	// The restore copies to the scratch volume, so it follows scratchCheck.
	if w.Umask == "" {
		if w.Restore {
			script = append(script, installRestorePrelude)
		}
		script = append(script, `exec "$@"`)
	} else {
		// stderr dropped: the workspace's .git is mounted read-only, so this
		// walk always reports it, and that line landed in every step's
		// captured output, a gate's failing lines included.
		reclaim := "chmod -R g+rwX -- " + workDir + " 2>/dev/null || true"
		script = append(script, "umask "+w.Umask)
		if w.Restore {
			script = append(script, installRestorePrelude)
		}
		script = append(script, `"$@"`, "ec=$?", reclaim, "exit $ec")
	}
	return strings.Join(script, "; ")
}

var byteSizePattern = regexp.MustCompile(`^([0-9]+)([bkmgBKMG]?)$`)

// ParseByteSize reads Docker's size syntax ("512m", "4g"): an integer with an
// optional b, k, m or g suffix. Zero parses; a caller that needs a positive
// size checks for it.
func ParseByteSize(value string) (int64, error) {
	m := byteSizePattern.FindStringSubmatch(value)
	if m == nil {
		return 0, fmt.Errorf("must be an integer with an optional b/k/m/g suffix, got %q", value)
	}
	n, err := strconv.ParseInt(m[1], 10, 64)
	if err != nil {
		return 0, err
	}
	shift := map[string]uint{"": 0, "b": 0, "k": 10, "m": 20, "g": 30}[strings.ToLower(m[2])]
	if n > (1<<62)>>shift {
		return 0, errors.New("size is too large")
	}
	return n << shift, nil
}
