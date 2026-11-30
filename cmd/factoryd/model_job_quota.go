package main

import (
	"errors"

	"buildgate/internal/run"
	"buildgate/internal/runner"
	"buildgate/internal/sandbox"
	"buildgate/internal/unresolved"
)

// withProviderQuota is err, a model job's failure, with a
// sandbox.ProviderQuotaError in its chain when the meter's record of the
// job's launch (res.RelayCalls) says the model provider refused its requests
// with its own limit (run.ModelRouteCause provider_quota): the route the
// launch used and the times the provider gave, as the meter recorded them.
// nil stays nil, and any other failure is returned unchanged. The job's log
// and err's wording are never read.
func withProviderQuota(err error, res runner.Result) error {
	if err == nil {
		return nil
	}
	calls := res.RelayCalls
	if run.ModelRouteCause(&calls) != unresolved.ProviderQuota {
		return err
	}
	return sandbox.ProviderQuotaError{Route: res.RelayRoute, RetryAt: calls.RetryAt, ResetAt: run.QuotaResetAt(&calls), Err: err}
}

// requestJobExitError is a model job's failure after its script ran:
// requestJobExitReason's line, with withProviderQuota's fact when the meter
// says the provider's limit refused it.
func requestJobExitError(scriptName string, res runner.Result, exitCode int, extraFact string) error {
	return withProviderQuota(errors.New(requestJobExitReason(scriptName, exitCode, extraFact, res.LogPath)), res)
}
