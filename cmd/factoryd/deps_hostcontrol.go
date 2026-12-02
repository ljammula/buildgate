package main

import (
	"buildgate/internal/hostcontrol"
	"context"
	"io"
	"time"
)

// The methods that make *deps a hostcontrol dependency set.

func (dp *deps) ColimaBinary() string { return dp.docker.colimaBinary() }
func (dp *deps) HostResources() (uint64, int, error) {
	return dp.host.hostResources()
}
func (dp *deps) MacOSVersion() (string, error) { return dp.host.macOSVersion() }
func (dp *deps) VMStat() ([]byte, error)       { return dp.host.vmStat() }
func (dp *deps) LookupEnv(key string) (string, bool) {
	return dp.host.lookupEnv(key)
}

// ProcessAlive and Listening make dp the consolelink.Prober of this machine
// (consolelink.ServeAddress, consolelink.ServePID).
func (dp *deps) ProcessAlive(pid int) bool  { return dp.host.pidAlive(pid) }
func (dp *deps) Listening(addr string) bool { return dp.host.tcpListening(addr) }
func (dp *deps) DockerBinary() string       { return dp.docker.dockerBinary() }
func (dp *deps) EnsureTemporal(ctx context.Context, w io.Writer) string {
	return dp.temporal.ensure(ctx, w)
}
func (dp *deps) GatewayHealthy(ctx context.Context) error { return dp.sandbox.gatewayHealthy(ctx) }
func (dp *deps) MeterHealthy(ctx context.Context) error   { return dp.sandbox.meterHealthy(ctx) }
func (dp *deps) SandboxNames(ctx context.Context) ([]string, error) {
	return dp.sandbox.sandboxNames(ctx)
}
func (dp *deps) Launchctl(args ...string) ([]byte, error) { return dp.host.launchctl(args...) }
func (dp *deps) LaunchdServicePID(domain string) (int, bool) {
	return dp.host.launchdServicePID(domain)
}
func (dp *deps) PortListeners(port string) ([]byte, error)  { return dp.host.portListeners(port) }
func (dp *deps) PidLooksLikeWorker(pid int) bool            { return dp.host.pidLooksLikeWorker(pid) }
func (dp *deps) ServiceManager() hostcontrol.ServiceManager { return dp.host.serviceManager() }
func (dp *deps) Systemctl(args ...string) ([]byte, error)   { return dp.host.systemctl(args...) }
func (dp *deps) ProcessUID(pid int) (int, bool)             { return dp.host.processUID(pid) }
func (dp *deps) ServeHealthzOK(addr string) bool            { return dp.host.serveHealthzOK(addr) }
func (dp *deps) ServeVerifiedOurs(dataDir string, addr string) (int, bool) {
	return dp.host.serveVerifiedOurs(dataDir, addr)
}
func (dp *deps) Sleep(d time.Duration) { dp.host.sleep(d) }
func (dp *deps) SpawnServe(w io.Writer, binaryPath string, configPath string, dataDir string, addr string) error {
	return dp.host.spawnServe(w, binaryPath, configPath, dataDir, addr)
}
func (dp *deps) SpawnWorker(w io.Writer, binaryPath string, configPath string, dataDir string, credentialEnv []string, pidPath string, temporalAddress string) error {
	return dp.host.spawnWorker(w, binaryPath, configPath, dataDir, credentialEnv, pidPath, temporalAddress)
}
func (dp *deps) TemporalHealthy(ctx context.Context, addr string) error {
	return dp.temporal.healthy(ctx, addr)
}
func (dp *deps) TemporalServerVersion(ctx context.Context, addr string) (string, error) {
	return dp.temporal.serverVersion(ctx, addr)
}
func (dp *deps) EnsureTemporalBinary(ctx context.Context) (string, error) {
	return dp.temporal.ensureBinary(ctx)
}
func (dp *deps) SpawnTemporal(w io.Writer, binaryPath string, args []string, pidPath string, logPath string) error {
	return dp.host.spawnTemporal(w, binaryPath, args, pidPath, logPath)
}
func (dp *deps) LegacyTemporalContainers(ctx context.Context) []string {
	return legacyTemporalContainers(ctx, dp)
}

func (dp *deps) WorkerServiceState(ctx context.Context, path string) string {
	return doctorCheckWorkerService(ctx, dp, path).Name
}

func (dp *deps) ServeStartToken(configPath string) (token, path string, err error) {
	path = serveStableStartTokenPathFor(configPath)
	token, _, err = ensureTokenFile(dp, path)
	return token, path, err
}

// The real boundary methods whose bodies live in hostcontrol.

func (impl realDocker) dockerBinary() string { return hostcontrol.RealDockerBinary(impl.dp) }
func (impl realTemporal) healthy(ctx context.Context, addr string) error {
	return hostcontrol.RealHealthy(impl.dp, ctx, addr)
}
func (impl realTemporal) ensure(ctx context.Context, w io.Writer) string {
	return hostcontrol.RealEnsure(impl.dp, ctx, w)
}
func (impl realTemporal) serverVersion(ctx context.Context, addr string) (string, error) {
	return realTemporalServerVersion(ctx, addr)
}
func (impl realTemporal) ensureBinary(ctx context.Context) (string, error) {
	return ensureTemporalBinary(ctx)
}
func (impl realHost) spawnTemporal(w io.Writer, binaryPath string, args []string, pidPath string, logPath string) error {
	return hostcontrol.RealSpawnTemporal(impl.dp, w, binaryPath, args, pidPath, logPath)
}
func (impl realDocker) colimaBinary() string  { return hostcontrol.RealColimaBinary(impl.dp) }
func (impl realHost) launchctlBinary() string { return hostcontrol.RealLaunchctlBinary(impl.dp) }
func (impl realHost) hostResources() (uint64, int, error) {
	return hostcontrol.RealHostResources(impl.dp)
}
func (impl realHost) macOSVersion() (string, error) {
	return hostcontrol.RealMacOSVersion(impl.dp)
}
func (impl realHost) vmStat() ([]byte, error) { return hostcontrol.RealVMStat(impl.dp) }
func (impl realHost) serveHealthzOK(addr string) bool {
	return hostcontrol.RealServeHealthzOK(impl.dp, addr)
}
func (impl realHost) portListeners(port string) ([]byte, error) {
	return hostcontrol.RealPortListeners(impl.dp, port)
}
func (impl realHost) processUID(pid int) (int, bool) { return hostcontrol.RealProcessUID(impl.dp, pid) }
func (impl realHost) serveVerifiedOurs(dataDir, addr string) (int, bool) {
	return hostcontrol.RealServeVerifiedOurs(impl.dp, dataDir, addr)
}

// spawnServe and spawnWorker pass the child absolute -config and -data-dir
// values: it runs in its data dir (hostcontrol.StableWorkDir), not in the
// directory this command was started in.
func (impl realHost) spawnServe(w io.Writer, binaryPath, configPath, dataDir, addr string) error {
	configPath, dataDir, err := spawnPaths(configPath, dataDir)
	if err != nil {
		return err
	}
	return hostcontrol.RealSpawnServe(impl.dp, w, binaryPath, configPath, dataDir, addr)
}

// spawnPaths is a spawned worker's or serve's -config and -data-dir, each
// absolute (absoluteConfigArg, absolutePaths).
func spawnPaths(configPath, dataDir string) (string, string, error) {
	configPath, err := absoluteConfigArg(configPath)
	if err != nil {
		return "", "", err
	}
	err = absolutePaths(&dataDir)
	return configPath, dataDir, err
}
func (impl realHost) pidLooksLikeWorker(pid int) bool {
	return hostcontrol.RealPidLooksLikeWorker(impl.dp, pid)
}
func (impl realHost) spawnWorker(w io.Writer, binaryPath, configPath, dataDir string, credentialEnv []string, pidPath string, temporalAddress string) error {
	configPath, dataDir, err := spawnPaths(configPath, dataDir)
	if err != nil {
		return err
	}
	if err := absolutePaths(&pidPath); err != nil {
		return err
	}
	return hostcontrol.RealSpawnWorker(impl.dp, w, binaryPath, configPath, dataDir, credentialEnv, pidPath, temporalAddress)
}
func (impl realHost) sleep(d time.Duration) { hostcontrol.RealSleep(impl.dp, d) }
func (impl realHost) launchdServicePID(domain string) (int, bool) {
	return hostcontrol.RealLaunchdServicePID(impl.dp, domain)
}
