package hostcontrol

import (
	"bytes"
	"context"
	"errors"
	"fmt"
	"io"
	"os"
	"os/exec"
	"path/filepath"
	"time"

	"go.temporal.io/sdk/client"

	"buildgate/internal/consolelink"
	"buildgate/internal/spinner"
)

// Deps is what the host-control code needs from outside: the process,
// Docker and Temporal boundaries it calls, and two answers that come from
// code elsewhere in the command.
type Deps interface {
	// Prober answers whether a recorded serve's process is alive and its
	// address answers (consolelink.ServeAddress, consolelink.ServePID).
	consolelink.Prober
	ColimaBinary() string
	DockerBinary() string
	EnsureTemporal(ctx context.Context, w io.Writer) string
	// EnsureTemporalBinary returns the pinned `temporal` CLI, downloading and
	// hash-checking it first when it is not installed (FetchTemporalBinary).
	EnsureTemporalBinary(ctx context.Context) (string, error)
	// LegacyTemporalContainers names the containers of the retired Docker
	// Temporal stack that are running.
	LegacyTemporalContainers(ctx context.Context) []string
	// GatewayHealthy returns nil when the OpenShell gateway completes an mTLS
	// handshake on the VM's loopback.
	GatewayHealthy(ctx context.Context) error
	Launchctl(args ...string) ([]byte, error)
	LaunchdServicePID(domain string) (int, bool)
	PortListeners(port string) ([]byte, error)
	// MeterHealthy returns nil when the meter accepts a connection on the
	// VM's loopback.
	MeterHealthy(ctx context.Context) error
	PidLooksLikeWorker(pid int) bool
	// ServiceManager is what supervises service install's services on this
	// machine.
	ServiceManager() ServiceManager
	// Systemctl runs `systemctl <args...>` and returns its combined output.
	Systemctl(args ...string) ([]byte, error)
	ProcessUID(pid int) (int, bool)
	// SandboxNames lists the sandboxes the OpenShell gateway runs.
	SandboxNames(ctx context.Context) ([]string, error)
	ServeHealthzOK(addr string) bool
	ServeVerifiedOurs(dataDir string, addr string) (int, bool)
	Sleep(d time.Duration)
	SpawnServe(w io.Writer, binaryPath string, configPath string, dataDir string, addr string) error
	// SpawnTemporal starts the Temporal server detached when no service
	// manager runs it (RealSpawnTemporal).
	SpawnTemporal(w io.Writer, binaryPath string, args []string, pidPath string, logPath string) error
	SpawnWorker(w io.Writer, binaryPath string, configPath string, dataDir string, credentialEnv []string, pidPath string, temporalAddress string) error
	TemporalHealthy(ctx context.Context, addr string) error
	// TemporalServerVersion is the server version the Temporal at addr
	// reports.
	TemporalServerVersion(ctx context.Context, addr string) (string, error)
	// HostResources is this machine's physical memory in bytes and its CPU
	// count (sysctl on a Mac).
	HostResources() (memory uint64, cpus int, err error)
	// MacOSVersion is `sw_vers -productVersion` on a Mac, "" elsewhere
	// (CheckMacOSVersion).
	MacOSVersion() (string, error)
	// VMStat is macOS's vm_stat output (ParseVMStat).
	VMStat() ([]byte, error)
	// LookupEnv reads this process's environment: DOCKER_CONTEXT, which
	// the docker_context pin sets.
	LookupEnv(key string) (string, bool)
	// WorkerServiceState is the installed worker service's state line for
	// its definition at path ("... loaded, running ...").
	WorkerServiceState(ctx context.Context, path string) string
	// ServeStartToken returns the stable serve start token for configPath,
	// creating it if needed, and the path it is kept at.
	ServeStartToken(configPath string) (token, path string, err error)
}

// AutostartEnvVar is the single opt-out for scripts and CI: "0" makes every
// command that would start a missing dependency (Temporal, worker, serve)
// only report it instead.
const AutostartEnvVar = "FACTORYD_AUTOSTART"

// AutostartEnabled reports whether commands may start missing dependencies.
func AutostartEnabled() bool {
	return os.Getenv(AutostartEnvVar) != "0"
}

const (
	// temporalDialTimeout mirrors run_ticket.go's -temporal-address dial
	// timeout: short enough that an absent server does not stall a command.
	TemporalDialTimeout = 3 * time.Second
)

// Package vars so tests can steer the probes and timings without a real
// Temporal server or minutes of waiting.
var (
	TemporalStartTimeout = 2 * time.Minute
	TemporalPollInterval = time.Second
)

// dockerBinary is the docker CLI the host-control commands run.
func RealDockerBinary(dp Deps) string { return "docker" }

// healthy dials addr and asks the server for its health.
func RealHealthy(dp Deps, ctx context.Context, addr string) error {
	ctx, cancel := context.WithTimeout(ctx, TemporalDialTimeout)
	defer cancel()
	c, err := client.DialContext(ctx, client.Options{HostPort: addr})
	if err != nil {
		return err
	}
	defer c.Close()
	_, err = c.CheckHealth(ctx, &client.CheckHealthRequest{})
	return err
}

// ensure is StartTemporal, indirected so tests can stub it: the real
// one downloads and starts a server.
func RealEnsure(dp Deps, ctx context.Context, w io.Writer) string {
	return StartTemporal(dp, ctx, w)
}

// StartTemporal returns the address runs execute through, or "" when
// Temporal is unavailable (builds cannot run without it). A server answering
// at the default address must be the pinned one (CheckTemporalServer). When
// none answers it installs the pinned `temporal` CLI and starts it under the
// service manager (autostart on), waits for it to become healthy behind a
// spinner, and prints one final line saying what happened.
func StartTemporal(dp Deps, ctx context.Context, w io.Writer) string {
	addr := client.DefaultHostPort
	if dp.TemporalHealthy(ctx, addr) == nil {
		err := CheckTemporalServer(dp, ctx, addr)
		if err == nil {
			fmt.Fprintf(w, "Temporal detected at %s -- runs will execute through it.\n", addr)
			return addr
		}
		// Buildgate's own service at an older pinned version is restarted
		// on the new binary; any other server is not ours to replace.
		if !temporalServiceHoldsPort(dp) {
			fmt.Fprintf(w, "Temporal not available (%v) -- builds cannot run without Temporal\n", err)
			return ""
		}
	}
	sp := spinner.New(w, spinner.IsTerminal(os.Stdout))
	warning, err := startTemporalServer(dp, ctx, sp, addr)
	if err != nil {
		sp.Stop(fmt.Sprintf("Temporal not available (%v) -- builds cannot run without Temporal", err))
		if warning != "" {
			fmt.Fprintln(w, warning)
		}
		return ""
	}
	sp.Stop(fmt.Sprintf("Temporal started at %s -- runs will execute through it.", addr))
	if warning != "" {
		fmt.Fprintln(w, warning)
	}
	return addr
}

// ensureDocker leaves a usable Docker daemon, starting the Colima VM that
// provides it when it is down. subject opens each error ("not reachable at
// <addr>") so the one-line reason names what could not start.
func ensureDocker(dp Deps, ctx context.Context, w io.Writer, subject string) error {
	infoCtx, cancel := context.WithTimeout(ctx, 20*time.Second)
	defer cancel()
	err := exec.CommandContext(infoCtx, dp.DockerBinary(), "info").Run()
	if err == nil {
		return nil
	}
	profile, isColima := colimaToStart(dp, ctx)
	if !isColima {
		return fmt.Errorf("%s and docker is not usable (start it: `colima start`): %v", subject, err)
	}
	// Every start passes the headroom checks and leaves the current context
	// as it is; a VM is never created here (doctor -fix creates the pinned
	// one).
	if _, verr := StartDockerVM(dp, ctx, w, profile); verr != nil {
		return fmt.Errorf("%s and docker is not usable (%v): %v", subject, err, verr)
	}
	infoCtx2, cancel2 := context.WithTimeout(ctx, 20*time.Second)
	defer cancel2()
	if err := exec.CommandContext(infoCtx2, dp.DockerBinary(), "info").Run(); err != nil {
		return fmt.Errorf("%s and docker is not usable after starting colima: %v", subject, err)
	}
	return nil
}

// TemporalStackPath is where the Temporal server's binary, database, log and
// lock live, and the machine-wide marker files of the idle VM stop:
// ~/.config/factoryd/temporal, without creating it. It does not follow
// XDG_CONFIG_HOME: the server and its service are one per machine, and a shell
// with another XDG_CONFIG_HOME must not point the service at another database.
func TemporalStackPath() (string, error) {
	home, err := os.UserHomeDir()
	if err != nil {
		return "", fmt.Errorf("resolve home directory: %w", err)
	}
	return filepath.Join(home, ".config", "factoryd", "temporal"), nil
}

// TemporalStackDir is TemporalStackPath, created private to the user (0700):
// the database and log hold run content.
func TemporalStackDir() (string, error) {
	dir, err := TemporalStackPath()
	if err != nil {
		return "", err
	}
	if err := os.MkdirAll(dir, 0o700); err != nil {
		return "", fmt.Errorf("create %s: %w", dir, err)
	}
	if err := os.Chmod(dir, 0o700); err != nil {
		return "", fmt.Errorf("chmod %s: %w", dir, err)
	}
	return dir, nil
}

func writeIfChanged(path string, content []byte) error {
	if existing, err := os.ReadFile(path); err == nil && bytes.Equal(existing, content) {
		return nil
	}
	if err := os.WriteFile(path, content, 0o644); err != nil {
		return fmt.Errorf("write %s: %w", path, err)
	}
	return nil
}

// ResolveTemporalAddress settles the Temporal address for worker and the run
// command alike: a non-empty flagValue is used as given; "" is auto (Temporal
// at the default address, started if down). Builds run only on Temporal, so
// the result is never empty: an address that cannot be settled is an error.
// With FACTORYD_AUTOSTART=0 nothing is started or selected automatically, and
// "" is an error.
func ResolveTemporalAddress(dp Deps, ctx context.Context, flagValue string, w io.Writer) (string, error) {
	if flagValue != "" {
		return flagValue, nil
	}
	if !AutostartEnabled() {
		return "", fmt.Errorf("no Temporal address: pass -temporal-address (%s=0 starts nothing)", AutostartEnvVar)
	}
	address := dp.EnsureTemporal(ctx, w)
	if address == "" {
		return "", errors.New("no Temporal address: Temporal is not running and could not be started (see above); builds run only on Temporal (factoryd doctor -fix starts it)")
	}
	return address, nil
}

// withSpinner shows text while fn runs; the spinner prints nothing after it.
func withSpinner(w io.Writer, text string, fn func()) {
	sp := spinner.New(w, spinner.IsTerminal(os.Stdout))
	sp.Start(text)
	defer sp.Stop("")
	fn()
}

// waitForServeWithSpinner waits for serve to answer /healthz at addr.
func waitForServeWithSpinner(dp Deps, w io.Writer, addr string) (ready bool) {
	withSpinner(w, "starting serve", func() { ready = quickstartWaitForServeReady(dp, addr, quickstartServeReadyTimeout) })
	return ready
}

// EnsureWorkerAndServe leaves a `factoryd worker` driving dataDir and a console
// serve answering for it, starting whichever is missing. Without Temporal no
// worker can start and the one-line reason says how to get it. The spawn
// helpers say what they started, with pid and log path. Nothing here fails the caller: a dependency
// that cannot start is reported in one line. configPath is the session config
// the caller resolved ("" when none).
func EnsureWorkerAndServe(dp Deps, w io.Writer, configPath, dataDir string) {
	binaryPath, err := os.Executable()
	if err != nil {
		fmt.Fprintf(w, "could not start a worker or serve: resolve this binary's path: %v\n", err)
		return
	}
	held, err := QuickstartWorkerLockHeld(dataDir)
	switch {
	case err != nil:
		fmt.Fprintf(w, "could not check for a running worker (%v) -- start one with `factoryd worker`.\n", err)
	case !held:
		temporalAddress := dp.EnsureTemporal(context.Background(), w)
		if err := QuickstartEnsureDaemon(dp, w, binaryPath, configPath, dataDir, ShellCredentialEnv(), false, temporalAddress); err != nil {
			if temporalAddress != "" {
				fmt.Fprintf(w, "could not start the worker (%v) -- start one with `factoryd worker -temporal-address %s`.\n", err, temporalAddress)
			} else {
				fmt.Fprintf(w, "could not start the worker (%v)\n", err)
			}
		}
	}
	EnsureServe(dp, w, binaryPath, configPath, dataDir)
}

// ShellCredentialEnv returns GITHUB_COPILOT_TOKEN as this process has it, so
// a worker started here can still use a github-copilot route that names no
// github_token_file, as `factoryd worker` from the same shell could. No other
// credential is forwarded: a static route reads its key from its
// credential_file, and ANTHROPIC_API_KEY, which QuickstartChildEnv scrubs, is
// never put back. quickstart passes its own route decision instead; submit
// and console have no such decision to make.
func ShellCredentialEnv() []string {
	if v, ok := os.LookupEnv("GITHUB_COPILOT_TOKEN"); ok {
		return []string{"GITHUB_COPILOT_TOKEN=" + v}
	}
	return nil
}

// EnsureServe starts `factoryd serve` for dataDir unless one is already
// recorded and answering. It reports why in one line when it cannot.
func EnsureServe(dp Deps, w io.Writer, binaryPath, configPath, dataDir string) {
	if consolelink.ServeAddress(dp, dataDir) != "" {
		return
	}
	if configPath == "" {
		fmt.Fprintln(w, "no session config found, so no console was started -- run `factoryd serve` for one.")
		return
	}
	QuickstartEnsureServe(dp, false, w, binaryPath, configPath, dataDir)
}

// WarnIfNoWorker tells the operator, when autostart is off, that a queued
// request has nothing driving it.
func WarnIfNoWorker(w io.Writer, dataDir string) {
	if held, err := QuickstartWorkerLockHeld(dataDir); err == nil && !held {
		fmt.Fprintln(w, "warning: no worker is driving this queue -- start one with `factoryd worker`.")
	}
}
