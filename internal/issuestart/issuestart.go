// Package issuestart decides whether a GitHub issue may start a request: the
// pure rule behind the worker's issue-label start. It reads facts the caller
// collected and returns start or skip with a one-line reason; it runs no
// process, reads no file and writes nothing.
package issuestart

import (
	"fmt"
	"strings"
)

// LabelEvent is one `labeled` event of an issue's timeline: who added which
// label. An empty Actor is a deleted user.
type LabelEvent struct {
	Actor string
	Label string
}

// Facts is what the forge reports about one open issue. Unreadable is empty
// when every fact below was read in full; otherwise it says which one was
// not (a connection with more pages than were read, or an actor GitHub
// reports as null), and the issue never starts.
type Facts struct {
	// Repo is "<owner>/<repo>" as GitHub spells it.
	Repo   string
	Number int
	URL    string
	Title  string
	Body   string
	Open   bool
	// Author is the issue author's login; empty is a deleted user.
	Author string
	// Labeled is every `labeled` event, oldest first.
	Labeled []LabelEvent
	// TitleEditors are the actors of every title rename and BodyEditors the
	// editors of every edit of the body; an empty entry is a deleted user.
	TitleEditors []string
	BodyEditors  []string
	Unreadable   string
}

// Ref is the issue's fully qualified "<owner>/<repo>#<N>" reference, the
// form a request records as its Source.IssueRef.
func (f Facts) Ref() string { return fmt.Sprintf("%s#%d", f.Repo, f.Number) }

// Decision is Decide's answer: Start, and in either case the reason in one
// line.
type Decision struct {
	Start  bool
	Reason string
}

// Decide starts an issue only when all hold: it is open; its facts were read
// in full; the most recent `labeled` event for label is by a trusted login;
// its author and every title and body editor are trusted; and its reference
// is not in used (the Source.IssueRef of every request in the data dir, in
// any state, lower-cased). Logins compare case-insensitively. An empty trusted list never
// starts anything.
func Decide(f Facts, label string, trusted []string, used map[string]bool) Decision {
	skip := func(format string, args ...any) Decision {
		return Decision{Reason: fmt.Sprintf(format, args...)}
	}
	if len(trusted) == 0 {
		return skip("no trusted authors are configured")
	}
	if !f.Open {
		return skip("the issue is not open")
	}
	if f.Unreadable != "" {
		return skip("unreadable: %s", f.Unreadable)
	}
	if used[strings.ToLower(f.Ref())] {
		return skip("a request already came from this issue")
	}
	var labeller string
	found := false
	for _, e := range f.Labeled {
		if strings.EqualFold(e.Label, label) {
			labeller, found = e.Actor, true
		}
	}
	if !found {
		return skip("no labeled event for %q", label)
	}
	if !isTrusted(labeller, trusted) {
		return skip("label %q was last added by %s, who is not trusted", label, loginOrDeleted(labeller))
	}
	if !isTrusted(f.Author, trusted) {
		return skip("the issue was written by %s, who is not trusted", loginOrDeleted(f.Author))
	}
	for _, e := range f.TitleEditors {
		if !isTrusted(e, trusted) {
			return skip("the title was renamed by %s, who is not trusted", loginOrDeleted(e))
		}
	}
	for _, e := range f.BodyEditors {
		if !isTrusted(e, trusted) {
			return skip("the body was edited by %s, who is not trusted", loginOrDeleted(e))
		}
	}
	return Decision{Start: true, Reason: fmt.Sprintf("label %q added by %s, author and editors trusted", label, labeller)}
}

func isTrusted(login string, trusted []string) bool {
	if login == "" {
		return false
	}
	for _, t := range trusted {
		if strings.EqualFold(t, login) {
			return true
		}
	}
	return false
}

func loginOrDeleted(login string) string {
	if login == "" {
		return "a deleted user"
	}
	return login
}
