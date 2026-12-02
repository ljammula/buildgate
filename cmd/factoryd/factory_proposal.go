package main

import (
	"bytes"
	"encoding/json"
	"errors"
	"fmt"
	"io"
	"slices"
	"strings"
	"unicode"
	"unicode/utf8"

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
	// revised is set for the setup agent's proposal: the file's comment
	// says it was revised after a failed baseline check.
	revised bool
}

// parseFactoryProposal reads data as one JSON object with only the keys
// verify_command (required) and setup, each command held to the rules of a
// .factory.yml setup entry, with no control character but a tab, and
// written back as .factory.yml lines that read as the same values.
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
		if strings.ContainsFunc(c, func(r rune) bool { return r != '\t' && unicode.IsControl(r) }) {
			return nil, fmt.Errorf("the command %q holds a control character", c)
		}
	}
	cfg, err := projectconfig.Parse([]byte(p.yaml()))
	if err != nil {
		return nil, fmt.Errorf("its .factory.yml lines do not parse: %w", err)
	}
	if cfg.VerifyCommand != p.VerifyCommand || !slices.Equal(cfg.Setup, p.Setup) || !slices.Equal(factoryYMLExcluded([]byte(p.yaml())), p.Excluded) {
		return nil, errors.New("its .factory.yml lines do not read back as the same commands")
	}
	return &p, nil
}

// validateExcluded holds the excluded names to their structural limits: at
// most run.BaselineVerifyMaxNamed, each non-empty, at most
// factoryProposalMaxExcludedBytes, valid UTF-8 with no control character
// (a newline included), no backtick, and not repeated.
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
		case !utf8.ValidString(name) || strings.ContainsFunc(name, unicode.IsControl) || strings.Contains(name, "`"):
			return fmt.Errorf("the excluded name %q holds a control character or a backtick", name)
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

// yaml is p as .factory.yml lines, after a comment that says where they came
// from.
func (p *factoryProposal) yaml() string {
	return p.yamlWithSetup(nil)
}

// yamlWithSetup is yaml with the commands of extraSetup run first in the one
// setup list; a proposal setup command equal to one of them is not repeated.
func (p *factoryProposal) yamlWithSetup(extraSetup []string) string {
	setup := slices.Clone(extraSetup)
	for _, c := range p.Setup {
		if !slices.Contains(extraSetup, c) {
			setup = append(setup, c)
		}
	}
	var b strings.Builder
	if p.revised {
		b.WriteString("# verify_command and setup: revised by the setup agent after the baseline check failed. The baseline check ran them in the sandbox before the pull request opened.\n")
	} else {
		b.WriteString("# verify_command and setup: proposed by the model that drafted AGENTS.md. The baseline check runs them in the sandbox before the pull request opens.\n")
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
