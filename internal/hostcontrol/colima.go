package hostcontrol

import (
	"context"
	"fmt"
	"io"
	"os"
	"os/exec"
	"path/filepath"
	"regexp"
	"strings"
	"time"

	"buildgate/internal/sanitize"
	"buildgate/internal/spinner"
)

// On macOS the Docker daemon usually lives in a Colima VM. Measured
// 2026-10-04: once builds have run the VM holds its whole configured memory
// on the host and never gives it back until it stops, so `stop -all`
// stops it and autostart starts it again. `colima stop` removes the `colima`
// docker context, so a VM that `stop -all` stopped is remembered in a marker
// file; autostart restarts a VM that has the marker or whose docker context is
// still `colima` (after a reboot).
const (
	colimaStartTimeout = 3 * time.Minute
	colimaStopTimeout  = 2 * time.Minute
	// colimaIgnoredContainer is factoryd's own local registry; it does not
	// count as other work keeping the VM up.
	colimaIgnoredContainer = "factoryd-local-registry"
)

// colimaBinary is a boundary method so tests never touch the operator's real VM.
func RealColimaBinary(dp Deps) string { return "colima" }

// ColimaProfile reports the Colima profile that provides Docker: the docker
// context is `colima` (profile "default") or `colima-<name>`, and a colima
// binary is on PATH. Anything else is not Colima. The context is
// DOCKER_CONTEXT when it is set (the one docker_context pins, which need not
// exist yet), else what `docker context show` prints.
func ColimaProfile(dp Deps, ctx context.Context) (profile string, ok bool) {
	if _, err := exec.LookPath(dp.ColimaBinary()); err != nil {
		return "", false
	}
	if name, _ := dp.LookupEnv("DOCKER_CONTEXT"); name != "" {
		return colimaContextProfile(name)
	}
	ctx, cancel := context.WithTimeout(ctx, 20*time.Second)
	defer cancel()
	out, err := exec.CommandContext(ctx, dp.DockerBinary(), "context", "show").Output()
	if err != nil {
		return "", false
	}
	return colimaContextProfile(strings.TrimSpace(string(out)))
}

var colimaProfileName = regexp.MustCompile(`^[A-Za-z0-9_-]+$`)

// colimaToStart is the profile autostart may start (colima on PATH): the one
// docker_context pins, else the one the docker CLI's current context names.
// No other profile is ever started.
func colimaToStart(dp Deps, ctx context.Context) (profile string, ok bool) {
	if _, err := exec.LookPath(dp.ColimaBinary()); err != nil {
		return "", false
	}
	if p, ok := PinnedColimaProfile(dp); ok {
		return p, true
	}
	return ColimaProfile(dp, ctx)
}

func ColimaArgs(verb, profile string) []string {
	args := []string{verb}
	if profile != "default" {
		args = append(args, "--profile", profile)
	}
	return args
}

// runColimaStart runs colima with args (a `start`), logging to
// colima-start.log beside the Temporal server's log, behind a spinner that
// says doing. The error is a one-line reason naming the log file.
func runColimaStart(dp Deps, ctx context.Context, w io.Writer, profile string, args []string, timeout time.Duration, doing string) error {
	dir, err := TemporalStackDir()
	if err != nil {
		return err
	}
	logPath := filepath.Join(dir, "colima-start.log")
	logFile, err := os.OpenFile(logPath, os.O_CREATE|os.O_WRONLY|os.O_TRUNC, 0o644)
	if err != nil {
		return err
	}
	defer logFile.Close()
	ctx, cancel := context.WithTimeout(ctx, timeout)
	defer cancel()
	sp := spinner.New(w, spinner.IsTerminal(os.Stdout))
	sp.Start(fmt.Sprintf("%s (profile %s)", doing, profile))
	cmd := exec.CommandContext(ctx, dp.ColimaBinary(), args...)
	cmd.Stdout, cmd.Stderr = logFile, logFile
	if err := cmd.Run(); err != nil {
		sp.Stop("")
		return fmt.Errorf("`colima start` failed: %v; see %s", err, logPath)
	}
	sp.Stop(fmt.Sprintf("Colima started (profile %s)", profile))
	return nil
}

// OtherContainers names the running containers of the current docker context
// other than factoryd's own registry, which does not count as other work
// keeping the VM up.
func OtherContainers(dp Deps, ctx context.Context) ([]string, error) {
	psCtx, cancel := context.WithTimeout(ctx, 20*time.Second)
	defer cancel()
	out, err := exec.CommandContext(psCtx, dp.DockerBinary(), "ps", "--format", "{{.Names}}").Output()
	if err != nil {
		return nil, fmt.Errorf("docker ps failed: %v", err)
	}
	var others []string
	for _, name := range strings.Fields(string(out)) {
		if name != colimaIgnoredContainer {
			others = append(others, sanitize.Line(name))
		}
	}
	return others, nil
}

// stopColima runs `colima stop` for profile. colima stop also sets the docker
// CLI's current context to "default" (it has no --activate=false, which
// start has), so every docker command that pins no context, the operator's
// own included, would reach a socket nothing listens on. The current context
// read before the stop is set back after it when the stop changed it.
func stopColima(dp Deps, ctx context.Context, profile string) error {
	before := configuredDockerContext(dp, ctx)
	stopCtx, cancel := context.WithTimeout(ctx, colimaStopTimeout)
	defer cancel()
	out, err := exec.CommandContext(stopCtx, dp.ColimaBinary(), ColimaArgs("stop", profile)...).CombinedOutput()
	if err != nil {
		return fmt.Errorf("%v: %s", err, sanitize.Line(LastLine(string(out))))
	}
	if before != "" && configuredDockerContext(dp, ctx) != before {
		if _, useErr := runDockerConfigCommand(dp, ctx, "context", "use", before); useErr != nil {
			return fmt.Errorf("colima stop reset the docker context, and setting it back to %s failed: %v", before, useErr)
		}
	}
	return nil
}

// configuredDockerContext is the docker CLI's current context as its config
// records it (DOCKER_CONTEXT and DOCKER_HOST unset), "" when it cannot be read.
func configuredDockerContext(dp Deps, ctx context.Context) string {
	out, err := runDockerConfigCommand(dp, ctx, "context", "show")
	if err != nil {
		return ""
	}
	return strings.TrimSpace(string(out))
}

// runDockerConfigCommand runs a docker command that reads the CLI's own
// config, not a context or host this process's environment names, and
// returns its standard output.
func runDockerConfigCommand(dp Deps, ctx context.Context, args ...string) ([]byte, error) {
	ctx, cancel := context.WithTimeout(ctx, 20*time.Second)
	defer cancel()
	cmd := exec.CommandContext(ctx, dp.DockerBinary(), args...)
	for _, kv := range os.Environ() {
		if !strings.HasPrefix(kv, "DOCKER_CONTEXT=") && !strings.HasPrefix(kv, "DOCKER_HOST=") {
			cmd.Env = append(cmd.Env, kv)
		}
	}
	return cmd.Output()
}

// StopColimaAfterStopAll applies the stop -all rule once Temporal was
// stopped: stop the VM docker_context pins when nothing else runs in it.
// With no pin no Colima VM is stopped: the one the docker CLI's current
// context names may be another project's. It prints one line and never
// fails stop.
func StopColimaAfterStopAll(dp Deps, w io.Writer) {
	ctx := context.Background()
	if _, err := exec.LookPath(dp.ColimaBinary()); err != nil {
		return
	}
	profile, ok := PinnedColimaProfile(dp)
	if !ok {
		fmt.Fprintln(w, "colima: left running (no docker_context pins a Colima VM of buildgate's)")
		return
	}
	if !AutostartEnabled() {
		fmt.Fprintf(w, "colima: left running (%s=0: nothing would start it again)\n", AutostartEnvVar)
		return
	}
	others, err := OtherContainers(dp, ctx)
	if err != nil {
		fmt.Fprintf(w, "colima: could not stop: %v\n", err)
		return
	}
	if len(others) > 0 {
		shown := others
		if len(shown) > 5 {
			shown = shown[:5]
		}
		fmt.Fprintf(w, "colima: left running, other containers are up: %s\n", strings.Join(shown, ", "))
		return
	}
	if err := stopColima(dp, ctx, profile); err != nil {
		fmt.Fprintf(w, "colima: could not stop: %v\n", err)
		return
	}
	fmt.Fprintf(w, "colima: stopped (profile %s); the next factoryd command starts it\n", profile)
}
