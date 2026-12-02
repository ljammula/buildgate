package main

import (
	"buildgate/internal/hostcontrol"
	"buildgate/internal/hostcontrol/hostcontroltest"
	"bytes"
	"errors"
	"os"
	"path/filepath"
	"strings"
	"testing"
)

// newColimaFake points dp at a fake docker and colima on disk
// (hostcontroltest.NewColima) for the length of the test.
func newColimaFake(dp *deps, t *testing.T, ctxName string, infoDown bool, ps ...string) *hostcontroltest.Colima {
	t.Helper()
	f := hostcontroltest.NewColima(t, ctxName, infoDown, ps...)
	prevD, prevC := dp.docker.dockerBinary(), dp.docker.colimaBinary()
	fakeDockerOf(dp).dockerBinaryFn, fakeDockerOf(dp).colimaBinaryFn = f.DockerBinary, f.ColimaBinary
	t.Cleanup(func() {
		fakeDockerOf(dp).dockerBinaryFn, fakeDockerOf(dp).colimaBinaryFn = func() string { return prevD }, func() string { return prevC }
	})
	t.Setenv("XDG_CONFIG_HOME", t.TempDir())
	t.Setenv("HOME", t.TempDir()) // the Temporal directory is under HOME, not XDG_CONFIG_HOME
	return f
}

func runStopAll(dp *deps, t *testing.T, args ...string) string {
	t.Helper()
	stubStopSeams(dp, t)
	newProfileFixture(t, "default")
	t.Setenv("HOME", t.TempDir())
	var out bytes.Buffer
	if err := stopRun(dp, args, &out); err != nil {
		t.Fatalf("stop %v: %v\n%s", args, err, out.String())
	}
	return out.String()
}

// pinWork pins dp's process to the Colima profile work, as a config's
// docker_context: colima-work does at dispatch.
func pinWork(dp *deps) {
	fakeHostOf(dp).env["DOCKER_CONTEXT"] = "colima-work"
	fakeHostOf(dp).env[pinnedDockerContextEnv] = "colima-work"
}

func TestStopAllStopsColimaWhenNothingElseRuns(t *testing.T) {
	dp := newTestDeps(t)
	t.Setenv(hostcontrol.AutostartEnvVar, "1")
	f := newColimaFake(dp, t, "colima-work", false, "factoryd-local-registry")
	pinWork(dp)
	out := runStopAll(dp, t, "-all")
	if got := strings.TrimSpace(f.ColimaCalls()); got != "stop --profile work" {
		t.Errorf("colima calls = %q", got)
	}
	if want := "colima: stopped (profile work); the next factoryd command starts it"; !strings.Contains(out, want) {
		t.Errorf("output lacks %q:\n%s", want, out)
	}
}

func TestStopAllLeavesColimaWhenOtherContainersRun(t *testing.T) {
	dp := newTestDeps(t)
	t.Setenv(hostcontrol.AutostartEnvVar, "1")
	f := newColimaFake(dp, t, "colima", false, "a", "b", "c", "d", "e", "f", "g")
	pinWork(dp)
	out := runStopAll(dp, t, "-all")
	if f.ColimaCalls() != "" {
		t.Errorf("colima stopped with other containers up: %q", f.ColimaCalls())
	}
	if want := "colima: left running, other containers are up: a, b, c, d, e\n"; !strings.Contains(out, want) {
		t.Errorf("output lacks %q:\n%s", want, out)
	}
}

func TestStopAllLeavesColimaWhenAutostartIsOff(t *testing.T) {
	dp := newTestDeps(t)
	t.Setenv(hostcontrol.AutostartEnvVar, "0")
	f := newColimaFake(dp, t, "colima", false)
	pinWork(dp)
	out := runStopAll(dp, t, "-all")
	if f.ColimaCalls() != "" {
		t.Errorf("colima stopped under FACTORYD_AUTOSTART=0: %q", f.ColimaCalls())
	}
	if want := "colima: left running (FACTORYD_AUTOSTART=0: nothing would start it again)"; !strings.Contains(out, want) {
		t.Errorf("output lacks %q:\n%s", want, out)
	}
}

func TestStopAllColimaStopFailureDoesNotFailStop(t *testing.T) {
	dp := newTestDeps(t)
	t.Setenv(hostcontrol.AutostartEnvVar, "1")
	f := newColimaFake(dp, t, "colima", false)
	pinWork(dp)
	if err := os.WriteFile(f.StopFail, nil, 0o644); err != nil {
		t.Fatal(err)
	}
	out := runStopAll(dp, t, "-all")
	if !strings.Contains(out, "colima: could not stop:") || !strings.Contains(out, "stop boom") {
		t.Errorf("output lacks the stop failure:\n%s", out)
	}
}

func TestStopWithoutAllNeverTouchesColima(t *testing.T) {
	dp := newTestDeps(t)
	t.Setenv(hostcontrol.AutostartEnvVar, "1")
	f := newColimaFake(dp, t, "colima", false)
	stubStopSeams(dp, t)
	dir := t.TempDir()
	var out bytes.Buffer
	if err := stopRun(dp, []string{"-data-dir", dir}, &out); err != nil {
		t.Fatal(err)
	}
	if f.ColimaCalls() != "" || strings.Contains(out.String(), "colima") {
		t.Errorf("stop without -all touched colima: %q\n%s", f.ColimaCalls(), out.String())
	}
}

func TestStopAllKeepsColimaWhenTemporalWasNotStopped(t *testing.T) {
	dp := newTestDeps(t)
	t.Setenv(hostcontrol.AutostartEnvVar, "1")
	f := newColimaFake(dp, t, "colima", false)
	// A service manager that refuses to stop the running server: Temporal
	// was not stopped.
	stubStopSeams(dp, t)
	fakeHostOf(dp).serviceManagerFn = func() hostcontrol.ServiceManager { return hostcontrol.Launchd }
	fakeHostOf(dp).launchdServicePIDFn = func(domain string) (int, bool) {
		return 4242, strings.HasSuffix(domain, "/"+hostcontrol.TemporalService.Label)
	}
	fakeHostOf(dp).launchctlFn = func(...string) ([]byte, error) { return []byte("boom"), errors.New("exit status 1") }
	newProfileFixture(t, "default")
	t.Setenv("HOME", t.TempDir())
	if err := stopRun(dp, []string{"-all"}, &bytes.Buffer{}); err == nil {
		t.Fatal("want a stop failure")
	}
	if f.ColimaCalls() != "" {
		t.Errorf("colima stopped although Temporal was not: %q", f.ColimaCalls())
	}
}

func TestUninstallStopLeavesColimaRunning(t *testing.T) {
	dp := newTestDeps(t)
	t.Setenv(hostcontrol.AutostartEnvVar, "1")
	f := newColimaFake(dp, t, "colima", false)
	stubStopSeams(dp, t)
	newProfileFixture(t, "default")
	t.Setenv("HOME", t.TempDir())
	env := newUninstallEnv(dp, t.TempDir(), filepath.Join(t.TempDir(), "factoryd"), &bytes.Buffer{})
	if err := env.stop([]string{"-all"}); err != nil {
		t.Fatalf("uninstall's stop: %v", err)
	}
	if f.ColimaCalls() != "" {
		t.Errorf("uninstall stopped colima: %q", f.ColimaCalls())
	}
}

// TestStopAllWithoutAPinStopsNoColima: the current context's VM may be
// another project's, and so may one the operator exported DOCKER_CONTEXT
// for: only factoryd's own pin (the marker equal to DOCKER_CONTEXT) counts.
func TestStopAllWithoutAPinStopsNoColima(t *testing.T) {
	for name, env := range map[string]map[string]string{
		"no DOCKER_CONTEXT":       {},
		"an operator's":           {"DOCKER_CONTEXT": "colima-work"},
		"a marker for another VM": {"DOCKER_CONTEXT": "colima-work", pinnedDockerContextEnv: "colima-buildgate"},
	} {
		t.Run(name, func(t *testing.T) {
			dp := newTestDeps(t)
			t.Setenv(hostcontrol.AutostartEnvVar, "1")
			f := newColimaFake(dp, t, "colima", false)
			fakeHostOf(dp).env = env
			out := runStopAll(dp, t, "-all")
			if f.ColimaCalls() != "" || !strings.Contains(out, "no docker_context pins") {
				t.Errorf("colima calls = %q\n%s", f.ColimaCalls(), out)
			}
		})
	}
}
