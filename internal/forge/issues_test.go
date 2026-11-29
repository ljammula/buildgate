package forge

import (
	"context"
	"errors"
	"os/exec"
	"strings"
	"testing"
)

const labeledIssuesReply = `{"data":{"repository":{"issues":{"nodes":[
{"number":7,"url":"https://github.com/Acme/Widgets/issues/7","title":"T","body":"B","author":{"login":"alice"},
 "userContentEdits":{"pageInfo":{"hasNextPage":false},"nodes":[{"editor":{"login":"alice"}},{"editor":null}]},
 "timelineItems":{"pageInfo":{"hasNextPage":false},"nodes":[
  {"__typename":"LabeledEvent","actor":{"login":"bob"},"label":{"name":"buildgate"}},
  {"__typename":"RenamedTitleEvent","actor":{"login":"carol"}},
  {"__typename":"LabeledEvent","actor":null,"label":{"name":"bug"}}]}},
{"number":8,"url":"https://github.com/Acme/Widgets/issues/8","title":"T","body":"","author":null,
 "userContentEdits":{"pageInfo":{"hasNextPage":true},"nodes":[]},
 "timelineItems":{"pageInfo":{"hasNextPage":false},"nodes":[]}},
{"number":9,"url":"https://github.com/Acme/Widgets/issues/9","title":"T","body":"","author":{"login":"a"},
 "userContentEdits":{"pageInfo":{"hasNextPage":false},"nodes":[]},
 "timelineItems":{"pageInfo":{"hasNextPage":true},"nodes":[]}}]}}}}`

func TestParseLabeledIssuesReadsEventsAndFlagsUnreadableFacts(t *testing.T) {
	got, err := parseLabeledIssues([]byte(labeledIssuesReply), "acme/widgets")
	if err != nil || len(got) != 3 {
		t.Fatalf("got %d issues, %v", len(got), err)
	}
	f := got[0]
	if f.Repo != "Acme/Widgets" || f.Number != 7 || f.Author != "alice" || f.Unreadable != "" || !f.Open {
		t.Errorf("issue 7 = %+v", f)
	}
	if len(f.Labeled) != 2 || f.Labeled[0].Actor != "bob" || f.Labeled[0].Label != "buildgate" {
		t.Errorf("labeled = %+v", f.Labeled)
	}
	if f.Labeled[1].Actor != "" || len(f.TitleEditors) != 1 || f.TitleEditors[0] != "carol" {
		t.Errorf("labeled/title editors = %+v %+v", f.Labeled, f.TitleEditors)
	}
	if len(f.BodyEditors) != 2 || f.BodyEditors[1] != "" {
		t.Errorf("body editors = %q, want a null editor kept as empty", f.BodyEditors)
	}
	if got[1].Unreadable == "" || got[1].Author != "" {
		t.Errorf("issue 8 (more edits, null author) = %+v", got[1])
	}
	if got[2].Unreadable == "" {
		t.Errorf("issue 9 (more timeline pages) = %+v", got[2])
	}
}

func TestParseLabeledIssuesRefusesGraphQLErrors(t *testing.T) {
	if _, err := parseLabeledIssues([]byte(`{"errors":[{"message":"boom"}]}`), "a/b"); err == nil || !strings.Contains(err.Error(), "boom") {
		t.Errorf("err = %v", err)
	}
	if _, err := parseLabeledIssues([]byte(`{"data":{"repository":null}}`), "a/b"); err == nil {
		t.Error("a missing repository must be an error")
	}
}

func TestLabeledIssuesRefusesANonGitHubOrigin(t *testing.T) {
	dir := t.TempDir()
	for _, args := range [][]string{{"init", "-q"}, {"remote", "add", "origin", "git@gitlab.example.com:acme/widgets.git"}} {
		if out, err := exec.Command("git", append([]string{"-C", dir}, args...)...).CombinedOutput(); err != nil {
			t.Fatalf("git %v: %v %s", args, err, out)
		}
	}
	_, err := GHPullRequestOpener{GHBinary: "/nonexistent-gh"}.LabeledIssues(context.Background(), dir, "x")
	if !errors.Is(err, ErrNotGitHubOrigin) {
		t.Errorf("err = %v, want ErrNotGitHubOrigin", err)
	}
}
