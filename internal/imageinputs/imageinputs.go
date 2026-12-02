// Package imageinputs computes a stable hash of the real source inputs
// that determine a locally built Docker image's content, so a caller can
// tell whether an already-built image is stale relative to the current
// checkout. The Makefile, `factoryd doctor`/`quickstart`, and the release
// workflow share this Go definition so their reuse and publication checks
// agree. It hashes file contents directly (no git dependency, so it works
// against an uncommitted local checkout too) and sorts with Go's own
// sort.Strings, which is a plain byte-wise comparison independent of the
// process locale.
package imageinputs

import (
	"crypto/sha256"
	"encoding/hex"
	"fmt"
	"io/fs"
	"os"
	"path/filepath"
	"sort"
	"strings"
)

// imagePaths lists, relative to a repo root, the source paths that
// determine each image's build inputs -- ported unchanged from
// canonical-image-inputs-hash.sh's own per-image path lists. A directory
// is walked recursively; every *_test.go file is excluded (none of it
// reaches the built image, so a test-only change shouldn't demand a
// rebuild).
var imagePaths = map[string][]string{
	"worker":         {"internal/sandbox/Dockerfile", "go.mod", "go.sum", "cmd/bg-forward"},
	"meter":          {"go.mod", "go.sum", "cmd/factoryd-meter", "internal/meter"},
	"registry-proxy": {"go.mod", "go.sum", "cmd/registry-proxy", "internal/registryproxy"},
}

// Images lists every image name Hash accepts, sorted, for a caller (e.g.
// the CLI's own usage text) that wants to enumerate them.
func Images() []string {
	names := make([]string, 0, len(imagePaths))
	for name := range imagePaths {
		names = append(names, name)
	}
	sort.Strings(names)
	return names
}

// Hash computes a stable, order-independent hash of image's real build
// inputs under repoRoot. Two checkouts with byte-identical inputs (in any
// file order) produce the same hash; changing, adding, or removing a
// single byte anywhere in those inputs changes it.
func Hash(repoRoot, image string) (string, error) {
	paths, ok := imagePaths[image]
	if !ok {
		return "", fmt.Errorf("imageinputs: unknown image %q (want one of %s)", image, strings.Join(Images(), ", "))
	}
	var lines []string
	for _, p := range paths {
		fileLines, err := hashPath(repoRoot, p)
		if err != nil {
			return "", err
		}
		lines = append(lines, fileLines...)
	}
	// Sorted before hashing so the combined result never depends on
	// filepath.WalkDir's own enumeration order or imagePaths' own
	// iteration order -- sort.Strings is a plain byte-wise comparison,
	// the same guarantee canonical-image-inputs-hash.sh's own `sort`
	// needed LC_ALL=C pinned to get.
	sort.Strings(lines)
	h := sha256.New()
	for _, l := range lines {
		h.Write([]byte(l))
		h.Write([]byte("\n"))
	}
	return hex.EncodeToString(h.Sum(nil)), nil
}

// hashPath returns one "relpath sha256hex" line per regular file under
// root/relPath, or a single such line when relPath names a file
// directly. relPath in the returned lines is always root-relative with
// forward slashes, regardless of OS, so the hash is stable across
// platforms.
func hashPath(root, relPath string) ([]string, error) {
	abs := filepath.Join(root, relPath)
	info, err := os.Stat(abs)
	if err != nil {
		return nil, fmt.Errorf("imageinputs: stat %s: %w", relPath, err)
	}
	if !info.IsDir() {
		line, err := hashFile(root, abs)
		if err != nil {
			return nil, err
		}
		return []string{line}, nil
	}
	var lines []string
	err = filepath.WalkDir(abs, func(path string, d fs.DirEntry, err error) error {
		if err != nil {
			return err
		}
		if d.IsDir() {
			return nil
		}
		if strings.HasSuffix(d.Name(), "_test.go") {
			return nil
		}
		line, err := hashFile(root, path)
		if err != nil {
			return err
		}
		lines = append(lines, line)
		return nil
	})
	if err != nil {
		return nil, err
	}
	return lines, nil
}

func hashFile(root, path string) (string, error) {
	data, err := os.ReadFile(path)
	if err != nil {
		return "", fmt.Errorf("imageinputs: read %s: %w", path, err)
	}
	sum := sha256.Sum256(data)
	rel, err := filepath.Rel(root, path)
	if err != nil {
		return "", fmt.Errorf("imageinputs: rel %s: %w", path, err)
	}
	return filepath.ToSlash(rel) + " " + hex.EncodeToString(sum[:]), nil
}
