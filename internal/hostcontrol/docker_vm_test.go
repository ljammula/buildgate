package hostcontrol

import (
	"bytes"
	"context"
	"errors"
	"io"
	"os"
	"path/filepath"
	"strconv"
	"strings"
	"testing"
)

// TestParseVMStatReadsACapturedOutput: a vm_stat output captured on a Mac
// Studio (16 KiB pages) reads as free + inactive + speculative + purgeable.
func TestParseVMStatReadsACapturedOutput(t *testing.T) {
	out, err := os.ReadFile(filepath.Join("testdata", "vm_stat.txt"))
	if err != nil {
		t.Fatal(err)
	}
	got, err := ParseVMStat(out)
	if err != nil {
		t.Fatal(err)
	}
	// free + speculative + purgeable + min(inactive 2105980, file-backed 2584499)
	if want := uint64((369227 + 52112 + 10256 + 2105980) * 16384); got != want {
		t.Errorf("ParseVMStat = %d, want %d", got, want)
	}
}

// TestParseVMStatCountsOnlyFileBackedInactivePages: inactive anonymous
// pages must be compressed or swapped to be reused, so inactive counts only
// up to the file-backed pages.
func TestParseVMStatCountsOnlyFileBackedInactivePages(t *testing.T) {
	out := "Mach Virtual Memory Statistics: (page size of 4096 bytes)\nPages free: 10.\nPages active: 999.\nPages inactive: 500.\nPages speculative: 2.\nPages purgeable: 3.\nFile-backed pages: 100.\n"
	got, err := ParseVMStat([]byte(out))
	if err != nil {
		t.Fatal(err)
	}
	if want := uint64((10 + 2 + 3 + 100) * 4096); got != want {
		t.Errorf("ParseVMStat = %d, want %d", got, want)
	}
}

// roomyHost gives dp a 96 GiB Mac with 40 GiB available.
func roomyHost(dp *fakeDeps) {
	dp.hostResourcesFn = func() (uint64, int, error) { return 96 << 30, 28, nil }
	dp.vmStatFn = vmStatWith(40 << 30)
}

// TestHeadroomCountsTheOtherRunningVMs: available memory can be plenty while
// the running VMs' configured memory, which they hold once used, leaves too
// little; a stopped VM and the profile itself do not count.
func TestHeadroomCountsTheOtherRunningVMs(t *testing.T) {
	dp := newFakeDeps(t)
	dp.hostResourcesFn = func() (uint64, int, error) { return 32 << 30, 8, nil }
	dp.vmStatFn = vmStatWith(20 << 30)
	vms := []ColimaVM{
		{Name: "default", Status: "Running", Memory: 16 << 30},
		{Name: "other", Status: "Stopped", Memory: 16 << 30},
		{Name: "buildgate", Status: "Stopped", Memory: 12 << 30},
	}
	err := CheckHostHeadroom(dp, "buildgate", 12<<30, vms)
	if err == nil {
		t.Fatal("no refusal: 32 GiB - 16 GiB - 12 GiB leaves 4 GiB")
	}
	for _, want := range []string{"the Mac has 32 GiB of memory", "the running Colima VMs hold 16 GiB (default 16 GiB)", "commits 28 GiB", "6 GiB macOS keeps"} {
		if !strings.Contains(err.Error(), want) {
			t.Errorf("refusal lacks %q: %v", want, err)
		}
	}
	if err := CheckHostHeadroom(dp, "buildgate", 8<<30, vms); err != nil {
		t.Errorf("32 - 16 - 8 leaves 8 GiB: %v", err)
	}
}

func TestParseVMStatRefusesAPartialOutput(t *testing.T) {
	for name, out := range map[string]string{
		"no page size": "Pages free: 1.\nPages inactive: 1.\nPages speculative: 1.\nPages purgeable: 1.\n",
		"missing line": "Mach Virtual Memory Statistics: (page size of 4096 bytes)\nPages free: 1.\n",
		"empty":        "",
	} {
		if _, err := ParseVMStat([]byte(out)); err == nil {
			t.Errorf("%s: ParseVMStat accepted %q", name, out)
		}
	}
}

func TestParseSysctlResources(t *testing.T) {
	memory, cpus, err := parseSysctlResources([]byte("103079215104\n28\n"))
	if err != nil || memory != 96<<30 || cpus != 28 {
		t.Errorf("got (%d, %d, %v)", memory, cpus, err)
	}
	if _, _, err := parseSysctlResources([]byte("123\n")); err == nil {
		t.Error("one line was accepted")
	}
}

// TestSizeVM: an eighth of the memory from 4 to 12 GiB, a quarter of the
// CPUs from 2 to 8.
func TestSizeVM(t *testing.T) {
	cases := []struct {
		memoryGiB uint64
		cpus      int
		want      VMSize
	}{
		{96, 28, VMSize{12, 7, 100}},
		{16, 8, VMSize{4, 2, 100}},
		{8, 4, VMSize{4, 2, 100}},
		{64, 12, VMSize{8, 3, 100}},
		{36, 14, VMSize{4, 3, 100}},
		{192, 64, VMSize{12, 8, 100}},
	}
	for _, c := range cases {
		if got := SizeVM(c.memoryGiB<<30, c.cpus); got != c.want {
			t.Errorf("SizeVM(%d GiB, %d) = %+v, want %+v", c.memoryGiB, c.cpus, got, c.want)
		}
	}
}

func TestParseColimaListReadsEachProfile(t *testing.T) {
	out := `{"name":"default","status":"Running","arch":"aarch64","cpus":8,"memory":17179869184,"disk":429496729600,"runtime":"docker"}
{"name":"other","status":"Stopped","arch":"aarch64","cpus":8,"memory":17179869184,"disk":107374182400,"runtime":"docker"}

`
	vms, err := ParseColimaList([]byte(out))
	if err != nil {
		t.Fatal(err)
	}
	if _, err := ParseColimaList([]byte(out + "not json\n")); err == nil {
		t.Error("an unreadable line was skipped, not refused")
	}
	if len(vms) != 2 || !vms[0].Running() || vms[1].Running() || vms[1].Name != "other" || vms[0].Memory != 16<<30 {
		t.Errorf("ParseColimaList = %+v", vms)
	}
}

func TestVMMountArgsLeaveOutOverlappingDirectories(t *testing.T) {
	got := strings.Join(vmMountArgs(VMMounts{
		Writable: "/Users/op/buildgate",
		ReadOnly: []string{"/Users/op/code", "/Users/op", "/Users/op/buildgate/x", "/Users/op/code/repo", "/Users/op/src"},
	}), " ")
	want := "--mount /Users/op/buildgate:w --mount /Users/op/code --mount /Users/op/src"
	if got != want {
		t.Errorf("mounts = %q, want %q", got, want)
	}
}

// vmStatWith answers vm_stat with available bytes as free pages.
func vmStatWith(available uint64) func() ([]byte, error) {
	return func() ([]byte, error) {
		pages := available / 4096
		return []byte("Mach Virtual Memory Statistics: (page size of 4096 bytes)\nPages free: " +
			strconv.FormatUint(pages, 10) + ".\nPages inactive: 0.\nPages speculative: 0.\nPages purgeable: 0.\nFile-backed pages: 0.\n"), nil
	}
}

func TestEnsureDockerVMCreatesAMissingProfileSizedForTheMac(t *testing.T) {
	t.Setenv(AutostartEnvVar, "1")
	dp := newFakeDeps(t)
	f := newColimaFake(dp, t, "default", false)
	f.SetList(t, `{"name":"default","status":"Running","cpus":8,"memory":17179869184}`)
	roomyHost(dp)
	data := filepath.Join(t.TempDir(), "buildgate")
	var out bytes.Buffer
	state, err := EnsureDockerVM(dp, context.Background(), &out, "buildgate", VMMounts{Writable: data, ReadOnly: []string{"/Users/op/code"}})
	if err != nil {
		t.Fatal(err)
	}
	if !state.Created || state.Memory != 12<<30 || state.String() != "Docker VM colima-buildgate: 12 GiB, created and running" {
		t.Errorf("state = %+v (%s)", state, state)
	}
	want := "start --profile buildgate --activate=false --vm-type vz --mount-type virtiofs --cpus 7 --memory 12 --disk 100 --mount " + data + ":w --mount /Users/op/code"
	if got := strings.TrimSpace(f.ColimaCalls()); !strings.HasSuffix(got, want) || strings.Contains(got, "default") {
		t.Errorf("colima calls = %q, want only list and %q", got, want)
	}
	if _, err := os.Stat(data); err != nil {
		t.Errorf("the writable mount was not created: %v", err)
	}
}

func TestEnsureDockerVMRefusesWithoutHeadroomAndCreatesNothing(t *testing.T) {
	t.Setenv(AutostartEnvVar, "1")
	dp := newFakeDeps(t)
	f := newColimaFake(dp, t, "default", false)
	dp.hostResourcesFn = func() (uint64, int, error) { return 16 << 30, 8, nil }
	dp.vmStatFn = vmStatWith(7 << 30)
	_, err := EnsureDockerVM(dp, context.Background(), &bytes.Buffer{}, "buildgate", VMMounts{})
	if err == nil {
		t.Fatal("no refusal")
	}
	for _, want := range []string{"7 GiB of memory available", "needs 10 GiB", "4 GiB for the VM plus 6 GiB"} {
		if !strings.Contains(err.Error(), want) {
			t.Errorf("refusal lacks %q: %v", want, err)
		}
	}
	if strings.Contains(f.ColimaCalls(), "start") {
		t.Errorf("colima started without headroom: %q", f.ColimaCalls())
	}
}

func TestEnsureDockerVMStartsAStoppedProfileWithItsOwnSize(t *testing.T) {
	t.Setenv(AutostartEnvVar, "1")
	dp := newFakeDeps(t)
	f := newColimaFake(dp, t, "default", false)
	f.SetList(t, `{"name":"buildgate","status":"Stopped","cpus":2,"memory":8589934592}`)
	roomyHost(dp)
	state, err := EnsureDockerVM(dp, context.Background(), &bytes.Buffer{}, "buildgate", VMMounts{Writable: "/x"})
	if err != nil {
		t.Fatal(err)
	}
	if !state.Started || state.Memory != 8<<30 {
		t.Errorf("state = %+v", state)
	}
	lines := strings.Split(strings.TrimSpace(f.ColimaCalls()), "\n")
	if got := lines[len(lines)-1]; got != "start --profile buildgate --activate=false" {
		t.Errorf("last colima call = %q", got)
	}
}

func TestEnsureDockerVMLeavesARunningProfileAlone(t *testing.T) {
	dp := newFakeDeps(t)
	f := newColimaFake(dp, t, "default", false)
	f.SetList(t, `{"name":"buildgate","status":"Running","cpus":2,"memory":4294967296}`)
	state, err := EnsureDockerVM(dp, context.Background(), &bytes.Buffer{}, "buildgate", VMMounts{})
	if err != nil {
		t.Fatal(err)
	}
	if state.Started || state.Created || state.String() != "Docker VM colima-buildgate: 4 GiB, running" {
		t.Errorf("state = %+v", state)
	}
	if strings.Contains(f.ColimaCalls(), "start") {
		t.Errorf("colima calls = %q", f.ColimaCalls())
	}
}

// TestAutostartFollowsThePinnedContext: with DOCKER_CONTEXT pinned, the
// profile autostart starts is the pinned one, whatever `docker context
// show` would print, and it starts without making its context current.
func TestAutostartFollowsThePinnedContext(t *testing.T) {
	dp := newFakeDeps(t)
	t.Setenv(AutostartEnvVar, "1")
	dp.env["DOCKER_CONTEXT"] = "colima-buildgate"
	f := newColimaFake(dp, t, "colima", true)
	f.SetList(t, `{"name":"default","status":"Running","memory":4294967296}`, `{"name":"buildgate","status":"Stopped","memory":4294967296}`)
	roomyHost(dp)
	if p, ok := ColimaProfile(dp, context.Background()); !ok || p != "buildgate" {
		t.Fatalf("ColimaProfile = (%q, %v), want buildgate", p, ok)
	}
	if err := ensureDocker(dp, context.Background(), &bytes.Buffer{}, "not reachable"); err != nil {
		t.Fatal(err)
	}
	lines := strings.Split(strings.TrimSpace(f.ColimaCalls()), "\n")
	if got := lines[len(lines)-1]; got != "start --profile buildgate --activate=false" {
		t.Errorf("colima calls = %q", f.ColimaCalls())
	}
}

// TestAutostartNamesDoctorFixForAMissingPinnedVM: a pinned VM that does not
// exist is never created by autostart: the reason names doctor -fix.
func TestAutostartNamesDoctorFixForAMissingPinnedVM(t *testing.T) {
	dp := newFakeDeps(t)
	t.Setenv(AutostartEnvVar, "1")
	dp.env["DOCKER_CONTEXT"] = "colima-buildgate"
	f := newColimaFake(dp, t, "colima", true)
	f.SetList(t, `{"name":"default","status":"Running","memory":4294967296}`)
	err := ensureDocker(dp, context.Background(), &bytes.Buffer{}, "not reachable at localhost:7233")
	if err == nil || !strings.Contains(err.Error(), "the Docker VM colima-buildgate does not exist: `factoryd doctor -fix` creates it") {
		t.Fatalf("ensureDocker = %v", err)
	}
	var missing MissingDockerVMError
	if !errors.As(MissingDockerVMError{Profile: "x"}, &missing) {
		t.Error("MissingDockerVMError is not matched by errors.As")
	}
	if strings.Contains(f.ColimaCalls(), "start") {
		t.Errorf("colima calls = %q", f.ColimaCalls())
	}
}

// TestDockerVMIsNeverStartedOrCreatedWithAutostartOff proves a test
// subprocess (FACTORYD_AUTOSTART=0) can never start or create a real VM.
func TestDockerVMIsNeverStartedOrCreatedWithAutostartOff(t *testing.T) {
	for _, tc := range []struct{ name, list, verb string }{
		{"missing", `{"name":"default","status":"Running","cpus":8,"memory":17179869184}`, "create"},
		{"stopped", `{"name":"buildgate","status":"Stopped","cpus":7,"memory":12884901888}`, "start"},
	} {
		t.Run(tc.name, func(t *testing.T) {
			t.Setenv(AutostartEnvVar, "0")
			dp := newFakeDeps(t)
			f := newColimaFake(dp, t, "default", false)
			f.SetList(t, tc.list)
			roomyHost(dp)
			_, err := EnsureDockerVM(dp, context.Background(), io.Discard, "buildgate", VMMounts{Writable: filepath.Join(t.TempDir(), "b")})
			var off AutostartOffError
			if !errors.As(err, &off) || off.Verb != tc.verb {
				t.Fatalf("err = %v, want AutostartOffError %s", err, tc.verb)
			}
			if calls := f.ColimaCalls(); strings.Contains(calls, "start") {
				t.Errorf("colima was asked to start: %q", calls)
			}
		})
	}
}

func TestColimaMountsReadsTheProfilesYAML(t *testing.T) {
	colimaHome := t.TempDir()
	if err := os.MkdirAll(filepath.Join(colimaHome, "p"), 0o755); err != nil {
		t.Fatal(err)
	}
	if err := os.WriteFile(filepath.Join(colimaHome, "p", "colima.yaml"), []byte("mounts:\n  - location: ~/buildgate\n    writable: true\n  - location: /Volumes/x\n"), 0o644); err != nil {
		t.Fatal(err)
	}
	dirs, found, err := ColimaMounts(colimaHome, "/Users/op", "p")
	if err != nil || !found || strings.Join(dirs, " ") != "/Users/op/buildgate /Volumes/x" {
		t.Errorf("got (%v, %v, %v)", dirs, found, err)
	}
	if !Shares(dirs, "/Users/op/buildgate/data") || Shares(dirs, "/Users/op/buildgatex") {
		t.Error("Shares")
	}
	if err := os.WriteFile(filepath.Join(colimaHome, "p", "colima.yaml"), []byte("cpu: 2\n"), 0o644); err != nil {
		t.Fatal(err)
	}
	if dirs, _, _ := ColimaMounts(colimaHome, "/Users/op", "p"); strings.Join(dirs, " ") != "/Users/op" {
		t.Errorf("no mounts is the home directory: %v", dirs)
	}
	if _, found, _ := ColimaMounts(colimaHome, "/Users/op", "absent"); found {
		t.Error("absent profile found")
	}
}

// TestSharesResolvesSymlinksAndAnEmptyHomeSharesNothing.
func TestSharesResolvesSymlinksAndAnEmptyHomeSharesNothing(t *testing.T) {
	root := t.TempDir()
	real := filepath.Join(root, "real")
	if err := os.MkdirAll(filepath.Join(real, "repo"), 0o755); err != nil {
		t.Fatal(err)
	}
	link := filepath.Join(root, "link")
	if err := os.Symlink(real, link); err != nil {
		t.Fatal(err)
	}
	if !Shares([]string{real}, filepath.Join(link, "repo")) || !Shares([]string{link}, filepath.Join(real, "repo")) {
		t.Error("a symlinked path was not matched to its mount")
	}
	if Shares([]string{""}, "/Users/op/code") {
		t.Error("an empty mount shared a path")
	}
	colimaHome := t.TempDir()
	if err := os.MkdirAll(filepath.Join(colimaHome, "p"), 0o755); err != nil {
		t.Fatal(err)
	}
	if err := os.WriteFile(filepath.Join(colimaHome, "p", "colima.yaml"), []byte("mounts:\n  - location: ~/code\n"), 0o644); err != nil {
		t.Fatal(err)
	}
	for _, yaml := range []string{"mounts:\n  - location: ~/code\n", "cpu: 2\n"} {
		if err := os.WriteFile(filepath.Join(colimaHome, "p", "colima.yaml"), []byte(yaml), 0o644); err != nil {
			t.Fatal(err)
		}
		if dirs, _, _ := ColimaMounts(colimaHome, "", "p"); Shares(dirs, "/code/repo") || Shares(dirs, "/Users/op/code") {
			t.Errorf("%q with no home shares %v", yaml, dirs)
		}
	}
}

func TestCheckMacOSVersion(t *testing.T) {
	for _, tc := range []struct {
		version string
		refused bool
	}{{"13.0", false}, {"12.7.6", false}, {"26.1", false}, {"", false}, {"11.7", true}} {
		dp := newFakeDeps(t)
		dp.macOSVersionFn = func() (string, error) { return tc.version, nil }
		err := CheckMacOSVersion(dp)
		if tc.refused != (err != nil) {
			t.Errorf("macOS %q: err = %v, refused want %v", tc.version, err, tc.refused)
		}
		if err != nil && !strings.Contains(err.Error(), "buildgate needs macOS 12 or later") {
			t.Errorf("macOS %q: refusal = %v", tc.version, err)
		}
	}
}

func TestEnsureDockerVMRefusesMacOSBefore12(t *testing.T) {
	dp := newFakeDeps(t)
	dp.macOSVersionFn = func() (string, error) { return "11.7.10", nil }
	_, err := EnsureDockerVM(dp, context.Background(), io.Discard, "buildgate", VMMounts{})
	if err == nil || !strings.Contains(err.Error(), "this Mac's macOS 11.7.10") {
		t.Fatalf("EnsureDockerVM on macOS 11 = %v", err)
	}
}

func TestVMTypeArgsUseQEMUBeforeMacOS13(t *testing.T) {
	for _, tc := range []struct {
		version string
		want    string
	}{
		{"12.7.6", "--mount-type sshfs"},
		{"13.0", "--vm-type vz --mount-type virtiofs"},
		{"26.1", "--vm-type vz --mount-type virtiofs"},
		{"", "--vm-type vz --mount-type virtiofs"},
	} {
		dp := newFakeDeps(t)
		dp.macOSVersionFn = func() (string, error) { return tc.version, nil }
		if got := strings.Join(vmTypeArgs(dp), " "); got != tc.want {
			t.Errorf("macOS %q: vmTypeArgs = %q, want %q", tc.version, got, tc.want)
		}
	}
}
