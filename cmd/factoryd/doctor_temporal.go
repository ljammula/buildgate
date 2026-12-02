package main

import (
	"context"
	"errors"
	"flag"
	"fmt"
	"io"
	"os"

	"go.temporal.io/sdk/client"

	"buildgate/internal/hostcontrol"
)

// doctorRegisterForceFlag registers -force directly on doctor's FlagSet, like
// the other flags added after newDoctorFlags' return tuple.
func doctorRegisterForceFlag(flags *flag.FlagSet) *bool {
	return flags.Bool("force", false, "With -fix, remove the retired Docker Temporal even while a build runs: that build ends in resume_review.")
}

// doctorCheckTemporal reports whether the pinned Temporal server answers at
// its default address. Not reachable fails the check: builds run only on
// Temporal. So does another server version there (a dev server of the
// operator's). With fix it removes the containers of the retired Docker
// stack, running or stopped (refused while a build runs, unless force),
// then calls temporal.ensure, which installs the pinned CLI and starts it
// under the service manager, and prints the outcome to w.
func doctorCheckTemporal(dp *deps, ctx context.Context, fix, force bool, w io.Writer) doctorCheck {
	addr := client.DefaultHostPort
	name := fmt.Sprintf("Temporal (%s)", addr)
	ok := doctorCheck{Name: name, Detail: "server " + hostcontrol.TemporalPinnedServerVersion}
	if fix {
		if refused, err := retireLegacyTemporal(ctx, dp, force, w); err != nil {
			check := doctorCheck{Name: name, Err: err}
			if refused {
				check.Fix = "wait for the builds to finish, then run `factoryd doctor -fix` again; `factoryd doctor -fix -force` removes it now and those builds end in resume_review"
			}
			return check
		}
	}
	var wrong error
	if dp.temporal.healthy(ctx, addr) == nil {
		if wrong = hostcontrol.CheckTemporalServer(dp, ctx, addr); wrong == nil {
			return ok
		}
	}
	if fix && dp.temporal.ensure(ctx, w) != "" {
		return ok
	}
	fixText := "run `factoryd doctor -fix` to install and start it; FACTORYD_AUTOSTART=0 disables the automatic start"
	if dir, err := hostcontrol.TemporalStackPath(); err == nil {
		fixText += "; if it keeps failing, read " + hostcontrol.TemporalLogPath(dir) + " (another process on port 7233 or 8233, or a database file the server cannot open, are the usual causes: `lsof -nP -iTCP:7233 -sTCP:LISTEN`)"
	}
	if wrong != nil {
		return doctorCheck{Name: name, Err: wrong, Fix: fixText}
	}
	return doctorCheck{Name: name, Err: errors.New("not reachable; builds need Temporal"), Fix: fixText}
}

// doctorTemporalHostChecks are the advisory rows about a Temporal that
// answers: whether a service manager runs it (a detached one does not come
// back after a crash or a reboot) and whether its database is on a local
// filesystem (SQLite's locking is not reliable over a network one).
func doctorTemporalHostChecks(dp *deps, ctx context.Context) []doctorCheck {
	// Rows about our own server: another one answering has its row above.
	if dp.temporal.healthy(ctx, client.DefaultHostPort) != nil || hostcontrol.CheckTemporalServer(dp, ctx, client.DefaultHostPort) != nil {
		return nil
	}
	var checks []doctorCheck
	if !hostcontrol.TemporalSupervised(dp) {
		checks = append(checks, doctorCheck{
			Name:     "Temporal is supervised",
			Err:      errors.New("Temporal is not supervised: it will not come back after a crash or reboot"),
			Fix:      "stop it with `factoryd stop -all`, then `factoryd doctor -fix` installs it as a launchd or systemd user service (needs a login session with a user service manager)",
			Advisory: true,
		})
	}
	dir, err := hostcontrol.TemporalStackPath()
	if err != nil {
		return checks
	}
	if local, fs, err := hostcontrol.TemporalDBLocal(dir); err == nil && !local {
		checks = append(checks, doctorCheck{
			Name:     "Temporal's database is on a local disk",
			Err:      fmt.Errorf("%s is on a %s filesystem: SQLite's file locking is not reliable there", dir, fs),
			Fix:      "move ~/.config/factoryd to a local disk, or set XDG_CONFIG_HOME to one",
			Advisory: true,
		})
	}
	return checks
}

// doctorTemporalRows are Temporal's rows of a doctor report: its own row (the
// one -fix already settled, when it ran) and the host rows. An explicit
// -temporal-address has its own reachability check instead.
func doctorTemporalRows(dp *deps, explicitAddress bool, fixed *doctorCheck) []doctorCheck {
	if explicitAddress {
		return nil
	}
	ctx := context.Background()
	row := fixed
	if row == nil {
		check := doctorCheckTemporal(dp, ctx, false, false, os.Stdout)
		row = &check
	}
	return append([]doctorCheck{*row}, doctorTemporalHostChecks(dp, ctx)...)
}
