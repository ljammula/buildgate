package hostcontrol

import (
	"context"
	"errors"
	"io"
	"os"
	"path/filepath"
	"testing"
	"time"

	"buildgate/internal/consolelink"
)

// TestMain keeps the package's tests off the operator's machine state: no
// command starts a missing dependency unless a test opts in, no test reads
// the operator's LaunchAgents or session config, and the console probe finds
// no live serve.
func TestMain(m *testing.M) {
	os.Exit(runTests(m))
}

// runTests is separate from TestMain so the deferred cleanup runs before
// os.Exit.
func runTests(m *testing.M) int {
	home, err := os.MkdirTemp("", "hostcontrol-test-home-*")
	if err != nil {
		panic(err)
	}
	defer os.RemoveAll(home)
	os.Setenv("HOME", home)
	os.Setenv("XDG_CONFIG_HOME", filepath.Join(home, "xdg"))
	os.Setenv(AutostartEnvVar, "0")
	return m.Run()
}

// fakeDeps is a Deps whose every method is a field, set by newFakeDeps and
// replaced by a test that needs another answer.
type fakeDeps struct {
	colimaBinaryFn       func() string
	dockerBinaryFn       func() string
	ensureTemporalFn     func(ctx context.Context, w io.Writer) string
	ensureBinaryFn       func(ctx context.Context) (string, error)
	legacyContainersFn   func(ctx context.Context) []string
	spawnTemporalFn      func(w io.Writer, binaryPath string, args []string, pidPath string, logPath string) error
	serverVersionFn      func(ctx context.Context, addr string) (string, error)
	gatewayHealthyFn     func(ctx context.Context) error
	launchctlFn          func(args ...string) ([]byte, error)
	launchdServicePIDFn  func(domain string) (int, bool)
	portListenersFn      func(port string) ([]byte, error)
	meterHealthyFn       func(ctx context.Context) error
	pidLooksLikeWorkerFn func(pid int) bool
	processUIDFn         func(pid int) (int, bool)
	sandboxNamesFn       func(ctx context.Context) ([]string, error)
	serveHealthzOKFn     func(addr string) bool
	serviceManagerFn     func() ServiceManager
	systemctlFn          func(args ...string) ([]byte, error)
	serveStartTokenFn    func(configPath string) (token, path string, err error)
	serveVerifiedOursFn  func(dataDir string, addr string) (int, bool)
	sleepFn              func(d time.Duration)
	spawnServeFn         func(w io.Writer, binaryPath string, configPath string, dataDir string, addr string) error
	spawnWorkerFn        func(w io.Writer, binaryPath string, configPath string, dataDir string, credentialEnv []string, pidPath string, temporalAddress string) error
	temporalHealthyFn    func(ctx context.Context, addr string) error
	workerServiceStateFn func(ctx context.Context, plistPath string) string
	env                  map[string]string
	hostResourcesFn      func() (uint64, int, error)
	macOSVersionFn       func() (string, error)
	vmStatFn             func() ([]byte, error)
	processAliveFn       func(pid int) bool
	listeningFn          func(addr string) bool
}

func (f *fakeDeps) ProcessAlive(pid int) bool  { return f.processAliveFn(pid) }
func (f *fakeDeps) Listening(addr string) bool { return f.listeningFn(addr) }

func (f *fakeDeps) ColimaBinary() string                { return f.colimaBinaryFn() }
func (f *fakeDeps) HostResources() (uint64, int, error) { return f.hostResourcesFn() }
func (f *fakeDeps) MacOSVersion() (string, error)       { return f.macOSVersionFn() }
func (f *fakeDeps) VMStat() ([]byte, error)             { return f.vmStatFn() }
func (f *fakeDeps) LookupEnv(key string) (string, bool) {
	v, ok := f.env[key]
	return v, ok
}
func (f *fakeDeps) DockerBinary() string { return f.dockerBinaryFn() }
func (f *fakeDeps) EnsureTemporal(ctx context.Context, w io.Writer) string {
	return f.ensureTemporalFn(ctx, w)
}
func (f *fakeDeps) EnsureTemporalBinary(ctx context.Context) (string, error) {
	return f.ensureBinaryFn(ctx)
}
func (f *fakeDeps) LegacyTemporalContainers(ctx context.Context) []string {
	return f.legacyContainersFn(ctx)
}
func (f *fakeDeps) SpawnTemporal(w io.Writer, binaryPath string, args []string, pidPath string, logPath string) error {
	return f.spawnTemporalFn(w, binaryPath, args, pidPath, logPath)
}
func (f *fakeDeps) TemporalServerVersion(ctx context.Context, addr string) (string, error) {
	return f.serverVersionFn(ctx, addr)
}
func (f *fakeDeps) GatewayHealthy(ctx context.Context) error    { return f.gatewayHealthyFn(ctx) }
func (f *fakeDeps) Launchctl(args ...string) ([]byte, error)    { return f.launchctlFn(args...) }
func (f *fakeDeps) LaunchdServicePID(domain string) (int, bool) { return f.launchdServicePIDFn(domain) }
func (f *fakeDeps) PortListeners(port string) ([]byte, error)   { return f.portListenersFn(port) }
func (f *fakeDeps) MeterHealthy(ctx context.Context) error      { return f.meterHealthyFn(ctx) }
func (f *fakeDeps) PidLooksLikeWorker(pid int) bool             { return f.pidLooksLikeWorkerFn(pid) }
func (f *fakeDeps) ProcessUID(pid int) (int, bool)              { return f.processUIDFn(pid) }
func (f *fakeDeps) SandboxNames(ctx context.Context) ([]string, error) {
	return f.sandboxNamesFn(ctx)
}
func (f *fakeDeps) ServeHealthzOK(addr string) bool          { return f.serveHealthzOKFn(addr) }
func (f *fakeDeps) ServiceManager() ServiceManager           { return f.serviceManagerFn() }
func (f *fakeDeps) Systemctl(args ...string) ([]byte, error) { return f.systemctlFn(args...) }
func (f *fakeDeps) ServeStartToken(configPath string) (token, path string, err error) {
	return f.serveStartTokenFn(configPath)
}
func (f *fakeDeps) ServeVerifiedOurs(dataDir string, addr string) (int, bool) {
	return f.serveVerifiedOursFn(dataDir, addr)
}
func (f *fakeDeps) Sleep(d time.Duration) { f.sleepFn(d) }
func (f *fakeDeps) SpawnServe(w io.Writer, binaryPath string, configPath string, dataDir string, addr string) error {
	return f.spawnServeFn(w, binaryPath, configPath, dataDir, addr)
}
func (f *fakeDeps) SpawnWorker(w io.Writer, binaryPath string, configPath string, dataDir string, credentialEnv []string, pidPath string, temporalAddress string) error {
	return f.spawnWorkerFn(w, binaryPath, configPath, dataDir, credentialEnv, pidPath, temporalAddress)
}
func (f *fakeDeps) TemporalHealthy(ctx context.Context, addr string) error {
	return f.temporalHealthyFn(ctx, addr)
}
func (f *fakeDeps) WorkerServiceState(ctx context.Context, plistPath string) string {
	return f.workerServiceStateFn(ctx, plistPath)
}

// newFakeDeps returns the Deps of one test. A method that only reads this
// machine (the docker binary's name, a pid's owner and command, a loopback
// port's holder, a loopback /healthz, a sleep) calls this package's real one;
// every method whose real call would leave the test process answers for
// itself:
//
//	ColimaBinary        the operator's Colima VM: a binary that does not exist
//	EnsureTemporal      starts a server: no address
//	EnsureTemporalBinary  downloads the Temporal CLI: refused
//	TemporalHealthy     dials a server: unhealthy
//	TemporalServerVersion  dials a server: refused
//	LegacyTemporalContainers  asks Docker: none
//	SpawnTemporal       starts a process: refused
//	GatewayHealthy, MeterHealthy  dial services: unhealthy
//	SandboxNames        lists a gateway's sandboxes: none
//	Launchctl           runs launchctl: refused
//	Systemctl           runs systemctl: refused
//	ServiceManager      the machine's: none, so no test reads a service
//	SpawnWorker         starts a process: refused
//	SpawnServe          starts a process: refused
//	WorkerServiceState  asks launchd: no service
//	ServeStartToken     writes beside the session config: refused
//	MacOSVersion        a current macOS (26.1), no sw_vers run
//	HostResources, VMStat  read this machine's memory: refused
//	LookupEnv           this process's environment: the fake's env map, empty
//
// A test that needs another answer sets the field (dp.spawnWorkerFn = ...); a
// test of a real method calls it with the fake (RealSpawnServe(dp, ...)).
func newFakeDeps(t testing.TB) *fakeDeps {
	t.Helper()
	f := &fakeDeps{}
	f.processAliveFn = consolelink.Machine{}.ProcessAlive
	// No console link to a serve that happens to run on this machine: a test
	// of a live serve sets its own.
	f.listeningFn = func(string) bool { return false }
	f.dockerBinaryFn = func() string { return RealDockerBinary(f) }
	f.launchdServicePIDFn = func(domain string) (int, bool) { return RealLaunchdServicePID(f, domain) }
	f.portListenersFn = func(port string) ([]byte, error) { return RealPortListeners(f, port) }
	f.pidLooksLikeWorkerFn = func(pid int) bool { return RealPidLooksLikeWorker(f, pid) }
	f.processUIDFn = func(pid int) (int, bool) { return RealProcessUID(f, pid) }
	f.serveHealthzOKFn = func(addr string) bool { return RealServeHealthzOK(f, addr) }
	f.serveVerifiedOursFn = func(dataDir, addr string) (int, bool) { return RealServeVerifiedOurs(f, dataDir, addr) }
	f.sleepFn = func(d time.Duration) { RealSleep(f, d) }

	f.colimaBinaryFn = func() string { return "hostcontrol-test-no-such-colima" }
	f.ensureTemporalFn = func(context.Context, io.Writer) string { return "" }
	f.temporalHealthyFn = func(context.Context, string) error { return errors.New("stubbed in tests") }
	f.ensureBinaryFn = func(context.Context) (string, error) {
		return "", errors.New("tests download no Temporal CLI")
	}
	f.legacyContainersFn = func(context.Context) []string { return nil }
	f.serverVersionFn = func(context.Context, string) (string, error) {
		return "", errors.New("tests ask no Temporal server its version")
	}
	f.spawnTemporalFn = func(io.Writer, string, []string, string, string) error {
		return errors.New("tests start no real Temporal server")
	}
	f.gatewayHealthyFn = func(context.Context) error { return errors.New("stubbed in tests") }
	f.meterHealthyFn = func(context.Context) error { return errors.New("stubbed in tests") }
	f.sandboxNamesFn = func(context.Context) ([]string, error) { return nil, nil }
	f.launchctlFn = func(...string) ([]byte, error) { return nil, errors.New("tests run no launchctl") }
	f.systemctlFn = func(...string) ([]byte, error) { return nil, errors.New("tests run no systemctl") }
	f.serviceManagerFn = func() ServiceManager { return NoServiceManager }
	f.spawnWorkerFn = func(io.Writer, string, string, string, []string, string, string) error {
		return errors.New("tests start no real worker")
	}
	f.spawnServeFn = func(io.Writer, string, string, string, string) error {
		return errors.New("tests start no real serve")
	}
	f.workerServiceStateFn = func(context.Context, string) string { return "" }
	f.env = map[string]string{}
	f.hostResourcesFn = func() (uint64, int, error) { return 0, 0, errors.New("tests read no host memory") }
	f.macOSVersionFn = func() (string, error) { return "26.1", nil }
	f.vmStatFn = func() ([]byte, error) { return nil, errors.New("tests run no vm_stat") }
	f.serveStartTokenFn = func(string) (string, string, error) {
		return "", "", errors.New("tests write no serve start token")
	}
	return f
}
