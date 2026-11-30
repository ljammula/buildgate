package main

import (
	"fmt"
	"os"
	"os/exec"
	"path/filepath"
	"strings"

	"buildgate/internal/languageprofile"
	"buildgate/internal/projectconfig"
)

// sandboxRegistryOfEcosystem maps a language profile's registry proxy
// ecosystem to the registry name a sandbox block lists.
var sandboxRegistryOfEcosystem = map[string]string{"npm": "npm", "PyPI": "pypi", "Go modules": "go", "Maven Central": "maven", "RubyGems": "rubygems"}

// sandboxBlockDraft is the `sandbox:` block a repository's one detected
// language profile suggests, as .factory.yml text (a `setup:` line instead
// when the repository declares workspaces), or "" when the profile has
// no install candidate or its lockfile is absent. The operator reads it in the onboarding
// pull request's diff and approves that (doctor -approve-onboarding);
// nothing here writes or approves anything.
func sandboxBlockDraft(repoRoot string) string {
	matches, err := languageprofile.Detect(repoRoot)
	if err != nil || len(matches) != 1 {
		return ""
	}
	profile := matches[0].Profile
	if profile.InstallCommand == "" {
		return ""
	}
	if info, err := os.Lstat(filepath.Join(repoRoot, profile.InstallRequires)); err != nil || !info.Mode().IsRegular() {
		return ""
	}
	for _, p := range profile.CachePaths {
		// A cache path the repository tracks would have the install write
		// over committed files.
		if out, err := exec.Command("git", "-C", repoRoot, "ls-files", "--", p).Output(); err != nil || len(strings.TrimSpace(string(out))) > 0 {
			return ""
		}
	}
	if profile.UsesWorkspaces(repoRoot) {
		// Workspace links leave the cache path, which the install capture
		// refuses, so the install is a setup command run in each step. It
		// writes the cache paths into the checkout, so each must be ignored:
		// a path git would show as changed ends the run outside its
		// allowed files.
		for _, p := range profile.CachePaths {
			if err := exec.Command("git", "-C", repoRoot, "check-ignore", "-q", "--", p+"/").Run(); err != nil {
				return ""
			}
		}
		return fmt.Sprintf("# setup: the workspaces' links leave node_modules, which a sandbox install cannot cache, so each step installs itself.\nsetup: [%s]\n", quotedYAMLList([]string{profile.InstallCommand}))
	}
	var registries []string
	for _, eco := range profile.RegistryProxyEcosystems {
		if name, ok := sandboxRegistryOfEcosystem[eco]; ok {
			registries = append(registries, name)
		}
	}
	var b strings.Builder
	b.WriteString("# sandbox: the dependency install each step runs first. It takes effect only after the operator approves this exact block (factoryd sandbox approve).\n")
	b.WriteString("sandbox:\n")
	fmt.Fprintf(&b, "  version: %d\n", projectconfig.SandboxVersion)
	fmt.Fprintf(&b, "  install: [%s]\n", quotedYAMLList([]string{profile.InstallCommand}))
	fmt.Fprintf(&b, "  cache_paths: [%s]\n", quotedYAMLList(profile.CachePaths))
	fmt.Fprintf(&b, "  registries: [%s]\n", strings.Join(registries, ", "))
	return b.String()
}

// factoryYMLWithSandbox is factoryYMLContent, with repoRoot's profile's lint
// command as the gates example, plus the drafted sandbox block for repoRoot,
// when its profile has one.
func factoryYMLWithSandbox(repoRoot, verifyCommand string) string {
	return factoryYMLContent(verifyCommand, detectedLintCommand(repoRoot)) + sandboxBlockDraft(repoRoot)
}
