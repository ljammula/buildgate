package main

import (
	"bytes"
	"os"
	"path/filepath"
	"strings"
	"testing"

	"buildgate/internal/sessionconfig"
)

func TestFittingLimits(t *testing.T) {
	const gib = int64(1) << 30
	tests := []struct {
		name     string
		total    int64
		wantJobs int
		wantEach string
		wantFits bool
	}{
		{"the defaults fit", 10 * gib, 2, "4g", true},
		{"one job keeps the default limit", 7 * gib, 1, "4g", true},
		{"one job gets what is left, in 512 MiB steps", 3*gib + 3*gib/4, 1, "2g", true},
		{"a 4 GiB Docker", 4 * gib, 1, "2560m", true},
		{"nothing fits", 2 * gib, 0, "", false},
	}
	for _, tc := range tests {
		t.Run(tc.name, func(t *testing.T) {
			jobs, each, fits := fittingLimits(tc.total)
			got := ""
			if fits {
				got = formatSandboxMemory(each)
			}
			if jobs != tc.wantJobs || got != tc.wantEach || fits != tc.wantFits {
				t.Errorf("fittingLimits(%d) = %d, %q, %v; want %d, %q, %v", tc.total, jobs, got, fits, tc.wantJobs, tc.wantEach, tc.wantFits)
			}
		})
	}
}

func TestNewConfigLimitsSizeForTheVMBuildgateCreates(t *testing.T) {
	const gib = uint64(1) << 30
	tests := []struct {
		name       string
		hostMemory uint64
		wantJobs   int
		wantMemory string
		wantOK     bool
	}{
		// SizeVM: a 4 GiB VM; Docker sees about 3.75 GiB of it.
		{"16 GiB laptop", 16 * gib, 1, "2g", true},
		{"32 GiB laptop", 32 * gib, 1, "2g", true},
		// An 8 GiB VM holds one job at the default limit.
		{"64 GiB Mac", 64 * gib, 1, "4g", true},
		// A 12 GiB VM holds the defaults: the config states neither.
		{"96 GiB Mac", 96 * gib, 0, "", false},
	}
	for _, tc := range tests {
		t.Run(tc.name, func(t *testing.T) {
			dp := newTestDeps(t)
			withFakeColima(t, dp)
			fakeHostOf(dp).hostResourcesFn = func() (uint64, int, error) { return tc.hostMemory, 10, nil }
			jobs, memory, ok := newConfigLimits(dp, "darwin")
			if jobs != tc.wantJobs || memory != tc.wantMemory || ok != tc.wantOK {
				t.Errorf("newConfigLimits = %d, %q, %v; want %d, %q, %v", jobs, memory, ok, tc.wantJobs, tc.wantMemory, tc.wantOK)
			}
			text := initConfigText(dp, "darwin")
			if tc.wantOK != strings.Contains(text, "\nmax_parallel_jobs: ") {
				t.Errorf("init-config text states limits = %v, want %v:\n%s", !tc.wantOK, tc.wantOK, text)
			}
			if !tc.wantOK {
				return
			}
			path := filepath.Join(t.TempDir(), "config.yml")
			if err := os.WriteFile(path, []byte(text), 0o600); err != nil {
				t.Fatal(err)
			}
			cfg, err := sessionconfig.Load(path)
			if err != nil {
				t.Fatalf("init-config text does not parse: %v", err)
			}
			if cfg.MaxParallelJobs == nil || *cfg.MaxParallelJobs != tc.wantJobs || cfg.SandboxMemory == nil || *cfg.SandboxMemory != tc.wantMemory {
				t.Errorf("init-config text limits = %v, %v", cfg.MaxParallelJobs, cfg.SandboxMemory)
			}
		})
	}
	t.Run("not buildgate's VM", func(t *testing.T) {
		dp := newTestDeps(t)
		fakeHostOf(dp).hostResourcesFn = func() (uint64, int, error) { return 16 * gib, 10, nil }
		if _, _, ok := newConfigLimits(dp, "linux"); ok {
			t.Error("linux: limits stated for a VM buildgate does not create")
		}
	})
}

func TestApplyNewConfigLimitsKeepsWhatTheConfigStates(t *testing.T) {
	dp := newTestDeps(t)
	withFakeColima(t, dp)
	fakeHostOf(dp).hostResourcesFn = func() (uint64, int, error) { return 16 << 30, 10, nil }
	var out bytes.Buffer
	cfg := &sessionconfig.Config{}
	applyNewConfigLimits(dp, cfg, &out, "darwin")
	if cfg.MaxParallelJobs == nil || *cfg.MaxParallelJobs != 1 || cfg.SandboxMemory == nil || *cfg.SandboxMemory != "2g" {
		t.Fatalf("limits = %v, %v", cfg.MaxParallelJobs, cfg.SandboxMemory)
	}
	if !strings.Contains(out.String(), "max_parallel_jobs 1, sandbox_memory 2g") {
		t.Errorf("output = %q", out.String())
	}
	three := 3
	cfg = &sessionconfig.Config{MaxParallelJobs: &three}
	applyNewConfigLimits(dp, cfg, &out, "darwin")
	if *cfg.MaxParallelJobs != 3 || cfg.SandboxMemory != nil {
		t.Errorf("a stated max_parallel_jobs was changed: %v, %v", *cfg.MaxParallelJobs, cfg.SandboxMemory)
	}
}
