package hostcontrol

import (
	"archive/tar"
	"bytes"
	"compress/gzip"
	"context"
	"crypto/sha256"
	"encoding/hex"
	"encoding/xml"
	"errors"
	"fmt"
	"io"
	"net/http"
	"os"
	"os/exec"
	"path/filepath"
	"strconv"
	"strings"
	"syscall"
	"time"

	"buildgate/internal/spinner"
)

// The Temporal server buildgate runs is one pinned `temporal server start-dev`
// process with a SQLite file, installed and supervised by factoryd itself: no
// Docker, no Postgres. TemporalCLIVersion is the release downloaded from
// github.com/temporalio/cli and TemporalPinnedServerVersion the server inside
// it; a server at the Temporal address that reports another version is not
// ours (CheckTemporalServer).
const (
	TemporalCLIVersion          = "1.9.1"
	TemporalPinnedServerVersion = "1.32.0"
	// temporalReleaseBase is where the release assets are.
	temporalReleaseBase = "https://github.com/temporalio/cli/releases/download/v" + TemporalCLIVersion + "/"
	// temporalArchiveLimit bounds a download: the archives are about 70 MB.
	temporalArchiveLimit = 300 << 20
	// temporalDBName, temporalLogName and temporalPIDName are the files the
	// server keeps beside the binary directory, in TemporalStackDir.
	temporalDBName  = "temporal.db"
	temporalLogName = "temporal.log"
	temporalPIDName = "temporal.pid"
	// temporalUIPort is the Web UI's port, a fixed offset from the frontend's
	// (status's TemporalUIURL assumes it).
	temporalUIPort = "8233"
)

// temporalAsset is one release archive and the SHA-256 of its bytes, from the
// release's checksums.txt.
type temporalAsset struct {
	Name   string
	SHA256 string
}

// temporalAssets is the pinned archive per GOOS/GOARCH. The hashes are the
// release's own checksums.txt for TemporalCLIVersion: bumping the version
// means taking all four again.
var temporalAssets = map[string]temporalAsset{
	"darwin/amd64": {"temporal_cli_1.9.1_darwin_amd64.tar.gz", "48cdd6c84c56e27ae8e4d9a47052b89289a9c552dee029b49dd312c6fb72873f"},
	"darwin/arm64": {"temporal_cli_1.9.1_darwin_arm64.tar.gz", "41e0425378fcb4fb5766340b97435e20fe47bbff2d7bf644ec2d51f7662b7c56"},
	"linux/amd64":  {"temporal_cli_1.9.1_linux_amd64.tar.gz", "09a0326a51db84d02735e53542b9ebd8c4758daf47482a9ab0abce15844e60d5"},
	"linux/arm64":  {"temporal_cli_1.9.1_linux_arm64.tar.gz", "6c57c352d52fc3df34412376fd9ba6f74b7e3ace8e426e6cba8600156d36a145"},
}

// TemporalService is the one machine-wide service: not per data dir, and not
// optional like the worker and serve, so StartTemporal installs it itself.
var TemporalService = Service{Kind: "temporal", Label: "dev.factoryd.temporal", Unit: "factoryd-temporal.service"}

// TemporalPlistPath is the Temporal LaunchAgent's plist:
// ~/Library/LaunchAgents/dev.factoryd.temporal.plist.
func TemporalPlistPath() (string, error) {
	return launchAgentPlistPath(TemporalService.Label)
}

// TemporalBinaryPath is where the pinned CLI is kept under dir.
func TemporalBinaryPath(dir string) string {
	return filepath.Join(dir, "bin", "temporal-"+TemporalCLIVersion)
}

// TemporalServerArgs is the server's command line, binary first. The three
// search attributes are the ones internal/workflow sets on every run; one
// write partition per task queue hands the worker's job slots out first come,
// first served (with the default four, a step waiting in one partition loses
// each free slot to a step scheduled moments later into another).
func TemporalServerArgs(binary, dir string) []string {
	return []string{
		binary, "server", "start-dev",
		"--ip", "127.0.0.1", "--port", "7233", "--ui-port", temporalUIPort,
		"--db-filename", filepath.Join(dir, temporalDBName),
		"--dynamic-config-value", "matching.numTaskqueueWritePartitions=1",
		"--search-attribute", "FactoryTicket=Keyword",
		"--search-attribute", "FactoryProject=Keyword",
		"--search-attribute", "FactoryRunID=Keyword",
		"--log-format", "json",
	}
}

func xmlEscape(s string) string {
	var buf bytes.Buffer
	_ = xml.EscapeText(&buf, []byte(s))
	return buf.String()
}

// BuildTemporalPlist renders the LaunchAgent for the server, deterministically:
// started at load and restarted whenever it exits (a few seconds apart), under
// umask 077 (the log can name paths), logging to dir/temporal.log.
func BuildTemporalPlist(args []string, home, dir string) []byte {
	logPath := filepath.Join(dir, temporalLogName)
	var b strings.Builder
	b.WriteString(xml.Header)
	b.WriteString("<!DOCTYPE plist PUBLIC \"-//Apple//DTD PLIST 1.0//EN\" \"http://www.apple.com/DTDs/PropertyList-1.0.dtd\">\n")
	b.WriteString("<plist version=\"1.0\">\n<dict>\n")
	fmt.Fprintf(&b, "\t<key>Label</key>\n\t<string>%s</string>\n", xmlEscape(TemporalService.Label))
	b.WriteString("\t<key>ProgramArguments</key>\n\t<array>\n")
	for _, a := range args {
		fmt.Fprintf(&b, "\t\t<string>%s</string>\n", xmlEscape(a))
	}
	b.WriteString("\t</array>\n")
	fmt.Fprintf(&b, "\t<key>WorkingDirectory</key>\n\t<string>%s</string>\n", xmlEscape(dir))
	b.WriteString("\t<key>KeepAlive</key>\n\t<true/>\n")
	b.WriteString("\t<key>ThrottleInterval</key>\n\t<integer>10</integer>\n")
	b.WriteString("\t<key>RunAtLoad</key>\n\t<true/>\n")
	// launchd reads the integer as decimal: 63 is the Unix umask 077.
	b.WriteString("\t<key>Umask</key>\n\t<integer>63</integer>\n")
	fmt.Fprintf(&b, "\t<key>StandardOutPath</key>\n\t<string>%s</string>\n", xmlEscape(logPath))
	fmt.Fprintf(&b, "\t<key>StandardErrorPath</key>\n\t<string>%s</string>\n", xmlEscape(logPath))
	b.WriteString("\t<key>EnvironmentVariables</key>\n\t<dict>\n")
	fmt.Fprintf(&b, "\t\t<key>HOME</key>\n\t\t<string>%s</string>\n", xmlEscape(home))
	b.WriteString("\t</dict>\n")
	b.WriteString("</dict>\n</plist>\n")
	return []byte(b.String())
}

// BuildTemporalUnit renders the systemd user unit for the server,
// deterministically: restarted whenever it exits, started with the user's
// manager, under umask 077, appending to dir/temporal.log.
func BuildTemporalUnit(args []string, home, dir string) []byte {
	quoted := make([]string, len(args))
	for i, a := range args {
		quoted[i] = SystemdQuote(a)
	}
	logPath := strings.ReplaceAll(filepath.Join(dir, temporalLogName), "%", "%%")
	var b strings.Builder
	b.WriteString("[Unit]\nDescription=buildgate Temporal server\n\n[Service]\nType=simple\n")
	fmt.Fprintf(&b, "ExecStart=%s\n", strings.Join(quoted, " "))
	b.WriteString("Restart=always\nRestartSec=10\nUMask=0077\n")
	fmt.Fprintf(&b, "WorkingDirectory=-%s\n", strings.ReplaceAll(dir, "%", "%%"))
	fmt.Fprintf(&b, "Environment=%s\n", SystemdQuoteEnvironment("HOME="+home))
	fmt.Fprintf(&b, "StandardOutput=append:%s\nStandardError=append:%s\n", logPath, logPath)
	b.WriteString("\n[Install]\nWantedBy=default.target\n")
	return []byte(b.String())
}

// FetchTemporalBinary returns the pinned CLI under dir, downloading it
// through hc first when it is not there: the release archive for goos/goarch,
// whose SHA-256 must equal the compiled-in one before anything is extracted.
func FetchTemporalBinary(ctx context.Context, hc *http.Client, goos, goarch, dir string) (string, error) {
	dest := TemporalBinaryPath(dir)
	if info, err := os.Stat(dest); err == nil && info.Mode().IsRegular() {
		return dest, nil
	}
	asset, ok := temporalAssets[goos+"/"+goarch]
	if !ok {
		return "", fmt.Errorf("no Temporal CLI release for %s/%s", goos, goarch)
	}
	if err := fetchTemporalAsset(ctx, hc, temporalReleaseBase+asset.Name, asset.SHA256, dest); err != nil {
		return "", err
	}
	return dest, nil
}

// fetchTemporalAsset downloads the archive at url, checks its SHA-256 against
// wantSHA, and writes the archive's `temporal` file to dest (mode 0755). A
// download whose hash differs leaves nothing behind.
func fetchTemporalAsset(ctx context.Context, hc *http.Client, url, wantSHA, dest string) error {
	binDir := filepath.Dir(dest)
	if err := os.MkdirAll(binDir, 0o755); err != nil {
		return fmt.Errorf("create %s: %w", binDir, err)
	}
	archive, err := os.CreateTemp(binDir, "temporal-download-*")
	if err != nil {
		return err
	}
	defer os.Remove(archive.Name())
	defer archive.Close()
	sum, err := downloadSHA256(ctx, hc, url, archive)
	if err != nil {
		return err
	}
	if sum != wantSHA {
		return fmt.Errorf("download of %s has SHA-256 %s, want %s: not installed", url, sum, wantSHA)
	}
	if _, err := archive.Seek(0, io.SeekStart); err != nil {
		return err
	}
	return extractTemporalBinary(archive, dest)
}

// downloadSHA256 copies the body at url into w and returns its SHA-256, hex.
func downloadSHA256(ctx context.Context, hc *http.Client, url string, w io.Writer) (string, error) {
	req, err := http.NewRequestWithContext(ctx, http.MethodGet, url, nil)
	if err != nil {
		return "", err
	}
	resp, err := hc.Do(req)
	if err != nil {
		return "", fmt.Errorf("download %s: %w", url, err)
	}
	defer resp.Body.Close()
	if resp.StatusCode != http.StatusOK {
		return "", fmt.Errorf("download %s: %s", url, resp.Status)
	}
	h := sha256.New()
	n, err := io.Copy(io.MultiWriter(w, h), io.LimitReader(resp.Body, temporalArchiveLimit+1))
	if err != nil {
		return "", fmt.Errorf("download %s: %w", url, err)
	}
	if n > temporalArchiveLimit {
		return "", fmt.Errorf("download %s: larger than %d bytes", url, temporalArchiveLimit)
	}
	return hex.EncodeToString(h.Sum(nil)), nil
}

// extractTemporalBinary writes the `temporal` regular file of the tar.gz in
// r to dest, through a temporary name and a rename.
func extractTemporalBinary(r io.Reader, dest string) error {
	zr, err := gzip.NewReader(r)
	if err != nil {
		return fmt.Errorf("read the Temporal archive: %w", err)
	}
	defer zr.Close()
	tr := tar.NewReader(zr)
	for {
		hdr, err := tr.Next()
		if errors.Is(err, io.EOF) {
			return errors.New("the Temporal archive has no `temporal` file")
		}
		if err != nil {
			return fmt.Errorf("read the Temporal archive: %w", err)
		}
		if hdr.Typeflag != tar.TypeReg || filepath.Base(hdr.Name) != "temporal" {
			continue
		}
		return writeExecutable(dest, io.LimitReader(tr, temporalArchiveLimit))
	}
}

func writeExecutable(dest string, r io.Reader) error {
	tmp := dest + ".tmp"
	f, err := os.OpenFile(tmp, os.O_CREATE|os.O_WRONLY|os.O_TRUNC, 0o755)
	if err != nil {
		return err
	}
	_, err = io.Copy(f, r)
	if cerr := f.Close(); err == nil {
		err = cerr
	}
	if err == nil {
		err = os.Chmod(tmp, 0o755)
	}
	if err == nil {
		err = os.Rename(tmp, dest)
	}
	if err != nil {
		_ = os.Remove(tmp)
		return fmt.Errorf("install %s: %w", dest, err)
	}
	return nil
}

// CheckTemporalServer returns nil when the server answering at addr is the
// pinned one. Another version is not buildgate's: the retired Docker stack
// coming back with the VM, or a dev server of the operator's.
func CheckTemporalServer(dp Deps, ctx context.Context, addr string) error {
	version, err := dp.TemporalServerVersion(ctx, addr)
	if err != nil {
		return fmt.Errorf("Temporal at %s answers but its version could not be read: %v", addr, err)
	}
	if version == TemporalPinnedServerVersion {
		return nil
	}
	if legacy := dp.LegacyTemporalContainers(ctx); len(legacy) > 0 {
		return fmt.Errorf("Temporal at %s is the retired Docker stack (%s, server %s) and buildgate runs %s: `factoryd doctor -fix` removes it and starts the supervised server (builds in flight end in resume_review)", addr, strings.Join(legacy, ", "), version, TemporalPinnedServerVersion)
	}
	return fmt.Errorf("Temporal at %s is server %s and buildgate runs %s: stop that server, then `factoryd doctor -fix`", addr, version, TemporalPinnedServerVersion)
}

// startTemporalServer installs the pinned CLI, hands the server to the
// service manager (or spawns it detached), and waits until addr is healthy.
// Reached from StartTemporal only, behind AutostartEnabled. The returned error
// is the one-line reason it could not.
func startTemporalServer(dp Deps, ctx context.Context, w io.Writer, sp *spinner.Spinner, addr string) error {
	if !AutostartEnabled() {
		return fmt.Errorf("not reachable at %s and %s=0", addr, AutostartEnvVar)
	}
	dir, err := TemporalStackDir()
	if err != nil {
		return err
	}
	sp.Start("starting Temporal (first start downloads the server)")
	binary, err := dp.EnsureTemporalBinary(ctx)
	if err != nil {
		return fmt.Errorf("install the Temporal server: %w", err)
	}
	args := TemporalServerArgs(binary, dir)
	if reason := superviseTemporal(dp, dir, args); reason != nil {
		fmt.Fprintf(w, "warning: Temporal is not supervised (%v): it will not come back after a crash or reboot\n", reason)
		if err := spawnDetachedTemporal(dp, w, dir, binary, args); err != nil {
			return err
		}
	}
	return waitTemporalHealthy(dp, ctx, addr, filepath.Join(dir, temporalLogName))
}

func waitTemporalHealthy(dp Deps, ctx context.Context, addr, logPath string) error {
	deadline := time.Now().Add(TemporalStartTimeout)
	for {
		if dp.TemporalHealthy(ctx, addr) == nil {
			return CheckTemporalServer(dp, ctx, addr)
		}
		if ctx.Err() != nil {
			return ctx.Err()
		}
		if time.Now().After(deadline) {
			return fmt.Errorf("not healthy at %s within %s; see %s", addr, TemporalStartTimeout, logPath)
		}
		time.Sleep(TemporalPollInterval)
	}
}

// superviseTemporal writes the service definition for args and has the
// service manager load and start it. A non-nil error says why the server is
// not under a manager (none on this OS, no user manager, a refusal), and the
// caller spawns it detached instead.
func superviseTemporal(dp Deps, dir string, args []string) error {
	m := dp.ServiceManager()
	home, err := os.UserHomeDir()
	if err != nil {
		return err
	}
	switch m {
	case Launchd:
		path, err := m.DefinitionPath(TemporalService)
		if err != nil {
			return err
		}
		return startLaunchdTemporal(dp, path, BuildTemporalPlist(args, home, dir))
	case Systemd:
		path, err := m.DefinitionPath(TemporalService)
		if err != nil {
			return err
		}
		return startSystemdTemporal(dp, path, BuildTemporalUnit(args, home, dir))
	}
	return errors.New("no service manager on this OS")
}

// writeDefinition writes a service definition when it differs from the one
// on disk, creating its directory, and reports whether it changed.
func writeDefinition(path string, body []byte) (changed bool, err error) {
	if existing, err := os.ReadFile(path); err == nil && bytes.Equal(existing, body) {
		return false, nil
	}
	if err := os.MkdirAll(filepath.Dir(path), 0o755); err != nil {
		return false, fmt.Errorf("create %s: %w", filepath.Dir(path), err)
	}
	if err := os.WriteFile(path, body, 0o644); err != nil {
		return false, fmt.Errorf("write %s: %w", path, err)
	}
	return true, nil
}

func startLaunchdTemporal(dp Deps, path string, body []byte) error {
	changed, err := writeDefinition(path, body)
	if err != nil {
		return err
	}
	domain := launchdDomain(TemporalService)
	if _, running := dp.LaunchdServicePID(domain); running && !changed {
		return nil
	}
	if changed {
		// Best effort: the old definition may not be loaded.
		_, _ = dp.Launchctl("bootout", domain)
	}
	out, err := dp.Launchctl("bootstrap", fmt.Sprintf("gui/%d", os.Getuid()), path)
	if err == nil {
		return nil
	}
	// Loaded already (after a crash throttle, or by a login): start it now.
	if _, kerr := dp.Launchctl("kickstart", "-k", domain); kerr == nil {
		return nil
	}
	return fmt.Errorf("launchctl bootstrap %s: %v: %s", path, err, strings.TrimSpace(string(out)))
}

func startSystemdTemporal(dp Deps, path string, body []byte) error {
	if out, err := dp.Systemctl("--user", "show-environment"); err != nil {
		return fmt.Errorf("no systemd user manager answers (%v: %s)", err, strings.TrimSpace(string(out)))
	}
	changed, err := writeDefinition(path, body)
	if err != nil {
		return err
	}
	unit := TemporalService.Unit
	verb := "start"
	steps := [][]string{{"--user", "enable", unit}}
	if changed {
		verb = "restart"
		steps = append([][]string{{"--user", "daemon-reload"}}, steps...)
	}
	steps = append(steps, []string{"--user", verb, unit})
	for _, args := range steps {
		if out, err := dp.Systemctl(args...); err != nil {
			return fmt.Errorf("systemctl %s: %v: %s", strings.Join(args, " "), err, strings.TrimSpace(string(out)))
		}
	}
	return nil
}

// spawnDetachedTemporal starts the server as a child that outlives this
// command, unless the pid file names a process that is still alive.
func spawnDetachedTemporal(dp Deps, w io.Writer, dir, binary string, args []string) error {
	pidPath := filepath.Join(dir, temporalPIDName)
	if _, ok := readTemporalPID(pidPath); ok {
		return nil
	}
	if err := dp.SpawnTemporal(w, binary, args[1:], pidPath, filepath.Join(dir, temporalLogName)); err != nil {
		return fmt.Errorf("start the Temporal server: %w", err)
	}
	return nil
}

// readTemporalPID reads the detached server's pid file and reports whether
// that process is alive.
func readTemporalPID(pidPath string) (int, bool) {
	b, err := os.ReadFile(pidPath)
	if err != nil {
		return 0, false
	}
	pid, err := strconv.Atoi(strings.TrimSpace(string(b)))
	if err != nil || pid <= 0 || syscall.Kill(pid, 0) != nil {
		return 0, false
	}
	return pid, true
}

// RealSpawnTemporal starts `binaryPath args...` detached (its own process
// group) with its output appended to logPath and its pid written to pidPath.
func RealSpawnTemporal(dp Deps, w io.Writer, binaryPath string, args []string, pidPath, logPath string) error {
	logFile, err := os.OpenFile(logPath, os.O_CREATE|os.O_WRONLY|os.O_APPEND, 0o600)
	if err != nil {
		return fmt.Errorf("open %s: %w", logPath, err)
	}
	defer logFile.Close()
	cmd := exec.Command(binaryPath, args...)
	cmd.Dir = filepath.Dir(logPath)
	cmd.Stdout, cmd.Stderr = logFile, logFile
	cmd.SysProcAttr = &syscall.SysProcAttr{Setpgid: true}
	if err := cmd.Start(); err != nil {
		return fmt.Errorf("start %s: %w", binaryPath, err)
	}
	if err := os.WriteFile(pidPath, []byte(strconv.Itoa(cmd.Process.Pid)), 0o600); err != nil {
		return fmt.Errorf("write pid file %s: %w", pidPath, err)
	}
	go func() { _, _ = cmd.Process.Wait() }()
	return nil
}

// TemporalSupervised reports whether the service manager runs the server: its
// definition is installed and its process is running.
func TemporalSupervised(dp Deps) bool {
	m := dp.ServiceManager()
	if m == NoServiceManager {
		return false
	}
	path, err := m.DefinitionPath(TemporalService)
	if err != nil {
		return false
	}
	if _, err := os.Stat(path); err != nil {
		return false
	}
	_, running := ServicePID(dp, TemporalService)
	return running
}

// StopTemporal stops the server: the service manager's service (its
// definition stays, and the next start loads it again), else the detached
// process the pid file names. stopped is true when something was running.
func StopTemporal(dp Deps, w io.Writer) (stopped bool, err error) {
	if _, running := ServicePID(dp, TemporalService); running {
		if err := stopTemporalService(dp); err != nil {
			fmt.Fprintf(w, "temporal: %v\n", err)
			return false, err
		}
		fmt.Fprintf(w, "temporal: stopped (%s)\n", dp.ServiceManager().Name(TemporalService))
		return true, nil
	}
	dir, err := TemporalStackPath()
	if err != nil {
		fmt.Fprintf(w, "temporal: %v\n", err)
		return false, err
	}
	return stopDetachedTemporal(dp, w, filepath.Join(dir, temporalPIDName))
}

func stopTemporalService(dp Deps) error {
	var out []byte
	var err error
	switch m := dp.ServiceManager(); m {
	case Launchd:
		// bootout, not kill: KeepAlive would start it again.
		out, err = dp.Launchctl("bootout", launchdDomain(TemporalService))
	case Systemd:
		out, err = dp.Systemctl("--user", "stop", TemporalService.Unit)
	default:
		return errors.New("no service manager on this OS")
	}
	if err != nil {
		return fmt.Errorf("stop the Temporal service: %v: %s", err, strings.TrimSpace(string(out)))
	}
	return nil
}

// stopDetachedTemporal signals the process in pidPath, when it is alive and
// is the one holding the Temporal port (a reused pid never is).
func stopDetachedTemporal(dp Deps, w io.Writer, pidPath string) (bool, error) {
	pid, ok := readTemporalPID(pidPath)
	if !ok || !QuickstartPortOwnedByPID(dp, "7233", pid) {
		fmt.Fprintln(w, "temporal: not running")
		return false, nil
	}
	if err := syscall.Kill(pid, syscall.SIGTERM); err != nil {
		fmt.Fprintf(w, "temporal: could not signal pid %d: %v\n", pid, err)
		return false, err
	}
	if err := waitPIDExit(dp, pid, pidPath, "temporal", stopExitTimeout); err != nil {
		fmt.Fprintf(w, "temporal: %v\n", err)
		return false, err
	}
	fmt.Fprintf(w, "temporal: stopped (pid %d)\n", pid)
	return true, nil
}

// RemoveTemporalService stops the service and removes its definition, for
// uninstall. It reports what it removed, one line each, and ignores a service
// that was never installed.
func RemoveTemporalService(dp Deps, w io.Writer) error {
	m := dp.ServiceManager()
	if m == NoServiceManager {
		return nil
	}
	path, err := m.DefinitionPath(TemporalService)
	if err != nil {
		return err
	}
	if _, err := os.Stat(path); err != nil {
		return nil
	}
	if _, running := ServicePID(dp, TemporalService); running {
		if err := stopTemporalService(dp); err != nil {
			fmt.Fprintf(w, "%v\n", err)
		}
	} else if m == Launchd {
		_, _ = dp.Launchctl("bootout", launchdDomain(TemporalService))
	}
	if m == Systemd {
		_, _ = dp.Systemctl("--user", "disable", TemporalService.Unit)
	}
	if err := os.Remove(path); err != nil {
		return fmt.Errorf("remove %s: %w", path, err)
	}
	fmt.Fprintf(w, "removed %s\n", path)
	return nil
}

// TemporalDBLocal reports whether the filesystem holding dir is a local one:
// SQLite's locking is not reliable over a network filesystem. fs names the
// filesystem when it is not.
func TemporalDBLocal(dir string) (local bool, fs string, err error) {
	return statLocalFilesystem(dir)
}
