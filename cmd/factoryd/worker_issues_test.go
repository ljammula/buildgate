package main

import (
	"context"
	"errors"
	"fmt"
	"os"
	"strings"
	"testing"
	"time"

	"buildgate/internal/forge"
	"buildgate/internal/issuestart"
	"buildgate/internal/request"
	"buildgate/internal/sessionconfig"
)

func trustedIssue(n int) issuestart.Facts {
	return issuestart.Facts{
		Repo: "acme/widgets", Number: n, URL: fmt.Sprintf("https://github.com/acme/widgets/issues/%d", n),
		Title: "Add a ping route", Body: "GET /ping returns pong.", Open: true, Author: "alice",
		Labeled: []issuestart.LabelEvent{{Actor: "bob", Label: "buildgate"}},
	}
}

func issueStarterFor(t *testing.T, workspaces []string, issues func(string) ([]issuestart.Facts, error)) (*issueStarter, string) {
	t.Helper()
	dp := newTestDeps(t)
	fakeForgeOf(dp).labeledIssuesFn = func(_ context.Context, ws, label string) ([]issuestart.Facts, error) {
		if label != "buildgate" {
			t.Errorf("label = %q", label)
		}
		return issues(ws)
	}
	dataDir := t.TempDir()
	s := &issueStarter{dp: dp, dataDir: dataDir, trusted: []string{"alice", "bob"}, logged: map[string]bool{},
		settings: sessionconfig.Settings{IssueLabel: "buildgate", Workspaces: workspaces}}
	return s, dataDir
}

func TestIssueLabelStartCreatesOneRequestPerIssue(t *testing.T) {
	ws := t.TempDir()
	writeTestSubmitRepo(t, ws, "verify_command: \"make ci-verify\"\n")
	s, dataDir := issueStarterFor(t, []string{ws}, func(string) ([]issuestart.Facts, error) {
		untrusted := trustedIssue(2)
		untrusted.Author = "mallory"
		return []issuestart.Facts{trustedIssue(1), untrusted}, nil
	})
	s.tick(context.Background())
	s.tick(context.Background())

	requests, err := request.List(dataDir)
	if err != nil {
		t.Fatal(err)
	}
	if len(requests) != 1 {
		t.Fatalf("%d requests, want 1 (issue 2 is untrusted, issue 1 starts once)", len(requests))
	}
	r := requests[0]
	if r.State != request.StateSubmitted || r.Source.Kind != request.SourceIssue || r.Source.IssueRef != "acme/widgets#1" {
		t.Errorf("request = state %q source %+v", r.State, r.Source)
	}
	b, err := os.ReadFile(request.TextPath(dataDir, r.ID))
	text := string(b)
	if err != nil || !strings.Contains(text, "Add a ping route") || !strings.Contains(text, "GET /ping returns pong.") {
		t.Errorf("request text = %q, %v", text, err)
	}
}

func TestIssueLabelStartNeverRepeatsACancelledIssue(t *testing.T) {
	ws := t.TempDir()
	writeTestSubmitRepo(t, ws, "verify_command: \"make ci-verify\"\n")
	s, dataDir := issueStarterFor(t, []string{ws}, func(string) ([]issuestart.Facts, error) {
		return []issuestart.Facts{trustedIssue(1)}, nil
	})
	s.tick(context.Background())
	requests, _ := request.List(dataDir)
	if len(requests) != 1 {
		t.Fatalf("%d requests after the first tick", len(requests))
	}
	requests[0].State = request.StateCancelled
	if err := requests[0].Save(dataDir); err != nil {
		t.Fatal(err)
	}
	s.tick(context.Background())
	if after, _ := request.List(dataDir); len(after) != 1 {
		t.Errorf("%d requests, want 1: a cancelled request's issue starts no second one", len(after))
	}
}

func TestIssueLabelStartReadErrorsAndForeignOriginsStartNothing(t *testing.T) {
	good, bad, foreign := t.TempDir(), t.TempDir(), t.TempDir()
	writeTestSubmitRepo(t, good, "verify_command: \"make ci-verify\"\n")
	s, dataDir := issueStarterFor(t, []string{bad, foreign, good}, func(ws string) ([]issuestart.Facts, error) {
		switch ws {
		case bad:
			return nil, errors.New("gh: rate limited")
		case foreign:
			return nil, forge.ErrNotGitHubOrigin
		}
		return []issuestart.Facts{trustedIssue(1)}, nil
	})
	s.tick(context.Background())
	requests, _ := request.List(dataDir)
	if len(requests) != 1 || requests[0].Workspace == bad || requests[0].Workspace == foreign {
		t.Fatalf("requests = %d, want only the good repository's", len(requests))
	}
}

func TestIssueLabelStartUnreadableFactsStartNothing(t *testing.T) {
	ws := t.TempDir()
	writeTestSubmitRepo(t, ws, "verify_command: \"make ci-verify\"\n")
	s, dataDir := issueStarterFor(t, []string{ws}, func(string) ([]issuestart.Facts, error) {
		f := trustedIssue(1)
		f.Unreadable = "the timeline has more events than were read"
		return []issuestart.Facts{f}, nil
	})
	s.tick(context.Background())
	if requests, _ := request.List(dataDir); len(requests) != 0 {
		t.Errorf("%d requests, want 0", len(requests))
	}
}

func TestIssueStartLoopIsOffWithoutALabel(t *testing.T) {
	dp := newTestDeps(t) // its labeledIssues refuses; the loop must not call it
	done := make(chan struct{})
	go func() {
		defer close(done)
		issueStartLoop(context.Background(), dp, t.TempDir(), sessionconfig.Settings{Workspaces: []string{"/x"}}, []string{"a"}, make(chan time.Time))
	}()
	select {
	case <-done:
	case <-time.After(5 * time.Second):
		t.Fatal("the loop did not return with no issue_label")
	}
}
