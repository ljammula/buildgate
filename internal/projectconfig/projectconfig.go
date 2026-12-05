// Package projectconfig reads .factory.yml, a per-repo config file a repo
// owner commits once at the git top level to declare defaults for flags
// every caller would otherwise have to pass by hand. Every field is
// optional and only ever supplies a default for a flag the caller left
// unset -- an explicit flag always wins (see cmd/factoryd/run_ticket.go).
package projectconfig

import (
	"bytes"
	"crypto/sha256"
	"encoding/hex"
	"errors"
	"fmt"
	"io"
	"log"
	"os"
	"os/exec"
	"path"
	"path/filepath"
	"regexp"
	"slices"
	"strings"
	"sync"

	"gopkg.in/yaml.v3"

	"buildgate/internal/policy"
)

// FileName is the config file's fixed name, always looked up at the
// workspace's git top level.
const FileName = ".factory.yml"

// DirName is the repository directory a project keeps the scripts its
// FileName commands call in. Like FileName it is protected at release.
const DirName = ".factory"

// Config is .factory.yml's schema. Every field is optional.
//
// sandbox_image is deliberately not a field: the API path's own
// -api-allowed-sandbox-images allowlist check runs in serve, before the
// run process that reads this file even starts, so a repo-committed
// image reference would bypass an allowlist the operator configured
// specifically to constrain it. Image digests belong in the operator's
// own signed policy bundle (the plan's org model), not in a repo a run's
// own sandboxed agent can influence.
type Config struct {
	VerifyCommand string `yaml:"verify_command"`
	// FastCheckCommand is an optional cheap check (format/lint/compile) run
	// before VerifyCommand each round, short-circuiting it on failure --
	// see -fast-check-command in cmd/factoryd.
	FastCheckCommand string `yaml:"fast_check_command"`
	// FullSuiteCommand is the repo-wide regression command the "full_suite_verify"
	// gate runs. The default release policy requires that gate to have passed,
	// and the worker/request path has no per-ticket flag for it, so without
	// this default no queued ticket could ever open a pull request (found live
	// on a Flutter + Go app repo, 2026-09-19).
	FullSuiteCommand string `yaml:"full_suite_command"`
	// TestPatterns is the tests_red_on_base gate boundary: glob patterns
	// (path.Match syntax) matched against a run's changed-file inventory,
	// both the full repo-relative path and the bare basename, so
	// "*_test.go" matches "internal/foo/bar_test.go" via the basename
	// form without also having to be written as "**/*_test.go". An entry
	// ending in "/" names a test directory: any file under a directory of
	// that name counts ("__tests__/" matches "src/__tests__/a.js"). Empty
	// (the default) falls back to policy.DefaultTestPatterns.
	TestPatterns []string `yaml:"test_patterns"`
	// AllowedPaths bounds every change a build makes in this repository: a
	// changed file that matches none of these patterns fails the diff_scope
	// gate, whatever the ticket's Allowed-Files says. Entries are anchored at
	// the repository root: "dir/" allows everything under dir, any other
	// entry is a path.Match glob of the whole path (pathrule.PathAllowed). Empty (the
	// default) bounds nothing. A person wrote it, so it always refuses.
	AllowedPaths []string `yaml:"allowed_paths"`
	// PROrder lists path groups that ship as separate, stacked pull requests,
	// in order: each group is a list of patterns in allowed_paths syntax. A
	// request ticket whose accepted run changes files of more than one group
	// is carved into one pull request per group it touches (internal/prorder).
	// Empty (the default) orders nothing.
	PROrder [][]string `yaml:"pr_order"`
	// RequiredBinaries names executables the operator-selected worker image
	// must provide for this repository's verify/setup commands.
	RequiredBinaries    []string `yaml:"required_binaries"`
	ProtectedPaths      []string `yaml:"protected_paths"`
	TokenCeiling        int64    `yaml:"token_ceiling"`
	CostCeilingMicroUSD int64    `yaml:"cost_ceiling_micro_usd"`
	// DesignGuide names the team design guide spec drafting and planning
	// read for this repository: a bare name, resolved by the operator's
	// session config (design_guide_dirs) to <dir>/<name>.md. The repository
	// only selects among guides the operator provides; it never supplies
	// a path or the text.
	DesignGuide string `yaml:"design_guide"`
	// PlanReview makes every request on this repository wait at plan_review
	// for a person to approve its tickets, even a one-ticket plan.
	PlanReview bool `yaml:"plan_review"`
	// Gates are command gates this repository defines for itself, beyond
	// the five named ones above: each runs in the sandbox after canonical
	// verification passes, like lint_command, and is its own
	// "repo-<id>" pass/fail line in the release decision. Same trust as
	// verify_command: read from the committed .factory.yml, run nowhere
	// but the sandbox. A gate can only add a denial.
	Gates []RepoGate `yaml:"gates"`
	// Setup and Autofix are lists of shell commands, one per entry, from
	// the committed .factory.yml. They are validated and carried to the
	// run. Setup runs at the start of every repository-command step (build,
	// verify, gates), after Sandbox.Install; Autofix runs in the worker's
	// build loop (build_app.py run_autofix) after the agent's turn each
	// round and before the round's checks; a failing command is recorded,
	// not a failure of the round.
	Setup   []string `yaml:"setup"`
	Autofix []string `yaml:"autofix"`
	// Sandbox is the optional install recipe. It binds only after the
	// operator approved its SHA-256 (ApprovalStore).
	Sandbox *Sandbox `yaml:"sandbox"`
	// SHA256 is the hex SHA-256 of the committed file's bytes this config
	// was parsed from. Set by Load, never read from the file.
	SHA256 string `yaml:"-"`
}

// MaxSetupCommands bounds each of Config.Setup and Config.Autofix.
const MaxSetupCommands = 8

// MaxRequiredBinaries bounds the number of executable names a repo can ask
// doctor to probe in the operator-selected worker image.
const MaxRequiredBinaries = 32

const maxRequiredBinaryNameBytes = 64

var requiredBinaryNameRE = regexp.MustCompile(`^[A-Za-z0-9][A-Za-z0-9._+-]*$`)

func validateRequiredBinaries(names []string) error {
	if len(names) > MaxRequiredBinaries {
		return fmt.Errorf("required_binaries has %d entries, at most %d are allowed", len(names), MaxRequiredBinaries)
	}
	seen := make(map[string]bool, len(names))
	for i, name := range names {
		switch {
		case strings.TrimSpace(name) == "":
			return fmt.Errorf("required_binaries entry %d is blank", i+1)
		case len(name) > maxRequiredBinaryNameBytes:
			return fmt.Errorf("required_binaries entry %d is %d bytes, at most %d are allowed", i+1, len(name), maxRequiredBinaryNameBytes)
		case !requiredBinaryNameRE.MatchString(name):
			return fmt.Errorf("required_binaries entry %d %q must be a bare executable name using only letters, digits, '.', '_', '+' or '-'", i+1, name)
		case seen[name]:
			return fmt.Errorf("required_binaries entry %q is listed twice", name)
		}
		seen[name] = true
	}
	return nil
}

// maxSetupCommandBytes bounds one Setup or Autofix entry.
const maxSetupCommandBytes = 2000

// ValidateCommandList checks one of Config.Setup or Config.Autofix, or a
// list of commands proposed for one, with key naming it in the error.
func ValidateCommandList(key string, commands []string) error {
	if len(commands) > MaxSetupCommands {
		return fmt.Errorf("%s has %d entries, at most %d are allowed", key, len(commands), MaxSetupCommands)
	}
	for i, c := range commands {
		if err := ValidateCommand(fmt.Sprintf("%s entry %d", key, i+1), c); err != nil {
			return err
		}
	}
	return nil
}

// ValidateCommand checks one command under the rules of a setup or autofix
// entry: not blank, at most 2000 bytes, one line without a NUL byte, and not
// beginning with '-'. name is how the error names it.
func ValidateCommand(name, c string) error {
	switch {
	case strings.TrimSpace(c) == "":
		return fmt.Errorf("%s is blank", name)
	case len(c) > maxSetupCommandBytes:
		return fmt.Errorf("%s is %d bytes, at most %d are allowed", name, len(c), maxSetupCommandBytes)
	case strings.ContainsAny(c, "\x00\n\r"):
		return fmt.Errorf("%s must be one line without a NUL byte (one command per entry)", name)
	case strings.HasPrefix(strings.TrimSpace(c), "-"):
		// sh -c would read it as an option, not a command.
		return fmt.Errorf("%s must not begin with '-' (the shell would read it as an option)", name)
	}
	return nil
}

// RepoGate is one entry of Config.Gates.
type RepoGate struct {
	// ID names the gate: lower-case letters, digits and underscores. The
	// run records it as "repo-<id>".
	ID string `yaml:"id"`
	// Command is the shell command, run from the workspace root.
	Command string `yaml:"command"`
}

// MaxRepoGates bounds Config.Gates: each one is a sandbox launch per run.
const MaxRepoGates = 16

var repoGateIDRE = regexp.MustCompile(`^[a-z0-9_]{1,32}$`)

// RepoGateCommands returns Config.Gates keyed by policy.RepoGateCheck(id),
// the form a run's gate commands take.
func (c Config) RepoGateCommands() map[string]string {
	if len(c.Gates) == 0 {
		return nil
	}
	out := make(map[string]string, len(c.Gates))
	for _, g := range c.Gates {
		out[policy.RepoGateCheck(g.ID)] = g.Command
	}
	return out
}

// validateGates checks Config.Gates.
func (c *Config) validateGates() error {
	if len(c.Gates) > MaxRepoGates {
		return fmt.Errorf("gates has %d entries, at most %d are allowed", len(c.Gates), MaxRepoGates)
	}
	seen := make(map[string]bool, len(c.Gates))
	for i, g := range c.Gates {
		if !repoGateIDRE.MatchString(g.ID) {
			return fmt.Errorf("gates[%d].id %q must match %s", i, g.ID, repoGateIDRE)
		}
		if seen[g.ID] {
			return fmt.Errorf("gates[%d].id %q is listed twice", i, g.ID)
		}
		seen[g.ID] = true
		if strings.TrimSpace(g.Command) == "" {
			return fmt.Errorf("gates[%d] (%s) has no command", i, g.ID)
		}
	}
	return nil
}

var designGuideNameRE = regexp.MustCompile(`^[a-z0-9][a-z0-9-]{0,63}$`)

// Validate rejects a structurally parseable but semantically invalid
// config, so a bad .factory.yml fails at load time with an actionable
// message instead of surfacing as a confusing failure downstream.
func (c *Config) Validate() error {
	for _, p := range c.ProtectedPaths {
		if p == "" {
			return errors.New("protected_paths must not contain an empty entry")
		}
		// applyProjectConfigDefaults joins ProtectedPaths into
		// -release-protected-paths' own comma-separated form, the flag
		// surface's existing convention -- a path containing a comma
		// would silently split into two paths there and never actually
		// protect the real path it named (found via Codex review, PR #84).
		if strings.Contains(p, ",") {
			return fmt.Errorf("protected_paths entry %q must not contain a comma (joined into a comma-separated flag)", p)
		}
	}
	if c.TokenCeiling < 0 {
		return errors.New("token_ceiling must not be negative")
	}
	if c.CostCeilingMicroUSD < 0 {
		return errors.New("cost_ceiling_micro_usd must not be negative")
	}
	if c.DesignGuide != "" && !designGuideNameRE.MatchString(c.DesignGuide) {
		return fmt.Errorf("design_guide %q must be a bare guide name (%s), not a path", c.DesignGuide, designGuideNameRE)
	}
	if err := validatePathPatterns("test_patterns", c.TestPatterns); err != nil {
		return err
	}
	if err := validateAllowedPaths(c.AllowedPaths); err != nil {
		return err
	}
	if err := validatePROrder(c.PROrder); err != nil {
		return err
	}
	if err := ValidateCommandList("setup", c.Setup); err != nil {
		return err
	}
	if err := ValidateCommandList("autofix", c.Autofix); err != nil {
		return err
	}
	if err := validateRequiredBinaries(c.RequiredBinaries); err != nil {
		return err
	}
	if c.Sandbox != nil {
		if err := c.Sandbox.validate(); err != nil {
			return err
		}
	}
	return c.validateGates()
}

// Load looks for .factory.yml at workspaceDir's git top level (or
// workspaceDir itself when it is not inside a git repo), parses it, and
// validates it. The bool return reports whether a file was found at all;
// (nil, false, nil) means "no .factory.yml", not an error -- the file is
// entirely optional.
//
// The content read is the committed HEAD revision of the file, never an
// uncommitted worktree edit, for every repository that has a HEAD -- see
// readCommitted's own doc comment for why that matters, and for the one
// case that cannot honor it (a directory outside git, or a repository
// with nothing committed yet, where there is no committed tree to read).
func Load(workspaceDir string) (*Config, bool, error) {
	return LoadAt(workspaceDir, "")
}

// LoadAt is Load of the .factory.yml as commit holds it, read from git
// objects in workspaceDir's repository, never from the worktree. An empty
// commit is Load: the committed HEAD revision. A commit that is not in the
// repository is an error.
func LoadAt(workspaceDir, commit string) (*Config, bool, error) {
	abs, err := filepath.Abs(workspaceDir)
	if err != nil {
		return nil, false, fmt.Errorf("resolve %s: %w", workspaceDir, err)
	}
	var data []byte
	var found bool
	if commit == "" {
		data, found, err = readCommitted(abs)
	} else {
		data, found, err = readCommittedAt(abs, commit)
	}
	if err != nil {
		return nil, false, err
	}
	if !found {
		return nil, false, nil
	}

	cfg, err := Parse(data)
	if err != nil {
		return nil, false, err
	}
	return cfg, true, nil
}

// Parse parses and validates data as the content of a .factory.yml and sets
// the result's SHA256. Load is Parse of the committed HEAD revision; a
// caller that holds the file's bytes as another commit has them (read from
// git objects) parses them here under the same rules.
func Parse(data []byte) (*Config, error) {
	dec := yaml.NewDecoder(bytes.NewReader(data))
	dec.KnownFields(true)
	var cfg Config
	if err := dec.Decode(&cfg); err != nil && err != io.EOF {
		// io.EOF means the document was empty (or comment-only) --
		// every field in Config is optional, so an empty document is a
		// valid, if pointless, config: a repo committing a placeholder
		// .factory.yml must not have every run/preview fail because of
		// it (found via Codex review, PR #84). cfg is left at its zero
		// value, exactly the same as if the field had decoded that way.
		return nil, fmt.Errorf("parse %s: %w", FileName, err)
	}
	if err := cfg.Validate(); err != nil {
		return nil, fmt.Errorf("%s: %w", FileName, err)
	}
	sum := sha256.Sum256(data)
	cfg.SHA256 = hex.EncodeToString(sum[:])
	return &cfg, nil
}

// readCommitted returns .factory.yml's content from the git-committed HEAD
// tree, never the worktree copy, whenever abs is inside a git repository
// with a HEAD commit. This matters specifically because the worktree copy
// is the checkout a run's own agent writes to:
// a sandboxed agent could edit .factory.yml (weaken verify_command, raise
// a ceiling, switch to a laxer preflight profile) and have the very same
// run consume its own edit before any gate ever saw it. Reading only what
// is already committed means an agent's edit takes effect on some later
// run at the earliest, after a human has reviewed and merged it -- and
// internal/release's own protected-path check (MergePolicyCheck) refuses
// to merge that diff at all.
//
// A repository with no HEAD yet (freshly `git init`, nothing committed)
// or a directory that is not a git repository at all has no committed
// tree to prefer, so both fall back to reading the plain worktree file.
func readCommitted(abs string) ([]byte, bool, error) {
	topOut, topErr := exec.Command("git", "-C", abs, "rev-parse", "--show-toplevel").Output()
	if topErr != nil {
		return readWorktreeFile(abs)
	}
	root := strings.TrimSpace(string(topOut))

	if err := exec.Command("git", "-C", root, "rev-parse", "--verify", "-q", "HEAD").Run(); err != nil {
		return readWorktreeFile(root)
	}

	headData, showErr := exec.Command("git", "-C", root, "show", "HEAD:"+FileName).Output()
	headFound := showErr == nil
	warnIfWorktreeDiverges(root, headData, headFound)
	if !headFound {
		return nil, false, nil
	}
	return headData, true, nil
}

// HeadCommit returns the full id of the commit HEAD names in the repository
// workspaceDir is in: the commit Load reads .factory.yml from. It is "" when
// workspaceDir is not inside a git repository or the repository has no
// commit yet, the two cases in which Load reads the worktree file.
func HeadCommit(workspaceDir string) string {
	abs, err := filepath.Abs(workspaceDir)
	if err != nil {
		return ""
	}
	out, err := exec.Command("git", "-C", abs, "rev-parse", "--verify", "-q", "HEAD^{commit}").Output()
	if err != nil {
		return ""
	}
	return strings.TrimSpace(string(out))
}

// ConfirmReadCommit returns the commit a Load of workspaceDir read
// .factory.yml from, after proving it: HEAD is still the commit it was
// before the read (before, "" to skip that half) and that commit's
// .factory.yml hashes to sha256, the Config.SHA256 Load returned ("" when
// Load found no file, which the commit must then lack too). A repository with
// no commit returns "" and no error. An error means HEAD moved while the
// file was being read, so the caller cannot name one commit for what it read.
func ConfirmReadCommit(workspaceDir, before, sha256Hex string) (string, error) {
	head := HeadCommit(workspaceDir)
	if head == "" {
		return "", nil
	}
	if before != "" && before != head {
		return "", fmt.Errorf("HEAD moved from %s to %s while %s was read; run again", before, head, FileName)
	}
	abs, err := filepath.Abs(workspaceDir)
	if err != nil {
		return "", fmt.Errorf("resolve %s: %w", workspaceDir, err)
	}
	return confirmCommitHolds(abs, head, sha256Hex)
}

// confirmCommitHolds returns head when its .factory.yml hashes to sha256Hex.
func confirmCommitHolds(abs, head, sha256Hex string) (string, error) {
	// The same read Load makes, by commit id rather than by HEAD.
	data, showErr := exec.Command("git", "-C", abs, "show", head+":"+FileName).Output()
	got := ""
	if showErr == nil {
		sum := sha256.Sum256(data)
		got = hex.EncodeToString(sum[:])
	}
	if got != sha256Hex {
		return "", fmt.Errorf("%s as commit %s holds it is not the file that was read (HEAD moved while it was read); run again", FileName, head)
	}
	return head, nil
}

// readCommittedAt returns .factory.yml as commit holds it. The commit must
// exist: unlike readCommitted it has no worktree fallback.
func readCommittedAt(abs, commit string) ([]byte, bool, error) {
	if err := exec.Command("git", "-C", abs, "cat-file", "-e", commit+"^{commit}").Run(); err != nil {
		return nil, false, fmt.Errorf("commit %s is not in the repository at %s", commit, abs)
	}
	data, err := exec.Command("git", "-C", abs, "show", commit+":"+FileName).Output()
	if err != nil {
		return nil, false, nil
	}
	return data, true, nil
}

// ConfirmReadCommitAt is ConfirmReadCommit for a LoadAt of commit: it returns
// the full id of commit after proving that its .factory.yml hashes to
// sha256Hex ("" when LoadAt found no file, which the commit must then lack
// too).
func ConfirmReadCommitAt(workspaceDir, commit, sha256Hex string) (string, error) {
	abs, err := filepath.Abs(workspaceDir)
	if err != nil {
		return "", fmt.Errorf("resolve %s: %w", workspaceDir, err)
	}
	full, err := exec.Command("git", "-C", abs, "rev-parse", "--verify", "-q", commit+"^{commit}").Output()
	if err != nil {
		return "", fmt.Errorf("commit %s is not in the repository at %s", commit, abs)
	}
	return confirmCommitHolds(abs, strings.TrimSpace(string(full)), sha256Hex)
}

// readWorktreeFile is the fallback path for a directory with no committed
// tree to prefer (not a git repo, or a git repo with no HEAD commit yet).
func readWorktreeFile(dir string) ([]byte, bool, error) {
	path := filepath.Join(dir, FileName)
	data, err := os.ReadFile(path)
	if err != nil {
		if os.IsNotExist(err) {
			return nil, false, nil
		}
		return nil, false, fmt.Errorf("read %s: %w", path, err)
	}
	return data, true, nil
}

// warnedReasons dedups warnIfWorktreeDiverges's own log lines per (path,
// reason) for the life of this process -- Load is called several times
// per submission (ApplyProjectConfigDefaults and Submit's own
// full-suite-command lookup both call it against the same workspace), and
// without this a single uncommitted .factory.yml produced the identical
// warning twice for one `factoryd submit`/quickstart run. Keyed by path,
// reason and the worktree file's content, so a long-lived process
// (`factoryd serve`, worker) warns again when the file is edited.
var (
	warnedMu      sync.Mutex
	warnedReasons = map[string]bool{}
)

const (
	warnReasonNotCommitted = "not-committed"
	warnReasonDiverges     = "diverges"
)

func warnKey(path, reason string, content []byte) string {
	sum := sha256.Sum256(content)
	return path + "|" + reason + "|" + hex.EncodeToString(sum[:])
}

// warnOnce logs format/args once per (path, reason, content) per process.
func warnOnce(path, reason string, content []byte, format string, args ...any) {
	key := warnKey(path, reason, content)
	warnedMu.Lock()
	defer warnedMu.Unlock()
	if warnedReasons[key] {
		return
	}
	warnedReasons[key] = true
	log.Printf(format, args...)
}

// warnIfWorktreeDiverges logs when root's worktree copy of .factory.yml is
// not what Load actually used (the committed HEAD version) -- an
// uncommitted edit or an untracked file a human reviewing the repo could
// otherwise mistake for what's in effect. Best-effort: an unreadable or
// absent worktree copy is silently not a divergence worth reporting.
func warnIfWorktreeDiverges(root string, headData []byte, headFound bool) {
	path := filepath.Join(root, FileName)
	worktreeData, err := os.ReadFile(path)
	if err != nil {
		return
	}
	switch {
	case !headFound:
		warnOnce(path, warnReasonNotCommitted, worktreeData, "%s: %s exists in the worktree but is not committed (absent from HEAD) -- ignoring it", FileName, path)
	case !bytes.Equal(worktreeData, headData):
		warnOnce(path, warnReasonDiverges, worktreeData, "%s: %s in the worktree differs from the committed HEAD version -- using the committed version", FileName, path)
	}
}

// validatePathPatterns checks the entries of a pattern list key (test_patterns): none empty or rooted at "/", and a directory entry (ending
// in "/") names a directory literally, with no glob character.
func validatePathPatterns(key string, patterns []string) error {
	for _, p := range patterns {
		if p == "" {
			return fmt.Errorf("%s must not contain an empty entry", key)
		}
		if strings.HasPrefix(p, "/") {
			return fmt.Errorf("%s entry %q must not begin with \"/\": a directory entry is relative, like \"__tests__/\"", key, p)
		}
		if strings.HasSuffix(p, "/") && strings.ContainsAny(p, "*?[") {
			return fmt.Errorf("%s directory entry %q must not contain a glob character: it names a directory literally, like \"__tests__/\"", key, p)
		}
	}
	return nil
}

// validateAllowedPaths checks allowed_paths: each entry non-empty, relative
// (no leading "/", no ".." segment), without "**" (unsupported) and, unless
// it names a directory ("src/"), a valid path.Match pattern.
func validateAllowedPaths(patterns []string) error {
	for _, p := range patterns {
		switch {
		case p == "":
			return errors.New("allowed_paths must not contain an empty entry")
		case strings.HasPrefix(p, "/"):
			return fmt.Errorf("allowed_paths entry %q must not begin with \"/\": entries are relative to the repository root", p)
		case slices.Contains(strings.Split(p, "/"), ".."):
			return fmt.Errorf("allowed_paths entry %q must not contain \"..\"", p)
		case strings.Contains(p, "**"):
			return fmt.Errorf("allowed_paths entry %q: \"**\" is not supported; end a directory entry with \"/\" to allow everything under it", p)
		case strings.HasSuffix(p, "/") && strings.ContainsAny(p, "*?["):
			return fmt.Errorf("allowed_paths directory entry %q must not contain a glob character: it names a directory literally, like \"src/\"", p)
		}
		if _, err := path.Match(p, ""); err != nil {
			return fmt.Errorf("allowed_paths entry %q is not a valid pattern: %w", p, err)
		}
	}
	return nil
}

// validatePROrder checks pr_order: each group a non-empty list whose entries
// are valid allowed_paths patterns.
func validatePROrder(groups [][]string) error {
	for i, group := range groups {
		if len(group) == 0 {
			return fmt.Errorf("pr_order group %d must list at least one pattern", i+1)
		}
		if err := validateAllowedPaths(group); err != nil {
			return fmt.Errorf("pr_order group %d: %s", i+1, strings.TrimPrefix(err.Error(), "allowed_paths "))
		}
	}
	return nil
}
