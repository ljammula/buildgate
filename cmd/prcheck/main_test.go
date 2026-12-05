package main

import (
	"bytes"
	"crypto/sha256"
	"encoding/hex"
	"encoding/json"
	"os"
	"path/filepath"
	"strings"
	"testing"
)

func writeFile(t *testing.T, p, body string) {
	t.Helper()
	if err := os.MkdirAll(filepath.Dir(p), 0o755); err != nil {
		t.Fatal(err)
	}
	if err := os.WriteFile(p, []byte(body), 0o644); err != nil {
		t.Fatal(err)
	}
}

func metaJSON(side, head string, exits ...string) string {
	return `{"schema":1,"side":"` + side + `","merge_sha":"m","base_sha":"b","head_sha":"` + head + `","verify":"go test -json ./...","runs":[` + strings.Join(exits, ",") + `],"runner_os":"Linux","truncated":false}`
}

const (
	passA = `{"Action":"pass","Package":"p","Test":"A"}` + "\n"
	failA = `{"Action":"fail","Package":"p","Test":"A"}` + "\n"
)

func setup(t *testing.T, headLeg bool, headReport string) (dir string, args []string) {
	t.Helper()
	dir = t.TempDir()
	in := filepath.Join(dir, "in")
	writeFile(t, filepath.Join(in, "bg-result-base", "meta.json"), metaJSON("base", "h1", `{"exit":0,"seconds":1}`))
	writeFile(t, filepath.Join(in, "bg-result-base", "reports", "go.json"), passA)
	if headLeg {
		writeFile(t, filepath.Join(in, "bg-result-head", "meta.json"), metaJSON("head", "h1", `{"exit":1,"seconds":1}`, `{"exit":1,"seconds":1}`))
		writeFile(t, filepath.Join(in, "bg-result-head", "reports", "go.json"), headReport)
		writeFile(t, filepath.Join(in, "bg-result-head", "reports.2", "go.json"), headReport)
	}
	writeFile(t, filepath.Join(dir, "diff.raw"), ":100644 100644 aaaa bbbb M\x00src/a.go\x00")
	writeFile(t, filepath.Join(dir, "diff.numstat"), "2\t1\tsrc/a.go\x00")
	return dir, []string{"-in", in, "-raw", filepath.Join(dir, "diff.raw"), "-numstat", filepath.Join(dir, "diff.numstat"),
		"-head", "h1", "-pr", "7", "-open-prs", "1", "-run-url", "https://example.test/run/1", "-out", filepath.Join(dir, "out")}
}

func read(t *testing.T, dir, name string) string {
	t.Helper()
	b, err := os.ReadFile(filepath.Join(dir, "out", name))
	if err != nil {
		t.Fatal(err)
	}
	return string(b)
}

func TestRunWritesTheFourFilesForARedHead(t *testing.T) {
	dir, args := setup(t, true, failA)
	var stderr bytes.Buffer
	if code := run(args, &stderr); code != 0 {
		t.Fatalf("exit %d: %s", code, stderr.String())
	}
	if got := read(t, dir, "conclusion"); got != "failure\n" {
		t.Errorf("conclusion %q", got)
	}
	if got := read(t, dir, "description"); got != "buildgate check: FAIL (new red: 1 test)\n" {
		t.Errorf("description %q", got)
	}
	rec := read(t, dir, "evidence.json")
	var parsed struct{ Conclusion string }
	if err := json.Unmarshal([]byte(rec), &parsed); err != nil || parsed.Conclusion != "failure" {
		t.Errorf("record: %v %q", err, parsed.Conclusion)
	}
	sum := sha256.Sum256([]byte(rec))
	if c := read(t, dir, "comment.md"); !strings.Contains(c, "sha256 `"+hex.EncodeToString(sum[:])+"`") || !strings.Contains(c, "- `p/A`") {
		t.Errorf("comment does not name the record hash and the test:\n%s", c)
	}
}

func TestRunJudgesARedExitAndAMissingHeadWithoutAUsageError(t *testing.T) {
	dir, args := setup(t, true, passA)
	if code := run(args, new(bytes.Buffer)); code != 0 {
		t.Fatalf("exit %d", code)
	}
	if got := read(t, dir, "conclusion"); got != "failure\n" { // verify exited non-zero twice where the base did not
		t.Errorf("conclusion %q", got)
	}
	dir, args = setup(t, false, "")
	if code := run(args, new(bytes.Buffer)); code != 0 {
		t.Fatalf("exit %d", code)
	}
	if got := read(t, dir, "conclusion"); got != "failure\n" || !strings.Contains(read(t, dir, "description"), "no head result") {
		t.Errorf("missing head: %q", got)
	}
}

func TestRunWritesNoneForAStaleResult(t *testing.T) {
	dir, args := setup(t, true, passA)
	for i, a := range args {
		if a == "h1" {
			args[i] = "other"
		}
	}
	if code := run(args, new(bytes.Buffer)); code != 0 {
		t.Fatalf("exit %d", code)
	}
	if got := read(t, dir, "conclusion"); got != "none\n" {
		t.Errorf("conclusion %q", got)
	}
}

func TestRunExitsNonZeroOnlyOnAUsageError(t *testing.T) {
	_, args := setup(t, true, passA)
	cases := map[string][]string{
		"no flags":                    nil,
		"unknown flag":                append(append([]string{}, args...), "-nope"),
		"malformed protected pattern": append(append([]string{}, args...), "-protected", "tests/**"),
		"missing -head":               {"-in", "x", "-raw", "x", "-numstat", "x", "-out", "x"},
	}
	bad := append([]string{}, args...)
	for i, a := range bad {
		if a == "-raw" {
			bad[i+1] = filepath.Join(t.TempDir(), "absent")
		}
	}
	cases["unreadable diff"] = bad
	for name, a := range cases {
		if code := run(a, new(bytes.Buffer)); code != 2 {
			t.Errorf("%s: exit %d, want 2", name, code)
		}
	}
}

func TestRunRecordsTheRunsOrigin(t *testing.T) {
	dir, args := setup(t, true, failA)
	args = append(args, "-repo", "o/r", "-run-id", "42", "-action-sha", "cafe", "-protected", "src")
	if code := run(args, new(bytes.Buffer)); code != 0 {
		t.Fatalf("exit %d", code)
	}
	var rec struct {
		Repo       string `json:"repo"`
		RunID      string `json:"run_id"`
		ActionSHA  string `json:"action_sha"`
		Time       string `json:"time"`
		Conclusion string `json:"conclusion"`
	}
	b := []byte(read(t, dir, "evidence.json"))
	if err := json.Unmarshal(b, &rec); err != nil {
		t.Fatal(err)
	}
	if rec.Repo != "o/r" || rec.RunID != "42" || rec.ActionSHA != "cafe" || !strings.HasSuffix(rec.Time, "Z") || rec.Conclusion != "failure" {
		t.Errorf("record = %+v", rec)
	}
	if !strings.Contains(read(t, dir, "comment.md"), "protected paths changed: 1") {
		t.Error("the plain pattern src did not protect src/a.go")
	}
}

func TestRenderRewritesOnlyTheCommentAndTheDescription(t *testing.T) {
	dir, args := setup(t, true, failA)
	if code := run(args, new(bytes.Buffer)); code != 0 {
		t.Fatalf("exit %d", code)
	}
	before := map[string]string{}
	for _, n := range []string{"evidence.json", "conclusion", "description", "comment.md"} {
		before[n] = read(t, dir, n)
	}
	if strings.Contains(before["evidence.json"], "attest") {
		t.Error("evidence.json holds an attest outcome")
	}
	if !strings.Contains(before["comment.md"], " · attested: no\n") {
		t.Errorf("first comment: %s", before["comment.md"])
	}
	out := filepath.Join(dir, "out")
	for _, c := range []struct {
		flags []string
		want  string
	}{
		{[]string{"-attest-note", "not available for this repository"}, "attested: no (not available for this repository)"},
		{[]string{"-attestation-url", "https://example.test/att/1"}, "attested: yes (https://example.test/att/1)"},
	} {
		if code := run(append([]string{"-render", "-out", out}, c.flags...), new(bytes.Buffer)); code != 0 {
			t.Fatalf("render exit %d", code)
		}
		for _, n := range []string{"evidence.json", "conclusion"} {
			if got := read(t, dir, n); got != before[n] {
				t.Errorf("render changed %s", n)
			}
		}
		sum := sha256.Sum256([]byte(before["evidence.json"]))
		comment := read(t, dir, "comment.md")
		if !strings.Contains(comment, c.want) || !strings.Contains(comment, hex.EncodeToString(sum[:])) {
			t.Errorf("comment lacks %q or the unchanged record hash:\n%s", c.want, comment)
		}
		if got := read(t, dir, "description"); got != before["description"] {
			t.Errorf("description %q", got)
		}
	}
	if code := run([]string{"-render", "-out", t.TempDir()}, new(bytes.Buffer)); code != 2 {
		t.Errorf("render without a record: exit %d, want 2", code)
	}
}
