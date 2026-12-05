// Command prcheck decides the verdict of the pull request check from the two
// legs' results, the changed paths and the forge's facts, and writes the
// evidence record, the comment, the conclusion and the status description.
// It exits non-zero only on a usage error.
package main

import (
	"crypto/sha256"
	"encoding/hex"
	"flag"
	"fmt"
	"io"
	"os"
	"path/filepath"
	"time"

	"buildgate/internal/prcheck"
)

func main() { os.Exit(run(os.Args[1:], os.Stderr)) }

type options struct {
	in, raw, numstat, protected, head, runURL, out, attest, repo, runID, actionSHA string
	pr, openPRs                                                                    int
}

func parseFlags(args []string, stderr io.Writer) (options, error) {
	var o options
	fs := flag.NewFlagSet("prcheck", flag.ContinueOnError)
	fs.SetOutput(stderr)
	fs.StringVar(&o.in, "in", "", "directory holding bg-result-base and bg-result-head")
	fs.StringVar(&o.raw, "raw", "", "file of git diff --raw -z --no-renames")
	fs.StringVar(&o.numstat, "numstat", "", "file of git diff --numstat -z --no-renames")
	fs.StringVar(&o.protected, "protected", "", "protected path patterns, one per line; a glob matches one directory level, a plain name everything under it")
	fs.StringVar(&o.head, "head", "", "the head commit the verdict job fetched")
	fs.IntVar(&o.pr, "pr", 0, "the pull request number")
	fs.IntVar(&o.openPRs, "open-prs", 1, "open pull requests that share the head commit")
	fs.StringVar(&o.runURL, "run-url", "", "URL of the run, for the record line")
	fs.StringVar(&o.attest, "attest-note", "", "why the record is not attested, if it is not")
	fs.StringVar(&o.repo, "repo", "", "the repository, owner/name, for the record")
	fs.StringVar(&o.runID, "run-id", "", "ID of the run job's workflow run, for the record")
	fs.StringVar(&o.actionSHA, "action-sha", "", "commit of the check's actions, for the record")
	fs.StringVar(&o.out, "out", "", "directory to write the four result files to")
	if err := fs.Parse(args); err != nil {
		return o, err
	}
	for name, v := range map[string]string{"-in": o.in, "-raw": o.raw, "-numstat": o.numstat, "-head": o.head, "-out": o.out} {
		if v == "" {
			return o, fmt.Errorf("%s is required", name)
		}
	}
	return o, nil
}

func run(args []string, stderr io.Writer) int {
	o, err := parseFlags(args, stderr)
	if err != nil {
		fmt.Fprintln(stderr, "prcheck:", err)
		return 2
	}
	in, err := buildInput(o)
	if err != nil {
		fmt.Fprintln(stderr, "prcheck:", err)
		return 2
	}
	in.Now = time.Now().UTC()
	if err := write(o.out, prcheck.Decide(in)); err != nil {
		fmt.Fprintln(stderr, "prcheck:", err)
		return 2
	}
	return 0
}

// buildInput reads the legs (a missing or unreadable one is nil) and the diff
// files. An unreadable diff is a usage error: nothing can be judged without it.
func buildInput(o options) (prcheck.Input, error) {
	in := prcheck.Input{HeadSHA: o.head, PR: o.pr, OpenPRs: o.openPRs, RunURL: o.runURL, AttestNote: o.attest,
		Repo: o.repo, RunID: o.runID, ActionSHA: o.actionSHA}
	var err error
	if in.Protected, err = prcheck.ParseProtected(o.protected); err != nil {
		return in, err
	}
	var baseErr, headErr error
	in.Base, baseErr = prcheck.ReadLeg(filepath.Join(o.in, "bg-result-base"), "base")
	in.Head, headErr = prcheck.ReadLeg(filepath.Join(o.in, "bg-result-head"), "head")
	if baseErr != nil {
		in.BaseProblem = baseErr.Error()
	}
	if headErr != nil {
		in.HeadProblem = headErr.Error()
	}
	raw, err := os.ReadFile(o.raw)
	if err != nil {
		return in, err
	}
	if in.Changes, err = prcheck.ParseRaw(raw); err != nil {
		return in, err
	}
	num, err := os.ReadFile(o.numstat)
	if err != nil {
		return in, err
	}
	if in.Stats, err = prcheck.ParseNumstat(num); err != nil {
		return in, err
	}
	return in, nil
}

func write(dir string, e prcheck.Evidence) error {
	if err := os.MkdirAll(dir, 0o755); err != nil {
		return err
	}
	rec, err := e.JSON()
	if err != nil {
		return err
	}
	sum := sha256.Sum256(rec)
	files := map[string]string{
		"evidence.json": string(rec),
		"comment.md":    e.Comment(hex.EncodeToString(sum[:])),
		"conclusion":    e.Conclusion + "\n",
		"description":   e.Description() + "\n",
	}
	for name, body := range files {
		if err := os.WriteFile(filepath.Join(dir, name), []byte(body), 0o644); err != nil {
			return err
		}
	}
	return nil
}
