package hostcontrol

import (
	"errors"
	"fmt"
	"os"
	"path/filepath"
	"reflect"
	"strings"
	"testing"
	"time"
)

func TestServiceManagerFor(t *testing.T) {
	for goos, want := range map[string]ServiceManager{"darwin": Launchd, "linux": Systemd, "windows": NoServiceManager, "freebsd": NoServiceManager} {
		if got := ServiceManagerFor(goos); got != want {
			t.Errorf("ServiceManagerFor(%q) = %q, want %q", goos, got, want)
		}
	}
}

// TestSystemdQuoteRoundTrips: every word service install writes into a unit
// reads back as written, whatever it holds.
func TestSystemdQuoteRoundTrips(t *testing.T) {
	words := []string{"/home/op/.local/bin/factoryd", "worker", "-config", `/home/op/my "dir"/c.yml`, `a\b`, "50%", "$HOME", "with space", ""}
	quoted := make([]string, len(words))
	for i, w := range words {
		quoted[i] = SystemdQuote(w)
	}
	unit := "[Unit]\nDescription=x\n\n[Service]\nExecStart=" + strings.Join(quoted, " ") + "\nRestart=always\n"
	if got := SystemdExecStartArgs([]byte(unit)); !reflect.DeepEqual(got, words) {
		t.Errorf("round trip = %q, want %q", got, words)
	}
	if got := SystemdExecStartArgs([]byte("ExecStart=/usr/bin/factoryd serve  -data-dir /d\n")); !reflect.DeepEqual(got, []string{"/usr/bin/factoryd", "serve", "-data-dir", "/d"}) {
		t.Errorf("bare words = %q", got)
	}
	if got := SystemdExecStartArgs([]byte("[Service]\n")); got != nil {
		t.Errorf("no ExecStart = %q, want nil", got)
	}
}

func TestDefinitionPath(t *testing.T) {
	home := t.TempDir()
	t.Setenv("HOME", home)
	t.Setenv("XDG_CONFIG_HOME", "")
	got, err := Systemd.DefinitionPath(WorkerService)
	if err != nil || got != filepath.Join(home, ".config", "systemd", "user", "factoryd-worker.service") {
		t.Errorf("systemd worker = %q, %v", got, err)
	}
	// The user manager's search path, not this shell's XDG_CONFIG_HOME.
	t.Setenv("XDG_CONFIG_HOME", filepath.Join(home, "xdg"))
	if got, _ := Systemd.DefinitionPath(ServeService); got != filepath.Join(home, ".config", "systemd", "user", "factoryd-serve.service") {
		t.Errorf("systemd serve = %q", got)
	}
	if got, _ := Launchd.DefinitionPath(ServeService); got != filepath.Join(home, "Library", "LaunchAgents", ServeServiceLabel+".plist") {
		t.Errorf("launchd serve = %q", got)
	}
	if _, err := NoServiceManager.DefinitionPath(WorkerService); err == nil {
		t.Error("no service manager gave a path")
	}
}

func TestSystemdServicePIDNeedsAnActiveUnitWithAMainPID(t *testing.T) {
	dp := newFakeDeps(t)
	for _, c := range []struct {
		out  string
		err  error
		pid  int
		want bool
	}{
		{out: "ActiveState=active\nMainPID=4242\n", pid: 4242, want: true},
		{out: "MainPID=4242\nActiveState=activating\n"},
		{out: "ActiveState=active\nMainPID=0\n"},
		{out: "ActiveState=inactive\nMainPID=0\n"},
		{err: errors.New("Failed to connect to bus")},
	} {
		dp.systemctlFn = func(...string) ([]byte, error) { return []byte(c.out), c.err }
		pid, ok := SystemdServicePID(dp, "factoryd-worker.service")
		if ok != c.want || pid != c.pid {
			t.Errorf("%q: got (%d, %v), want (%d, %v)", c.out, pid, ok, c.pid, c.want)
		}
	}
}

func TestRestartServiceUsesTheManager(t *testing.T) {
	dp := newFakeDeps(t)
	var got []string
	dp.systemctlFn = func(args ...string) ([]byte, error) { got = append([]string{"systemctl"}, args...); return nil, nil }
	dp.launchctlFn = func(args ...string) ([]byte, error) { got = append([]string{"launchctl"}, args...); return nil, nil }

	dp.serviceManagerFn = func() ServiceManager { return Systemd }
	if err := RestartService(dp, ServeService); err != nil || strings.Join(got, " ") != "systemctl --user restart factoryd-serve.service" {
		t.Errorf("systemd: %q, %v", got, err)
	}
	dp.serviceManagerFn = func() ServiceManager { return Launchd }
	want := fmt.Sprintf("launchctl kickstart -k gui/%d/%s", os.Getuid(), WorkerServiceLabel)
	if err := RestartService(dp, WorkerService); err != nil || strings.Join(got, " ") != want {
		t.Errorf("launchd: %q, %v", got, err)
	}
	dp.serviceManagerFn = func() ServiceManager { return NoServiceManager }
	if err := RestartService(dp, WorkerService); err == nil {
		t.Error("restarted a service with no service manager")
	}
	dp.serviceManagerFn = func() ServiceManager { return Systemd }
	dp.systemctlFn = func(...string) ([]byte, error) { return []byte("Unit not found.\n"), errors.New("exit status 5") }
	if err := RestartService(dp, WorkerService); err == nil || !strings.Contains(err.Error(), "Unit not found.") {
		t.Errorf("a failed restart = %v, want systemctl's output in it", err)
	}
}

// TestStopLeavesASystemdSupervisedWorkerRunning: systemd would restart a
// worker stop killed, so stop names the unit and leaves it.
func TestStopLeavesASystemdSupervisedWorkerRunning(t *testing.T) {
	dp := newFakeDeps(t)
	dp.serviceManagerFn = func() ServiceManager { return Systemd }
	t.Setenv("HOME", t.TempDir())
	dir := t.TempDir()
	unitPath, _ := Systemd.DefinitionPath(WorkerService)
	if err := os.MkdirAll(filepath.Dir(unitPath), 0o755); err != nil {
		t.Fatal(err)
	}
	unit := "ExecStart=" + SystemdQuote("/bin/factoryd") + " worker -config /c.yml -data-dir " + SystemdQuote(dir) + "\n"
	if err := os.WriteFile(unitPath, []byte(unit), 0o644); err != nil {
		t.Fatal(err)
	}
	dp.systemctlFn = func(...string) ([]byte, error) { return []byte("ActiveState=active\nMainPID=99999999\n"), nil }

	var b strings.Builder
	out := StopDataDir(dp, &b, dir, false, time.Now())
	if !out.QueueLive || !strings.Contains(b.String(), "worker ("+dir+"): supervised by systemd (factoryd-worker.service), left running") {
		t.Errorf("stop = %+v, said %q", out, b.String())
	}
	if !ServiceSupervises(dp, WorkerService, dir) || ServiceSupervises(dp, WorkerService, t.TempDir()) {
		t.Error("ServiceSupervises does not follow the unit's -data-dir")
	}
}

const launchdSpawnScheduledCodesign = `gui/501/dev.factoryd.worker = {
	state = spawn scheduled
	last exit reason = OS_REASON_CODESIGNING
	last exit code = 78: EX_CONFIG
}`

const launchdRunningPrint = `gui/501/dev.factoryd.worker = {
	state = running
	pid = 4242
}`

// A job the kernel refused to respawn (its executable was rewritten in
// place) is not running after kickstart; one bootout and bootstrap registers
// it afresh, and the restart is then confirmed with the new pid.
func TestConfirmServiceRestartRegistersALaunchdJobAgainOnce(t *testing.T) {
	dp := newFakeDeps(t)
	dp.serviceManagerFn = func() ServiceManager { return Launchd }
	dp.sleepFn = func(time.Duration) {}
	var calls []string
	bootstrapped := false
	dp.launchctlFn = func(args ...string) ([]byte, error) {
		calls = append(calls, args[0])
		switch args[0] {
		case "bootstrap":
			bootstrapped = true
			return nil, nil
		case "print":
			if bootstrapped {
				return []byte(launchdRunningPrint), nil
			}
			return []byte(launchdSpawnScheduledCodesign), nil
		}
		return nil, nil
	}
	pid, err := ConfirmServiceRestart(dp, WorkerService, 100)
	if err != nil || pid != 4242 {
		t.Fatalf("pid %d, err %v; want 4242, nil", pid, err)
	}
	if n := strings.Count(strings.Join(calls, " "), "bootstrap"); n != 1 {
		t.Errorf("bootstrap ran %d times (%v), want once", n, calls)
	}
}

// A job that never runs is reported with the reason launchd gives, never as
// restarted.
func TestConfirmServiceRestartNamesTheReasonWhenTheJobNeverRuns(t *testing.T) {
	dp := newFakeDeps(t)
	dp.serviceManagerFn = func() ServiceManager { return Launchd }
	dp.sleepFn = func(time.Duration) {}
	dp.launchctlFn = func(args ...string) ([]byte, error) {
		if args[0] == "print" {
			return []byte(launchdSpawnScheduledCodesign), nil
		}
		return nil, nil
	}
	_, err := ConfirmServiceRestart(dp, WorkerService, 100)
	if err == nil || !strings.Contains(err.Error(), "OS_REASON_CODESIGNING") || !strings.Contains(err.Error(), "78: EX_CONFIG") {
		t.Fatalf("want an error naming the exit reason and code, got %v", err)
	}
}

// The old process still holding the service is not a restart.
func TestConfirmServiceRestartRefusesTheOldPID(t *testing.T) {
	dp := newFakeDeps(t)
	dp.serviceManagerFn = func() ServiceManager { return Launchd }
	dp.sleepFn = func(time.Duration) {}
	dp.launchctlFn = func(args ...string) ([]byte, error) {
		if args[0] == "print" {
			return []byte(launchdRunningPrint), nil
		}
		return nil, nil
	}
	if _, err := ConfirmServiceRestart(dp, WorkerService, 4242); err == nil {
		t.Fatal("want an error: the pid did not change")
	}
}

func TestConfirmServiceRestartSystemd(t *testing.T) {
	dp := newFakeDeps(t)
	dp.serviceManagerFn = func() ServiceManager { return Systemd }
	dp.sleepFn = func(time.Duration) {}
	dp.systemctlFn = func(args ...string) ([]byte, error) {
		return []byte("LoadState=loaded\nActiveState=active\nSubState=running\nMainPID=77\nResult=success\n"), nil
	}
	if pid, err := ConfirmServiceRestart(dp, ServeService, 5); err != nil || pid != 77 {
		t.Fatalf("pid %d, err %v", pid, err)
	}
	dp.systemctlFn = func(args ...string) ([]byte, error) {
		return []byte("LoadState=loaded\nActiveState=failed\nSubState=failed\nMainPID=0\nResult=exit-code\n"), nil
	}
	if _, err := ConfirmServiceRestart(dp, ServeService, 5); err == nil || !strings.Contains(err.Error(), "exit-code") {
		t.Fatalf("want the systemd result in the error, got %v", err)
	}
}
