package hostcontrol

import (
	"context"
	"errors"
	"io"
	"os"
	"strings"
	"testing"
	"time"
)

// stubTemporalProbe makes the Temporal health probe answer healthy() and
// shortens the start wait, so no test dials a server or waits minutes. The
// server it "finds" is the pinned version.
func stubTemporalProbe(dp *fakeDeps, t *testing.T, healthy func() bool) {
	t.Helper()
	oldHealthy := dp.temporalHealthyFn
	oldTimeout, oldPoll := TemporalStartTimeout, TemporalPollInterval
	dp.temporalHealthyFn = func(context.Context, string) error {
		if healthy() {
			return nil
		}
		return errors.New("connection refused")
	}
	dp.serverVersionFn = func(context.Context, string) (string, error) { return TemporalPinnedServerVersion, nil }
	TemporalStartTimeout, TemporalPollInterval = 200*time.Millisecond, 5*time.Millisecond
	t.Cleanup(func() {
		dp.temporalHealthyFn = oldHealthy
		TemporalStartTimeout, TemporalPollInterval = oldTimeout, oldPoll
	})
	t.Setenv("XDG_CONFIG_HOME", t.TempDir())
	t.Setenv("HOME", t.TempDir()) // the Temporal directory is under HOME, not XDG_CONFIG_HOME
}

func TestAutostartEnabled(t *testing.T) {
	t.Setenv(AutostartEnvVar, "0")
	if AutostartEnabled() {
		t.Error("autostartEnabled with FACTORYD_AUTOSTART=0 = true")
	}
	t.Setenv(AutostartEnvVar, "1")
	if !AutostartEnabled() {
		t.Error("autostartEnabled with FACTORYD_AUTOSTART=1 = false")
	}
	os.Unsetenv(AutostartEnvVar)
	if !AutostartEnabled() {
		t.Error("autostartEnabled with the variable unset = false; want on by default")
	}
}

func TestResolveTemporalAddress(t *testing.T) {
	dp := newFakeDeps(t)
	t.Setenv(AutostartEnvVar, "1")
	old := dp.ensureTemporalFn
	t.Cleanup(func() { dp.ensureTemporalFn = old })
	var calls int
	dp.ensureTemporalFn = func(context.Context, io.Writer) string { calls++; return "localhost:7233" }

	if addr, err := ResolveTemporalAddress(dp, context.Background(), "10.0.0.5:7233", io.Discard); err != nil || addr != "10.0.0.5:7233" || calls != 0 {
		t.Errorf("explicit: got (%q, %v) after %d checks, want the address forwarded with no check", addr, err, calls)
	}
	if addr, err := ResolveTemporalAddress(dp, context.Background(), "none", io.Discard); err != nil || addr != "none" || calls != 0 {
		t.Errorf("none is just a host name: got (%q, %v) after %d checks, want it forwarded unchanged", addr, err, calls)
	}
	if addr, err := ResolveTemporalAddress(dp, context.Background(), "", io.Discard); err != nil || addr != "localhost:7233" || calls != 1 {
		t.Errorf("auto: got (%q, %v) after %d checks, want the ensured address", addr, err, calls)
	}
	dp.ensureTemporalFn = func(context.Context, io.Writer) string { return "" }
	if addr, err := ResolveTemporalAddress(dp, context.Background(), "", io.Discard); err == nil || addr != "" || !strings.Contains(err.Error(), "builds run only on Temporal") {
		t.Errorf("auto without Temporal: got (%q, %v), want an error saying builds run only on Temporal", addr, err)
	}
	// FACTORYD_AUTOSTART=0: nothing is selected automatically and Temporal
	// is not even probed.
	t.Setenv(AutostartEnvVar, "0")
	calls = 0
	dp.ensureTemporalFn = func(context.Context, io.Writer) string { calls++; return "localhost:7233" }
	_, err := ResolveTemporalAddress(dp, context.Background(), "", io.Discard)
	if want := "no Temporal address: pass -temporal-address (FACTORYD_AUTOSTART=0 starts nothing)"; err == nil || err.Error() != want || calls != 0 {
		t.Errorf("autostart off: got error %v after %d checks, want %q with no check", err, calls, want)
	}
}

func TestWorkerSpawnArgs(t *testing.T) {
	got := strings.Join(WorkerSpawnArgs("c.yml", "d", "temporal.example:7233"), " ")
	if want := "worker -config c.yml -data-dir d -temporal-address temporal.example:7233"; got != want {
		t.Errorf("worker argv = %q, want %q", got, want)
	}
}

// TestShellCredentialEnvKeepsOnlyTheCopilotToken proves a worker started from
// a shell gets the shell's GITHUB_COPILOT_TOKEN and never its
// ANTHROPIC_API_KEY: no route reads a key from the environment.
func TestShellCredentialEnvKeepsOnlyTheCopilotToken(t *testing.T) {
	t.Setenv("ANTHROPIC_API_KEY", "sk-test")
	t.Setenv("GITHUB_COPILOT_TOKEN", "")
	got := QuickstartChildEnv(ShellCredentialEnv())
	var anthropic, copilot []string
	for _, kv := range got {
		switch {
		case strings.HasPrefix(kv, "ANTHROPIC_API_KEY="):
			anthropic = append(anthropic, kv)
		case strings.HasPrefix(kv, "GITHUB_COPILOT_TOKEN="):
			copilot = append(copilot, kv)
		}
	}
	if len(anthropic) != 0 {
		t.Errorf("child ANTHROPIC_API_KEY entries = %v, want none", anthropic)
	}
	if len(copilot) != 1 || copilot[0] != "GITHUB_COPILOT_TOKEN=" {
		t.Errorf("child GITHUB_COPILOT_TOKEN entries = %v, want exactly the shell's (empty) value", copilot)
	}
}
