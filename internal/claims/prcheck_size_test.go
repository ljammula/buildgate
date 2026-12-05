package claims

import (
	"bytes"
	"os"
	"os/exec"
	"path/filepath"
	"strings"
	"testing"
)

// prcheckSizeCap is the most non-test lines the pull request check may hold
// across checkDirs: the 2,118 it held when its pilot ran, plus 20%. The check
// is counted apart from the runtime, which is meant to shrink release over
// release; this cap keeps the check from growing into a second runtime. A
// change that needs more lines raises the cap in the same pull request and
// says why.
const prcheckSizeCap = 2542

var checkDirs = []string{"check/", "cmd/prcheck/", "internal/prcheck/"}

// TestPullRequestCheckStaysUnderItsSizeCap counts the lines of every tracked
// file under checkDirs that is not a Go test file and not under a testdata
// directory.
func TestPullRequestCheckStaysUnderItsSizeCap(t *testing.T) {
	repoRoot := findRepoRoot(t)
	args := append([]string{"-C", repoRoot, "ls-files", "-z", "--"}, checkDirs...)
	out, err := exec.Command("git", args...).Output()
	if err != nil {
		t.Fatalf("git ls-files: %v", err)
	}
	total := 0
	for _, rel := range bytes.Split(bytes.TrimRight(out, "\x00"), []byte{0}) {
		path := string(rel)
		if path == "" || strings.HasSuffix(path, "_test.go") || strings.Contains("/"+path, "/testdata/") {
			continue
		}
		data, err := os.ReadFile(filepath.Join(repoRoot, path))
		if err != nil {
			continue // deleted in the working tree, not yet staged
		}
		total += bytes.Count(data, []byte{'\n'})
	}
	if total == 0 {
		t.Fatal("counted no lines under the check's directories; the paths moved")
	}
	if total > prcheckSizeCap {
		t.Errorf("the pull request check holds %d non-test lines, over its cap of %d", total, prcheckSizeCap)
	}
}
