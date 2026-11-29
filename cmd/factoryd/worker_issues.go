package main

import (
	"context"
	"errors"
	"log"
	"strings"
	"time"

	"buildgate/internal/forge"
	"buildgate/internal/issuestart"
	"buildgate/internal/request"
	"buildgate/internal/sanitize"
	"buildgate/internal/sessionconfig"
)

// With issue_label set the worker starts a request from an open issue that
// carries the label in a workspaces: repository whose origin is on GitHub,
// when issuestart.Decide finds the label, the author and every edit of the
// issue to be by pr_trusted_authors. The request is created as `factoryd
// submit -issue` creates it, so it is drafted and waits at spec_review.
// Nothing is written to GitHub.

// issueStarter is one worker's issue-label start: its settings and the log
// lines it has already written, so a skipped issue is said once.
type issueStarter struct {
	dp       *deps
	dataDir  string
	settings sessionconfig.Settings
	trusted  []string
	logged   map[string]bool
}

// issueStartLoop reads the labelled issues now and on every tick until ctx is
// done. An empty issue_label does nothing.
func issueStartLoop(ctx context.Context, dp *deps, dataDir string, settings sessionconfig.Settings, trusted []string, ticks <-chan time.Time) {
	if settings.IssueLabel == "" {
		return
	}
	s := &issueStarter{dp: dp, dataDir: dataDir, settings: settings, trusted: trusted, logged: map[string]bool{}}
	if len(trusted) == 0 {
		log.Printf("factoryd worker: issue start: issue_label %q is set but pr_trusted_authors is empty, so no issue starts a request", sanitize.Line(settings.IssueLabel))
	}
	s.tick(ctx)
	for {
		select {
		case <-ctx.Done():
			return
		case <-ticks:
			s.tick(ctx)
		}
	}
}

// logOnce writes a line the first time key is seen by this process.
func (s *issueStarter) logOnce(key, format string, args ...any) {
	if s.logged[key] {
		return
	}
	s.logged[key] = true
	log.Printf("factoryd worker: issue start: "+format, args...)
}

// tick reads each workspace's labelled issues once and starts the ones
// Decide accepts. A read that fails starts nothing for that repository.
func (s *issueStarter) tick(ctx context.Context) {
	used, err := issueRefsInUse(s.dataDir)
	if err != nil {
		s.logOnce("list:"+err.Error(), "list requests: %s", sanitize.Line(err.Error()))
		return
	}
	for _, ws := range s.settings.Workspaces {
		if ctx.Err() != nil {
			return
		}
		issues, err := s.dp.forge.labeledIssues(ctx, ws, s.settings.IssueLabel)
		switch {
		case errors.Is(err, forge.ErrNotGitHubOrigin):
			s.logOnce("origin:"+ws, "%s: skipped, its origin is not a GitHub repository", sanitize.Line(ws))
			continue
		case err != nil:
			s.logOnce("read:"+ws+err.Error(), "%s: read failed, nothing started: %s", sanitize.Line(ws), sanitize.Line(err.Error()))
			continue
		}
		for _, f := range issues {
			s.consider(ctx, ws, f, used)
		}
	}
}

// consider starts the request for one issue when Decide says so, and records
// its reference in used.
func (s *issueStarter) consider(ctx context.Context, ws string, f issuestart.Facts, used map[string]bool) {
	d := issuestart.Decide(f, s.settings.IssueLabel, s.trusted, used)
	ref := sanitize.Line(f.Ref())
	if !d.Start {
		s.logOnce("skip:"+f.Ref()+d.Reason, "%s: skipped: %s", ref, sanitize.Line(d.Reason))
		return
	}
	fetch := func(context.Context, string) (string, string, int, error) { return f.Title, f.Body, f.Number, nil }
	tokenCeiling, costCeilingMicroUSD := s.settings.EffectiveRelayCeilings()
	result, err := submitRequest(s.dp, ctx, submitParams{
		workspaceArg:               ws,
		issue:                      f.URL,
		dataDir:                    s.dataDir,
		sessionTokenCeiling:        int64(tokenCeiling),
		sessionCostCeilingMicroUSD: costCeilingMicroUSD,
		settings:                   s.settings,
		fetchIssue:                 fetch,
	})
	if err != nil {
		s.logOnce("submit:"+f.Ref()+err.Error(), "%s: not started: %s", ref, sanitize.Line(err.Error()))
		return
	}
	used[strings.ToLower(f.Ref())] = true
	log.Printf("factoryd worker: issue start: %s: started request %s (%s)", ref, result.id, sanitize.Line(d.Reason))
}

// issueRefsInUse is the lower-cased Source.IssueRef of every request in the
// data dir, in any state.
func issueRefsInUse(dataDir string) (map[string]bool, error) {
	requests, err := request.List(dataDir)
	if err != nil {
		return nil, err
	}
	used := map[string]bool{}
	for _, r := range requests {
		if r.Source.IssueRef != "" {
			used[strings.ToLower(r.Source.IssueRef)] = true
		}
	}
	return used, nil
}

// labeledIssues reads the open issues with label in workspaceDir's GitHub
// repository through gh.
func (impl realForge) labeledIssues(ctx context.Context, workspaceDir, label string) ([]issuestart.Facts, error) {
	return forge.GHPullRequestOpener{}.LabeledIssues(ctx, workspaceDir, label)
}
