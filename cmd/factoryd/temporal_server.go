package main

import (
	"context"
	"crypto/tls"
	"crypto/x509"
	"errors"
	"fmt"
	"io"
	"net/http"
	"os"
	"os/exec"
	"runtime"
	"slices"
	"strings"
	"time"

	"go.temporal.io/api/workflowservice/v1"
	"go.temporal.io/sdk/client"

	"buildgate/internal/hostcontrol"
	"buildgate/internal/sanitize"
)

// The Temporal server is a pinned `temporal server start-dev` process that
// internal/hostcontrol installs and starts (StartTemporal); this file is its
// real boundary bodies and the removal of the retired Docker stack.

// temporalDownloadTimeout bounds the download of the pinned CLI.
const temporalDownloadTimeout = 5 * time.Minute

// ensureTemporalBinary installs the pinned CLI under the Temporal directory
// when it is missing.
func ensureTemporalBinary(ctx context.Context) (string, error) {
	dir, err := hostcontrol.TemporalStackDir()
	if err != nil {
		return "", err
	}
	ctx, cancel := context.WithTimeout(ctx, temporalDownloadTimeout)
	defer cancel()
	return hostcontrol.FetchTemporalBinary(ctx, temporalDownloadClient(), runtime.GOOS, runtime.GOARCH, dir)
}

// temporalDownloadClient is the HTTP client of the download: the
// environment's HTTPS proxy, and, on a network that intercepts TLS, the CA
// bundle `doctor -fix` wrote (buildCABundlePath) beside the system roots.
func temporalDownloadClient() *http.Client {
	transport := &http.Transport{Proxy: http.ProxyFromEnvironment}
	if pool := systemPoolWithBuildCA(); pool != nil {
		transport.TLSClientConfig = &tls.Config{RootCAs: pool, MinVersion: tls.VersionTLS12}
	}
	return &http.Client{Transport: transport}
}

// systemPoolWithBuildCA is the system trust store plus the build CA bundle,
// nil when there is no bundle (or the system store cannot be read).
func systemPoolWithBuildCA() *x509.CertPool {
	bundle, err := os.ReadFile(buildCABundlePath())
	if err != nil {
		return nil
	}
	pool, err := x509.SystemCertPool()
	if err != nil || pool == nil {
		pool = x509.NewCertPool()
	}
	pool.AppendCertsFromPEM(bundle)
	return pool
}

// realTemporalServerVersion asks the server at addr for its version.
func realTemporalServerVersion(ctx context.Context, addr string) (string, error) {
	ctx, cancel := context.WithTimeout(ctx, hostcontrol.TemporalDialTimeout)
	defer cancel()
	c, err := client.DialContext(ctx, client.Options{HostPort: addr})
	if err != nil {
		return "", err
	}
	defer c.Close()
	info, err := c.WorkflowService().GetSystemInfo(ctx, &workflowservice.GetSystemInfoRequest{})
	if err != nil {
		return "", err
	}
	return info.GetServerVersion(), nil
}

// removeContainers is the real dockerBoundary removal: `docker rm -f`.
func (impl realDocker) removeContainers(ctx context.Context, dockerBinary string, names []string) error {
	ctx, cancel := context.WithTimeout(ctx, time.Minute)
	defer cancel()
	out, err := exec.CommandContext(ctx, dockerBinary, append([]string{"rm", "-f"}, names...)...).CombinedOutput()
	if err != nil {
		return fmt.Errorf("docker rm -f %v: %v: %s", names, err, hostcontrol.LastLine(string(out)))
	}
	return nil
}

// legacyTemporalContainers lists the running containers of the retired
// Docker Temporal stack; none when Docker cannot be asked.
func legacyTemporalContainers(ctx context.Context, dp *deps) []string {
	running, err := dp.docker.runningContainers(ctx, dp.docker.dockerBinary(), "")
	if err != nil {
		return nil
	}
	return namedLegacyContainers(running)
}

// existingLegacyTemporalContainers lists the retired stack's containers
// that exist, stopped ones too: a stopped one with a restart policy comes
// back with the VM.
func existingLegacyTemporalContainers(ctx context.Context, dp *deps) []string {
	all, err := dp.docker.existingContainers(ctx, dp.docker.dockerBinary())
	if err != nil {
		return nil
	}
	return namedLegacyContainers(all)
}

func namedLegacyContainers(names []string) []string {
	var legacy []string
	for _, name := range buildgateTemporalContainers {
		if slices.Contains(names, name) {
			legacy = append(legacy, name)
		}
	}
	return legacy
}

// liveBuilds names the requests that every profile's worker reports as
// building: what removing the retired stack's history would cut short.
func liveBuilds(dp *deps) []string {
	profiles, err := loadProfiles()
	if err != nil {
		return nil
	}
	dirs, _ := distinctDataDirs(profiles)
	var live []string
	for _, dir := range dirs {
		for _, id := range hostcontrol.ActiveRequests(dp, dir, time.Now()) {
			live = append(live, sanitize.Line(id))
		}
	}
	return live
}

// retireLegacyTemporal removes the retired stack's containers, running or
// stopped (all three names that exist), so a restart policy cannot bring them
// back with the VM. Its history is not migrated: a build in flight ends in
// resume_review, so it refuses while a worker reports one unless force is
// set. refused is that refusal. With Docker not answering there is nothing
// to remove.
func retireLegacyTemporal(ctx context.Context, dp *deps, force bool, w io.Writer) (refused bool, err error) {
	legacy := existingLegacyTemporalContainers(ctx, dp)
	if len(legacy) == 0 {
		return false, nil
	}
	if live := liveBuilds(dp); len(live) > 0 && !force {
		fmt.Fprintf(w, "not removing the retired Docker Temporal stack (%s): %s building would end in resume_review\n", strings.Join(legacy, ", "), strings.Join(live, ", "))
		return true, errors.New("builds are running: " + strings.Join(live, ", "))
	}
	if err := dp.docker.removeContainers(ctx, dp.docker.dockerBinary(), legacy); err != nil {
		return false, errors.New("could not remove the retired Docker Temporal stack: " + err.Error())
	}
	fmt.Fprintf(w, "removed the retired Docker Temporal stack (%s); its history stays in the Docker volume until `factoryd uninstall -purge`\n", strings.Join(legacy, ", "))
	return false, nil
}
