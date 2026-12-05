package main

import (
	"bytes"
	"context"
	"os"
	"path/filepath"
	"strings"
	"testing"
)

// An AGENTS.md the operator keeps untracked or ignored is not drafted over.
func TestOnboardingKeepsAnUntrackedOrIgnoredFileOfTheOperator(t *testing.T) {
	for name, ignore := range map[string]string{"untracked": "", "ignored": "AGENTS.md\n"} {
		t.Run(name, func(t *testing.T) {
			files := map[string]string{}
			for n, body := range goRepoFiles {
				files[n] = body
			}
			if ignore != "" {
				files[".gitignore"] = ignore
			}
			f := newOnboardingFixture(t, files)
			own := filepath.Join(f.repo, "AGENTS.md")
			if err := os.WriteFile(own, []byte("mine\n"), 0o644); err != nil {
				t.Fatal(err)
			}
			var w bytes.Buffer
			o := &onboarding{dp: f.dp, repo: f.repo, w: &w}
			missing, err := o.missing(context.Background())
			if err != nil || len(missing) != 1 || missing[0] != ".factory.yml" {
				t.Fatalf("missing = %v, %v; want only .factory.yml", missing, err)
			}
			if !strings.Contains(w.String(), "Keeping your untracked or ignored AGENTS.md") {
				t.Errorf("output = %q, want the one line naming the kept file", w.String())
			}
			if body, _ := os.ReadFile(own); string(body) != "mine\n" {
				t.Errorf("AGENTS.md = %q, want the operator's", body)
			}
		})
	}
}

func fastForwardFixture(t *testing.T) (origin, clone string) {
	t.Helper()
	origin = commitFiles(t, map[string]string{"README.md": "x\n"})
	clone = filepath.Join(t.TempDir(), "clone")
	if out, err := runGit(t, filepath.Dir(clone), "clone", "-q", origin, clone); err != nil {
		t.Fatalf("clone: %v: %s", err, out)
	}
	if err := os.WriteFile(filepath.Join(origin, "AGENTS.md"), []byte("from the pull request\n"), 0o644); err != nil {
		t.Fatal(err)
	}
	for _, args := range [][]string{{"add", "AGENTS.md"}, {"-c", "user.name=t", "-c", "user.email=t@example.com", "commit", "-q", "-m", "onboard"}} {
		if out, err := runGit(t, origin, args...); err != nil {
			t.Fatalf("git %v: %v: %s", args, err, out)
		}
	}
	return origin, clone
}

func TestFastForwardCheckoutRefusesToOverwriteAnIgnoredOrUntrackedOnboardingFile(t *testing.T) {
	for name, ignore := range map[string]bool{"untracked": false, "ignored": true} {
		t.Run(name, func(t *testing.T) {
			_, clone := fastForwardFixture(t)
			if ignore {
				if err := os.WriteFile(filepath.Join(clone, ".git", "info", "exclude"), []byte("AGENTS.md\n"), 0o644); err != nil {
					t.Fatal(err)
				}
			}
			own := filepath.Join(clone, "AGENTS.md")
			if err := os.WriteFile(own, []byte("mine\n"), 0o644); err != nil {
				t.Fatal(err)
			}
			err := realForge{}.fastForwardCheckout(context.Background(), clone, "main")
			if err == nil || !strings.Contains(err.Error(), "was not updated") {
				t.Fatalf("err = %v, want a refusal that the checkout was not updated", err)
			}
			if ignore && !strings.Contains(err.Error(), "AGENTS.md") {
				t.Errorf("err = %v, want the ignored file named", err)
			}
			if body, _ := os.ReadFile(own); string(body) != "mine\n" {
				t.Errorf("AGENTS.md = %q, want the operator's file untouched", body)
			}
		})
	}
}

func TestFastForwardCheckoutUpdatesACleanCheckout(t *testing.T) {
	_, clone := fastForwardFixture(t)
	if err := (realForge{}).fastForwardCheckout(context.Background(), clone, "main"); err != nil {
		t.Fatal(err)
	}
	if body, _ := os.ReadFile(filepath.Join(clone, "AGENTS.md")); string(body) != "from the pull request\n" {
		t.Errorf("AGENTS.md = %q, want origin's", body)
	}
}
