package main

import (
	"buildgate/internal/hostcontrol"
	"bytes"
	"context"
	"errors"
	"io"
	"os"
	"path/filepath"
	"strings"
	"testing"
	"time"
)

func stubTemporalProbe(dp *deps, t *testing.T, healthy func() bool) {
	t.Helper()
	oldHealthy, oldVersion := fakeTemporalOf(dp).healthyFn, fakeTemporalOf(dp).serverVersionFn
	oldTimeout, oldPoll := hostcontrol.TemporalStartTimeout, hostcontrol.TemporalPollInterval
	fakeTemporalOf(dp).healthyFn = func(context.Context, string) error {
		if healthy() {
			return nil
		}
		return errors.New("connection refused")
	}
	fakeTemporalOf(dp).serverVersionFn = func(context.Context, string) (string, error) {
		return hostcontrol.TemporalPinnedServerVersion, nil
	}
	hostcontrol.TemporalStartTimeout, hostcontrol.TemporalPollInterval = 200*time.Millisecond, 5*time.Millisecond
	t.Cleanup(func() {
		fakeTemporalOf(dp).healthyFn, fakeTemporalOf(dp).serverVersionFn = oldHealthy, oldVersion
		hostcontrol.TemporalStartTimeout, hostcontrol.TemporalPollInterval = oldTimeout, oldPoll
	})
	t.Setenv("XDG_CONFIG_HOME", t.TempDir())
	t.Setenv("HOME", t.TempDir()) // the Temporal directory is under HOME, not XDG_CONFIG_HOME
}

func TestDoctorCheckTemporal(t *testing.T) {
	dp := newTestDeps(t)
	old := fakeTemporalOf(dp).ensureFn
	t.Cleanup(func() { fakeTemporalOf(dp).ensureFn = old })
	stubTemporalProbe(dp, t, func() bool { return false })

	fakeTemporalOf(dp).ensureFn = func(context.Context, io.Writer) string { t.Fatal("ensureTemporal called without -fix"); return "" }
	check := doctorCheckTemporal(dp, context.Background(), false, false, io.Discard)
	if check.Err == nil || check.Advisory || !strings.Contains(check.Err.Error(), "builds need Temporal") || !strings.Contains(check.Fix, "factoryd doctor -fix") {
		t.Errorf("unreachable without -fix = %+v, want a non-advisory failure saying builds need Temporal and naming doctor -fix", check)
	}

	fakeTemporalOf(dp).ensureFn = func(context.Context, io.Writer) string { return "localhost:7233" }
	if check := doctorCheckTemporal(dp, context.Background(), true, false, io.Discard); check.Err != nil {
		t.Errorf("-fix that started Temporal = %+v, want ok", check)
	}
	fakeTemporalOf(dp).ensureFn = func(context.Context, io.Writer) string { return "" }
	if check := doctorCheckTemporal(dp, context.Background(), true, false, io.Discard); check.Err == nil || check.Advisory {
		t.Errorf("-fix that could not start Temporal = %+v, want a non-advisory failure", check)
	}
}

func TestDoctorCheckTemporalPassesForThePinnedServer(t *testing.T) {
	dp := newTestDeps(t)
	stubTemporalProbe(dp, t, func() bool { return true })
	check := doctorCheckTemporal(dp, context.Background(), false, false, io.Discard)
	if check.Err != nil || !strings.Contains(check.Detail, hostcontrol.TemporalPinnedServerVersion) {
		t.Errorf("check = %+v, want ok naming the pinned server version", check)
	}
}

func TestDoctorCheckTemporalFailsForAnotherServerVersion(t *testing.T) {
	dp := newTestDeps(t)
	stubTemporalProbe(dp, t, func() bool { return true })
	fakeTemporalOf(dp).serverVersionFn = func(context.Context, string) (string, error) { return "1.29.3", nil }
	check := doctorCheckTemporal(dp, context.Background(), false, false, io.Discard)
	if check.Err == nil || check.Advisory || !strings.Contains(check.Err.Error(), "server 1.29.3 and buildgate runs "+hostcontrol.TemporalPinnedServerVersion) || !strings.Contains(check.Fix, "factoryd doctor -fix") {
		t.Errorf("check = %+v, want a failure naming both versions and doctor -fix", check)
	}
}

// TestDoctorFixRemovesTheLegacyComposeContainersThenStartsTheServer: the
// retired stack answers at 7233 with another version; -fix removes exactly
// its running containers, then installs and starts the supervised server.
func TestDoctorFixRemovesTheLegacyComposeContainersThenStartsTheServer(t *testing.T) {
	dp := newTestDeps(t)
	stubTemporalProbe(dp, t, func() bool { return true })
	fakeTemporalOf(dp).serverVersionFn = func(context.Context, string) (string, error) { return "1.29.3", nil }
	fakeDockerOf(dp).existingFn = func(context.Context, string) ([]string, error) {
		return []string{"unrelated", "buildgate-temporal-1", "buildgate-postgresql-1"}, nil
	}
	var removed []string
	fakeDockerOf(dp).removeContainersFn = func(_ context.Context, _ string, names []string) error {
		removed = names
		return nil
	}
	ensured := false
	fakeTemporalOf(dp).ensureFn = func(context.Context, io.Writer) string { ensured = len(removed) > 0; return "localhost:7233" }
	var out bytes.Buffer
	check := doctorCheckTemporal(dp, context.Background(), true, false, &out)
	if check.Err != nil || !ensured {
		t.Fatalf("check = %+v ensured=%v\n%s", check, ensured, out.String())
	}
	if strings.Join(removed, ",") != "buildgate-temporal-1,buildgate-postgresql-1" {
		t.Errorf("removed %q, want exactly the retired stack's running containers", removed)
	}
	if !strings.Contains(out.String(), "removed the retired Docker Temporal stack") {
		t.Errorf("output lacks the removal line:\n%s", out.String())
	}
}

// TestDoctorFixRemovesStoppedLegacyContainersEvenWhenThePinnedServerIsUp: a
// stopped container with a restart policy comes back with the VM, so -fix
// removes it whenever Docker answers.
func TestDoctorFixRemovesStoppedLegacyContainersEvenWhenThePinnedServerIsUp(t *testing.T) {
	dp := newTestDeps(t)
	stubTemporalProbe(dp, t, func() bool { return true })
	fakeDockerOf(dp).existingFn = func(context.Context, string) ([]string, error) {
		return []string{"buildgate-temporal-ui-1", "unrelated"}, nil
	}
	var removed []string
	fakeDockerOf(dp).removeContainersFn = func(_ context.Context, _ string, names []string) error { removed = names; return nil }
	fakeTemporalOf(dp).ensureFn = func(context.Context, io.Writer) string {
		t.Fatal("ensure called for a healthy pinned server")
		return ""
	}
	if check := doctorCheckTemporal(dp, context.Background(), true, false, io.Discard); check.Err != nil {
		t.Fatalf("check = %+v", check)
	}
	if strings.Join(removed, ",") != "buildgate-temporal-ui-1" {
		t.Errorf("removed %q, want the stopped legacy container only", removed)
	}
	removed = nil
	doctorCheckTemporal(dp, context.Background(), false, false, io.Discard)
	if removed != nil {
		t.Errorf("a check without -fix removed %q", removed)
	}
}

// TestDoctorFixRefusesToRemoveTheLegacyStackWhileABuildRuns: removing it
// ends the build in resume_review, so -fix (which make install runs) refuses
// and names the build; -force removes it.
func TestDoctorFixRefusesToRemoveTheLegacyStackWhileABuildRuns(t *testing.T) {
	dp := newTestDeps(t)
	// The probe isolates XDG_CONFIG_HOME and HOME: the profile comes after.
	stubTemporalProbe(dp, t, func() bool { return false })
	stubStopSeams(dp, t)
	f := newProfileFixture(t, "default")
	worker := standIn(t)
	writeFreshHeartbeatWithoutAddress(t, f.roots["default"], worker.Process.Pid, "req-live")
	fakeDockerOf(dp).existingFn = func(context.Context, string) ([]string, error) { return []string{"buildgate-temporal-1"}, nil }
	var removed []string
	fakeDockerOf(dp).removeContainersFn = func(_ context.Context, _ string, names []string) error { removed = names; return nil }
	fakeTemporalOf(dp).ensureFn = func(context.Context, io.Writer) string { return "localhost:7233" }
	var out bytes.Buffer
	check := doctorCheckTemporal(dp, context.Background(), true, false, &out)
	if check.Err == nil || !strings.Contains(check.Err.Error(), "req-live") || !strings.Contains(check.Fix, "doctor -fix -force") {
		t.Errorf("check = %+v, want a refusal naming the build and -force", check)
	}
	if removed != nil {
		t.Errorf("removed %q while a build runs", removed)
	}
	if check := doctorCheckTemporal(dp, context.Background(), true, true, &out); check.Err != nil || len(removed) != 1 {
		t.Errorf("with -force: check = %+v removed %q", check, removed)
	}
}

func TestDoctorCheckTemporalUnreachableNamesTheLogAndThePortHolder(t *testing.T) {
	dp := newTestDeps(t)
	stubTemporalProbe(dp, t, func() bool { return false })
	check := doctorCheckTemporal(dp, context.Background(), false, false, io.Discard)
	for _, want := range []string{"temporal.log", "port 7233", "lsof"} {
		if !strings.Contains(check.Fix, want) {
			t.Errorf("fix lacks %q: %s", want, check.Fix)
		}
	}
}

func TestDoctorTemporalHostChecksStaySilentForAnotherServer(t *testing.T) {
	dp := newTestDeps(t)
	stubTemporalProbe(dp, t, func() bool { return true })
	t.Setenv("HOME", t.TempDir())
	fakeTemporalOf(dp).serverVersionFn = func(context.Context, string) (string, error) { return "1.31.0", nil }
	if checks := doctorTemporalHostChecks(dp, context.Background()); len(checks) != 0 {
		t.Errorf("rows about a server that is not ours: %+v", checks)
	}
}

func TestDoctorFixLeavesAForeignServerAlone(t *testing.T) {
	dp := newTestDeps(t)
	stubTemporalProbe(dp, t, func() bool { return true })
	fakeTemporalOf(dp).serverVersionFn = func(context.Context, string) (string, error) { return "1.31.0", nil }
	fakeTemporalOf(dp).ensureFn = func(context.Context, io.Writer) string { return "" }
	check := doctorCheckTemporal(dp, context.Background(), true, false, io.Discard)
	if check.Err == nil || !strings.Contains(check.Err.Error(), "server 1.31.0") {
		t.Errorf("check = %+v, want the foreign server named", check)
	}
}

func TestDoctorTemporalHostChecksWarnWhenUnsupervised(t *testing.T) {
	dp := newTestDeps(t)
	stubTemporalProbe(dp, t, func() bool { return true })
	t.Setenv("HOME", t.TempDir())
	checks := doctorTemporalHostChecks(dp, context.Background())
	if len(checks) != 1 || !checks[0].Advisory || checks[0].Err == nil || !strings.Contains(checks[0].Err.Error(), "Temporal is not supervised: it will not come back after a crash or reboot") {
		t.Fatalf("checks = %+v, want one advisory unsupervised row", checks)
	}
	// Supervised: a definition on disk and a running process.
	fakeHostOf(dp).serviceManagerFn = func() hostcontrol.ServiceManager { return hostcontrol.Launchd }
	fakeHostOf(dp).launchdServicePIDFn = func(string) (int, bool) { return 4242, true }
	path, err := hostcontrol.TemporalPlistPath()
	if err != nil {
		t.Fatal(err)
	}
	if err := os.MkdirAll(filepath.Dir(path), 0o755); err != nil {
		t.Fatal(err)
	}
	if err := os.WriteFile(path, []byte("<plist/>"), 0o644); err != nil {
		t.Fatal(err)
	}
	if checks := doctorTemporalHostChecks(dp, context.Background()); len(checks) != 0 {
		t.Errorf("a supervised, healthy Temporal on a local disk produced rows: %+v", checks)
	}
}

func TestDoctorTemporalHostChecksSayNothingWhenTemporalIsDown(t *testing.T) {
	dp := newTestDeps(t)
	stubTemporalProbe(dp, t, func() bool { return false })
	if checks := doctorTemporalHostChecks(dp, context.Background()); len(checks) != 0 {
		t.Errorf("checks = %+v, want none while Temporal is down", checks)
	}
}

// stubDependencySpawns replaces the spawn helpers with recorders and points
// launchd lookups at nothing, so no test starts a process or touches the
// operator's own LaunchAgents. workers counts host.spawnWorker calls.
func stubDependencySpawns(dp *deps, t *testing.T) (workers, serves *int) {
	t.Helper()
	t.Setenv("HOME", t.TempDir())
	t.Setenv("XDG_CONFIG_HOME", t.TempDir())
	t.Setenv("HOME", t.TempDir()) // the Temporal directory is under HOME, not XDG_CONFIG_HOME
	oldS, oldH, oldL := fakeHostOf(dp).spawnServeFn, fakeHostOf(dp).serveHealthzOKFn, dp.host.launchctlBinary()
	oldW, oldT := fakeHostOf(dp).spawnWorkerFn, fakeTemporalOf(dp).ensureFn
	// No Temporal unless a test names one.
	fakeTemporalOf(dp).ensureFn = func(context.Context, io.Writer) string { return "" }
	workers, serves = new(int), new(int)
	fakeHostOf(dp).spawnWorkerFn = func(io.Writer, string, string, string, []string, string, string) error { *workers++; return nil }
	fakeHostOf(dp).spawnServeFn = func(io.Writer, string, string, string, string) error { *serves++; return nil }
	fakeHostOf(dp).serveHealthzOKFn = func(string) bool { return false }
	fakeHostOf(dp).launchctlBinaryFn = func() string { return filepath.Join(t.TempDir(), "no-launchctl") }
	t.Cleanup(func() {
		fakeHostOf(dp).spawnServeFn, fakeHostOf(dp).serveHealthzOKFn, fakeHostOf(dp).launchctlBinaryFn = oldS, oldH, func() string { return oldL }
		fakeHostOf(dp).spawnWorkerFn, fakeTemporalOf(dp).ensureFn = oldW, oldT
	})
	return workers, serves
}

// TestStartDependenciesAfterSubmitWithoutTemporalStartsNoWorker proves there is
// no fallback driver: with no Temporal the worker is not started, serve still
// is, and the output says why and how to fix it.
func TestStartDependenciesAfterSubmitWithoutTemporalStartsNoWorker(t *testing.T) {
	dp := newTestDeps(t)
	t.Setenv(hostcontrol.AutostartEnvVar, "1")
	workers, serves := stubDependencySpawns(dp, t)
	dataDir := t.TempDir()
	configPath := filepath.Join(t.TempDir(), "config.yml")
	if err := os.WriteFile(configPath, []byte("{}\n"), 0o600); err != nil {
		t.Fatal(err)
	}
	var out bytes.Buffer
	startDependenciesAfterSubmit(dp, &out, configPath, dataDir)
	if *workers != 0 || *serves != 1 {
		t.Errorf("spawned worker %d and serve %d times, want 0 and 1; output:\n%s", *workers, *serves, out.String())
	}
	if !strings.Contains(out.String(), "the worker needs Temporal") || !strings.Contains(out.String(), "factoryd doctor -fix") {
		t.Errorf("output %q lacks the worker-needs-Temporal error and its fix", out.String())
	}
}

func TestStartDependenciesAfterSubmitStartsWorkerWhenTemporalIsUp(t *testing.T) {
	dp := newTestDeps(t)
	t.Setenv(hostcontrol.AutostartEnvVar, "1")
	_, serves := stubDependencySpawns(dp, t)
	fakeTemporalOf(dp).ensureFn = func(context.Context, io.Writer) string { return "temporal.example:7233" }
	var gotAddr, gotConfig string
	var workers int
	fakeHostOf(dp).spawnWorkerFn = func(_ io.Writer, _, configPath, _ string, _ []string, _ string, addr string) error {
		workers++
		gotAddr, gotConfig = addr, configPath
		return nil
	}
	configPath := filepath.Join(t.TempDir(), "config.yml")
	if err := os.WriteFile(configPath, []byte("{}\n"), 0o600); err != nil {
		t.Fatal(err)
	}
	var out bytes.Buffer
	startDependenciesAfterSubmit(dp, &out, configPath, t.TempDir())
	if workers != 1 || gotAddr != "temporal.example:7233" || gotConfig != configPath {
		t.Errorf("worker spawns = %d (addr %q, config %q), want 1 with the Temporal address and config", workers, gotAddr, gotConfig)
	}
	if *serves != 1 {
		t.Errorf("spawned serve %d times, want 1", *serves)
	}
}

func TestStartDependenciesAfterSubmitLeavesLiveDrainerAlone(t *testing.T) {
	dp := newTestDeps(t)
	t.Setenv(hostcontrol.AutostartEnvVar, "1")
	workers, _ := stubDependencySpawns(dp, t)
	dataDir := t.TempDir()
	release, err := acquireWorkerLock(dp, dataDir)
	if err != nil {
		t.Fatalf("hold the drain lock: %v", err)
	}
	defer release()
	var out bytes.Buffer
	startDependenciesAfterSubmit(dp, &out, "", dataDir)
	if *workers != 0 {
		t.Errorf("spawned worker %d times against a live drainer, want 0", *workers)
	}
	if !strings.Contains(out.String(), "no session config found") {
		t.Errorf("output %q lacks the one-line reason no console started", out.String())
	}
}

func TestStartDependenciesAfterSubmitAutostartOffOnlyWarns(t *testing.T) {
	dp := newTestDeps(t)
	t.Setenv(hostcontrol.AutostartEnvVar, "0")
	workers, serves := stubDependencySpawns(dp, t)
	var out bytes.Buffer
	startDependenciesAfterSubmit(dp, &out, "", t.TempDir())
	if *workers != 0 || *serves != 0 {
		t.Errorf("spawned worker %d and serve %d times with autostart off, want none", *workers, *serves)
	}
	if !strings.Contains(out.String(), "no worker is driving") {
		t.Errorf("output %q lacks the no-drainer warning", out.String())
	}
}
