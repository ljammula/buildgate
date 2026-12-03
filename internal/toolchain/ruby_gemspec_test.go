package toolchain

import (
	"os"
	"path/filepath"
	"testing"
)

// A gemspec declares Ruby only when nothing else is at the root: a package.json
// beside it is a JavaScript repository that ships a gem.
func TestGemspecDeclaresRubyOnlyAsTheSoleEcosystem(t *testing.T) {
	reqs, err := Detect(repo(t, map[string]string{"x.gemspec": "", "package.json": "{}"}))
	if err != nil {
		t.Fatal(err)
	}
	for _, r := range reqs {
		if r.Tool == Ruby || r.Tool == Bundler {
			t.Errorf("requirement %+v declared beside a package.json", r)
		}
	}
}

// A symlinked marker of another profile does not fail the lookup of a repo
// that has no Gemfile: Python is still detected.
func TestRubyLookupIgnoresAnotherProfilesSymlinkedMarker(t *testing.T) {
	dir := repo(t, map[string]string{".python-version": "3.12\n", "real.txt": ""})
	if err := os.Symlink(filepath.Join(dir, "real.txt"), filepath.Join(dir, "requirements.txt")); err != nil {
		t.Fatal(err)
	}
	reqs, err := Detect(dir)
	if err != nil {
		t.Fatalf("Detect: %v", err)
	}
	if len(reqs) != 1 || reqs[0].Tool != Python {
		t.Errorf("requirements = %+v, want Python alone", reqs)
	}
}
