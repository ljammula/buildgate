package hostcontrol

import (
	"fmt"
	"os"
	"path/filepath"
	"regexp"
	"strconv"
	"strings"
	"time"
)

// ServiceManager is what supervises the worker and serve `factoryd
// service install` installs: launchd LaunchAgents on macOS, systemd user
// units on Linux, nothing elsewhere. It is chosen from the OS once
// (ServiceManagerFor) and reaches the code as a value through Deps, so the
// tests of each run on every OS.
type ServiceManager string

const (
	Launchd          ServiceManager = "launchd"
	Systemd          ServiceManager = "systemd"
	NoServiceManager ServiceManager = "none"
)

// ServiceManagerFor is the service manager of an OS, named as runtime.GOOS
// names it.
func ServiceManagerFor(goos string) ServiceManager {
	switch goos {
	case "darwin":
		return Launchd
	case "linux":
		return Systemd
	}
	return NoServiceManager
}

// Service is one of the services factoryd keeps running (the worker and
// serve that service install installs, and the Temporal server that autostart
// installs), with its name under each manager.
type Service struct {
	// Kind is "worker", "serve" or "temporal".
	Kind string
	// Label is the LaunchAgent label, and Unit the systemd user unit.
	Label string
	Unit  string
}

// WorkerService and ServeService are the two services service install
// installs; TemporalService (temporal.go) is the third.
var (
	WorkerService = Service{Kind: "worker", Label: WorkerServiceLabel, Unit: "factoryd-worker.service"}
	ServeService  = Service{Kind: "serve", Label: ServeServiceLabel, Unit: "factoryd-serve.service"}
)

// Name is how the manager names s: the label or the unit.
func (m ServiceManager) Name(s Service) string {
	if m == Systemd {
		return s.Unit
	}
	return s.Label
}

// DefinitionPath is the file service install writes for s: the plist under
// ~/Library/LaunchAgents, or the unit under ~/.config/systemd/user
// (SystemdUserUnitDir). An error with no service manager.
func (m ServiceManager) DefinitionPath(s Service) (string, error) {
	switch m {
	case Launchd:
		switch s.Kind {
		case "serve":
			return ServePlistPath()
		case "temporal":
			return TemporalPlistPath()
		}
		return WorkerPlistPath()
	case Systemd:
		dir, err := SystemdUserUnitDir()
		if err != nil {
			return "", err
		}
		return filepath.Join(dir, s.Unit), nil
	}
	return "", fmt.Errorf("no service manager on this OS")
}

// SystemdUserUnitDir is where the user's systemd manager looks for the
// user's own units: ~/.config/systemd/user. It is the manager's
// environment that decides, not this shell's, and a user manager started at
// login or by linger normally has no XDG_CONFIG_HOME, so this shell's
// XDG_CONFIG_HOME is not followed: a unit written there would not be found.
func SystemdUserUnitDir() (string, error) {
	home, err := os.UserHomeDir()
	if err != nil {
		return "", fmt.Errorf("resolve home directory: %w", err)
	}
	return filepath.Join(home, ".config", "systemd", "user"), nil
}

// ProgramArgs reads the command line back out of a definition this package's
// caller wrote: the plist's ProgramArguments or the unit's ExecStart. nil
// when the definition has none.
func (m ServiceManager) ProgramArgs(definition []byte) []string {
	if m == Systemd {
		return SystemdExecStartArgs(definition)
	}
	return ProgramArgumentsStrings(definition)
}

// launchdDomain is the launchd service target of s for this user.
func launchdDomain(s Service) string {
	return fmt.Sprintf("gui/%d/%s", os.Getuid(), s.Label)
}

// ServiceFor returns the definition path of s when s is installed and serves
// dataDir: service install pins each service to one data dir, and another
// data dir's service is neither this data dir's nor one to restart on its
// behalf.
func ServiceFor(dp Deps, s Service, dataDir string) (string, bool) {
	m := dp.ServiceManager()
	if m == NoServiceManager {
		return "", false
	}
	path, err := m.DefinitionPath(s)
	if err != nil {
		return "", false
	}
	b, err := os.ReadFile(path)
	if err != nil {
		return "", false
	}
	got, ok := ProgramArgumentsFlagValue(m.ProgramArgs(b), "-data-dir")
	if !ok || !samePath(got, dataDir) {
		return "", false
	}
	return path, true
}

// ServicePID reports the pid the service manager runs for s, when it runs
// one.
func ServicePID(dp Deps, s Service) (int, bool) {
	switch dp.ServiceManager() {
	case Launchd:
		return dp.LaunchdServicePID(launchdDomain(s))
	case Systemd:
		return SystemdServicePID(dp, s.Unit)
	}
	return 0, false
}

// ServiceSupervises reports whether s, installed for dir, is running: its
// manager would restart anything stop killed, so stop leaves it alone.
func ServiceSupervises(dp Deps, s Service, dir string) bool {
	if _, ok := ServiceFor(dp, s, dir); !ok {
		return false
	}
	_, running := ServicePID(dp, s)
	return running
}

// RestartCommand is the command that restarts s under m, started or not:
// `launchctl kickstart -k` or `systemctl --user restart`.
func (m ServiceManager) RestartCommand(s Service) (name string, args []string) {
	if m == Systemd {
		return "systemctl", []string{"--user", "restart", s.Unit}
	}
	return "launchctl", []string{"kickstart", "-k", launchdDomain(s)}
}

// RestartService restarts s through its manager.
func RestartService(dp Deps, s Service) error {
	m := dp.ServiceManager()
	name, args := m.RestartCommand(s)
	var out []byte
	var err error
	switch m {
	case Launchd:
		out, err = dp.Launchctl(args...)
	case Systemd:
		out, err = dp.Systemctl(args...)
	default:
		return fmt.Errorf("no service manager on this OS")
	}
	if err != nil {
		return fmt.Errorf("%s %s: %v: %s", name, strings.Join(args, " "), err, strings.TrimSpace(string(out)))
	}
	return nil
}

// ServiceStatus is what a service manager says about one service.
type ServiceStatus struct {
	// Loaded is true when the manager knows the service (launchd has the job
	// registered; systemd has its unit loaded).
	Loaded  bool
	Running bool
	PID     int
	// Reason, when the service is loaded and not running, is what the manager
	// gives for it: launchd's state, last exit reason and last exit code, or
	// systemd's sub state and result. "" when it says nothing.
	Reason string
}

var (
	launchdStateLine      = regexp.MustCompile(`(?m)^\s*state = (.+?)\s*$`)
	launchdExitReasonLine = regexp.MustCompile(`(?m)^\s*last exit reason = (.+?)\s*$`)
	launchdExitCodeLine   = regexp.MustCompile(`(?m)^\s*last exit code = (.+?)\s*$`)
)

// LaunchdServiceStatus reads `launchctl print`'s output for one job.
func LaunchdServiceStatus(out []byte) ServiceStatus {
	st := ServiceStatus{Loaded: true}
	if m := launchctlServicePIDPattern.FindSubmatch(out); m != nil {
		if pid, err := strconv.Atoi(string(m[1])); err == nil && pid > 0 {
			st.PID, st.Running = pid, true
			return st
		}
	}
	var parts []string
	if m := launchdStateLine.FindSubmatch(out); m != nil {
		parts = append(parts, "state = "+string(m[1]))
	}
	if m := launchdExitReasonLine.FindSubmatch(out); m != nil {
		parts = append(parts, "last exit reason = "+string(m[1]))
	}
	if m := launchdExitCodeLine.FindSubmatch(out); m != nil && !strings.HasPrefix(string(m[1]), "(") && string(m[1]) != "0" {
		parts = append(parts, "last exit code = "+string(m[1]))
	}
	st.Reason = strings.Join(parts, ", ")
	return st
}

// ServiceStatusOf asks s's manager whether s is loaded and running.
func ServiceStatusOf(dp Deps, s Service) ServiceStatus {
	switch dp.ServiceManager() {
	case Launchd:
		out, err := dp.Launchctl("print", launchdDomain(s))
		if err != nil {
			return ServiceStatus{}
		}
		return LaunchdServiceStatus(out)
	case Systemd:
		out, err := dp.Systemctl("--user", "show", "--property=LoadState,ActiveState,SubState,MainPID,Result", s.Unit)
		props := SystemdProperties(out)
		if err != nil || props["LoadState"] != "loaded" {
			return ServiceStatus{}
		}
		st := ServiceStatus{Loaded: true}
		if pid, convErr := strconv.Atoi(props["MainPID"]); props["ActiveState"] == "active" && convErr == nil && pid > 0 {
			st.PID, st.Running = pid, true
			return st
		}
		st.Reason = fmt.Sprintf("state = %s/%s, result = %s", props["ActiveState"], props["SubState"], props["Result"])
		return st
	}
	return ServiceStatus{}
}

const (
	serviceConfirmChecks   = 20
	serviceConfirmInterval = 500 * time.Millisecond
)

// ConfirmServiceRestart waits, a bounded time, for s to run a pid other than
// oldPID (0: any). A launchd job that is still not running then is registered
// again once (bootout, bootstrap of its definition): the kernel refuses to
// respawn a job whose executable was rewritten in place, and only a fresh
// registration clears that. It returns the new pid, or an error giving the
// reason the manager states.
func ConfirmServiceRestart(dp Deps, s Service, oldPID int) (int, error) {
	st := waitServiceRunning(dp, s, oldPID)
	if st.Running {
		return st.PID, nil
	}
	if dp.ServiceManager() == Launchd {
		path, err := Launchd.DefinitionPath(s)
		if err != nil {
			return 0, err
		}
		_, _ = dp.Launchctl("bootout", launchdDomain(s))
		if out, err := dp.Launchctl("bootstrap", fmt.Sprintf("gui/%d", os.Getuid()), path); err != nil {
			return 0, fmt.Errorf("not running after restart (%s); launchctl bootstrap %s: %v: %s", serviceReason(st), path, err, strings.TrimSpace(string(out)))
		}
		first := st
		st = waitServiceRunning(dp, s, oldPID)
		if st.Running {
			return st.PID, nil
		}
		if st.Reason == "" {
			st = first
		}
	}
	return 0, fmt.Errorf("not running after restart (%s)", serviceReason(st))
}

func serviceReason(st ServiceStatus) string {
	switch {
	case !st.Loaded:
		return "the manager no longer has it loaded"
	case st.Reason == "":
		return "the manager gives no reason"
	}
	return st.Reason
}

func waitServiceRunning(dp Deps, s Service, oldPID int) ServiceStatus {
	var st ServiceStatus
	for i := 0; i < serviceConfirmChecks; i++ {
		if st = ServiceStatusOf(dp, s); st.Running && (oldPID == 0 || st.PID != oldPID) {
			return st
		}
		dp.Sleep(serviceConfirmInterval)
	}
	if st.Running {
		// Still the old process: running, but not restarted.
		st.Reason = fmt.Sprintf("still the old process, pid %d", st.PID)
		st.Running = false
	}
	return st
}

// SystemdServicePID asks the user's systemd for unit's main pid; (0, false)
// unless the unit is active with a main process.
func SystemdServicePID(dp Deps, unit string) (int, bool) {
	out, err := dp.Systemctl("--user", "show", "--property=ActiveState,MainPID", unit)
	if err != nil {
		return 0, false
	}
	props := SystemdProperties(out)
	if props["ActiveState"] != "active" {
		return 0, false
	}
	pid, convErr := strconv.Atoi(props["MainPID"])
	if convErr != nil || pid <= 0 {
		return 0, false
	}
	return pid, true
}

// SystemdProperties parses `systemctl show`'s Key=Value lines.
func SystemdProperties(out []byte) map[string]string {
	props := map[string]string{}
	for _, line := range strings.Split(string(out), "\n") {
		if k, v, ok := strings.Cut(strings.TrimSpace(line), "="); ok {
			props[k] = v
		}
	}
	return props
}

// SystemdQuote quotes one word of a unit's ExecStart= or Environment= line:
// double quotes, with backslash and double quote escaped, and systemd's
// specifier (%) and variable ($) characters doubled so the word reaches the
// process as written.
func SystemdQuote(s string) string {
	r := strings.NewReplacer(`\`, `\\`, `"`, `\"`, "%", "%%", "$", "$$")
	return `"` + r.Replace(s) + `"`
}

// SystemdQuoteEnvironment quotes one NAME=value assignment of an
// Environment= line, which expands specifiers but not variables: like
// SystemdQuote, with "$" left as it is.
func SystemdQuoteEnvironment(assignment string) string {
	r := strings.NewReplacer(`\`, `\\`, `"`, `\"`, "%", "%%")
	return `"` + r.Replace(assignment) + `"`
}

var execStartLine = regexp.MustCompile(`(?m)^ExecStart=(.*)$`)

// SystemdExecStartArgs reads the words of a unit's first ExecStart= line,
// undoing SystemdQuote; bare words are taken as they stand. nil when the
// unit has none.
func SystemdExecStartArgs(unit []byte) []string {
	m := execStartLine.FindSubmatch(unit)
	if m == nil {
		return nil
	}
	return splitSystemdWords(string(m[1]))
}

// splitSystemdWords splits line into words, honouring double quotes and
// the escapes SystemdQuote writes.
func splitSystemdWords(line string) []string {
	var words []string
	var cur strings.Builder
	inWord, quoted := false, false
	for i := 0; i < len(line); i++ {
		c := line[i]
		switch {
		case quoted && c == '\\' && i+1 < len(line):
			i++
			cur.WriteByte(line[i])
		case c == '"':
			quoted, inWord = !quoted, true
		case (c == '%' || c == '$') && i+1 < len(line) && line[i+1] == c:
			i++
			cur.WriteByte(c)
			inWord = true
		case !quoted && (c == ' ' || c == '\t'):
			if inWord {
				words = append(words, cur.String())
				cur.Reset()
				inWord = false
			}
		default:
			cur.WriteByte(c)
			inWord = true
		}
	}
	if inWord {
		words = append(words, cur.String())
	}
	return words
}
