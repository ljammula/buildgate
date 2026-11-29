package issuestart

import (
	"strings"
	"testing"
)

func okFacts() Facts {
	return Facts{
		Repo: "acme/widgets", Number: 7, Open: true, Author: "Alice",
		Labeled:      []LabelEvent{{Actor: "bob", Label: "buildgate"}},
		TitleEditors: []string{"alice"}, BodyEditors: []string{"BOB"},
	}
}

func TestIssueStartDecide(t *testing.T) {
	trusted := []string{"alice", "bob"}
	cases := []struct {
		name    string
		mutate  func(*Facts)
		trusted []string
		used    map[string]bool
		start   bool
		reason  string
	}{
		{"all hold", func(*Facts) {}, trusted, nil, true, "added by bob"},
		{"empty trust list", func(*Facts) {}, nil, nil, false, "no trusted"},
		{"closed", func(f *Facts) { f.Open = false }, trusted, nil, false, "not open"},
		{"unreadable", func(f *Facts) { f.Unreadable = "more timeline pages" }, trusted, nil, false, "unreadable"},
		{"already used", func(*Facts) {}, trusted, map[string]bool{"acme/widgets#7": true}, false, "already came"},
		{"other issue used", func(*Facts) {}, trusted, map[string]bool{"acme/widgets#8": true}, true, ""},
		{"no label event", func(f *Facts) { f.Labeled = nil }, trusted, nil, false, "no labeled event"},
		{"other label only", func(f *Facts) { f.Labeled = []LabelEvent{{"bob", "bug"}} }, trusted, nil, false, "no labeled event"},
		{"untrusted labeller", func(f *Facts) { f.Labeled = []LabelEvent{{"mallory", "buildgate"}} }, trusted, nil, false, "mallory"},
		{"latest label event untrusted", func(f *Facts) {
			f.Labeled = []LabelEvent{{"bob", "buildgate"}, {"mallory", "buildgate"}}
		}, trusted, nil, false, "mallory"},
		{"latest label event trusted, earlier untrusted", func(f *Facts) {
			f.Labeled = []LabelEvent{{"mallory", "buildgate"}, {"bob", "buildgate"}}
		}, trusted, nil, true, ""},
		{"untrusted event of another label is ignored", func(f *Facts) {
			f.Labeled = []LabelEvent{{"bob", "buildgate"}, {"mallory", "bug"}}
		}, trusted, nil, true, ""},
		{"deleted labeller", func(f *Facts) { f.Labeled = []LabelEvent{{"", "buildgate"}} }, trusted, nil, false, "deleted"},
		{"untrusted author", func(f *Facts) { f.Author = "mallory" }, trusted, nil, false, "written by mallory"},
		{"deleted author", func(f *Facts) { f.Author = "" }, trusted, nil, false, "deleted"},
		{"untrusted title renamer", func(f *Facts) { f.TitleEditors = []string{"alice", "mallory"} }, trusted, nil, false, "renamed by mallory"},
		{"untrusted body editor", func(f *Facts) { f.BodyEditors = []string{"mallory"} }, trusted, nil, false, "edited by mallory"},
		{"deleted body editor", func(f *Facts) { f.BodyEditors = []string{""} }, trusted, nil, false, "deleted"},
		{"label case differs", func(f *Facts) { f.Labeled = []LabelEvent{{"bob", "BuildGate"}} }, trusted, nil, true, ""},
		{"exact logins only", func(f *Facts) { f.Author = "alice2" }, trusted, nil, false, "alice2"},
	}
	for _, tc := range cases {
		t.Run(tc.name, func(t *testing.T) {
			f := okFacts()
			tc.mutate(&f)
			got := Decide(f, "buildgate", tc.trusted, tc.used)
			if got.Start != tc.start {
				t.Fatalf("Start = %v (%s), want %v", got.Start, got.Reason, tc.start)
			}
			if !strings.Contains(got.Reason, tc.reason) {
				t.Errorf("Reason = %q, want it to contain %q", got.Reason, tc.reason)
			}
			if strings.Contains(got.Reason, "\n") {
				t.Errorf("Reason spans lines: %q", got.Reason)
			}
		})
	}
}
