package main

import (
	"bytes"
	"context"
	"os"
	"path/filepath"
	"strings"
	"testing"
)

const denyFixture = `{"tools":[
	{"name":"get_thing","inputSchema":{"type":"object"},"annotations":{"readOnlyHint":true}},
	{"name":"send_message","description":"Sends a message.","inputSchema":{"type":"object"}},
	{"name":"wipe","inputSchema":{"type":"object"},"annotations":{"destructiveHint":true}},
	{"name":"pay_invoice","inputSchema":{"type":"object"}}
]}`

func writeTemp(t *testing.T, name, body string) string {
	t.Helper()
	path := filepath.Join(t.TempDir(), name)
	if err := os.WriteFile(path, []byte(body), 0o600); err != nil {
		t.Fatalf("write %s: %v", name, err)
	}
	return path
}

func fullSetGuardfile(extra string) string {
	return `serve all
deny "pay_invoice" class="money" reason="Moves money."
` + extra + `
mcp-upstream "test/things" {
    url "https://example.test/mcp"
}
`
}

func TestLintUpstreamDenyCheckFailsOnAnUndecidedLookalike(t *testing.T) {
	spec := writeTemp(t, "things.mcp.kdl", fullSetGuardfile(""))
	fixture := writeTemp(t, "tools.json", denyFixture)
	var out bytes.Buffer
	err := runLintUpstream(context.Background(), &out, []string{spec, "--deny-check", "--from", fixture})
	if err == nil || !strings.Contains(err.Error(), "2 served tools") {
		t.Fatalf("err = %v, want two findings", err)
	}
	want := "send_message\tsend-as-owner\tname \"send\", name \"message\", description \"sends\"\n" +
		"wipe\tirreversible-delete\tdestructiveHint=true\n"
	if out.String() != want {
		t.Fatalf("stdout = %q, want %q", out.String(), want)
	}
}

func TestLintUpstreamDenyCheckPassesOnceEachIsDecided(t *testing.T) {
	spec := writeTemp(t, "things.mcp.kdl", fullSetGuardfile(`deny "send_message" class="send-as-owner" reason="Posts as Kai."
accept "wipe" reason="Wipes a scratch cache the upstream rebuilds."`))
	fixture := writeTemp(t, "tools.json", denyFixture)
	var out bytes.Buffer
	if err := runLintUpstream(context.Background(), &out, []string{spec, "--deny-check", "--from", fixture}); err != nil {
		t.Fatalf("runLintUpstream: %v", err)
	}
	// The served set: the listing minus both denies, sorted.
	if got, want := out.String(), "get_thing\nwipe\n"; got != want {
		t.Fatalf("stdout = %q, want %q", got, want)
	}
}

func TestLintUpstreamDenyCheckOnAnAllowlistReadsOnlyItsTools(t *testing.T) {
	fixture := writeTemp(t, "tools.json", denyFixture)
	var out bytes.Buffer
	err := runLintUpstream(context.Background(), &out, []string{"--tool", "get_thing", "--tool", "wipe", "--deny-check", "--from", fixture})
	if err == nil || !strings.Contains(err.Error(), "1 served tools") || !strings.HasPrefix(out.String(), "wipe\t") {
		t.Fatalf("err = %v stdout = %q, want wipe alone", err, out.String())
	}
	out.Reset()
	argv := []string{"--tool", "get_thing", "--tool", "wipe", "--accept", "wipe=Rebuilt on demand.", "--deny-check", "--from", fixture}
	if err := runLintUpstream(context.Background(), &out, argv); err != nil {
		t.Fatalf("runLintUpstream with accept: %v", err)
	}
}

func TestLintUpstreamFullSetFromFlagsListsTheUpstream(t *testing.T) {
	ts := hintedUpstream(t)
	defer ts.Close()
	var out bytes.Buffer
	argv := []string{"--upstream", ts.URL + "/mcp", "--serve-all", "--deny", "delete_thing=irreversible-delete:No undo."}
	if err := runLintUpstream(context.Background(), &out, argv); err != nil {
		t.Fatalf("runLintUpstream: %v", err)
	}
	if got, want := out.String(), "get_thing\nmystery\n"; got != want {
		t.Fatalf("stdout = %q, want %q", got, want)
	}
}

func TestLintUpstreamRefusesAMisstatedDenyPolicy(t *testing.T) {
	for name, tc := range map[string]struct {
		argv []string
		want string
	}{
		"deny without serve-all": {[]string{"--tool", "a", "--deny", "b=money:r"}, "needs `serve all`"},
		"serve-all beside tool":  {[]string{"--tool", "a", "--serve-all"}, "takes no allowlist"},
		"bad class":              {[]string{"--serve-all", "--deny", "b=rude:r"}, "not one of"},
		"read-only on full set":  {[]string{"--serve-all", "--read-only", "heuristic"}, "has none"},
		"from without check":     {[]string{"--tool", "a", "--from", "x.json"}, "needs --deny-check"},
	} {
		t.Run(name, func(t *testing.T) {
			err := runLintUpstream(context.Background(), &bytes.Buffer{}, tc.argv)
			if err == nil || !strings.Contains(err.Error(), tc.want) {
				t.Fatalf("err = %v, want %q", err, tc.want)
			}
		})
	}
}

func TestLintPrintsAStarForTheFullSet(t *testing.T) {
	spec := writeTemp(t, "things.mcp.kdl", fullSetGuardfile(""))
	var out bytes.Buffer
	if err := runLintTo(&out, &bytes.Buffer{}, []string{spec}); err != nil {
		t.Fatalf("lint: %v", err)
	}
	if got, want := out.String(), "*\nmcp_beaver_info\n"; got != want {
		t.Fatalf("stdout = %q, want %q", got, want)
	}
}

func TestServeUpstreamStillRefusesAnEmptyAllowlist(t *testing.T) {
	err := runServeUpstream(context.Background(), []string{"--upstream", "https://example.test/mcp"})
	if err == nil || !strings.Contains(err.Error(), "at least one allowlisted tool, or `serve all`") {
		t.Fatalf("err = %v", err)
	}
}
