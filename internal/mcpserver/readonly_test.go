package mcpserver

import (
	"net/http/httptest"
	"strings"
	"testing"
)

const readOnlySpec = `
wrap ward mcp test {
    base-url "http://127.0.0.1:1"
    auth bearer { value literal "unused" }
    can get thing { path "/things/{id}"; }
    can create decision { path "/decide"; }
    can delete thing { path "/things/{id}"; }
}`

func readOnlyHints(t *testing.T, spec string) map[string]bool {
	t.Helper()
	s, err := New("test", "test.mcp.kdl", []byte(spec))
	if err != nil {
		t.Fatalf("New: %v", err)
	}
	ts := httptest.NewServer(s.Handler())
	t.Cleanup(ts.Close)
	resp := postToServer(t, ts.Client(), ts.URL+"/mcp", "", `{"jsonrpc":"2.0","id":1,"method":"tools/list"}`)
	out := map[string]bool{}
	for _, tool := range toolList(t, decodeRPCResponse(t, resp)) {
		annotations, _ := tool["annotations"].(map[string]any)
		hint, _ := annotations["readOnlyHint"].(bool)
		out[tool["name"].(string)] = hint
	}
	return out
}

func TestReadOnlyDeclarationSetsTheHint(t *testing.T) {
	if readOnlyHints(t, readOnlySpec)["create_decision"] {
		t.Fatal("an undeclared POST reads as read-only")
	}
	hints := readOnlyHints(t, `read-only "create_decision" reason="Stores nothing."`+"\n"+readOnlySpec)
	if !hints["create_decision"] || !hints["get_thing"] || hints["delete_thing"] {
		t.Fatalf("hints = %v", hints)
	}
}

func TestReadOnlyFailsClosed(t *testing.T) {
	for name, tc := range map[string]struct{ node, want string }{
		"unknown tool":     {`read-only "create_nothing" reason="x"`, "not a grant-backed tool"},
		"info tool":        {`read-only "mcp_beaver_info" reason="x"`, "not a grant-backed tool"},
		"destructive":      {`read-only "delete_thing" reason="x"`, "destructive"},
		"already":          {`read-only "get_thing" reason="x"`, "already marks read-only"},
		"no reason":        {`read-only "create_decision"`, "non-empty reason="},
		"blank reason":     {`read-only "create_decision" reason=" "`, "non-empty reason="},
		"unknown property": {`read-only "create_decision" why="x"`, `unknown ` + "`read-only`" + ` property`},
		"child":            {`read-only "create_decision" { reason "x"; }`, "takes no children"},
		"duplicate": {"read-only \"create_decision\" reason=\"x\"\nread-only \"create_decision\" reason=\"y\"",
			"duplicate `read-only`"},
	} {
		t.Run(name, func(t *testing.T) {
			_, err := New("test", "test.mcp.kdl", []byte(tc.node+"\n"+readOnlySpec))
			if err == nil {
				t.Fatalf("New accepted %q", tc.node)
			}
			if !strings.Contains(err.Error(), tc.want) {
				t.Fatalf("error = %q, want it to contain %q", err, tc.want)
			}
		})
	}
}
