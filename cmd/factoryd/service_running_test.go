package main

import (
	"bytes"
	"errors"
	"os"
	"path/filepath"
	"strings"
	"testing"
	"time"

	"buildgate/internal/hostcontrol"
)

const launchdCodesignKill = "gui/501/dev.factoryd.worker = {\n\tstate = spawn scheduled\n\tlast exit reason = OS_REASON_CODESIGNING\n\tlast exit code = 78: EX_CONFIG\n}"

// serviceRunningHarness installs a worker plist for dataDir under the test
// HOME and answers launchctl from print, which each test sets.
func serviceRunningHarness(t *testing.T) (dp *deps, dataDir string, calls *[]string, print *func(bootstrapped bool) ([]byte, error)) {
	t.Helper()
	dp = newTestDeps(t)
	dataDir = t.TempDir()
	plist, err := hostcontrol.WorkerPlistPath()
	if err != nil {
		t.Fatal(err)
	}
	if err := os.MkdirAll(filepath.Dir(plist), 0o755); err != nil {
		t.Fatal(err)
	}
	body := "<plist><dict><key>ProgramArguments</key><array><string>/installed/factoryd</string><string>worker</string><string>-data-dir</string><string>" + dataDir + "</string></array></dict></plist>"
	if err := os.WriteFile(plist, []byte(body), 0o644); err != nil {
		t.Fatal(err)
	}
	t.Cleanup(func() { _ = os.Remove(plist) })
	h := fakeHostOf(dp)
	h.serviceManagerFn = func() hostcontrol.ServiceManager { return hostcontrol.Launchd }
	h.sleepFn = func(time.Duration) {}
	h.runUpgradeCommandFn = func(upgradeCmd) ([]byte, error) { return nil, nil }
	var log []string
	var printFn func(bool) ([]byte, error)
	bootstrapped := false
	h.launchctlFn = func(args ...string) ([]byte, error) {
		log = append(log, args[0])
		if args[0] == "bootstrap" {
			bootstrapped = true
		}
		if args[0] == "print" {
			return printFn(bootstrapped)
		}
		return nil, nil
	}
	return dp, dataDir, &log, &printFn
}

func TestRestartReRegistersAJobTheKernelKilledAndReportsItRunning(t *testing.T) {
	dp, dataDir, calls, print := serviceRunningHarness(t)
	*print = func(bootstrapped bool) ([]byte, error) {
		if bootstrapped {
			return []byte("gui/501/dev.factoryd.worker = {\n\tstate = running\n\tpid = 555\n}"), nil
		}
		return []byte(launchdCodesignKill), nil
	}
	var out bytes.Buffer
	p := upgradeProcess{Kind: "worker", DataDir: dataDir, Supervisor: hostcontrol.Launchd, Service: hostcontrol.WorkerService}
	got, failed := upgradeRestart(dp, &out, "/installed/factoryd", []upgradeProcess{p})
	if len(failed) != 0 || len(got) != 1 || !strings.Contains(got[0], "pid 555") {
		t.Fatalf("restarted %v, failed %v\n%s", got, failed, out.String())
	}
	if !strings.Contains(strings.Join(*calls, " "), "bootout bootstrap") {
		t.Errorf("launchctl calls %v: want a bootout then a bootstrap", *calls)
	}
}

func TestRestartFailsWhenTheJobNeverRuns(t *testing.T) {
	dp, dataDir, _, print := serviceRunningHarness(t)
	*print = func(bool) ([]byte, error) { return []byte(launchdCodesignKill), nil }
	var out bytes.Buffer
	p := upgradeProcess{Kind: "worker", DataDir: dataDir, Supervisor: hostcontrol.Launchd, Service: hostcontrol.WorkerService}
	got, failed := upgradeRestart(dp, &out, "/installed/factoryd", []upgradeProcess{p})
	if len(got) != 0 || len(failed) != 1 || !strings.Contains(out.String(), "OS_REASON_CODESIGNING") {
		t.Fatalf("restarted %v, failed %v, want one failure naming the reason\n%s", got, failed, out.String())
	}
}

func TestDoctorFailsALoadedServiceThatIsNotRunning(t *testing.T) {
	dp, dataDir, _, print := serviceRunningHarness(t)
	*print = func(bool) ([]byte, error) { return []byte(launchdCodesignKill), nil }
	checks := doctorServiceRunningChecks(dp, dataDir)
	if len(checks) != 1 || checks[0].Err == nil || !strings.Contains(checks[0].Err.Error(), "OS_REASON_CODESIGNING") || !strings.Contains(checks[0].Fix, "factoryd restart") {
		t.Fatalf("checks = %+v", checks)
	}
	*print = func(bool) ([]byte, error) { return []byte("gui/501/x = {\n\tstate = running\n\tpid = 9\n}"), nil }
	if checks := doctorServiceRunningChecks(dp, dataDir); len(checks) != 0 {
		t.Errorf("a running service got rows: %+v", checks)
	}
	*print = func(bool) ([]byte, error) { return nil, errors.New("not loaded") }
	if checks := doctorServiceRunningChecks(dp, dataDir); len(checks) != 0 {
		t.Errorf("a service that is not loaded got rows: %+v", checks)
	}
}
