package main

import (
	"errors"
	"path/filepath"
	"strings"
	"testing"
	"time"

	"buildgate/internal/meter"
	"buildgate/internal/sessionconfig"
)

func expiredCodexRouteSettings(t *testing.T) sessionconfig.Settings {
	t.Helper()
	authFile := writeCodexAuthFile(t, t.TempDir(), map[string]any{
		"auth_mode": "chatgpt",
		"tokens": map[string]any{
			"access_token": fakeCodexJWT(t, time.Now().Add(-time.Hour)),
			"account_id":   "acct-123",
		},
	})
	settings := sessionconfig.DefaultSettings()
	settings.Routes = map[string]sessionconfig.Route{
		"codex": {CredentialMode: meter.CredentialModeChatGPTCodex, CodexAuthFile: authFile},
	}
	settings.Models = map[string]sessionconfig.Model{
		"gpt-5.6-luna": {ID: "gpt-5.6-luna", Routes: []string{"codex"}},
	}
	settings.Roles = &sessionconfig.Roles{
		Execution: &sessionconfig.RoleConfig{Model: "gpt-5.6-luna"},
		Review:    &sessionconfig.RoleConfig{Model: "gpt-5.6-luna"},
	}
	return settings
}

// A baseline check calls no model: a route whose credential does not resolve
// (an expired codex login) neither refuses it nor leaves it a relay policy
// (so its sandboxes launch with no route), while an ordinary run on the same
// settings is refused at route selection.
func TestBaselineCheckSelectsNoModelRoute(t *testing.T) {
	settings := expiredCodexRouteSettings(t)
	repo, _ := onboardedRepo(t)
	data := filepath.Join(t.TempDir(), "data")

	check := baselineRunFor(t, "-baseline-check", "-workspace", repo, "-data-dir", data)
	check.settings = settings
	if err := check.prepareBaselineCheck(); err != nil {
		t.Fatal(err)
	}
	defer check.runDeferred()
	err := check.resolveModelRoutes(false)
	if err != nil && strings.Contains(err.Error(), "roles.") {
		t.Fatalf("the baseline check was refused over a model route: %v", err)
	}
	if check.relayNeededForExecution || check.execSelection != nil || check.reviewSelection != nil || check.challengerSelection != nil || check.relayPolicy != nil {
		t.Errorf("the baseline check selected a route: relay needed=%v exec=%v review=%v challenger=%v policy=%v",
			check.relayNeededForExecution, check.execSelection, check.reviewSelection, check.challengerSelection, check.relayPolicy)
	}

	build := baselineRunFor(t, "-workspace", repo, "-data-dir", data)
	build.settings = settings
	build.executionModel, build.executionHarness, build.executionThinkingChoice = build.rf.executionModel, build.rf.executionHarness, build.rf.executionThinking
	if err := build.resolveModelRoutes(false); err == nil || !strings.Contains(err.Error(), "roles.execution") {
		t.Fatalf("an ordinary run on the same settings: err = %v, want a roles.execution route refusal", err)
	}
}

// doctor -target-repo runs the baseline check when only model route rows
// failed (the check calls no model), and still skips it for any other failure.
func TestDoctorBaselineCheckIgnoresRouteRowFailures(t *testing.T) {
	routeFail := doctorCheck{Name: "route codex", Err: errors.New("credential did not resolve"), ModelRoute: true}
	dockerFail := doctorCheck{Name: "docker daemon reachable", Err: errors.New("down")}
	warn := doctorCheck{Name: "advisory", Err: errors.New("hint"), Advisory: true}
	ran := false
	in := doctorInputs{targetRepo: "/repo", baselineCheck: func(string) error { ran = true; return nil }}

	if got := doctorChecksFailedOutsideRoutes([]doctorCheck{routeFail, warn, {Name: "ok"}}); got != 0 {
		t.Fatalf("failures outside routes with only a route failing = %d, want 0", got)
	}
	if c := doctorCheckBaseline(in, doctorChecksFailedOutsideRoutes([]doctorCheck{routeFail})); !ran || c.Err != nil {
		t.Fatalf("only a route row failed: ran=%v row=%+v, want the check to run and pass", ran, c)
	}
	ran = false
	if c := doctorCheckBaseline(in, doctorChecksFailedOutsideRoutes([]doctorCheck{routeFail, dockerFail})); ran || c.Err == nil {
		t.Fatalf("a docker row failed too: ran=%v row=%+v, want skipped", ran, c)
	}
}

// doctorChecksFor marks every row of the route checks, so a real expired
// credential is one of them.
func TestDoctorMarksRouteRowsForTheBaselineCheck(t *testing.T) {
	repo, _ := onboardedRepo(t)
	in := doctorTargetRepoInputs(repo, fakeDockerMemTotal(t, "8589934592"))
	in.settings = expiredCodexRouteSettings(t)
	marked := false
	for _, c := range doctorChecksFor(t.Context(), in) {
		if c.ModelRoute && c.Err != nil && !c.Advisory && strings.Contains(c.Name, "route selection") {
			marked = true
		}
	}
	if !marked {
		t.Error("the failed route-selection row is not marked ModelRoute")
	}
}
