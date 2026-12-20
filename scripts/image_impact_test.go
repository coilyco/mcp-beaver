package scripts_test

import (
	"os"
	"os/exec"
	"path/filepath"
	"strings"
	"testing"
)

// repo builds a throwaway history and returns its directory and a committer
// that writes one file per commit and returns the new sha.
func repo(t *testing.T) (string, func(path string) string) {
	t.Helper()
	dir := t.TempDir()
	git := func(args ...string) string {
		cmd := exec.Command("git", append([]string{"-c", "user.name=t", "-c", "user.email=t@example.com",
			"-c", "commit.gpgsign=false"}, args...)...)
		cmd.Dir = dir
		out, err := cmd.CombinedOutput()
		if err != nil {
			t.Fatalf("git %v: %v: %s", args, err, out)
		}
		return strings.TrimSpace(string(out))
	}
	git("init", "-q")
	n := 0
	return dir, func(path string) string {
		n++
		full := filepath.Join(dir, path)
		if err := os.MkdirAll(filepath.Dir(full), 0o755); err != nil {
			t.Fatal(err)
		}
		if err := os.WriteFile(full, []byte(strings.Repeat("x", n)), 0o644); err != nil {
			t.Fatal(err)
		}
		git("add", "-A")
		git("commit", "-q", "-m", path)
		return git("rev-parse", "HEAD")
	}
}

// impact runs the script with a probe that knows only the published shas.
func impact(t *testing.T, dir, head, event string, published ...string) string {
	t.Helper()
	probe := filepath.Join(t.TempDir(), "probe")
	body := "#!/bin/sh\ncase \"$1\" in\n"
	for _, sha := range published {
		body += "  img:" + sha + ") exit 0 ;;\n"
	}
	body += "esac\nexit 1\n"
	if err := os.WriteFile(probe, []byte(body), 0o755); err != nil {
		t.Fatal(err)
	}
	script, err := filepath.Abs("image-impact.sh")
	if err != nil {
		t.Fatal(err)
	}
	cmd := exec.Command("sh", script, "img", head)
	cmd.Dir = dir
	cmd.Env = append(os.Environ(), "IMAGE_PROBE="+probe, "IMAGE_EVENT="+event)
	out, err := cmd.Output()
	if err != nil {
		t.Fatalf("image-impact: %v", err)
	}
	return strings.TrimSpace(string(out))
}

func TestImageImpact(t *testing.T) {
	dir, commit := repo(t)
	base := commit("cmd/main.go")
	docs := commit("docs/a.md")
	if got := impact(t, dir, docs, "push", base); got != "false" {
		t.Errorf("docs-only commit = %s, want false", got)
	}
	if got := impact(t, dir, docs, "workflow_dispatch", base); got != "true" {
		t.Errorf("manual dispatch = %s, want true", got)
	}
	code := commit("internal/a.go")
	if got := impact(t, dir, code, "push", base); got != "true" {
		t.Errorf("runtime commit = %s, want true", got)
	}
	// The runtime commit's publish failed, so only base has an image.
	after := commit("docs/b.md")
	if got := impact(t, dir, after, "push", base); got != "true" {
		t.Errorf("docs commit after an unpublished runtime commit = %s, want true", got)
	}
	if got := impact(t, dir, after, "push"); got != "true" {
		t.Errorf("no published ancestor = %s, want true", got)
	}
}
