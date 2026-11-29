package main

import (
	"fmt"
	"io"

	"buildgate/internal/hostcontrol"
	"buildgate/internal/sessionconfig"
)

// limitsStep is the granularity of a sized sandbox_memory.
const limitsStep = 512 << 20

// minSizedSandboxMemory is the smallest sandbox_memory fittingLimits names:
// below it a typical Go build (peak about 1.3 GiB, page cache included) no
// longer fits.
const minSizedSandboxMemory = 1 << 30

// fittingLimits is the max_parallel_jobs and sandbox_memory (bytes) that fit
// a Docker with total bytes of memory beside dockerInfraReserve, as doctor's
// memory-limits row counts them: the defaults when they fit; else one job
// whose limit is what is left, in 512 MiB steps, from 1 GiB up to the default
// limit. Dropping to one job before lowering the limit keeps the default
// ceiling a large Go build with -race needs. fits is false when even the
// smallest limit leaves no room.
func fittingLimits(total int64) (jobs int, each int64, fits bool) {
	defaults := sessionconfig.DefaultSettings()
	each, err := sandboxMemoryBytes(defaults.SandboxMemory)
	if err != nil {
		return 0, 0, false
	}
	jobs = defaults.MaxParallelJobs
	if int64(jobs)*each+dockerInfraReserve <= total {
		return jobs, each, true
	}
	left := (total - dockerInfraReserve) / limitsStep * limitsStep
	if left < minSizedSandboxMemory {
		return 0, 0, false
	}
	return 1, min(each, left), true
}

// formatSandboxMemory writes bytes in sandbox_memory's syntax: "2g" for a
// whole number of GiB, else "2560m".
func formatSandboxMemory(bytes int64) string {
	if bytes%(1<<30) == 0 {
		return fmt.Sprintf("%dg", bytes>>30)
	}
	return fmt.Sprintf("%dm", bytes>>20)
}

// vmGuestMemory estimates the memory Docker reports inside a Colima VM of
// vmBytes: the guest kernel keeps 0.2 to 0.45 GiB of it (measured on 4, 12
// and 16 GiB VMs), so a thirty-second is counted. Sizing rounds the limit down
// to 512 MiB, which absorbs the difference on a small VM.
func vmGuestMemory(vmBytes int64) int64 { return vmBytes - vmBytes/32 }

// newConfigLimits is the max_parallel_jobs and sandbox_memory a session
// config written on this machine states when the defaults would not fit the
// Docker VM buildgate creates for it (docker_context pins colima-buildgate,
// sized by hostcontrol.SizeVM): on a 16 GiB Mac's 4 GiB VM, one job with a
// smaller limit, so doctor does not warn on day one and a build's limit sits
// below the VM instead of the kernel choosing what to kill. ok is false when
// the defaults fit, buildgate does not own the VM, or the Mac's memory cannot
// be read; the config then states neither and the defaults apply.
func newConfigLimits(dp *deps, goos string) (jobs int, memory string, ok bool) {
	if newConfigDockerContext(dp, goos) != hostcontrol.DockerVMContext {
		return 0, "", false
	}
	hostMemory, cpus, err := dp.HostResources()
	if err != nil || hostMemory == 0 {
		return 0, "", false
	}
	vm := int64(hostcontrol.SizeVM(hostMemory, cpus).MemoryGiB) << 30
	jobs, each, fits := fittingLimits(vmGuestMemory(vm))
	defaults := sessionconfig.DefaultSettings()
	if !fits || (jobs == defaults.MaxParallelJobs && formatSandboxMemory(each) == defaults.SandboxMemory) {
		return 0, "", false
	}
	return jobs, formatSandboxMemory(each), true
}

// newConfigLimitsText is newConfigLimits as session-config lines with a
// comment, "" when the config states neither.
func newConfigLimitsText(dp *deps, goos string) string {
	jobs, memory, ok := newConfigLimits(dp, goos)
	if !ok {
		return ""
	}
	return fmt.Sprintf("\n# Sized for the Docker VM buildgate creates on this Mac; raise both with the VM's memory.\nmax_parallel_jobs: %d\nsandbox_memory: %s\n", jobs, memory)
}

// applyNewConfigLimits states newConfigLimits in cfg, a config quickstart is
// about to write, unless it already states either key, and says so on w.
func applyNewConfigLimits(dp *deps, cfg *sessionconfig.Config, w io.Writer, goos string) {
	jobs, memory, ok := newConfigLimits(dp, goos)
	if !ok || cfg.MaxParallelJobs != nil || cfg.SandboxMemory != nil {
		return
	}
	cfg.MaxParallelJobs, cfg.SandboxMemory = &jobs, &memory
	fmt.Fprintf(w, "Sized for this Mac's Docker VM: max_parallel_jobs %d, sandbox_memory %s.\n", jobs, memory)
}
