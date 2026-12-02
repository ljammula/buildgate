package main

import (
	"errors"
	"strings"
	"testing"

	"buildgate/internal/meter"
	"buildgate/internal/runner"
	"buildgate/internal/sandbox"
)

// A model job's failure carries the provider-quota fact only when the
// meter's record of its launch says the provider's limit refused it, with
// the route and the times from that record; any other record leaves the
// failure as it was.
func TestWithProviderQuotaReadsTheMetersRecordOnly(t *testing.T) {
	failure := errors.New("draft_spec.py exited 2")
	limited := meter.Calls{RateLimited: 3, RefusedAtEnd: 3, RefusedAtEndBy: meter.RefusedByProviderLimit, RetryAt: "2026-11-29T20:00:00Z", RefusedAtEndRetryAt: "2026-11-29T21:00:00Z"}
	cases := []struct {
		name  string
		calls meter.Calls
		quota bool
	}{
		{"the provider's limit refused every request", limited, true},
		{"the provider's limit from some point on", meter.Calls{Answered: 4, RateLimited: 2, RefusedAtEnd: 2, RefusedAtEndBy: meter.RefusedByProviderLimit}, true},
		{"a route that never answered (model_unavailable)", meter.Calls{Unanswered: 3}, false},
		{"the meter refused (meter_denied)", meter.Calls{DeniedBudget: 2, RefusedAtEnd: 2, RefusedAtEndBy: meter.RefusedByMeter}, false},
		{"a served job that failed on its own", meter.Calls{Answered: 9}, false},
		{"a 429 the job got past", meter.Calls{Answered: 9, RateLimited: 1}, false},
		{"no model request", meter.Calls{}, false},
		{"a ledger that cannot say", meter.Calls{RateLimited: 3, Legacy: true}, false},
	}
	for _, tc := range cases {
		t.Run(tc.name, func(t *testing.T) {
			err := withProviderQuota(failure, runner.Result{RelayRoute: "codex", RelayCalls: tc.calls})
			var quota sandbox.ProviderQuotaError
			if got := errors.As(err, &quota); got != tc.quota {
				t.Fatalf("ProviderQuotaError in the chain = %t, want %t (err %v)", got, tc.quota, err)
			}
			if !errors.Is(err, failure) || err.Error() != failure.Error() {
				t.Errorf("err = %v, want the job's failure kept in the chain with its message", err)
			}
			if tc.quota && quota.Route != "codex" {
				t.Errorf("Route = %q, want the launch's route", quota.Route)
			}
		})
	}
	err := withProviderQuota(failure, runner.Result{RelayRoute: "codex", RelayCalls: limited})
	var quota sandbox.ProviderQuotaError
	if !errors.As(err, &quota) || quota.RetryAt != limited.RetryAt || quota.ResetAt != limited.RefusedAtEndRetryAt {
		t.Errorf("quota = %+v, want the meter's retry and reset times", quota)
	}
	if withProviderQuota(nil, runner.Result{RelayCalls: limited}) != nil {
		t.Error("a job that did not fail was given a failure")
	}
}

// A job whose script exited non-zero says its exit and log as before, and
// carries the quota fact from the meter, not from the log's words.
func TestRequestJobExitErrorCarriesTheQuotaFact(t *testing.T) {
	limited := meter.Calls{RateLimited: 1, RefusedAtEnd: 1, RefusedAtEndBy: meter.RefusedByProviderLimit, RefusedAtEndRetryAt: "2026-11-29T21:00:00Z"}
	err := requestJobExitError("draft_spec.py", runner.Result{LogPath: "/nonexistent/draft_spec.log", RelayRoute: "codex", RelayCalls: limited}, 2, "")
	var quota sandbox.ProviderQuotaError
	if !errors.As(err, &quota) || quota.ResetAt != limited.RefusedAtEndRetryAt {
		t.Fatalf("err = %v, want a ProviderQuotaError with the reset", err)
	}
	if !strings.HasPrefix(err.Error(), "draft_spec.py exited 2") {
		t.Errorf("message = %q, want the exit reason", err.Error())
	}
	if err := requestJobExitError("draft_spec.py", runner.Result{LogPath: "/nonexistent/draft_spec.log", RelayCalls: meter.Calls{Answered: 3}}, 2, ""); errors.As(err, &quota) {
		t.Errorf("a served job's exit carries the quota fact: %v", err)
	}
}
