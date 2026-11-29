package hostcontrol

import (
	"bytes"
	"context"
	"os"
	"path/filepath"
	"strings"
	"testing"

	"buildgate/internal/hostcontrol/hostcontroltest"
)

// newColimaFake points dp at a fake docker and colima on disk
// (hostcontroltest.NewColima) for the length of the test.
func newColimaFake(dp *fakeDeps, t *testing.T, ctxName string, infoDown bool, ps ...string) *hostcontroltest.Colima {
	t.Helper()
	f := hostcontroltest.NewColima(t, ctxName, infoDown, ps...)
	prevD, prevC := dp.DockerBinary(), dp.ColimaBinary()
	dp.dockerBinaryFn, dp.colimaBinaryFn = f.DockerBinary, f.ColimaBinary
	t.Cleanup(func() {
		dp.dockerBinaryFn, dp.colimaBinaryFn = func() string { return prevD }, func() string { return prevC }
	})
	t.Setenv("XDG_CONFIG_HOME", t.TempDir())
	return f
}

func TestColimaProfileArgs(t *testing.T) {
	if got := strings.Join(ColimaArgs("stop", "default"), " "); got != "stop" {
		t.Errorf("default profile args = %q", got)
	}
	if got := strings.Join(ColimaArgs("start", "work"), " "); got != "start --profile work" {
		t.Errorf("named profile args = %q", got)
	}
}

func TestColimaProfileDetection(t *testing.T) {
	dp := newFakeDeps(t)
	cases := []struct {
		ctx     string
		profile string
		ok      bool
	}{
		{"colima", "default", true},
		{"colima-work", "work", true},
		{"default", "", false},
		{"desktop-linux", "", false},
	}
	for _, c := range cases {
		newColimaFake(dp, t, c.ctx, false)
		profile, ok := ColimaProfile(dp, context.Background())
		if profile != c.profile || ok != c.ok {
			t.Errorf("context %q: got (%q, %v), want (%q, %v)", c.ctx, profile, ok, c.profile, c.ok)
		}
	}
}

func TestColimaProfileNeedsTheColimaBinary(t *testing.T) {
	dp := newFakeDeps(t)
	newColimaFake(dp, t, "colima", false)
	dp.colimaBinaryFn = func() string { return filepath.Join(t.TempDir(), "absent") }
	if _, ok := ColimaProfile(dp, context.Background()); ok {
		t.Error("colima context without a colima binary must not count as Colima")
	}
}

func TestAutostartStartsColimaWhenDockerIsDownThenProceeds(t *testing.T) {
	dp := newFakeDeps(t)
	t.Setenv(AutostartEnvVar, "1")
	f := newColimaFake(dp, t, "colima-work", true)
	f.SetList(t, `{"name":"work","status":"Stopped","memory":4294967296}`)
	roomyHost(dp)
	stubTemporalProbe(dp, t, func() bool {
		log, _ := os.ReadFile(f.DockerLog)
		return strings.Contains(string(log), "up -d")
	})
	dp.dockerBinaryFn = func() string { return filepath.Join(f.Dir, "docker") }
	t.Setenv("XDG_CONFIG_HOME", t.TempDir())
	var out bytes.Buffer
	if got := StartTemporal(dp, context.Background(), &out); got == "" {
		t.Fatalf("startTemporal failed:\n%s", out.String())
	}
	if got := strings.TrimSpace(f.ColimaCalls()); got != "list --json\nstart --profile work --activate=false" {
		t.Errorf("colima calls = %q, want the list, then start --profile work --activate=false", got)
	}
	if !strings.Contains(out.String(), "Temporal started at") {
		t.Errorf("output lacks the Temporal line:\n%s", out.String())
	}
}

func TestAutostartReportsWhyColimaCouldNotStart(t *testing.T) {
	dp := newFakeDeps(t)
	t.Setenv(AutostartEnvVar, "1")
	f := newColimaFake(dp, t, "colima", true)
	f.SetList(t, `{"name":"default","status":"Stopped","memory":4294967296}`)
	roomyHost(dp)
	if err := os.WriteFile(f.StartFail, nil, 0o644); err != nil {
		t.Fatal(err)
	}
	stubTemporalProbe(dp, t, func() bool { return false })
	dp.dockerBinaryFn = func() string { return filepath.Join(f.Dir, "docker") }
	t.Setenv("XDG_CONFIG_HOME", t.TempDir())
	var out bytes.Buffer
	if got := StartTemporal(dp, context.Background(), &out); got != "" {
		t.Fatalf("startTemporal = %q, want empty", got)
	}
	for _, want := range []string{"docker is not usable", "`colima start` failed", "colima-start.log"} {
		if !strings.Contains(out.String(), want) {
			t.Errorf("output lacks %q:\n%s", want, out.String())
		}
	}
	if log, _ := os.ReadFile(f.DockerLog); strings.Contains(string(log), "compose") {
		t.Errorf("compose ran although Colima did not start:\n%s", log)
	}
}

func TestAutostartDockerDownWithoutColimaStartsNothing(t *testing.T) {
	dp := newFakeDeps(t)
	t.Setenv(AutostartEnvVar, "1")
	f := newColimaFake(dp, t, "desktop-linux", true)
	stubTemporalProbe(dp, t, func() bool { return false })
	dp.dockerBinaryFn = func() string { return filepath.Join(f.Dir, "docker") }
	t.Setenv("XDG_CONFIG_HOME", t.TempDir())
	var out bytes.Buffer
	StartTemporal(dp, context.Background(), &out)
	if f.ColimaCalls() != "" {
		t.Errorf("colima ran although it is not the provider: %q", f.ColimaCalls())
	}
}

// TestAutostartIgnoresColimaWithoutItsContext: a context that is not
// colima's starts no VM, whatever profiles colima has.
func TestAutostartIgnoresColimaWithoutItsContext(t *testing.T) {
	dp := newFakeDeps(t)
	t.Setenv(AutostartEnvVar, "1")
	for _, name := range []string{"default", "desktop-linux", "orbstack"} {
		t.Run(name, func(t *testing.T) {
			f := newColimaFake(dp, t, name, true)
			f.SetList(t, `{"name":"default","status":"Stopped","memory":4294967296}`)
			stubTemporalProbe(dp, t, func() bool { return false })
			dp.dockerBinaryFn = func() string { return filepath.Join(f.Dir, "docker") }
			t.Setenv("XDG_CONFIG_HOME", t.TempDir())
			var out bytes.Buffer
			if got := StartTemporal(dp, context.Background(), &out); got != "" {
				t.Fatalf("startTemporal = %q", got)
			}
			if f.ColimaCalls() != "" || !strings.Contains(out.String(), "docker is not usable") {
				t.Errorf("colima=%q out=%q", f.ColimaCalls(), out.String())
			}
		})
	}
}

// TestAutostartRefusesAnUnpinnedStartWithoutHeadroom: the current context's
// VM is started only after the same headroom checks as the pinned one.
func TestAutostartRefusesAnUnpinnedStartWithoutHeadroom(t *testing.T) {
	dp := newFakeDeps(t)
	t.Setenv(AutostartEnvVar, "1")
	f := newColimaFake(dp, t, "colima", true)
	f.SetList(t, `{"name":"default","status":"Stopped","memory":8589934592}`)
	dp.hostResourcesFn = func() (uint64, int, error) { return 16 << 30, 8, nil }
	dp.vmStatFn = vmStatWith(10 << 30)
	err := ensureDocker(dp, context.Background(), &bytes.Buffer{}, "not reachable")
	if err == nil || !strings.Contains(err.Error(), "10 GiB of memory available") {
		t.Fatalf("ensureDocker = %v", err)
	}
	if strings.Contains(f.ColimaCalls(), "start") {
		t.Errorf("colima calls = %q", f.ColimaCalls())
	}
}

// TestStopAllStopsOnlyThePinnedVM: with no pin stop -all stops no Colima
// VM, whatever the current context names; with one it stops that profile
// only.
func TestStopAllStopsOnlyThePinnedVM(t *testing.T) {
	t.Setenv(AutostartEnvVar, "1")
	dp := newFakeDeps(t)
	f := newColimaFake(dp, t, "colima", false)
	var out bytes.Buffer
	StopColimaAfterStopAll(dp, &out)
	if f.ColimaCalls() != "" || !strings.Contains(out.String(), "no docker_context pins") {
		t.Errorf("unpinned: colima calls %q, out %q", f.ColimaCalls(), out.String())
	}
	dp.env["DOCKER_CONTEXT"] = "colima-buildgate"
	out.Reset()
	StopColimaAfterStopAll(dp, &out)
	if f.ColimaCalls() != "" {
		t.Errorf("an operator's DOCKER_CONTEXT alone stopped a VM: %q", f.ColimaCalls())
	}
	dp.env[PinnedDockerContextEnv] = "colima-buildgate"
	out.Reset()
	StopColimaAfterStopAll(dp, &out)
	if got := strings.TrimSpace(f.ColimaCalls()); got != "stop --profile buildgate" {
		t.Errorf("pinned: colima calls = %q", got)
	}
}

// colima stop sets the docker CLI's current context to "default"; the stop
// sets back the one the operator had, so their unpinned docker commands keep
// reaching a daemon.
func TestColimaStopKeepsTheOperatorsDockerContext(t *testing.T) {
	t.Setenv(AutostartEnvVar, "1")
	t.Setenv("DOCKER_CONTEXT", "colima-buildgate")
	dp := newFakeDeps(t)
	f := newColimaFake(dp, t, "colima", false)
	if err := stopColima(dp, context.Background(), "buildgate"); err != nil {
		t.Fatal(err)
	}
	if got := configuredDockerContext(dp, context.Background()); got != "colima" {
		t.Errorf("current context after the stop = %q, want the operator's colima", got)
	}
	log, _ := os.ReadFile(f.DockerLog)
	if !strings.Contains(string(log), "context use colima") {
		t.Errorf("docker calls = %q, want the context set back", log)
	}
}
