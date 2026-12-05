// Command prcheck decides the verdict of the pull request check from the two
// legs' results, the changed paths and the forge's facts, and writes the
// evidence record, the comment, the conclusion and the status description.
// It exits non-zero only on a usage error.
package main

import (
	"crypto/sha256"
	"encoding/hex"
	"encoding/json"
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
	in, raw, numstat, protected, head, runURL, out, attest, attestURL, repo, runID, actionSHA string
	pr, openPRs                                                                               int
	render                                                                                    bool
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
	fs.StringVar(&o.attest, "attest-note", "", "why the record is not attested, if it is not; the record line shows it")
	fs.StringVar(&o.attestURL, "attestation-url", "", "URL of the record's attestation; the record line shows it")
	fs.BoolVar(&o.render, "render", false, "reread evidence.json in -out and rewrite only comment.md and description, with the attestation text")
	fs.StringVar(&o.repo, "repo", "", "the repository, owner/name, for the record")
	fs.StringVar(&o.runID, "run-id", "", "ID of the run job's workflow run, for the record")
	fs.StringVar(&o.actionSHA, "action-sha", "", "commit of the check's actions, for the record")
	fs.StringVar(&o.out, "out", "", "directory to write the four result files to")
	if err := fs.Parse(args); err != nil {
		return o, err
	}
	if o.render {
		if o.out == "" {
			return o, fmt.Errorf("-out is required")
		}
		return o, nil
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
	if o.render {
		if err := render(o); err != nil {
			fmt.Fprintln(stderr, "prcheck:", err)
			return 2
		}
		return 0
	}
	in, err := buildInput(o)
	if err != nil {
		fmt.Fprintln(stderr, "prcheck:", err)
		return 2
	}
	in.Now = time.Now().UTC()
	if err := write(o.out, prcheck.Decide(in), attested(o)); err != nil {
		fmt.Fprintln(stderr, "prcheck:", err)
		return 2
	}
	return 0
}

// buildInput reads the legs (a missing or unreadable one is nil) and the diff
// files. An unreadable diff is a usage error: nothing can be judged without it.
func buildInput(o options) (prcheck.Input, error) {
	in := prcheck.Input{HeadSHA: o.head, PR: o.pr, OpenPRs: o.openPRs, RunURL: o.runURL,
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

// attested is the text the comment's record line shows after "attested: ".
func attested(o options) string {
	switch {
	case o.attestURL != "":
		return "yes (" + o.attestURL + ")"
	case o.attest != "":
		return "no (" + o.attest + ")"
	}
	return "no"
}

// render rereads evidence.json in the output directory and rewrites comment.md
// and description from it, leaving the evidence bytes as they are: the
// attestation is made over evidence.json, so its outcome cannot be inside it.
func render(o options) error {
	rec, err := os.ReadFile(filepath.Join(o.out, "evidence.json"))
	if err != nil {
		return err
	}
	var e prcheck.Evidence
	if err := json.Unmarshal(rec, &e); err != nil {
		return fmt.Errorf("evidence.json: %w", err)
	}
	return writeRendered(o.out, e, rec, attested(o))
}

func writeRendered(dir string, e prcheck.Evidence, rec []byte, attest string) error {
	sum := sha256.Sum256(rec)
	files := map[string]string{
		"comment.md":  e.Comment(hex.EncodeToString(sum[:]), attest),
		"description": e.Description() + "\n",
	}
	for name, body := range files {
		if err := os.WriteFile(filepath.Join(dir, name), []byte(body), 0o644); err != nil {
			return err
		}
	}
	return nil
}

func write(dir string, e prcheck.Evidence, attest string) error {
	if err := os.MkdirAll(dir, 0o755); err != nil {
		return err
	}
	rec, err := e.JSON()
	if err != nil {
		return err
	}
	for name, body := range map[string]string{"evidence.json": string(rec), "conclusion": e.Conclusion + "\n"} {
		if err := os.WriteFile(filepath.Join(dir, name), []byte(body), 0o644); err != nil {
			return err
		}
	}
	return writeRendered(dir, e, rec, attest)
}
