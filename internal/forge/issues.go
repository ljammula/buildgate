package forge

import (
	"context"
	"encoding/json"
	"errors"
	"fmt"
	"os/exec"
	"strings"

	"buildgate/internal/issuestart"
)

// ErrNotGitHubOrigin is LabeledIssues' answer for a workspace whose origin
// remote is no github.com repository.
var ErrNotGitHubOrigin = errors.New("origin is not a GitHub repository")

// labeledIssuesQuery reads the first 50 open issues carrying a label, with
// what issuestart.Decide needs of each: the author, every `labeled` and
// title-rename timeline event (actor, label) and every editor of the body.
// A connection with another page is reported by hasNextPage and makes the
// issue unreadable; a null actor is a deleted user.
const labeledIssuesQuery = `query($owner: String!, $repo: String!, $label: String!) {
  repository(owner: $owner, name: $repo) {
    issues(first: 50, states: OPEN, labels: [$label], orderBy: {field: CREATED_AT, direction: ASC}) {
      nodes {
        number
        url
        title
        body
        author { login }
        userContentEdits(first: 100) {
          pageInfo { hasNextPage }
          nodes { editor { login } }
        }
        timelineItems(first: 100, itemTypes: [LABELED_EVENT, RENAMED_TITLE_EVENT]) {
          pageInfo { hasNextPage }
          nodes {
            __typename
            ... on LabeledEvent { actor { login } label { name } }
            ... on RenamedTitleEvent { actor { login } }
          }
        }
      }
    }
  }
}`

type ghLogin struct {
	Login string `json:"login"`
}

type ghPageInfo struct {
	HasNextPage bool `json:"hasNextPage"`
}

type ghLabeledIssue struct {
	Number           int      `json:"number"`
	URL              string   `json:"url"`
	Title            string   `json:"title"`
	Body             string   `json:"body"`
	Author           *ghLogin `json:"author"`
	UserContentEdits struct {
		PageInfo ghPageInfo `json:"pageInfo"`
		Nodes    []struct {
			Editor *ghLogin `json:"editor"`
		} `json:"nodes"`
	} `json:"userContentEdits"`
	TimelineItems struct {
		PageInfo ghPageInfo `json:"pageInfo"`
		Nodes    []struct {
			Typename string   `json:"__typename"`
			Actor    *ghLogin `json:"actor"`
			Label    *struct {
				Name string `json:"name"`
			} `json:"label"`
		} `json:"nodes"`
	} `json:"timelineItems"`
}

type ghLabeledIssues struct {
	Data struct {
		Repository *struct {
			Issues struct {
				Nodes []ghLabeledIssue `json:"nodes"`
			} `json:"issues"`
		} `json:"repository"`
	} `json:"data"`
	Errors []struct {
		Message string `json:"message"`
	} `json:"errors"`
}

func loginOf(l *ghLogin) string {
	if l == nil {
		return ""
	}
	return l.Login
}

// parseLabeledIssues turns the labeledIssuesQuery reply into issue facts.
// repo is "<owner>/<repo>" as asked for; the issue's own URL, which GitHub
// spells canonically, replaces it when it names a repository.
func parseLabeledIssues(data []byte, repo string) ([]issuestart.Facts, error) {
	var reply ghLabeledIssues
	if err := json.Unmarshal(data, &reply); err != nil {
		return nil, fmt.Errorf("parse labeled issues: %w", err)
	}
	if len(reply.Errors) > 0 {
		return nil, fmt.Errorf("labeled issues: %s", reply.Errors[0].Message)
	}
	if reply.Data.Repository == nil {
		return nil, fmt.Errorf("labeled issues: repository %s not found", repo)
	}
	var out []issuestart.Facts
	for _, n := range reply.Data.Repository.Issues.Nodes {
		out = append(out, issueFacts(n, repo))
	}
	return out, nil
}

func issueFacts(n ghLabeledIssue, repo string) issuestart.Facts {
	f := issuestart.Facts{
		Repo: repo, Number: n.Number, URL: n.URL, Title: n.Title, Body: n.Body,
		Open: true, Author: loginOf(n.Author),
	}
	if canonical, ok := repoOfIssueURL(n.URL); ok {
		f.Repo = canonical
	}
	switch {
	case n.TimelineItems.PageInfo.HasNextPage:
		f.Unreadable = "the timeline has more events than were read"
	case n.UserContentEdits.PageInfo.HasNextPage:
		f.Unreadable = "the body has more edits than were read"
	}
	for _, e := range n.UserContentEdits.Nodes {
		f.BodyEditors = append(f.BodyEditors, loginOf(e.Editor))
	}
	for _, e := range n.TimelineItems.Nodes {
		switch e.Typename {
		case "LabeledEvent":
			name := ""
			if e.Label != nil {
				name = e.Label.Name
			}
			f.Labeled = append(f.Labeled, issuestart.LabelEvent{Actor: loginOf(e.Actor), Label: name})
		case "RenamedTitleEvent":
			f.TitleEditors = append(f.TitleEditors, loginOf(e.Actor))
		}
	}
	return f
}

// repoOfIssueURL returns "<owner>/<repo>" of https://github.com/<owner>/<repo>/issues/<N>.
func repoOfIssueURL(u string) (string, bool) {
	rest, ok := strings.CutPrefix(u, "https://github.com/")
	if !ok {
		return "", false
	}
	parts := strings.Split(rest, "/")
	if len(parts) != 4 || parts[2] != "issues" || parts[0] == "" || parts[1] == "" {
		return "", false
	}
	return parts[0] + "/" + parts[1], true
}

// LabeledIssues lists the open issues carrying label (the first 50) in the
// GitHub repository workspaceDir's origin remote names, with the facts
// issuestart.Decide reads. A workspace whose origin is not on github.com
// returns ErrNotGitHubOrigin. It only reads.
func (o GHPullRequestOpener) LabeledIssues(ctx context.Context, workspaceDir, label string) ([]issuestart.Facts, error) {
	gitBinary := o.GitBinary
	if gitBinary == "" {
		gitBinary = "git"
	}
	ghBinary := o.GHBinary
	if ghBinary == "" {
		ghBinary = "gh"
	}
	origin, err := originRepository(ctx, gitBinary, workspaceDir)
	if err != nil {
		return nil, fmt.Errorf("%w: %v", ErrNotGitHubOrigin, err)
	}
	repoPath, ok := strings.CutPrefix(origin, "github.com/")
	if !ok {
		return nil, fmt.Errorf("%w: %s", ErrNotGitHubOrigin, origin)
	}
	owner, repo, _ := strings.Cut(repoPath, "/")
	cmd := exec.CommandContext(ctx, ghBinary, "api", "graphql",
		"-f", "query="+labeledIssuesQuery,
		"-f", "owner="+owner, "-f", "repo="+repo, "-f", "label="+label)
	out, err := cmd.Output()
	if err != nil {
		var stderr string
		var ee *exec.ExitError
		if errors.As(err, &ee) {
			stderr = strings.TrimSpace(string(ee.Stderr))
		}
		return nil, fmt.Errorf("gh api graphql labeled issues of %s: %w: %s", repoPath, err, stderr)
	}
	return parseLabeledIssues(out, repoPath)
}
