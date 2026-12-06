package main

import (
	"fmt"
	"os"
	"path/filepath"
	"strings"

	"buildgate/internal/languageprofile"
)

// factoryYMLContent builds the .factory.yml quickstart and `doctor -fix`
// write: a detected verify_command (omitted when the caller's own detection
// found none) and a commented-out example of the `gates:` list running
// lintCommand (the detected language profile's lint command), or a
// placeholder when there is none -- so an operator only has to uncomment and
// adjust rather than look up the key names. Commented out, not written live: unlike verify_command, a gate is
// never safe to guess as *the* command for an arbitrary repository. Pure
// content generation, no I/O.
func factoryYMLContent(verifyCommand, lintCommand string) string {
	var body strings.Builder
	if verifyCommand != "" {
		fmt.Fprintf(&body, "verify_command: %q\n", verifyCommand)
	}
	if lintCommand == "" {
		lintCommand = lintCommandPlaceholder
	}
	body.WriteString("# gates:\n")
	body.WriteString("#   - id: lint\n")
	fmt.Fprintf(&body, "#     command: %q\n", lintCommand)
	return body.String()
}

// lintCommandPlaceholder is the gates example's command when the repository's
// language profile names no lint command.
const lintCommandPlaceholder = "<your lint command>"

// detectedLintCommand is the lint command of repoRoot's one detected language
// profile, "" when it matches none, several, or one without a lint command.
func detectedLintCommand(repoRoot string) string {
	matches, err := languageprofile.Detect(repoRoot)
	if err != nil || len(matches) != 1 {
		return ""
	}
	return matches[0].Profile.LintCommand
}

// detectVerifyCommand is the verify command quickstart and `doctor -fix`
// suggest for repoRoot, and its source: languageprofile.DetectVerifyCommand.
func detectVerifyCommand(repoRoot string) (command, source string) {
	return languageprofile.DetectVerifyCommand(repoRoot)
}

// rejectSymlinkedAncestor refuses a root that is itself a symlink, and any
// symlinked directory between root and path.
func rejectSymlinkedAncestor(root, path string) error {
	if info, err := os.Lstat(root); err == nil && info.Mode()&os.ModeSymlink != 0 {
		return fmt.Errorf("refusing to write: %q is itself a symlink", root)
	} else if err != nil && !os.IsNotExist(err) {
		return fmt.Errorf("lstat %s: %w", root, err)
	}
	rel, err := filepath.Rel(root, filepath.Dir(path))
	if err != nil {
		return fmt.Errorf("resolve %s relative to %s: %w", path, root, err)
	}
	current := root
	for _, part := range strings.Split(rel, string(filepath.Separator)) {
		if part == "" || part == "." {
			continue
		}
		current = filepath.Join(current, part)
		info, err := os.Lstat(current)
		if err != nil {
			if os.IsNotExist(err) {
				return nil
			}
			return fmt.Errorf("lstat %s: %w", current, err)
		}
		if info.Mode()&os.ModeSymlink != 0 {
			return fmt.Errorf("refusing to write through symlinked directory %q", current)
		}
	}
	return nil
}
