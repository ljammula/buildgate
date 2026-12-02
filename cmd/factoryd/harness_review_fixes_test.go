package main

import (
	"strings"
	"testing"

	"buildgate/internal/harness"
	"buildgate/internal/sessionconfig"
)

// TestDoctorHarnessProbeArgsAreHardened: the in-image probe is launched like a
// real worker and like the mount-visibility probe (PR #163).
func TestDoctorHarnessProbeArgsAreHardened(t *testing.T) {
	d := mustHarness(t, "codex")
	got := strings.Join(doctorHarnessProbeArgs("img@sha256:aa", d), " ")
	for _, want := range []string{
		"--network none", "--user ", "--entrypoint /bin/sh", "--tmpfs /home/worker:",
		"--read-only", "--cap-drop=ALL", "img@sha256:aa -c codex --version",
	} {
		if !strings.Contains(got, want) {
			t.Errorf("probe argv = %q, missing %q", got, want)
		}
	}
	if strings.Contains(strings.Join(doctorHarnessProbeArgs("img", mustHarness(t, "pi")), " "), "--env") {
		t.Error("pi probe carries an --env it has no WorkerEnv for")
	}
}

func mustHarness(t *testing.T, name string) harness.Descriptor {
	t.Helper()
	d, err := harness.Lookup(name)
	if err != nil {
		t.Fatal(err)
	}
	return d
}

// allowedCodexSettings runs every role on pi by default but lets
// execution be switched to codex per request.
func allowedCodexSettings() sessionconfig.Settings {
	s := routesModeExecutionOnlySettings()
	s.Roles.Execution.Harness = "pi"
	s.Roles.Execution.AllowedHarnesses = []string{"pi", "codex"}
	return s
}

// TestDoctorProbesEveryAllowedHarness: a role whose DEFAULT harness is pi but
// whose allowed_harnesses include codex has both probed in the image.
func TestDoctorProbesEveryAllowedHarness(t *testing.T) {
	sets, _ := harnessRoleSets(allowedCodexSettings())
	var distinct []string
	for _, d := range doctorDistinctHarnesses(sets) {
		distinct = append(distinct, d.Name)
	}
	if strings.Join(distinct, ",") != "codex,pi" {
		t.Errorf("doctorDistinctHarnesses = %v, want every harness a role can resolve to", distinct)
	}
}

// TestResolveRunHarnessesReviewNeverTakesTheExecutionChoice: resolveRunHarnesses
// is what run_ticket.go feeds into the build argv (execution) and every review
// job's argv/ReviewHarness (review). With no roles.review, a per-run
// -execution-harness pick reaches only the execution jobs; review keeps the
// execution role's configured harness.
func TestResolveRunHarnessesReviewNeverTakesTheExecutionChoice(t *testing.T) {
	s := allowedCodexSettings()
	exec, review, err := resolveRunHarnesses(s, "codex")
	if err != nil || exec != "codex" || review != "pi" {
		t.Fatalf("resolveRunHarnesses(choice codex) = %q, %q, %v, want execution codex, review pi (the configured execution harness)", exec, review, err)
	}
	exec, review, err = resolveRunHarnesses(s, "")
	if err != nil || exec != "pi" || review != "pi" {
		t.Fatalf("resolveRunHarnesses(no choice) = %q, %q, %v, want pi, pi", exec, review, err)
	}
	if _, _, err := resolveRunHarnesses(s, "copilot"); err == nil {
		t.Error("a choice outside allowed_harnesses was accepted")
	}
	// A configured review role wins, still untouched by the choice.
	s.Roles.Review = &sessionconfig.RoleConfig{Model: "luna", Harness: "codex", AllowSharedModel: true}
	if _, review, _ := resolveRunHarnesses(s, "pi"); review != "codex" {
		t.Errorf("review with roles.review = %q, want codex", review)
	}
}
