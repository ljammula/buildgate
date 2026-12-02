package main

import (
	"fmt"
	"io"
	"sort"
	"strings"
	"text/tabwriter"

	"buildgate/internal/sanitize"
	"buildgate/internal/timereport"
)

// statsRequest implements `factoryd stats -request <id>`: where one request's
// time went. It reads the request, its runs' progress feeds and its wait log.
func statsRequest(w io.Writer, dataDir, id string, asJSON bool) error {
	rep, err := timereport.Compute(dataDir, id)
	if err != nil {
		return fmt.Errorf("time report for request %q: %w", id, err)
	}
	if asJSON {
		return encodeJSON(w, rep)
	}
	printRequestTime(w, rep)
	return nil
}

// minutes prints seconds as minutes with one decimal.
func minutes(seconds float64) string { return fmt.Sprintf("%.1f", seconds/60) }

// statsRequests implements `-request a,b,c`: one request prints in full; several
// print one summary row each and the medians. ids are already resolved.
func statsRequests(w io.Writer, dataDir string, ids []string, asJSON bool) error {
	if len(ids) == 1 {
		return statsRequest(w, dataDir, ids[0], asJSON)
	}
	reps := make([]*timereport.Report, 0, len(ids))
	for _, id := range ids {
		rep, err := timereport.Compute(dataDir, id)
		if err != nil {
			return fmt.Errorf("time report for request %q: %w", id, err)
		}
		reps = append(reps, rep)
	}
	if asJSON {
		return encodeJSON(w, reps)
	}
	printRequestSummaries(w, reps)
	return nil
}

// printRequestSummaries prints one row per request (its span from first phase to
// last ended one, factory and person minutes, minutes per state) and the median
// of every column over the requests.
func printRequestSummaries(w io.Writer, reps []*timereport.Report) {
	sums := make([]timereport.PhaseSummary, len(reps))
	var states []string
	seen := map[string]bool{}
	for i, rep := range reps {
		sums[i] = timereport.Summarise(rep)
		for _, p := range rep.Phases {
			if !seen[p.State] {
				seen[p.State] = true
				states = append(states, p.State)
			}
		}
	}
	sort.Strings(states)
	tw := tabwriter.NewWriter(w, 0, 4, 2, ' ', 0)
	head := "REQUEST\tSTATE\tSPAN MIN\tFACTORY MIN\tPERSON MIN"
	for _, st := range states {
		head += "\t" + strings.ToUpper(st) + " MIN"
	}
	fmt.Fprintln(tw, head)
	for _, s := range sums {
		row := fmt.Sprintf("%s\t%s\t%s\t%s\t%s", sanitize.Line(s.RequestID), sanitize.Line(s.State), minutes(s.Span), minutes(s.Factory), minutes(s.Person))
		for _, st := range states {
			row += "\t" + minutes(s.ByState[st])
		}
		fmt.Fprintln(tw, row)
	}
	col := func(f func(timereport.PhaseSummary) float64) string {
		vs := make([]float64, len(sums))
		for i, s := range sums {
			vs[i] = f(s)
		}
		return minutes(timereport.Median(vs))
	}
	row := fmt.Sprintf("median\t\t%s\t%s\t%s",
		col(func(s timereport.PhaseSummary) float64 { return s.Span }),
		col(func(s timereport.PhaseSummary) float64 { return s.Factory }),
		col(func(s timereport.PhaseSummary) float64 { return s.Person }))
	for _, st := range states {
		row += "\t" + col(func(s timereport.PhaseSummary) float64 { return s.ByState[st] })
	}
	fmt.Fprintln(tw, row)
	tw.Flush()
}

func printRequestTime(w io.Writer, rep *timereport.Report) {
	fmt.Fprintf(w, "request %s (%s)\n", sanitize.Line(rep.RequestID), sanitize.Line(rep.State))
	printPhases(w, rep)
	for _, t := range rep.Tickets {
		fmt.Fprintf(w, "\nticket %d\n", t.Index)
		tw := tabwriter.NewWriter(w, 0, 4, 2, ' ', 0)
		fmt.Fprintln(tw, "RUN\tSTATE\tWALL MIN\tLOCK WAIT MIN\tSTAGES (MIN)\tRUN ID")
		for _, r := range t.Runs {
			fmt.Fprintf(tw, "%s\t%s\t%s\t%s\t%s\t%s\n", runLabel(r), sanitize.Line(r.State), minutes(r.Seconds), lockCell(r), stageCell(r), sanitize.Line(r.RunID))
		}
		tw.Flush()
		for _, r := range t.Runs {
			if cell := launchCell(r); cell != "" {
				fmt.Fprintf(w, "  %s reproduction launches: %s\n", runLabel(r), cell)
			}
		}
	}
	fmt.Fprintln(w, "\nrepository-busy waits (a step found the repository held by another build):")
	if len(rep.Waits) == 0 {
		fmt.Fprintln(w, "  (none recorded)")
	}
	for _, wt := range rep.Waits {
		fmt.Fprintf(w, "  %s  %s\n", wt.Start, waitEnd(wt))
	}
	c := rep.Critical
	fmt.Fprintln(w, "\ncritical path:")
	if c.Start == "" {
		fmt.Fprintln(w, "  (no run or wait with times)")
		return
	}
	tw := tabwriter.NewWriter(w, 0, 4, 2, ' ', 0)
	fmt.Fprintf(tw, "  span\t%s min\t%s to %s\n", minutes(c.SpanSeconds), c.Start, c.End)
	fmt.Fprintf(tw, "  run time\t%s min\tsum over every run\n", minutes(c.RunSeconds))
	fmt.Fprintf(tw, "  lock waits inside runs\t%s min\tpart of the run time\n", minutes(c.LockSeconds))
	fmt.Fprintf(tw, "  repository-busy waits\t%s min\n", minutes(c.BusySeconds))
	fmt.Fprintf(tw, "  idle\t%s min\tspan no run or busy wait covers (includes time waiting on a person; see phases)\n", minutes(c.IdleSeconds))
	tw.Flush()
	if c.OngoingWaits > 0 {
		fmt.Fprintf(w, "  %d run(s) in progress are waiting for the lock; not counted.\n", c.OngoingWaits)
	}
	if c.OpenWaits > 0 {
		fmt.Fprintf(w, "  %d wait(s) have no end recorded and count in no total.\n", c.OpenWaits)
	}
}

// printPhases prints the request's own phases and who each waited on; the
// phase the request is in now has no end and counts in no total.
func printPhases(w io.Writer, rep *timereport.Report) {
	if len(rep.Phases) == 0 {
		return
	}
	fmt.Fprintln(w, "\nphases:")
	tw := tabwriter.NewWriter(w, 0, 4, 2, ' ', 0)
	fmt.Fprintln(tw, "STATE\tWAITING ON\tMIN\tSTART")
	for _, p := range rep.Phases {
		cell := minutes(p.Seconds)
		if p.End == "" {
			cell = "(now)"
		}
		fmt.Fprintf(tw, "%s\t%s\t%s\t%s\n", sanitize.Line(p.State), p.WaitingOn, cell, p.Start)
	}
	tw.Flush()
	c := rep.Critical
	fmt.Fprintf(w, "  waiting on a person %s min, on the factory %s min\n", minutes(c.PersonSeconds), minutes(c.FactorySeconds))
}

func runLabel(r timereport.RunTime) string {
	label := r.Kind
	if r.Round > 0 {
		label = fmt.Sprintf("%s %d", r.Kind, r.Round)
	}
	if r.Attempt > 0 {
		label += fmt.Sprintf(" (attempt %d)", r.Attempt)
	}
	return label
}

func lockCell(r timereport.RunTime) string {
	if len(r.LockWaits) == 0 {
		return "-"
	}
	cell := minutes(r.LockSeconds)
	for _, wt := range r.LockWaits {
		if wt.Open {
			cell += " + open since " + wt.Start
		}
		if wt.Ongoing {
			cell += " + waiting since " + wt.Start
		}
	}
	return cell
}

// launchCell is a run's reproduction launches per stage: how many, their
// summed time, and the stage's first start to last end, so overlapping
// launches show as a wall time under the sum. "" when the run made none.
func launchCell(r timereport.RunTime) string {
	var parts []string
	for _, s := range r.Stages {
		if s.Launches > 0 {
			parts = append(parts, fmt.Sprintf("%s %d launches, %s min summed, %s min wall", s.Stage, s.Launches, minutes(s.LaunchSeconds), minutes(s.WallSeconds)))
		}
	}
	return strings.Join(parts, "; ")
}

func stageCell(r timereport.RunTime) string {
	var parts []string
	for _, s := range r.Stages {
		if s.Seconds < 3 {
			continue // under 0.1 minute: in the JSON, not the table
		}
		part := fmt.Sprintf("%s %s", s.Stage, minutes(s.Seconds))
		if s.Parallel {
			part += " (parallel)"
		}
		parts = append(parts, part)
	}
	if r.Other >= 1 {
		parts = append(parts, "other "+minutes(r.Other))
	}
	if len(parts) == 0 {
		return "-"
	}
	return strings.Join(parts, ", ")
}

func waitEnd(wt timereport.Wait) string {
	if wt.Open {
		return "open (no end recorded)"
	}
	return fmt.Sprintf("%s  %s min", wt.End, minutes(wt.Seconds))
}
