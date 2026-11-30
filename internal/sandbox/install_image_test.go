package sandbox

import (
	"archive/tar"
	"bytes"
	"context"
	"errors"
	"fmt"
	"io"
	"net/http"
	"net/http/httptest"
	"os"
	"os/exec"
	"path/filepath"
	"regexp"
	"slices"
	"strings"
	"syscall"
	"testing"
	"time"

	"buildgate/internal/run"
)

const (
	testDigestA = "sha256:aaaaaaaaaaaaaaaaaaaaaaaaaaaaaaaaaaaaaaaaaaaaaaaaaaaaaaaaaaaaaaaa"
	testDigestB = "sha256:bbbbbbbbbbbbbbbbbbbbbbbbbbbbbbbbbbbbbbbbbbbbbbbbbbbbbbbbbbbbbbbb"
)

func baseInstallKeyInputs() InstallKeyInputs {
	return InstallKeyInputs{
		Scope:           run.InstallScopeShared,
		RepoKey:         "app-0123456789ab",
		SandboxSHA256:   strings.Repeat("1", 64),
		ConfiguredImage: "localhost:5050/buildgate-worker@" + testDigestA,
		EffectiveImage:  "localhost:5050/buildgate-toolchain@" + testDigestA,
		WorkerIdentity:  "65532:65532",
		Routes: []RegistryProxyRoute{
			{Prefix: "/npm/", Upstream: "https://registry.npmjs.org", AllowedHosts: []string{"a.example", "b.example"}},
			{Prefix: "/pypi/", Upstream: "https://pypi.org"},
		},
		ProxyImage: "localhost:5050/registry-proxy@" + testDigestA,
		Inputs:     []run.InstallInput{{Path: "package-lock.json", Blob: "1111"}, {Path: "package.json", Blob: "2222"}},
	}
}

// Changing any one input changes the key; listing routes, allowed hosts or
// inputs in another order does not.
func TestInstallImageKeyFollowsEveryInput(t *testing.T) {
	base, err := InstallImageKey(baseInstallKeyInputs())
	if err != nil {
		t.Fatal(err)
	}
	changes := map[string]func(*InstallKeyInputs){
		"scope":            func(in *InstallKeyInputs) { in.Scope = run.InstallScopeRunPrefix + "r1" },
		"repo":             func(in *InstallKeyInputs) { in.RepoKey = "other-0123456789ab" },
		"sandbox block":    func(in *InstallKeyInputs) { in.SandboxSHA256 = strings.Repeat("2", 64) },
		"configured image": func(in *InstallKeyInputs) { in.ConfiguredImage = "localhost:5050/buildgate-worker@" + testDigestB },
		"effective image":  func(in *InstallKeyInputs) { in.EffectiveImage = "localhost:5050/buildgate-toolchain@" + testDigestB },
		"worker identity":  func(in *InstallKeyInputs) { in.WorkerIdentity = "501:20" },
		"route upstream":   func(in *InstallKeyInputs) { in.Routes[0].Upstream = "https://mirror.example" },
		"route hosts":      func(in *InstallKeyInputs) { in.Routes[0].AllowedHosts = []string{"a.example"} },
		"route dropped":    func(in *InstallKeyInputs) { in.Routes = in.Routes[:1] },
		"proxy image":      func(in *InstallKeyInputs) { in.ProxyImage = "localhost:5050/registry-proxy@" + testDigestB },
		"input blob":       func(in *InstallKeyInputs) { in.Inputs[0].Blob = "3333" },
		"input path":       func(in *InstallKeyInputs) { in.Inputs[1].Path = "sub/package.json" },
		"input added": func(in *InstallKeyInputs) {
			in.Inputs = append(in.Inputs, run.InstallInput{Path: "yarn.lock", Blob: "4"})
		},
	}
	seen := map[string]string{base: "base"}
	for name, change := range changes {
		in := baseInstallKeyInputs()
		change(&in)
		key, err := InstallImageKey(in)
		if err != nil {
			t.Fatalf("%s: %v", name, err)
		}
		if other, dup := seen[key]; dup {
			t.Errorf("changing the %s gives the key of %s", name, other)
		}
		seen[key] = name
	}
	reordered := baseInstallKeyInputs()
	slices.Reverse(reordered.Routes)
	slices.Reverse(reordered.Routes[1].AllowedHosts)
	slices.Reverse(reordered.Inputs)
	if key, _ := InstallImageKey(reordered); key != base {
		t.Error("reordering routes, hosts or inputs changed the key")
	}
	for name, change := range map[string]func(*InstallKeyInputs){
		"tagged image":           func(in *InstallKeyInputs) { in.ConfiguredImage = "localhost:5050/buildgate-worker:latest" },
		"tagged effective image": func(in *InstallKeyInputs) { in.EffectiveImage = "buildgate-toolchain:abc" },
		"tagged proxy image":     func(in *InstallKeyInputs) { in.ProxyImage = "registry-proxy:1" },
		"bad scope":              func(in *InstallKeyInputs) { in.Scope = "run:" },
	} {
		in := baseInstallKeyInputs()
		change(&in)
		if _, err := InstallImageKey(in); err == nil {
			t.Errorf("%s: key computed, want a refusal", name)
		}
	}
}

func tarEntries(t *testing.T, data []byte) map[string]*tar.Header {
	t.Helper()
	got := map[string]*tar.Header{}
	tr := tar.NewReader(bytes.NewReader(data))
	for {
		h, err := tr.Next()
		if err == io.EOF {
			return got
		}
		if err != nil {
			t.Fatal(err)
		}
		got[h.Name] = h
	}
}

// newInstallTree is a cache path node_modules as an install leaves it, with a
// file outside it.
func newInstallTree(t *testing.T) string {
	t.Helper()
	dir := t.TempDir()
	for _, p := range []string{"node_modules/pkg/bin", "node_modules/.bin"} {
		if err := os.MkdirAll(filepath.Join(dir, p), 0o755); err != nil {
			t.Fatal(err)
		}
	}
	if err := os.WriteFile(filepath.Join(dir, "node_modules/pkg/bin/run"), []byte("#!/bin/sh\n"), 0o755|os.ModeSetuid); err != nil {
		t.Fatal(err)
	}
	if err := os.Chmod(filepath.Join(dir, "node_modules/pkg/bin/run"), 0o755|os.ModeSetuid|os.ModeSticky); err != nil {
		t.Fatal(err)
	}
	if err := os.Symlink("../pkg/bin/run", filepath.Join(dir, "node_modules/.bin/run")); err != nil {
		t.Fatal(err)
	}
	if err := os.WriteFile(filepath.Join(dir, "secret.txt"), []byte("outside"), 0o644); err != nil {
		t.Fatal(err)
	}
	// A private file and a read-only directory, as an install may leave.
	if err := os.WriteFile(filepath.Join(dir, "node_modules/pkg/private.json"), []byte("{}"), 0o600); err != nil {
		t.Fatal(err)
	}
	if err := os.MkdirAll(filepath.Join(dir, "node_modules/ro/inner"), 0o755); err != nil {
		t.Fatal(err)
	}
	// A link to its own parent is downward-safe on its own.
	if err := os.Symlink("..", filepath.Join(dir, "node_modules/ro/inner/up")); err != nil {
		t.Fatal(err)
	}
	if err := os.Chmod(filepath.Join(dir, "node_modules/ro"), 0o555); err != nil {
		t.Fatal(err)
	}
	t.Cleanup(func() { _ = os.Chmod(filepath.Join(dir, "node_modules/ro"), 0o755) })
	return dir
}

// A clean tree is captured with its in-tree links, owned by root, with normal
// modes: no set-id bit, a 0600 file 0644, a 0555 directory 0755.
func TestInstallCaptureNormalisesModesAndKeepsInTreeLinks(t *testing.T) {
	dir := newInstallTree(t)
	var buf bytes.Buffer
	captured, err := CaptureInstallTree(context.Background(), dir, []string{"node_modules", "missing"}, &buf, DefaultInstallCaptureLimits)
	if err != nil {
		t.Fatal(err)
	}
	if !slices.Equal(captured, []string{"node_modules"}) {
		t.Errorf("captured %v, want only node_modules", captured)
	}
	got := tarEntries(t, buf.Bytes())
	run := got["node_modules/pkg/bin/run"]
	if run == nil || run.Mode != 0o755 || run.Uid != 0 || run.Gid != 0 {
		t.Errorf("file entry = %+v, want mode 0755 owned 0:0", run)
	}
	if f := got["node_modules/pkg/private.json"]; f == nil || f.Mode != 0o644 {
		t.Errorf("a 0600 file is captured as %+v, want mode 0644", f)
	}
	if d := got["node_modules/ro/"]; d == nil || d.Mode != 0o755 {
		t.Errorf("a 0555 directory is captured as %+v, want mode 0755", d)
	}
	if link := got["node_modules/.bin/run"]; link == nil || link.Typeflag != tar.TypeSymlink || link.Linkname != "../pkg/bin/run" {
		t.Errorf("link entry = %+v", link)
	}
	if _, ok := got["secret.txt"]; ok {
		t.Error("a file outside the cache paths was captured")
	}
}

func TestInstallCaptureRefusesLinksOutOfTheTreeAndSpecialFiles(t *testing.T) {
	refusals := map[string]func(t *testing.T, dir string){
		"a chain of links out of the cache path": func(t *testing.T, dir string) {
			_ = os.MkdirAll(filepath.Join(dir, "node_modules/a"), 0o755)
			_ = os.Symlink("..", filepath.Join(dir, "node_modules/a/sub"))
			_ = os.Symlink("sub/../..", filepath.Join(dir, "node_modules/a/esc"))
		},
		"a link through a dangling name stays refused when it leaves first": func(t *testing.T, dir string) {
			_ = os.Symlink("../../secret.txt", filepath.Join(dir, "node_modules/pkg/far"))
		},
		"a dangling link that names a way out after the missing name": func(t *testing.T, dir string) {
			_ = os.Symlink("missing/../../../etc", filepath.Join(dir, "node_modules/esc"))
		},
		"a loop of links": func(t *testing.T, dir string) {
			_ = os.Symlink("l2/x", filepath.Join(dir, "node_modules/l1"))
			_ = os.Symlink("l1/x", filepath.Join(dir, "node_modules/l2"))
		},
		"absolute link": func(t *testing.T, dir string) {
			_ = os.Symlink("/etc/passwd", filepath.Join(dir, "node_modules/abs"))
		},
		"link out of the cache path": func(t *testing.T, dir string) {
			_ = os.Symlink("../../secret.txt", filepath.Join(dir, "node_modules/pkg/out"))
		},
		"fifo": func(t *testing.T, dir string) {
			if err := syscall.Mkfifo(filepath.Join(dir, "node_modules/fifo"), 0o644); err != nil {
				t.Skip(err)
			}
		},
		"cache path itself a link": func(t *testing.T, dir string) {
			_ = os.Chmod(filepath.Join(dir, "node_modules/ro"), 0o755)
			if err := os.RemoveAll(filepath.Join(dir, "node_modules")); err != nil {
				t.Fatal(err)
			}
			if err := os.Symlink("/", filepath.Join(dir, "node_modules")); err != nil {
				t.Fatal(err)
			}
		},
	}
	for name, plant := range refusals {
		t.Run(name, func(t *testing.T) {
			dir := newInstallTree(t)
			plant(t, dir)
			_, err := CaptureInstallTree(context.Background(), dir, []string{"node_modules"}, io.Discard, DefaultInstallCaptureLimits)
			if !errors.Is(err, ErrInstallCaptureRefused) {
				t.Errorf("err = %v, want a refusal", err)
			}
		})
	}
	t.Run("limits", func(t *testing.T) {
		dir := newInstallTree(t)
		for _, limits := range []InstallCaptureLimits{{MaxBytes: 1, MaxEntries: 100}, {MaxBytes: 1 << 20, MaxEntries: 2}} {
			if _, err := CaptureInstallTree(context.Background(), dir, []string{"node_modules"}, io.Discard, limits); !errors.Is(err, ErrInstallCaptureRefused) {
				t.Errorf("limits %+v: err = %v, want a refusal", limits, err)
			}
		}
	})
}

// The install image is built with no network from a Dockerfile with no RUN
// step, launched by digest, and its restore prelude is valid shell.
func TestInstallImageBuildRunsNothingAndTheRestoreParses(t *testing.T) {
	if regexp.MustCompile(`(?mi)^\s*RUN\b`).Match(InstallDockerfile) {
		t.Error("Dockerfile.install has a RUN step")
	}
	args := InstallBuildArgs(InstallImageBuild{Key: "k", Base: "b@" + testDigestA, ContextDir: "/c"})
	if !slices.Contains(args, "--network") || args[slices.Index(args, "--network")+1] != "none" {
		t.Errorf("build args %v lack --network none", args)
	}
	for _, want := range []string{`chmod -R u+rwX -- "./$p"`, `is a link"; exit 95`, `rm -rf -- "./$p"`, `if [ -e "$d/tree/$p" ]`, `cp -RP --preserve=mode,timestamps -- "$d/tree/$p" "/scratch/install/$p"`, `ln -s -- "/scratch/install/$p" "./$p"`} {
		if !strings.Contains(installRestorePrelude, want) {
			t.Errorf("the restore lacks %s", want)
		}
	}
	for _, umask := range []string{"", "0002"} {
		script := workerWrapperScript(workerWrapper{GuardDir: "/g", OutputDir: "/o", WorkDir: "/w", Umask: umask, GuardTries: 3, Restore: true}, true)
		if !strings.Contains(script, installRestorePrelude) {
			t.Fatalf("umask %q: the wrapper has no restore", umask)
		}
		if out, err := exec.Command("sh", "-n", "-c", script).CombinedOutput(); err != nil {
			t.Errorf("umask %q: the wrapper does not parse: %v: %s", umask, err, out)
		}
		if plain := workerWrapperScript(workerWrapper{GuardDir: "/g", OutputDir: "/o", WorkDir: "/w", Umask: umask, GuardTries: 3}, true); strings.Contains(plain, InstallDir) {
			t.Errorf("umask %q: a launch without RestoreInstall restores", umask)
		}
	}
	files := InstallContextFiles(InstallImageBuild{Key: "abc", Paths: []string{"node_modules", "bad\npath"}, Commands: []string{"npm ci", "echo 'x'"}, Inputs: []InstallInputSum{{Path: "package-lock.json", SHA256: "ff"}}})
	if string(files["paths"]) != "node_modules\n" || string(files["inputs.sha256"]) != "ff  package-lock.json\n" {
		t.Errorf("paths %q inputs %q", files["paths"], files["inputs.sha256"])
	}
	if out, err := exec.Command("sh", "-n", "-c", string(files["commands"])).CombinedOutput(); err != nil {
		t.Errorf("commands do not parse: %v: %s", err, out)
	}
}

func TestInstallLookupAndEvictReadDocker(t *testing.T) {
	ref := InstallImageRepo + "@" + testDigestA
	ok := `{"buildgate.image":"install","buildgate.install-key":"k1","buildgate.install-built-by":"r1"}` + "\n" + `["` + ref + `"]`
	if got := parseInstallInspect(ok, "k1"); got.Image != ref || got.BuiltBy != "r1" {
		t.Errorf("lookup = %+v", got)
	}
	for name, out := range map[string]string{
		"wrong key":   strings.Replace(ok, `"k1"`, `"k2"`, 1),
		"no digest":   strings.Replace(ok, `"`+ref+`"`, ``, 1),
		"other repo":  strings.Replace(ok, InstallImageRepo, "localhost:5050/other", 1),
		"not install": strings.Replace(ok, `"install"`, `"toolchain"`, 1),
	} {
		if got := parseInstallInspect(out, "k1"); got.Image != "" {
			t.Errorf("%s: lookup found %+v", name, got)
		}
	}
	if got := installImagesToEvict("a\nb\nb\nc\nd\n", 3); !slices.Equal(got, []string{"d"}) {
		t.Errorf("evict = %v, want [d]", got)
	}
	if got := installImagesToEvict("a\nb\n", 0); !slices.Equal(got, []string{"a", "b"}) {
		t.Errorf("evict all = %v", got)
	}
}

// A fan-out of links (lK -> lK-1 four times over) would take 4^30 lookups to
// resolve by nesting depth alone; counting every link followed refuses it at
// once, and a capture whose context ended stops.
func TestInstallCaptureRefusesALinkFanOutFastAndStopsWithItsContext(t *testing.T) {
	dir := t.TempDir()
	c := filepath.Join(dir, "node_modules", "c")
	if err := os.MkdirAll(c, 0o755); err != nil {
		t.Fatal(err)
	}
	if err := os.Symlink(".", filepath.Join(c, "l0")); err != nil {
		t.Fatal(err)
	}
	for k := 1; k <= 30; k++ {
		prev := fmt.Sprintf("l%d", k-1)
		if err := os.Symlink(strings.Repeat(prev+"/", 4)+".", filepath.Join(c, fmt.Sprintf("l%d", k))); err != nil {
			t.Fatal(err)
		}
	}
	done := make(chan error, 1)
	go func() {
		_, err := CaptureInstallTree(context.Background(), dir, []string{"node_modules"}, io.Discard, DefaultInstallCaptureLimits)
		done <- err
	}()
	select {
	case err := <-done:
		if !errors.Is(err, ErrInstallCaptureRefused) || !strings.Contains(err.Error(), "more than 40 links") {
			t.Errorf("err = %v, want the fan-out refused for following too many links", err)
		}
	case <-time.After(10 * time.Second):
		t.Fatal("the capture of a link fan-out did not finish")
	}
	ctx, cancel := context.WithCancel(context.Background())
	cancel()
	if _, err := CaptureInstallTree(ctx, newInstallTree(t), []string{"node_modules"}, io.Discard, DefaultInstallCaptureLimits); !errors.Is(err, context.Canceled) {
		t.Errorf("a capture whose context ended: err = %v, want context.Canceled", err)
	}
	budget := DefaultInstallCaptureLimits
	budget.MaxSteps = 3
	if _, err := CaptureInstallTree(context.Background(), newInstallTree(t), []string{"node_modules"}, io.Discard, budget); !errors.Is(err, ErrInstallCaptureRefused) {
		t.Errorf("a capture past its step budget: err = %v, want a refusal", err)
	}
}

// The digest a build returns is the registry's own answer for the tag.
func TestRegistryManifestDigestIsTheRegistrysAnswer(t *testing.T) {
	digest := "sha256:" + strings.Repeat("d", 64)
	var accept, path string
	srv := httptest.NewServer(http.HandlerFunc(func(w http.ResponseWriter, r *http.Request) {
		accept, path = r.Header.Get("Accept"), r.URL.Path
		if r.Method != http.MethodHead {
			w.WriteHeader(http.StatusMethodNotAllowed)
			return
		}
		w.Header().Set("Docker-Content-Digest", digest)
	}))
	defer srv.Close()
	got, err := registryManifestDigest(context.Background(), srv.URL, installImageRepoPath, "k1")
	if err != nil || got != digest {
		t.Fatalf("digest = %q, %v; want %q", got, err, digest)
	}
	if path != "/v2/buildgate-install/manifests/k1" || !strings.Contains(accept, "application/vnd.oci.image.index.v1+json") {
		t.Errorf("asked %s with Accept %q", path, accept)
	}
	bad := httptest.NewServer(http.HandlerFunc(func(w http.ResponseWriter, r *http.Request) { w.Header().Set("Docker-Content-Digest", "md5:x") }))
	defer bad.Close()
	if _, err := registryManifestDigest(context.Background(), bad.URL, installImageRepoPath, "k1"); err == nil {
		t.Error("a registry answer with no sha256 digest was taken")
	}
	missing := httptest.NewServer(http.NotFoundHandler())
	defer missing.Close()
	if _, err := registryManifestDigest(context.Background(), missing.URL, installImageRepoPath, "k1"); err == nil {
		t.Error("a tag the registry does not have was taken")
	}
}

// The restore follows the scratch check, whatever the umask: it copies into
// the scratch volume the check makes writable.
func TestInstallRestoreFollowsTheScratchCheck(t *testing.T) {
	for _, umask := range []string{"", "0002"} {
		script := workerWrapperScript(workerWrapper{GuardDir: "/g", OutputDir: "/o", WorkDir: "/w", Umask: umask, GuardTries: 3, Restore: true}, true)
		check, restore := strings.Index(script, scratchCheck(WorkerScratchMount)), strings.Index(script, installRestorePrelude)
		if check < 0 || restore < check {
			t.Errorf("umask %q: the restore (%d) does not follow the scratch check (%d)", umask, restore, check)
		}
	}
}

// A launch that restores the install and has no scratch volume is refused
// where its request is built.
func TestRestoreInstallWithoutScratchIsRefused(t *testing.T) {
	spec := LaunchSpec{Network: "none", RestoreInstall: true}
	_, err := spec.SandboxRequest(SandboxLaunch{Name: "x"})
	if err == nil || !strings.Contains(err.Error(), "needs Scratch") {
		t.Fatalf("err = %v, want the RestoreInstall-needs-Scratch refusal", err)
	}
}

// Run in a real shell with the image and scratch paths pointed at a temp dir,
// the prelude leaves each cache path a link to a copy of the image's tree in
// the scratch volume, with whatever a build left there gone.
func TestInstallRestoreLinksCachePathsToTheScratchCopy(t *testing.T) {
	root := t.TempDir()
	image, scratch, work := filepath.Join(root, "install"), filepath.Join(root, "scratch"), filepath.Join(root, "work")
	for _, d := range []string{filepath.Join(image, "tree", "a", "node_modules", "pkg"), scratch, filepath.Join(work, "a", "node_modules"), filepath.Join(work, "b")} {
		if err := os.MkdirAll(d, 0o755); err != nil {
			t.Fatal(err)
		}
	}
	write := func(path, body string) {
		t.Helper()
		if err := os.WriteFile(path, []byte(body), 0o644); err != nil {
			t.Fatal(err)
		}
	}
	write(filepath.Join(image, "paths"), "a/node_modules\nb/missing\n")
	write(filepath.Join(image, "key"), "0123456789abcdef\n")
	write(filepath.Join(image, "tree", "a", "node_modules", "pkg", "index.js"), "ok")
	write(filepath.Join(work, "a", "node_modules", "planted"), "x")
	prelude := strings.ReplaceAll(strings.ReplaceAll(installRestorePrelude, InstallDir, image), WorkerScratchMount, scratch)
	// The image has GNU cp; a host may have BSD cp, which has no --preserve=.
	shim := filepath.Join(root, "bin")
	if err := os.MkdirAll(shim, 0o755); err != nil {
		t.Fatal(err)
	}
	cp, err := exec.LookPath("cp")
	if err != nil {
		t.Fatal(err)
	}
	write(filepath.Join(shim, "cp"), "#!/bin/sh\nfor a; do shift; case \"$a\" in --preserve=*) ;; *) set -- \"$@\" \"$a\" ;; esac; done\nexec "+cp+" \"$@\"\n")
	if err := os.Chmod(filepath.Join(shim, "cp"), 0o755); err != nil {
		t.Fatal(err)
	}
	cmd := exec.Command("sh", "-c", prelude)
	cmd.Dir = work
	cmd.Env = append(os.Environ(), "PATH="+shim+string(os.PathListSeparator)+os.Getenv("PATH"))
	if out, err := cmd.CombinedOutput(); err != nil {
		t.Fatalf("the prelude failed: %v: %s", err, out)
	}
	link := filepath.Join(work, "a", "node_modules")
	if target, err := os.Readlink(link); err != nil || target != filepath.Join(scratch, "install", "a", "node_modules") {
		t.Fatalf("readlink %s = %q, %v", link, target, err)
	}
	if b, err := os.ReadFile(filepath.Join(link, "pkg", "index.js")); err != nil || string(b) != "ok" {
		t.Errorf("the scratch copy through the link: %q, %v", b, err)
	}
	if _, err := os.Lstat(filepath.Join(link, "planted")); err == nil {
		t.Error("what a build planted survived the restore")
	}
	if _, err := os.Lstat(filepath.Join(work, "b", "missing")); err == nil {
		t.Error("a cache path with no tree was linked")
	}
}

// The drafted Python install builds its virtualenv with --copies: a plain
// venv's python3 is an absolute link, which the capture refuses, a copied one
// is a file it keeps.
func TestInstallCaptureAcceptsACopiesVirtualenv(t *testing.T) {
	py, err := exec.LookPath("python3")
	if err != nil {
		t.Skip("no python3")
	}
	capture := func(args ...string) error {
		dir := t.TempDir()
		cmd := exec.Command(py, append([]string{"-m", "venv", "--without-pip"}, append(args, filepath.Join(dir, ".venv"))...)...)
		if out, err := cmd.CombinedOutput(); err != nil {
			t.Skipf("python3 -m venv: %v: %s", err, out)
		}
		_, err := CaptureInstallTree(context.Background(), dir, []string{".venv"}, io.Discard, DefaultInstallCaptureLimits)
		return err
	}
	if err := capture("--copies"); err != nil {
		t.Errorf("--copies venv refused: %v", err)
	}
	if err := capture(); !errors.Is(err, ErrInstallCaptureRefused) {
		t.Logf("a plain venv was not refused here (%v); the drafted command does not depend on it", err)
	}
}
