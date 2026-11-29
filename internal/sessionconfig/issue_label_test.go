package sessionconfig

import (
	"strings"
	"testing"
)

func TestIssueLabelIsOffByDefaultAndValidated(t *testing.T) {
	if got := DefaultSettings().IssueLabel; got != "" {
		t.Errorf("default IssueLabel = %q, want empty", got)
	}
	cfg, err := Load(writeConfig(t, "issue_label: buildgate\n"))
	if err != nil {
		t.Fatal(err)
	}
	s, err := cfg.ApplySettings(DefaultSettings())
	if err != nil || s.IssueLabel != "buildgate" {
		t.Fatalf("IssueLabel = %q, %v; want buildgate", s.IssueLabel, err)
	}
	for _, bad := range []string{`"two words"`, `"a,b"`, `"` + strings.Repeat("x", 51) + `"`} {
		cfg, err := Load(writeConfig(t, "issue_label: "+bad+"\n"))
		if err != nil {
			t.Fatal(err)
		}
		if _, err := cfg.ApplySettings(DefaultSettings()); err == nil || !strings.Contains(err.Error(), "issue_label") {
			t.Errorf("issue_label %s: %v, want a refusal naming issue_label", bad, err)
		}
	}
}
