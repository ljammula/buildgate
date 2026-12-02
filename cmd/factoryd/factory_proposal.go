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

	"buildgate/internal/projectconfig"
)

const (
	// agentsDraftProposalName is the file, in the drafting job's scratch
	// directory, the model writes its factoryProposal to.
	agentsDraftProposalName = "factory-proposal.json"
	// factoryProposalMaxBytes bounds the proposal file: one command and at
	// most projectconfig.MaxSetupCommands more, each at most 2000 bytes.
	factoryProposalMaxBytes = 32 << 10
)

// factoryProposal is the verify command and setup commands the AGENTS.md
// drafting model proposes for a new .factory.yml, when the repository gives
// no verify command buildgate can detect. It is model-written: onboarding
// puts it in the candidate the operator approves by hash, and it is first
// run by the baseline check, in the sandbox.
type factoryProposal struct {
	VerifyCommand string   `json:"verify_command"`
	Setup         []string `json:"setup,omitempty"`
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
		return nil, fmt.Errorf("it is not a JSON object of verify_command and setup: %w", err)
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
	for _, c := range append([]string{p.VerifyCommand}, p.Setup...) {
		if strings.ContainsFunc(c, func(r rune) bool { return r != '\t' && unicode.IsControl(r) }) {
			return nil, fmt.Errorf("the command %q holds a control character", c)
		}
	}
	cfg, err := projectconfig.Parse([]byte(p.yaml()))
	if err != nil {
		return nil, fmt.Errorf("its .factory.yml lines do not parse: %w", err)
	}
	if cfg.VerifyCommand != p.VerifyCommand || !slices.Equal(cfg.Setup, p.Setup) {
		return nil, errors.New("its .factory.yml lines do not read back as the same commands")
	}
	return &p, nil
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
	b.WriteString("# verify_command and setup: proposed by the model that drafted AGENTS.md. The baseline check runs them in the sandbox before the pull request opens.\n")
	fmt.Fprintf(&b, "verify_command: %q\n", p.VerifyCommand)
	if len(setup) > 0 {
		b.WriteString("setup:\n")
		for _, c := range setup {
			fmt.Fprintf(&b, "  - %q\n", c)
		}
	}
	return b.String()
}
