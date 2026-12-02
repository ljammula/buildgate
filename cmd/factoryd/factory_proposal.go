package main

import (
	"bytes"
	"encoding/json"
	"errors"
	"fmt"
	"io"
	"reflect"
	"slices"
	"strconv"
	"strings"
	"unicode"
	"unicode/utf8"

	"gopkg.in/yaml.v3"

	"buildgate/internal/projectconfig"
	"buildgate/internal/run"
)

const (
	// agentsDraftProposalName is the file, in the drafting job's scratch
	// directory, the model writes its factoryProposal to.
	agentsDraftProposalName = "factory-proposal.json"
	// factoryProposalMaxBytes bounds the proposal file: one command and at
	// most projectconfig.MaxSetupCommands more, each at most 2000 bytes.
	factoryProposalMaxBytes = 32 << 10
	// factoryProposalMaxExcludedBytes bounds one excluded test or module
	// name.
	factoryProposalMaxExcludedBytes = 200
	// factoryYMLExcludedPrefix starts each comment line, above
	// verify_command, that names one test or module the verify command
	// deselects because it fails on the base commit in the sandbox.
	factoryYMLExcludedPrefix = "# Excluded, failing on the base commit in the sandbox: "
	// factoryYMLHeaderPrefix starts the comment line above a proposal's
	// lines that says where they came from.
	factoryYMLHeaderPrefix = "# verify_command and setup: "
	// factoryYMLRevisedPrefix starts that line for the setup agent's
	// revision, which ends with the revision's number and a full stop.
	factoryYMLRevisedPrefix = factoryYMLHeaderPrefix + "revised by the setup agent after the baseline check failed, which the revision passed; revision "
)

// factoryProposal is the verify command and setup commands the AGENTS.md
// drafting model proposes for a new .factory.yml, when the repository gives
// no verify command buildgate can detect. It is model-written: onboarding
// puts it in the candidate the operator approves by hash, and it is first
// run by the baseline check, in the sandbox. Onboarding's setup agent, the
// same job given a failed baseline check, writes one too: Excluded then names
// the tests or modules its verify_command deselects, as the runner prints
// them, each listed above verify_command in the file the operator approves.
type factoryProposal struct {
	VerifyCommand string   `json:"verify_command"`
	Setup         []string `json:"setup,omitempty"`
	Excluded      []string `json:"excluded,omitempty"`
	// revision is set for the setup agent's proposal: which revision of
	// this onboarding it is, which the file's comment says
	// (factoryYMLRevision reads it back).
	revision int
}

// parseFactoryProposal reads data as one JSON object with only the keys
// verify_command (required), setup and excluded, each command held to the
// rules of a .factory.yml setup entry, with no control, format, line- or
// paragraph-separator character but a tab, and written back as .factory.yml
// lines that read as the same values and set no other key.
func parseFactoryProposal(data []byte) (*factoryProposal, error) {
	if len(data) > factoryProposalMaxBytes {
		return nil, fmt.Errorf("it is %d bytes, at most %d are allowed", len(data), factoryProposalMaxBytes)
	}
	dec := json.NewDecoder(bytes.NewReader(data))
	dec.DisallowUnknownFields()
	var p factoryProposal
	if err := dec.Decode(&p); err != nil {
		return nil, fmt.Errorf("it is not a JSON object of verify_command, setup and excluded: %w", err)
	}
	if _, err := dec.Token(); !errors.Is(err, io.EOF) {
		return nil, errors.New("it holds more than one JSON value")
	}
	if err := projectconfig.ValidateCommand("verify_command", p.VerifyCommand); err != nil {
		return nil, err
	}
	if err := projectconfig.ValidateCommandList("setup", p.Setup); err != nil {
		return nil, err
	}
	if err := validateExcluded(p.Excluded); err != nil {
		return nil, err
	}
	for _, c := range append([]string{p.VerifyCommand}, p.Setup...) {
		if !utf8.ValidString(c) || strings.ContainsFunc(c, unsafeYAMLRune(true)) {
			return nil, fmt.Errorf("the command %q holds a control, format or line-separator character", c)
		}
	}
	text := []byte(p.yaml())
	cfg, err := projectconfig.Parse(text)
	if err != nil {
		return nil, fmt.Errorf("its .factory.yml lines do not parse: %w", err)
	}
	if cfg.VerifyCommand != p.VerifyCommand || !slices.Equal(cfg.Setup, p.Setup) || !slices.Equal(factoryYMLExcluded(text), p.Excluded) {
		return nil, errors.New("its .factory.yml lines do not read back as the same commands")
	}
	if err := otherKeysEqual(text, nil); err != nil {
		return nil, fmt.Errorf("its .factory.yml lines %w", err)
	}
	return &p, nil
}

// unsafeYAMLRune reports a rune no proposal string may hold: a control
// character (but a tab, when allowTab), a format character, or a line or
// paragraph separator, which YAML reads as a line break and could start a key.
func unsafeYAMLRune(allowTab bool) func(rune) bool {
	return func(r rune) bool {
		if r == '\t' {
			return !allowTab
		}
		return unicode.In(r, unicode.Cc, unicode.Cf, unicode.Zl, unicode.Zp)
	}
}

// otherKeysEqual refuses a .factory.yml whose top-level keys other than
// verify_command and setup are not those of want, value for value (want nil:
// no other key). It reads the parsed mapping, never comment text.
func otherKeysEqual(got, want []byte) error {
	read := func(content []byte) (map[string]any, error) {
		m := map[string]any{}
		if err := yaml.Unmarshal(content, &m); err != nil {
			return nil, err
		}
		delete(m, "verify_command")
		delete(m, "setup")
		return m, nil
	}
	g, err := read(got)
	if err != nil {
		return fmt.Errorf("do not parse: %w", err)
	}
	w, err := read(want)
	if err != nil {
		return fmt.Errorf("cannot be compared: %w", err)
	}
	if !reflect.DeepEqual(g, w) {
		return errors.New("change keys other than verify_command and setup")
	}
	return nil
}

// validateExcluded holds the excluded names to their structural limits: at
// most run.BaselineVerifyMaxNamed, each non-empty, at most
// factoryProposalMaxExcludedBytes, valid UTF-8 with no control, format,
// line- or paragraph-separator character (a newline and a tab included), no
// backtick, and not repeated.
func validateExcluded(names []string) error {
	if len(names) > run.BaselineVerifyMaxNamed {
		return fmt.Errorf("excluded names %d tests, at most %d are allowed", len(names), run.BaselineVerifyMaxNamed)
	}
	seen := map[string]bool{}
	for _, name := range names {
		switch {
		case strings.TrimSpace(name) == "":
			return errors.New("excluded holds an empty name")
		case len(name) > factoryProposalMaxExcludedBytes:
			return fmt.Errorf("the excluded name %.40q... is %d bytes, at most %d are allowed", name, len(name), factoryProposalMaxExcludedBytes)
		case !utf8.ValidString(name) || strings.ContainsFunc(name, unsafeYAMLRune(false)) || strings.Contains(name, "`"):
			return fmt.Errorf("the excluded name %q holds a control, format or line-separator character, or a backtick", name)
		case name != strings.TrimSpace(name):
			return fmt.Errorf("the excluded name %q starts or ends with a space", name)
		case seen[name]:
			return fmt.Errorf("the excluded name %q is listed twice", name)
		}
		seen[name] = true
	}
	return nil
}

// factoryYMLExcluded is the names a .factory.yml lists as excluded: each
// column-0 comment line that starts with factoryYMLExcludedPrefix, in order.
// It reads that fixed prefix, never other comment text.
func factoryYMLExcluded(content []byte) []string {
	var names []string
	for _, line := range strings.Split(string(content), "\n") {
		if name, ok := strings.CutPrefix(line, factoryYMLExcludedPrefix); ok {
			names = append(names, name)
		}
	}
	return names
}

// factoryYMLRevision is the revision number a .factory.yml's revised header
// line names (factoryYMLRevisedPrefix), 0 when it has none: a fixed prefix
// and a number, never other comment text.
func factoryYMLRevision(content []byte) int {
	for _, line := range strings.Split(string(content), "\n") {
		if rest, ok := strings.CutPrefix(line, factoryYMLRevisedPrefix); ok {
			if n, err := strconv.Atoi(strings.TrimSuffix(rest, ".")); err == nil && n > 0 && n <= onboardingRepairMaxTries {
				return n
			}
		}
	}
	return 0
}

// rewriteFactoryYML is approved, a .factory.yml candidate, with only p's
// lines changed: the header and exclusion comment lines and the top-level
// verify_command and setup entries (with any lines that continue them) are
// replaced by p's lines (yamlWithSetup with extraSetup), where verify_command
// stood, or first; every other line is kept byte for byte. The result must
// read back as p's commands and names, and every other key must equal
// approved's (otherKeysEqual).
func rewriteFactoryYML(approved []byte, p *factoryProposal, extraSetup []string) ([]byte, error) {
	lines := strings.SplitAfter(string(approved), "\n")
	block := p.yamlWithSetup(extraSetup)
	var out []string
	placed := false
	for i := 0; i < len(lines); i++ {
		bare := strings.TrimRight(lines[i], "\r\n")
		switch {
		case strings.HasPrefix(bare, factoryYMLHeaderPrefix), strings.HasPrefix(bare, factoryYMLExcludedPrefix):
		case isTopLevelKey(bare, "verify_command"), isTopLevelKey(bare, "setup"):
			for i+1 < len(lines) && continuesEntry(lines[i+1]) {
				i++
			}
			if isTopLevelKey(bare, "verify_command") && !placed {
				out, placed = append(out, block), true
			}
		default:
			if bare != "" && !strings.HasSuffix(lines[i], "\n") {
				lines[i] += "\n"
			}
			out = append(out, lines[i])
		}
	}
	if !placed {
		out = append([]string{block}, out...)
	}
	content := []byte(strings.Join(out, ""))
	cfg, err := projectconfig.Parse(content)
	if err != nil {
		return nil, fmt.Errorf("the revised .factory.yml does not parse: %w", err)
	}
	if cfg.VerifyCommand != p.VerifyCommand || !slices.Equal(cfg.Setup, p.mergedSetup(extraSetup)) || !slices.Equal(factoryYMLExcluded(content), p.Excluded) {
		return nil, errors.New("the revised .factory.yml does not read back as the revision's commands")
	}
	if err := otherKeysEqual(content, approved); err != nil {
		return nil, fmt.Errorf("the revised .factory.yml would %w", err)
	}
	return content, nil
}

// isTopLevelKey reports whether line is key's entry at column 0.
func isTopLevelKey(line, key string) bool {
	rest, ok := strings.CutPrefix(line, key)
	return ok && strings.HasPrefix(strings.TrimLeft(rest, " "), ":")
}

// continuesEntry reports whether line continues a top-level entry: it is
// indented, or a sequence item at column 0.
func continuesEntry(line string) bool {
	return strings.HasPrefix(line, " ") || strings.HasPrefix(line, "\t") || strings.HasPrefix(line, "-")
}

// yaml is p as .factory.yml lines, after a comment that says where they came
// from.
func (p *factoryProposal) yaml() string {
	return p.yamlWithSetup(nil)
}

// mergedSetup is the one setup list of extraSetup's commands first, then
// p's that are not among them.
func (p *factoryProposal) mergedSetup(extraSetup []string) []string {
	setup := slices.Clone(extraSetup)
	for _, c := range p.Setup {
		if !slices.Contains(extraSetup, c) {
			setup = append(setup, c)
		}
	}
	return setup
}

// yamlWithSetup is yaml with the commands of extraSetup run first in the one
// setup list; a proposal setup command equal to one of them is not repeated.
func (p *factoryProposal) yamlWithSetup(extraSetup []string) string {
	setup := p.mergedSetup(extraSetup)
	var b strings.Builder
	if p.revision > 0 {
		fmt.Fprintf(&b, "%s%d.\n", factoryYMLRevisedPrefix, p.revision)
	} else {
		b.WriteString(factoryYMLHeaderPrefix + "proposed by the model that drafted AGENTS.md. The baseline check runs them in the sandbox before the pull request opens.\n")
	}
	for _, name := range p.Excluded {
		b.WriteString(factoryYMLExcludedPrefix + name + "\n")
	}
	fmt.Fprintf(&b, "verify_command: %q\n", p.VerifyCommand)
	if len(setup) > 0 {
		b.WriteString("setup:\n")
		for _, c := range setup {
			fmt.Fprintf(&b, "  - %q\n", c)
		}
	}
	return b.String()
}
