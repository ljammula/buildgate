package hostcontrol

import (
	"bytes"
	"context"
	"os"
	"path/filepath"
	"strings"
	"testing"
	"time"
)

// missingContextDocker is a docker CLI whose selected context has no
// metadata, as after `docker context rm` or a deleted ~/.docker.
func missingContextDocker(t *testing.T) string {
	t.Helper()
	path := filepath.Join(t.TempDir(), "docker")
	script := "#!/bin/sh\n" +
		`echo 'Failed to initialize: unable to resolve docker endpoint: context "colima-buildgate": context not found: open /x/meta.json: no such file or directory' >&2` + "\n" +
		"exit 1\n"
	if err := os.WriteFile(path, []byte(script), 0o755); err != nil {
		t.Fatal(err)
	}
	return path
}

func TestOpenShellStopTreatsAMissingDockerContextAsNotRunning(t *testing.T) {
	f := newOpenShellFixture(t)
	docker := missingContextDocker(t)
	f.dp.dockerBinaryFn = func() string { return docker }
	f.dp.sandboxNamesFn = func(context.Context) ([]string, error) { return nil, nil }
	var out bytes.Buffer
	stopped, err := StopOpenShell(f.dp, context.Background(), &out, nil, time.Now(), time.Minute)
	if err != nil || stopped {
		t.Fatalf("stopped=%v err=%v, want not running and no error\n%s", stopped, err, out.String())
	}
	if !strings.Contains(out.String(), `docker context "colima-buildgate" no longer exists`) {
		t.Errorf("output lacks the reason:\n%s", out.String())
	}
}

func TestTemporalStopTreatsAMissingDockerContextAsNotRunning(t *testing.T) {
	dp := newFakeDeps(t)
	t.Setenv("XDG_CONFIG_HOME", t.TempDir())
	docker := missingContextDocker(t)
	dp.dockerBinaryFn = func() string { return docker }
	var out bytes.Buffer
	stopped, err := StopTemporal(dp, &out)
	if err != nil || stopped {
		t.Fatalf("stopped=%v err=%v, want not running and no error\n%s", stopped, err, out.String())
	}
	if !strings.Contains(out.String(), `docker context "colima-buildgate" no longer exists`) {
		t.Errorf("output lacks the reason:\n%s", out.String())
	}
}

func TestMissingDockerContextIgnoresOtherDockerFailures(t *testing.T) {
	for _, out := range []string{
		"Cannot connect to the Docker daemon at unix:///var/run/docker.sock. Is the docker daemon running?",
		"service \"gateway\" is not running",
		"",
	} {
		if name, ok := MissingDockerContext(out); ok {
			t.Errorf("MissingDockerContext(%q) = %q, true; want false", out, name)
		}
	}
}
