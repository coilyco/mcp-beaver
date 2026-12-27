package scripts_test

import (
	"os"
	"os/exec"
	"path/filepath"
	"strings"
	"testing"
)

const stubDocker = `#!/bin/sh
echo "$1" >> "$STUB_DIR/calls"
case "$1" in
  manifest)
    case "$MANIFEST" in
      present) exit 0 ;;
      error) echo "Get ghcr.io: unauthorized" >&2; exit 1 ;;
      *) [ -f "$STUB_DIR/pushed" ] && exit 0
         echo "no such manifest: ghcr.io/coilyco/mcp-beaver:tag" >&2; exit 1 ;;
    esac ;;
  push) touch "$STUB_DIR/pushed" ;;
  buildx) echo "sha256:feedface" ;;
esac
`

// publish runs publish-image.sh against a stub docker, with image-impact stubbed to
// answer true, and returns its exit error, the docker verbs called and the outputs file.
func publish(t *testing.T, manifest string) (error, string, string) {
	t.Helper()
	dir := t.TempDir()
	bin := filepath.Join(dir, "bin")
	if err := os.MkdirAll(bin, 0o755); err != nil {
		t.Fatal(err)
	}
	if err := os.WriteFile(filepath.Join(bin, "docker"), []byte(stubDocker), 0o755); err != nil {
		t.Fatal(err)
	}
	work := filepath.Join(dir, "work")
	if err := os.MkdirAll(filepath.Join(work, "scripts"), 0o755); err != nil {
		t.Fatal(err)
	}
	impact := "#!/bin/sh\necho true\n"
	if err := os.WriteFile(filepath.Join(work, "scripts", "image-impact.sh"), []byte(impact), 0o755); err != nil {
		t.Fatal(err)
	}
	script, err := filepath.Abs("publish-image.sh")
	if err != nil {
		t.Fatal(err)
	}
	outputs := filepath.Join(dir, "outputs")
	cmd := exec.Command("bash", script)
	cmd.Dir = work
	cmd.Env = append(os.Environ(),
		"PATH="+bin+":"+os.Getenv("PATH"),
		"STUB_DIR="+dir,
		"GITHUB_TOKEN=t",
		"GITHUB_SHA="+strings.Repeat("b", 40),
		"GITHUB_OUTPUT="+outputs,
		"MANIFEST="+manifest,
	)
	runErr := cmd.Run()
	calls, _ := os.ReadFile(filepath.Join(dir, "calls"))
	out, _ := os.ReadFile(outputs)
	return runErr, string(calls), string(out)
}

// called reports whether docker was run with exactly this verb.
func called(calls, verb string) bool {
	for _, line := range strings.Split(calls, "\n") {
		if line == verb {
			return true
		}
	}
	return false
}

func TestPublishBuildsOnlyAnAbsentTag(t *testing.T) {
	err, calls, out := publish(t, "absent")
	if err != nil {
		t.Fatalf("absent tag: %v", err)
	}
	if !called(calls, "build") || !called(calls, "push") {
		t.Errorf("absent tag was not built and pushed: %q", calls)
	}
	if !strings.Contains(out, "published=true") {
		t.Errorf("absent tag did not report published=true: %q", out)
	}
}

func TestPublishLeavesAnExistingTagAlone(t *testing.T) {
	err, calls, out := publish(t, "present")
	if err != nil {
		t.Fatalf("existing tag: %v", err)
	}
	if called(calls, "build") || called(calls, "push") {
		t.Errorf("existing tag was rebuilt or pushed: %q", calls)
	}
	if !strings.Contains(out, "published=true") {
		t.Errorf("a re-run must still report published=true: %q", out)
	}
}

func TestPublishFailsOnARegistryError(t *testing.T) {
	err, calls, _ := publish(t, "error")
	if err == nil {
		t.Fatal("a registry error was read as an absent tag")
	}
	if called(calls, "build") || called(calls, "push") {
		t.Errorf("a registry error still built: %q", calls)
	}
}
