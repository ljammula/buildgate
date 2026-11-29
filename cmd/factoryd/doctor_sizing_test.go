package main

import (
	"context"
	"os"
	"path/filepath"
	"strconv"
	"strings"
	"testing"
	"time"

	"buildgate/internal/sessionconfig"
	"buildgate/internal/stats"
)

// sizingFake describes a fake docker: what `info --format` answers per
// format, and what `run` prints and exits with. Every call's argv is
// recorded, one argument per line, a "--" line between calls.
type sizingFake struct {
	memTotal, driver string
	runOut           string
	runStatus        int
	hang             bool
}

func (f sizingFake) install(t *testing.T) (docker, argvFile string) {
	t.Helper()
	dir := t.TempDir()
	docker, argvFile = filepath.Join(dir, "docker"), filepath.Join(dir, "argv")
	script := "#!/bin/sh\n{ printf '%s\\n' \"$@\"; echo --; } >> '" + argvFile + "'\n"
	if f.hang {
		script += "exec sleep 30\n"
	}
	driver := f.driver
	if driver == "" {
		driver = "overlay2"
	}
	script += "case \"$2$3\" in\n" +
		"  '--format{{.MemTotal}}') printf '%s\\n' '" + f.memTotal + "'; exit 0;;\n" +
		"  '--format{{.Driver}}') printf '%s\\n' '" + driver + "'; exit 0;;\n" +
		"esac\n" +
		"[ \"$1\" = run ] && { printf '%s\\n' '" + f.runOut + "'; exit " + strconv.Itoa(f.runStatus) + "; }\n" +
		"exit 9\n"
	if err := writeExecutable(docker, []byte(script), 0o755); err != nil {
		t.Fatal(err)
	}
	return docker, argvFile
}

func readArgv(t *testing.T, path string) string {
	t.Helper()
	b, err := os.ReadFile(path)
	if err != nil && !os.IsNotExist(err) {
		t.Fatal(err)
	}
	return string(b)
}

// quickTimeouts are for a fake that answers: generous, since a process start
// is slow under a loaded test run (2 s failed in a full make verify). The
// hanging-docker cases test the timeout itself with their own short ones.
var quickTimeouts = sizingTimeouts{info: 30 * time.Second, run: 30 * time.Second}

// realMemDeps is test deps whose Docker memory is read from the fake docker
// script, as the real boundary reads it.
func realMemDeps(t *testing.T) *deps {
	t.Helper()
	dp := newTestDeps(t)
	fakeDockerOf(dp).memTotalFn = realDocker{dp: dp}.memTotal
	return dp
}

func TestDoctorCheckParallelMemory(t *testing.T) {
	tests := []struct {
		name     string
		jobs     int
		memory   string
		compose  string
		memTotal string
		wantErr  string // substring; empty means the row passes
		wantFix  string
	}{
		{"fits", 2, "4g", "", "17179869184", "", ""},
		{"does not fit", 4, "4g", "", "8589934592", "limits add up to 17.5 GiB (4 × 4.0 GiB, 1.5 GiB for Temporal, the gateway, the meter and the registry proxy), Docker has 8.0 GiB -- limits, not measured use", "Docker Desktop: Settings > Resources"},
		{"sidecars counted with compose services on", 4, "4g", "512m", "8589934592", "limits add up to 18.0 GiB (4 × 4.0 GiB, 1.5 GiB for Temporal, the gateway, the meter and the registry proxy, 1 × 0.5 GiB of compose sidecars)", "Compose sidecars are counted at compose_services_memory per run"},
		{"one job counts the stack too", 1, "4g", "", "4294967296", "limits add up to 5.5 GiB (1 × 4.0 GiB", "max_parallel_jobs: 1 and sandbox_memory: 2560m fit Docker's 4.0 GiB; or lower max_parallel_jobs"},
		{"the stack fits beside one job", 1, "4g", "", "6442450944", "", ""},
		{"unparseable", 4, "4g", "", "lots", "parse Docker MemTotal", ""},
		{"empty memory", 4, "", "", "8589934592", "sandbox_memory is empty: every launch is refused with \"sandbox resource limits are required\"", ""},
		{"zero memory", 4, "0", "", "8589934592", "not a positive size", ""},
		{"bad memory", 4, "lots", "", "8589934592", "sandbox_memory: parse memory amount", ""},
	}
	for _, tc := range tests {
		t.Run(tc.name, func(t *testing.T) {
			s := sessionconfig.DefaultSettings()
			s.MaxParallelJobs, s.SandboxMemory, s.ComposeServicesMemory = tc.jobs, tc.memory, tc.compose
			s.ComposeServices = tc.compose != ""
			docker, argv := sizingFake{memTotal: tc.memTotal}.install(t)
			c := doctorCheckParallelMemory(realMemDeps(t), context.Background(), docker, s, stats.MemoryPeaks{}, quickTimeouts)
			checkSizingRow(t, c, tc.wantErr)
			if !strings.Contains(c.Fix, tc.wantFix) {
				t.Errorf("fix = %q, want it to contain %q", c.Fix, tc.wantFix)
			}
			if want := "memory limits: max_parallel_jobs " + strconv.Itoa(tc.jobs) + " × sandbox_memory " + tc.memory + " within Docker's memory"; c.Name != want {
				t.Errorf("name = %q, want %q", c.Name, want)
			}
			if got := readArgv(t, argv); tc.jobs > 1 && tc.memory != "" && tc.memory != "0" && tc.memory != "lots" && got != "info\n--format\n{{.MemTotal}}\n--\n" {
				t.Errorf("argv = %q", got)
			}
		})
	}
	t.Run("a challenger doubles each job where Docker's memory holds both", func(t *testing.T) {
		s := sessionconfig.DefaultSettings()
		s.MaxParallelJobs, s.SandboxMemory = 2, "4g"
		s.Roles = &sessionconfig.Roles{Challenger: &sessionconfig.RoleConfig{Model: "m"}}
		docker, _ := sizingFake{memTotal: "19327352832"}.install(t)
		c := doctorCheckParallelMemory(realMemDeps(t), context.Background(), docker, s, stats.MemoryPeaks{}, quickTimeouts)
		checkSizingRow(t, c, "")
		if c.Detail != "" {
			t.Errorf("detail = %q, want none when both run together within memory", c.Detail)
		}
		// Too little for both at once and for the jobs one at a time: the
		// serial count (4 × 4 GiB) still warns.
		s.MaxParallelJobs = 4
		docker, _ = sizingFake{memTotal: "12884901888"}.install(t)
		checkSizingRow(t, doctorCheckParallelMemory(realMemDeps(t), context.Background(), docker, s, stats.MemoryPeaks{}, quickTimeouts), "limits add up to 17.5 GiB (4 × 4.0 GiB, 1.5 GiB for Temporal")
	})
	t.Run("a challenger runs after the review where Docker's memory is under jobs x 2 x sandbox_memory", func(t *testing.T) {
		s := sessionconfig.DefaultSettings()
		s.MaxParallelJobs, s.SandboxMemory = 2, "4g"
		s.Roles = &sessionconfig.Roles{Challenger: &sessionconfig.RoleConfig{Model: "m"}}
		docker, _ := sizingFake{memTotal: "12884901888"}.install(t)
		c := doctorCheckParallelMemory(realMemDeps(t), context.Background(), docker, s, stats.MemoryPeaks{}, quickTimeouts)
		checkSizingRow(t, c, "")
		if !strings.Contains(c.Detail, "one after the other") {
			t.Errorf("detail = %q, want it to say the review and challenger run one after the other", c.Detail)
		}
		s.MaxParallelJobs = 1
		docker, _ = sizingFake{memTotal: "6442450944"}.install(t)
		c = doctorCheckParallelMemory(realMemDeps(t), context.Background(), docker, s, stats.MemoryPeaks{}, quickTimeouts)
		checkSizingRow(t, c, "")
		if !strings.Contains(c.Detail, "one after the other") {
			t.Errorf("one job: detail = %q", c.Detail)
		}
	})
	t.Run("no suggestion a challenger beside the review would still exceed", func(t *testing.T) {
		s := sessionconfig.DefaultSettings()
		s.MaxParallelJobs, s.SandboxMemory = 2, "4g"
		s.Roles = &sessionconfig.Roles{Challenger: &sessionconfig.RoleConfig{Model: "m"}}
		// 9.4 GiB: one job at 4g fits alone, but the review and the
		// challenger together (2 × 4g + 1.5 GiB) do not.
		docker, _ := sizingFake{memTotal: "10093173145"}.install(t)
		c := doctorCheckParallelMemory(realMemDeps(t), context.Background(), docker, s, stats.MemoryPeaks{}, quickTimeouts)
		if strings.Contains(c.Fix, "fit Docker's") {
			t.Errorf("fix = %q, want no suggestion that still warns", c.Fix)
		}
	})
	t.Run("a pinned Colima VM is named in the fix", func(t *testing.T) {
		s := sessionconfig.DefaultSettings()
		s.MaxParallelJobs, s.SandboxMemory, s.DockerContext = 4, "4g", "colima-buildgate"
		docker, _ := sizingFake{memTotal: "8589934592"}.install(t)
		c := doctorCheckParallelMemory(realMemDeps(t), context.Background(), docker, s, stats.MemoryPeaks{}, quickTimeouts)
		if !strings.Contains(c.Fix, "buildgate's VM colima-buildgate") || !strings.Contains(c.Fix, "colima start -p buildgate --memory <GiB> --activate=false") {
			t.Errorf("fix = %q", c.Fix)
		}
	})
	t.Run("docker failure", func(t *testing.T) {
		s := sessionconfig.DefaultSettings()
		s.MaxParallelJobs, s.SandboxMemory = 4, "4g"
		checkSizingRow(t, doctorCheckParallelMemory(realMemDeps(t), context.Background(), filepath.Join(t.TempDir(), "absent"), s, stats.MemoryPeaks{}, quickTimeouts), " info: ")
	})
	t.Run("hanging docker", func(t *testing.T) {
		s := sessionconfig.DefaultSettings()
		s.MaxParallelJobs, s.SandboxMemory = 4, "4g"
		docker, _ := sizingFake{hang: true}.install(t)
		start := time.Now()
		checkSizingRow(t, doctorCheckParallelMemory(realMemDeps(t), context.Background(), docker, s, stats.MemoryPeaks{}, sizingTimeouts{info: 100 * time.Millisecond}), "did not answer within 100ms")
		if time.Since(start) > 10*time.Second {
			t.Errorf("took %s", time.Since(start))
		}
	})
}

func TestDoctorCheckDockerDisk(t *testing.T) {
	df := func(availKiB string) string {
		return "Filesystem 1024-blocks Used Available Capacity Mounted on\noverlay 61255492 1000 " + availKiB + " 10% /"
	}
	const absent = "Unable to find image 'worker:1' locally"
	tests := []struct {
		name     string
		image    string
		jobs     int
		driver   string
		runOut   string
		status   int
		wantName string
		wantErr  string
	}{
		{"fits", "worker:1", 2, "", df("20971520"), 0, "Docker disk has room for 2 builds", ""},
		{"does not fit", "worker:1", 4, "", df("8388608"), 0, "", "has 8.0 GiB free and 4 builds at once need about 16.0 GiB"},
		{"one job needs 4 GiB", "worker:1", 1, "", df("3145728"), 0, "Docker disk has room for 1 build", "has 3.0 GiB free and 1 build at once"},
		{"zero jobs count as one", "worker:1", 0, "", df("5242880"), 0, "Docker disk has room for 1 build", ""},
		{"unparseable", "worker:1", 2, "", "garbage", 0, "", "parse df output"},
		{"bad column", "worker:1", 2, "", "h\noverlay 1 2 x 4 /", 0, "", "parse df available"},
		{"docker failure", "worker:1", 2, "", "boom", 1, "", "measure Docker's free disk"},
		{"absent image", "worker:1", 2, "", absent, 125, "", "the sandbox image is not present locally, so Docker's free disk was not measured (see the image row)"},
		{"no image", "", 2, "", "", 0, "", "no sandbox image is configured"},
		{"non-overlay driver", "worker:1", 2, "btrfs", df("1"), 0, "Docker disk has room for 2 builds (not measured: storage driver \"btrfs\" is not overlay2)", ""},
	}
	for _, tc := range tests {
		t.Run(tc.name, func(t *testing.T) {
			s := sessionconfig.DefaultSettings()
			s.MaxParallelJobs = tc.jobs
			docker, argv := sizingFake{driver: tc.driver, runOut: tc.runOut, runStatus: tc.status}.install(t)
			c := doctorCheckDockerDisk(context.Background(), docker, tc.image, s, quickTimeouts)
			checkSizingRow(t, c, tc.wantErr)
			if tc.wantName != "" && c.Name != tc.wantName {
				t.Errorf("name = %q, want %q", c.Name, tc.wantName)
			}
			got := readArgv(t, argv)
			switch tc.name {
			case "no image":
				if got != "" {
					t.Errorf("docker was called without an image: %q", got)
				}
			case "non-overlay driver":
				if strings.Contains(got, "run\n") {
					t.Errorf("a non-overlay driver must not run a container: %q", got)
				}
			default:
				wantRun := "run\n--rm\n--pull=never\n--network\nnone\n--read-only\n--cap-drop=ALL\n--security-opt=no-new-privileges\n--user\n65532\n--entrypoint\ndf\nworker:1\n-Pk\n/\n--\n"
				if want := "info\n--format\n{{.Driver}}\n--\n" + wantRun; got != want {
					t.Errorf("argv = %q, want %q", got, want)
				}
			}
		})
	}
	t.Run("hanging docker", func(t *testing.T) {
		docker, _ := sizingFake{hang: true}.install(t)
		start := time.Now()
		checkSizingRow(t, doctorCheckDockerDisk(context.Background(), docker, "worker:1", sessionconfig.DefaultSettings(), sizingTimeouts{info: 100 * time.Millisecond, run: 100 * time.Millisecond}), "did not answer within 100ms")
		if time.Since(start) > 10*time.Second {
			t.Errorf("took %s", time.Since(start))
		}
	})
}

// Both rows are advisory: a shortfall warns and never fails the doctor run.
func TestDoctorSizingRowsWarnNeverFail(t *testing.T) {
	s := sessionconfig.DefaultSettings()
	s.MaxParallelJobs, s.SandboxMemory = 4, "4g"
	docker, _ := sizingFake{memTotal: "8589934592", runOut: "h\noverlay 1 2 1024 4 /"}.install(t)
	checks := doctorDockerSizingChecksWith(realMemDeps(t), context.Background(), doctorInputs{sandboxDocker: docker, sandboxImage: "worker:1", settings: s}, quickTimeouts)
	var out strings.Builder
	if failed := runDoctorChecks(checks, &out); failed != 0 {
		t.Fatalf("failed = %d, want 0:\n%s", failed, out.String())
	}
	for _, want := range []string{"warn  memory limits: max_parallel_jobs 4 × sandbox_memory 4g", "warn  Docker disk has room for 4 builds"} {
		if !strings.Contains(out.String(), want) {
			t.Errorf("output missing %q:\n%s", want, out.String())
		}
	}
}

// The real `factoryd doctor` prints both rows.
func TestIntegrationDoctorPrintsTheDockerSizingRows(t *testing.T) {
	t.Parallel()
	docker, _ := sizingFake{memTotal: "8589934592", runOut: "h\noverlay 1 2 99999999 4 /"}.install(t)
	cmd := factorydCommand(t, "doctor", "-v", "-sandbox-image", "worker:1")
	cmd.Env = append(os.Environ(), isolatedSessionConfigEnv(t, "sandbox_docker: "+docker+"\nmax_parallel_jobs: 3\nsandbox_memory: 4g\n")...)
	out, _ := cmd.CombinedOutput()
	for _, want := range []string{"memory limits: max_parallel_jobs 3 × sandbox_memory 4g within Docker's memory", "Docker disk has room for 3 builds"} {
		if !strings.Contains(string(out), want) {
			t.Errorf("output lacks %q:\n%s", want, out)
		}
	}
}

func checkSizingRow(t *testing.T, c doctorCheck, wantErr string) {
	t.Helper()
	if wantErr == "" {
		if c.Err != nil {
			t.Fatalf("row = %q, want it to pass", c.Err)
		}
		return
	}
	if c.Err == nil || !strings.Contains(c.Err.Error(), wantErr) {
		t.Fatalf("err = %v, want it to contain %q", c.Err, wantErr)
	}
	if !c.Advisory {
		t.Errorf("row must be advisory, never a FAIL")
	}
}

// The rule is shared by doctor and the run input: together only where
// jobs × 2 × sandbox_memory fits, and never without a challenger or with an
// unparseable sandbox_memory.
func TestReviewAndChallengerTogetherRule(t *testing.T) {
	s := sessionconfig.DefaultSettings()
	s.MaxParallelJobs, s.SandboxMemory = 2, "4g"
	if reviewAndChallengerTogether(s, 1<<40) {
		t.Error("no challenger role: want false")
	}
	s.Roles = &sessionconfig.Roles{Challenger: &sessionconfig.RoleConfig{Model: "m"}}
	for total, want := range map[int64]bool{16 << 30: true, 16<<30 - 1: false, 0: false} {
		if got := reviewAndChallengerTogether(s, total); got != want {
			t.Errorf("memTotal %d: got %v, want %v", total, got, want)
		}
	}
	s.SandboxMemory = "lots"
	if reviewAndChallengerTogether(s, 1<<40) {
		t.Error("unparseable sandbox_memory: want false")
	}
}

// The memory row shows what buildgate measured beside the limits, and
// suggests a smaller sandbox_memory only from 20 readings that leave it room.
func TestDoctorCheckParallelMemoryShowsMeasuredSandboxes(t *testing.T) {
	const gib = 1 << 30
	tests := []struct {
		name       string
		peaks      stats.MemoryPeaks
		memory     string
		wantDetail string
	}{
		{"no readings", stats.MemoryPeaks{}, "4g", ""},
		{"five readings, no suggestion", stats.MemoryPeaks{Launches: 5, P90Bytes: gib, MaxBytes: 1.5 * gib}, "4g", "measured: max 1.5 GiB, p90 1.0 GiB over 5 sandboxes (page cache included)"},
		// 1.48 GiB × 5/4 = 1.85 GiB, rounded up to 2 GiB.
		{"twenty-five readings suggest 2g", stats.MemoryPeaks{Launches: 25, P90Bytes: gib, MaxBytes: 1589137900}, "4g", "measured: max 1.5 GiB, p90 1.0 GiB over 25 sandboxes (page cache included); sandbox_memory: 2g covers every measured sandbox with a quarter to spare"},
		// 3.9 GiB × 5/4 is above the configured 4 GiB.
		{"near the limit, no suggestion", stats.MemoryPeaks{Launches: 25, P90Bytes: 3 * gib, MaxBytes: 4187593114}, "4g", "measured: max 3.9 GiB, p90 3.0 GiB over 25 sandboxes (page cache included)"},
		// 0.1 GiB × 5/4 rounds up to 512 MiB, floored at 1 GiB; 1536m configured.
		{"floor of 1g", stats.MemoryPeaks{Launches: 30, P90Bytes: 100 << 20, MaxBytes: 100 << 20}, "1536m", "measured: max 0.1 GiB, p90 0.1 GiB over 30 sandboxes (page cache included); sandbox_memory: 1g covers every measured sandbox with a quarter to spare"},
		// 1.2 GiB × 5/4 = 1.5 GiB, which is a whole number of 512 MiB steps.
		{"half-gig step", stats.MemoryPeaks{Launches: 30, P90Bytes: gib, MaxBytes: 1288490189}, "4g", "measured: max 1.2 GiB, p90 1.0 GiB over 30 sandboxes (page cache included); sandbox_memory: 1536m covers every measured sandbox with a quarter to spare"},
	}
	for _, tc := range tests {
		t.Run(tc.name, func(t *testing.T) {
			s := sessionconfig.DefaultSettings()
			s.MaxParallelJobs, s.SandboxMemory = 2, tc.memory
			docker, _ := sizingFake{memTotal: "34359738368"}.install(t)
			c := doctorCheckParallelMemory(realMemDeps(t), context.Background(), docker, s, tc.peaks, quickTimeouts)
			checkSizingRow(t, c, "")
			if c.Detail != tc.wantDetail {
				t.Errorf("detail = %q, want %q", c.Detail, tc.wantDetail)
			}
		})
	}
	t.Run("a warning carries the clause and the suggestion", func(t *testing.T) {
		s := sessionconfig.DefaultSettings()
		s.MaxParallelJobs, s.SandboxMemory = 4, "4g"
		docker, _ := sizingFake{memTotal: "8589934592"}.install(t)
		c := doctorCheckParallelMemory(realMemDeps(t), context.Background(), docker, s, stats.MemoryPeaks{Launches: 25, P90Bytes: gib, MaxBytes: 1589137900}, quickTimeouts)
		checkSizingRow(t, c, "kernel would OOM-kill one; measured: max 1.5 GiB, p90 1.0 GiB over 25 sandboxes (page cache included)")
		if !strings.HasSuffix(c.Fix, "; sandbox_memory: 2g covers every measured sandbox with a quarter to spare") {
			t.Errorf("fix = %q", c.Fix)
		}
	})
}
