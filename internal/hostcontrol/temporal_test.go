package hostcontrol

import (
	"archive/tar"
	"bytes"
	"compress/gzip"
	"context"
	"crypto/sha256"
	"encoding/hex"
	"errors"
	"fmt"
	"io"
	"net/http"
	"net/http/httptest"
	"os"
	"path/filepath"
	"regexp"
	"strconv"
	"strings"
	"testing"
)

// temporalRig is a fake host for starting the Temporal server: a service
// manager, a pinned-version server that answers once started, and the calls
// each boundary saw.
type temporalRig struct {
	dp       *fakeDeps
	dir      string
	binary   string
	started  bool
	launchd  [][]string
	systemd  [][]string
	spawned  [][]string
	ensured  int
	pidPaths []string
}

func newTemporalRig(t *testing.T, m ServiceManager) *temporalRig {
	t.Helper()
	t.Setenv(AutostartEnvVar, "1")
	dp := newFakeDeps(t)
	r := &temporalRig{dp: dp}
	stubTemporalProbe(dp, t, func() bool { return r.started })
	dir, err := TemporalStackPath()
	if err != nil {
		t.Fatal(err)
	}
	r.dir = dir
	r.binary = TemporalBinaryPath(dir)
	dp.serviceManagerFn = func() ServiceManager { return m }
	dp.ensureBinaryFn = func(context.Context) (string, error) { r.ensured++; return r.binary, nil }
	dp.launchctlFn = func(args ...string) ([]byte, error) {
		r.launchd = append(r.launchd, args)
		if len(args) > 0 && args[0] == "bootstrap" {
			r.started = true
		}
		return nil, nil
	}
	dp.systemctlFn = func(args ...string) ([]byte, error) {
		r.systemd = append(r.systemd, args)
		if len(args) > 1 && (args[1] == "start" || args[1] == "restart") {
			r.started = true
		}
		return nil, nil
	}
	dp.spawnTemporalFn = func(_ io.Writer, binary string, args []string, pidPath, logPath string) error {
		r.spawned = append(r.spawned, append([]string{binary}, args...))
		r.pidPaths = append(r.pidPaths, pidPath)
		r.started = true
		return nil
	}
	return r
}

func TestStartTemporalInstallsAndStartsTheSupervisedServer(t *testing.T) {
	r := newTemporalRig(t, Launchd)
	var out bytes.Buffer
	if got := StartTemporal(r.dp, context.Background(), &out); got != "localhost:7233" {
		t.Fatalf("StartTemporal = %q\n%s", got, out.String())
	}
	if r.ensured != 1 {
		t.Errorf("the binary was ensured %d times, want 1", r.ensured)
	}
	path, err := TemporalPlistPath()
	if err != nil {
		t.Fatal(err)
	}
	plist, err := os.ReadFile(path)
	if err != nil {
		t.Fatalf("the LaunchAgent was not written: %v", err)
	}
	if got, want := ProgramArgumentsStrings(plist), TemporalServerArgs(r.binary, r.dir); strings.Join(got, "\n") != strings.Join(want, "\n") {
		t.Errorf("plist argv = %q, want the pinned server's %q", got, want)
	}
	if len(r.launchd) == 0 || r.launchd[len(r.launchd)-1][0] != "bootstrap" ||
		r.launchd[len(r.launchd)-1][1] != "gui/"+strconv.Itoa(os.Getuid()) || r.launchd[len(r.launchd)-1][2] != path {
		t.Errorf("launchctl calls = %q, want a bootstrap of the plist into the user's domain", r.launchd)
	}
	if len(r.spawned) != 0 {
		t.Errorf("a supervised server was also spawned: %q", r.spawned)
	}
	if !strings.Contains(out.String(), "Temporal started at") || strings.Contains(out.String(), "not supervised") {
		t.Errorf("output:\n%s", out.String())
	}
}

func TestStartTemporalInstallsTheSystemdUnit(t *testing.T) {
	r := newTemporalRig(t, Systemd)
	var out bytes.Buffer
	if got := StartTemporal(r.dp, context.Background(), &out); got == "" {
		t.Fatalf("StartTemporal failed:\n%s", out.String())
	}
	path, err := Systemd.DefinitionPath(TemporalService)
	if err != nil {
		t.Fatal(err)
	}
	unit, err := os.ReadFile(path)
	if err != nil {
		t.Fatalf("the unit was not written: %v", err)
	}
	if got, want := SystemdExecStartArgs(unit), TemporalServerArgs(r.binary, r.dir); strings.Join(got, "\n") != strings.Join(want, "\n") {
		t.Errorf("ExecStart = %q, want %q", got, want)
	}
	var calls []string
	for _, c := range r.systemd {
		calls = append(calls, strings.Join(c, " "))
	}
	want := []string{"--user show-environment", "--user daemon-reload", "--user enable " + TemporalService.Unit, "--user restart " + TemporalService.Unit}
	if strings.Join(calls, "|") != strings.Join(want, "|") {
		t.Errorf("systemctl calls = %q, want %q", calls, want)
	}
}

func TestStartTemporalLeavesARunningUnchangedServiceAlone(t *testing.T) {
	r := newTemporalRig(t, Launchd)
	StartTemporal(r.dp, context.Background(), io.Discard)
	r.started = false
	r.launchd = nil
	r.dp.launchdServicePIDFn = func(string) (int, bool) { return 4242, true }
	r.dp.temporalHealthyFn = func(context.Context, string) error {
		if len(r.launchd) == 0 && !r.started {
			r.started = true
			return errors.New("still starting")
		}
		return nil
	}
	if got := StartTemporal(r.dp, context.Background(), io.Discard); got == "" {
		t.Fatal("StartTemporal failed")
	}
	if len(r.launchd) != 0 {
		t.Errorf("a running service with an unchanged definition was reloaded: %q", r.launchd)
	}
}

func TestStartTemporalWithoutAServiceManagerSpawnsDetached(t *testing.T) {
	r := newTemporalRig(t, NoServiceManager)
	var out bytes.Buffer
	if got := StartTemporal(r.dp, context.Background(), &out); got == "" {
		t.Fatalf("StartTemporal failed:\n%s", out.String())
	}
	if len(r.spawned) != 1 || strings.Join(r.spawned[0], "\n") != strings.Join(TemporalServerArgs(r.binary, r.dir), "\n") {
		t.Errorf("spawned %q, want the pinned server's argv once", r.spawned)
	}
	if want := filepath.Join(r.dir, "temporal.pid"); len(r.pidPaths) != 1 || r.pidPaths[0] != want {
		t.Errorf("pid file = %q, want %q", r.pidPaths, want)
	}
	if !strings.Contains(out.String(), "warning: Temporal is not supervised") || !strings.Contains(out.String(), "will not come back after a crash or reboot") {
		t.Errorf("output lacks the unsupervised warning:\n%s", out.String())
	}
}

func TestStartTemporalFallsBackToDetachedWhenTheManagerRefuses(t *testing.T) {
	r := newTemporalRig(t, Systemd)
	r.dp.systemctlFn = func(args ...string) ([]byte, error) {
		return []byte("Failed to connect to bus"), errors.New("exit status 1")
	}
	var out bytes.Buffer
	if got := StartTemporal(r.dp, context.Background(), &out); got == "" || len(r.spawned) != 1 {
		t.Fatalf("StartTemporal = %q, spawned %q\n%s", got, r.spawned, out.String())
	}
	if !strings.Contains(out.String(), "no systemd user manager answers") {
		t.Errorf("the warning does not say why:\n%s", out.String())
	}
}

func TestStartTemporalDoesNotSpawnTwiceWhileTheDetachedServerLives(t *testing.T) {
	r := newTemporalRig(t, NoServiceManager)
	if err := os.MkdirAll(r.dir, 0o755); err != nil {
		t.Fatal(err)
	}
	// This test process is alive: its pid stands for the server's.
	if err := os.WriteFile(filepath.Join(r.dir, "temporal.pid"), []byte(strconv.Itoa(os.Getpid())), 0o600); err != nil {
		t.Fatal(err)
	}
	r.started = true
	r.dp.temporalHealthyFn = func(context.Context, string) error {
		if r.ensured == 0 {
			return errors.New("not yet")
		}
		return nil
	}
	StartTemporal(r.dp, context.Background(), io.Discard)
	if len(r.spawned) != 0 {
		t.Errorf("spawned %q although the pid file names a live process", r.spawned)
	}
}

func TestStartTemporalRefusesAServerOfAnotherVersion(t *testing.T) {
	r := newTemporalRig(t, Launchd)
	r.started = true
	r.dp.serverVersionFn = func(context.Context, string) (string, error) { return "1.29.3", nil }
	var out bytes.Buffer
	if got := StartTemporal(r.dp, context.Background(), &out); got != "" {
		t.Fatalf("StartTemporal = %q, want it refused", got)
	}
	want := "Temporal at localhost:7233 is server 1.29.3 and buildgate runs " + TemporalPinnedServerVersion
	if !strings.Contains(out.String(), want) {
		t.Errorf("output lacks %q:\n%s", want, out.String())
	}
	if r.ensured != 0 || len(r.launchd) != 0 {
		t.Errorf("a foreign server was replaced: ensured %d, launchctl %q", r.ensured, r.launchd)
	}
}

func TestStartTemporalRefusesTheLegacyComposeContainers(t *testing.T) {
	r := newTemporalRig(t, Launchd)
	r.started = true
	r.dp.serverVersionFn = func(context.Context, string) (string, error) { return "1.29.3", nil }
	r.dp.legacyContainersFn = func(context.Context) []string { return []string{"buildgate-temporal-1", "buildgate-postgresql-1"} }
	var out bytes.Buffer
	if got := StartTemporal(r.dp, context.Background(), &out); got != "" {
		t.Fatalf("StartTemporal = %q, want it refused", got)
	}
	for _, want := range []string{"retired Docker stack", "buildgate-temporal-1, buildgate-postgresql-1", "factoryd doctor -fix"} {
		if !strings.Contains(out.String(), want) {
			t.Errorf("output lacks %q:\n%s", want, out.String())
		}
	}
}

func TestStartTemporalReportsAVersionItCannotRead(t *testing.T) {
	r := newTemporalRig(t, Launchd)
	r.started = true
	r.dp.serverVersionFn = func(context.Context, string) (string, error) { return "", errors.New("unimplemented") }
	var out bytes.Buffer
	if got := StartTemporal(r.dp, context.Background(), &out); got != "" || !strings.Contains(out.String(), "its version could not be read") {
		t.Errorf("StartTemporal = %q\n%s", got, out.String())
	}
}

func TestStartTemporalAutostartOffStartsNothing(t *testing.T) {
	r := newTemporalRig(t, Launchd)
	t.Setenv(AutostartEnvVar, "0")
	var out bytes.Buffer
	if got := StartTemporal(r.dp, context.Background(), &out); got != "" {
		t.Fatalf("StartTemporal = %q, want empty", got)
	}
	if r.ensured != 0 || len(r.launchd) != 0 || len(r.spawned) != 0 {
		t.Errorf("something started with FACTORYD_AUTOSTART=0: %d %q %q", r.ensured, r.launchd, r.spawned)
	}
	for _, want := range []string{"Temporal not available", "FACTORYD_AUTOSTART=0"} {
		if !strings.Contains(out.String(), want) {
			t.Errorf("output lacks %q:\n%s", want, out.String())
		}
	}
}

func TestStartTemporalNeverHealthyReportsTheLog(t *testing.T) {
	r := newTemporalRig(t, Launchd)
	r.dp.launchctlFn = func(args ...string) ([]byte, error) { return nil, nil }
	var out bytes.Buffer
	if got := StartTemporal(r.dp, context.Background(), &out); got != "" {
		t.Fatalf("StartTemporal = %q, want empty", got)
	}
	if !strings.Contains(out.String(), "not healthy") || !strings.Contains(out.String(), "temporal.log") {
		t.Errorf("output lacks the timeout reason and the log:\n%s", out.String())
	}
}

func TestStartTemporalReportsADownloadFailure(t *testing.T) {
	r := newTemporalRig(t, Launchd)
	r.dp.ensureBinaryFn = func(context.Context) (string, error) { return "", errors.New("SHA-256 differs") }
	var out bytes.Buffer
	if got := StartTemporal(r.dp, context.Background(), &out); got != "" || !strings.Contains(out.String(), "install the Temporal server: SHA-256 differs") {
		t.Errorf("StartTemporal = %q\n%s", got, out.String())
	}
	if len(r.launchd) != 0 || len(r.spawned) != 0 {
		t.Errorf("a server was started without its binary: %q %q", r.launchd, r.spawned)
	}
}

func TestTemporalServerArgs(t *testing.T) {
	got := strings.Join(TemporalServerArgs("/b/temporal", "/c/temporal"), " ")
	want := "/b/temporal server start-dev --ip 127.0.0.1 --port 7233 --ui-port 8233 --db-filename /c/temporal/temporal.db " +
		"--dynamic-config-value matching.numTaskqueueWritePartitions=1 " +
		"--search-attribute FactoryTicket=Keyword --search-attribute FactoryProject=Keyword --search-attribute FactoryRunID=Keyword " +
		"--log-format json"
	if got != want {
		t.Errorf("argv =\n%s\nwant\n%s", got, want)
	}
}

func TestTemporalServiceDefinitionIsDeterministic(t *testing.T) {
	macArgs := TemporalServerArgs("/Users/me/.config/factoryd/temporal/bin/temporal-1.9.1", "/Users/me/.config/factoryd/temporal")
	linuxArgs := TemporalServerArgs("/home/me/.config/factoryd/temporal/bin/temporal-1.9.1", "/home/me/.config/factoryd/temporal")
	for name, build := range map[string]func() []byte{
		"temporal.plist":   func() []byte { return BuildTemporalPlist(macArgs, "/Users/me", "/Users/me/.config/factoryd/temporal") },
		"temporal.service": func() []byte { return BuildTemporalUnit(linuxArgs, "/home/me", "/home/me/.config/factoryd/temporal") },
	} {
		got := build()
		if !bytes.Equal(got, build()) {
			t.Errorf("%s differs between two renderings", name)
		}
		want, err := os.ReadFile(filepath.Join("testdata", name))
		if err != nil {
			t.Fatal(err)
		}
		if string(got) != string(want) {
			t.Errorf("%s =\n%s\nwant testdata/%s:\n%s", name, got, name, want)
		}
	}
}

func TestTemporalServiceDefinitionsRoundTripTheirArgv(t *testing.T) {
	args := TemporalServerArgs("/b/temporal", "/c/odd dir/100%")
	if got := ProgramArgumentsStrings(BuildTemporalPlist(args, "/h", "/c/odd dir/100%")); strings.Join(got, "\n") != strings.Join(args, "\n") {
		t.Errorf("plist argv = %q, want %q", got, args)
	}
	if got := SystemdExecStartArgs(BuildTemporalUnit(args, "/h", "/c/odd dir/100%")); strings.Join(got, "\n") != strings.Join(args, "\n") {
		t.Errorf("unit argv = %q, want %q", got, args)
	}
}

// temporalArchive is a tar.gz holding a LICENSE and a `temporal` file.
func temporalArchive(t *testing.T, body string) []byte {
	t.Helper()
	var buf bytes.Buffer
	zw := gzip.NewWriter(&buf)
	tw := tar.NewWriter(zw)
	for _, f := range []struct{ name, body string }{{"LICENSE", "license"}, {"temporal", body}} {
		if err := tw.WriteHeader(&tar.Header{Name: f.name, Mode: 0o644, Size: int64(len(f.body)), Typeflag: tar.TypeReg}); err != nil {
			t.Fatal(err)
		}
		if _, err := tw.Write([]byte(f.body)); err != nil {
			t.Fatal(err)
		}
	}
	if err := tw.Close(); err != nil {
		t.Fatal(err)
	}
	if err := zw.Close(); err != nil {
		t.Fatal(err)
	}
	return buf.Bytes()
}

func TestFetchTemporalAssetInstallsAVerifiedArchive(t *testing.T) {
	archive := temporalArchive(t, "#!/bin/sh\necho temporal\n")
	srv := httptest.NewServer(http.HandlerFunc(func(w http.ResponseWriter, r *http.Request) { _, _ = w.Write(archive) }))
	defer srv.Close()
	sum := sha256.Sum256(archive)
	dest := filepath.Join(t.TempDir(), "bin", "temporal-1.9.1")
	if err := fetchTemporalAsset(context.Background(), srv.Client(), srv.URL, hex.EncodeToString(sum[:]), dest); err != nil {
		t.Fatal(err)
	}
	info, err := os.Stat(dest)
	if err != nil || info.Mode().Perm() != 0o755 {
		t.Fatalf("installed file: %v %v, want mode 0755", info, err)
	}
	if b, _ := os.ReadFile(dest); string(b) != "#!/bin/sh\necho temporal\n" {
		t.Errorf("installed content = %q", b)
	}
	if entries, _ := os.ReadDir(filepath.Dir(dest)); len(entries) != 1 {
		t.Errorf("bin holds %d entries, want only the binary", len(entries))
	}
}

func TestEnsureTemporalBinaryRefusesAWrongHash(t *testing.T) {
	archive := temporalArchive(t, "tampered")
	srv := httptest.NewServer(http.HandlerFunc(func(w http.ResponseWriter, r *http.Request) { _, _ = w.Write(archive) }))
	defer srv.Close()
	dest := filepath.Join(t.TempDir(), "bin", "temporal-1.9.1")
	err := fetchTemporalAsset(context.Background(), srv.Client(), srv.URL, strings.Repeat("0", 64), dest)
	if err == nil || !strings.Contains(err.Error(), "not installed") {
		t.Fatalf("err = %v, want a refusal", err)
	}
	if _, statErr := os.Stat(dest); statErr == nil {
		t.Error("a download with the wrong hash was installed")
	}
	if entries, _ := os.ReadDir(filepath.Dir(dest)); len(entries) != 0 {
		t.Errorf("the refused download left %d files behind", len(entries))
	}
}

func TestEnsureTemporalBinaryRefusesABadStatusAndAnArchiveWithoutTheBinary(t *testing.T) {
	notFound := httptest.NewServer(http.NotFoundHandler())
	defer notFound.Close()
	dest := filepath.Join(t.TempDir(), "bin", "temporal-1.9.1")
	if err := fetchTemporalAsset(context.Background(), notFound.Client(), notFound.URL, strings.Repeat("0", 64), dest); err == nil || !strings.Contains(err.Error(), "404") {
		t.Errorf("err = %v, want the 404", err)
	}
	var buf bytes.Buffer
	zw := gzip.NewWriter(&buf)
	tw := tar.NewWriter(zw)
	_ = tw.WriteHeader(&tar.Header{Name: "LICENSE", Mode: 0o644, Size: 1, Typeflag: tar.TypeReg})
	_, _ = tw.Write([]byte("x"))
	_ = tw.Close()
	_ = zw.Close()
	sum := sha256.Sum256(buf.Bytes())
	empty := httptest.NewServer(http.HandlerFunc(func(w http.ResponseWriter, r *http.Request) { _, _ = w.Write(buf.Bytes()) }))
	defer empty.Close()
	if err := fetchTemporalAsset(context.Background(), empty.Client(), empty.URL, hex.EncodeToString(sum[:]), dest); err == nil || !strings.Contains(err.Error(), "no `temporal` file") {
		t.Errorf("err = %v, want the missing file", err)
	}
	if _, err := os.Stat(dest); err == nil {
		t.Error("an archive without the binary installed something")
	}
}

// refusingTransport fails every request: a test that must not reach the
// network passes a client on it.
type refusingTransport struct{}

func (refusingTransport) RoundTrip(*http.Request) (*http.Response, error) {
	return nil, errors.New("tests download nothing")
}

func TestFetchTemporalBinaryKeepsAnInstalledOneAndNamesTheUnsupported(t *testing.T) {
	hc := &http.Client{Transport: refusingTransport{}}
	dir := t.TempDir()
	dest := TemporalBinaryPath(dir)
	if err := os.MkdirAll(filepath.Dir(dest), 0o755); err != nil {
		t.Fatal(err)
	}
	if err := os.WriteFile(dest, []byte("x"), 0o755); err != nil {
		t.Fatal(err)
	}
	if got, err := FetchTemporalBinary(context.Background(), hc, "darwin", "arm64", dir); err != nil || got != dest {
		t.Errorf("FetchTemporalBinary = %q, %v, want the installed binary with no download", got, err)
	}
	if _, err := FetchTemporalBinary(context.Background(), hc, "plan9", "arm64", t.TempDir()); err == nil || !strings.Contains(err.Error(), "plan9/arm64") {
		t.Errorf("err = %v, want the platform named", err)
	}
}

// TestTemporalAssetsArePinnedForEveryPlatform: one release archive per
// supported OS and architecture, each with a full SHA-256 and the pinned
// version in its name.
func TestTemporalAssetsArePinnedForEveryPlatform(t *testing.T) {
	sha := regexp.MustCompile(`^[0-9a-f]{64}$`)
	for _, platform := range []string{"darwin/amd64", "darwin/arm64", "linux/amd64", "linux/arm64"} {
		asset, ok := temporalAssets[platform]
		if !ok {
			t.Errorf("no asset for %s", platform)
			continue
		}
		want := fmt.Sprintf("temporal_cli_%s_%s.tar.gz", TemporalCLIVersion, strings.ReplaceAll(platform, "/", "_"))
		if asset.Name != want || !sha.MatchString(asset.SHA256) {
			t.Errorf("%s = %+v, want name %s and a 64-digit SHA-256", platform, asset, want)
		}
	}
	if len(temporalAssets) != 4 {
		t.Errorf("%d assets, want the four platforms", len(temporalAssets))
	}
	if !strings.HasPrefix(temporalReleaseBase, "https://github.com/temporalio/cli/releases/download/v"+TemporalCLIVersion+"/") {
		t.Errorf("release base %q is not the pinned release", temporalReleaseBase)
	}
}

func TestStopTemporalStopsTheService(t *testing.T) {
	for _, tc := range []struct {
		name    string
		manager ServiceManager
		want    string
	}{
		{"launchd", Launchd, "bootout gui/" + strconv.Itoa(os.Getuid()) + "/dev.factoryd.temporal"},
		{"systemd", Systemd, "--user stop factoryd-temporal.service"},
	} {
		t.Run(tc.name, func(t *testing.T) {
			r := newTemporalRig(t, tc.manager)
			r.dp.launchdServicePIDFn = func(string) (int, bool) { return 4242, true }
			r.dp.systemctlFn = func(args ...string) ([]byte, error) {
				r.systemd = append(r.systemd, args)
				return []byte("MainPID=4242\nActiveState=active\n"), nil
			}
			var out bytes.Buffer
			stopped, err := StopTemporal(r.dp, &out)
			if err != nil || !stopped {
				t.Fatalf("stopped=%v err=%v\n%s", stopped, err, out.String())
			}
			var calls []string
			for _, c := range append(r.launchd, r.systemd...) {
				calls = append(calls, strings.Join(c, " "))
			}
			found := false
			for _, c := range calls {
				found = found || c == tc.want
			}
			if !found {
				t.Errorf("calls = %q, want %q", calls, tc.want)
			}
			if !strings.Contains(out.String(), "temporal: stopped") {
				t.Errorf("output = %q", out.String())
			}
		})
	}
}

func TestStopTemporalReportsAFailedStop(t *testing.T) {
	r := newTemporalRig(t, Launchd)
	r.dp.launchdServicePIDFn = func(string) (int, bool) { return 4242, true }
	r.dp.launchctlFn = func(...string) ([]byte, error) { return []byte("Boot-out failed"), errors.New("exit status 5") }
	var out bytes.Buffer
	if stopped, err := StopTemporal(r.dp, &out); err == nil || stopped {
		t.Errorf("stopped=%v err=%v, want the failure", stopped, err)
	}
}

func TestStopTemporalNeverSignalsAPidThatDoesNotHoldThePort(t *testing.T) {
	r := newTemporalRig(t, NoServiceManager)
	if err := os.MkdirAll(r.dir, 0o755); err != nil {
		t.Fatal(err)
	}
	pidPath := filepath.Join(r.dir, "temporal.pid")
	if err := os.WriteFile(pidPath, []byte(strconv.Itoa(os.Getpid())), 0o600); err != nil {
		t.Fatal(err)
	}
	r.dp.portListenersFn = func(string) ([]byte, error) { return []byte("1\n"), nil }
	var out bytes.Buffer
	stopped, err := StopTemporal(r.dp, &out)
	if err != nil || stopped || !strings.Contains(out.String(), "temporal: not running") {
		t.Errorf("stopped=%v err=%v\n%s", stopped, err, out.String())
	}
}

func TestStopTemporalWithNothingRunning(t *testing.T) {
	r := newTemporalRig(t, Launchd)
	r.dp.launchdServicePIDFn = func(string) (int, bool) { return 0, false }
	var out bytes.Buffer
	if stopped, err := StopTemporal(r.dp, &out); err != nil || stopped || !strings.Contains(out.String(), "not running") {
		t.Errorf("stopped=%v err=%v\n%s", stopped, err, out.String())
	}
	if len(r.launchd) != 0 {
		t.Errorf("launchctl ran for a service that is not running: %q", r.launchd)
	}
}

func TestRemoveTemporalServiceRemovesTheDefinition(t *testing.T) {
	r := newTemporalRig(t, Launchd)
	StartTemporal(r.dp, context.Background(), io.Discard)
	path, _ := TemporalPlistPath()
	r.dp.launchdServicePIDFn = func(string) (int, bool) { return 4242, true }
	r.launchd = nil
	var out bytes.Buffer
	if err := RemoveTemporalService(r.dp, &out); err != nil {
		t.Fatal(err)
	}
	if _, err := os.Stat(path); err == nil {
		t.Error("the LaunchAgent was left in place")
	}
	if len(r.launchd) != 1 || r.launchd[0][0] != "bootout" {
		t.Errorf("launchctl calls = %q, want one bootout", r.launchd)
	}
	if err := RemoveTemporalService(r.dp, io.Discard); err != nil {
		t.Errorf("removing it again: %v", err)
	}
}

func TestTemporalSupervisedNeedsADefinitionAndARunningProcess(t *testing.T) {
	r := newTemporalRig(t, Launchd)
	if TemporalSupervised(r.dp) {
		t.Error("supervised before any definition")
	}
	StartTemporal(r.dp, context.Background(), io.Discard)
	r.dp.launchdServicePIDFn = func(string) (int, bool) { return 4242, true }
	if !TemporalSupervised(r.dp) {
		t.Error("not supervised with a definition and a running process")
	}
	r.dp.launchdServicePIDFn = func(string) (int, bool) { return 0, false }
	if TemporalSupervised(r.dp) {
		t.Error("supervised with no running process")
	}
}

func TestTemporalDBLocalIsTrueForTheTempDir(t *testing.T) {
	local, fs, err := TemporalDBLocal(t.TempDir())
	if err != nil || !local {
		t.Errorf("local=%v fs=%q err=%v, want a local filesystem", local, fs, err)
	}
	if _, _, err := TemporalDBLocal(filepath.Join(t.TempDir(), "absent")); err == nil {
		t.Error("a missing directory answered")
	}
}
