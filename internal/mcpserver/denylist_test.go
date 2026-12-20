package mcpserver

import (
	"bytes"
	"context"
	"log/slog"
	"net/http/httptest"
	"strings"
	"sync"
	"testing"

	"github.com/modelcontextprotocol/go-sdk/mcp"
)

func fullSetSpec(url, extra string) string {
	return `serve all

deny "delete_thing" class="irreversible-delete" reason="Deletes a thing with no undo."
` + extra + `
mcp-upstream "test/things" {
    url "` + url + `"
}
`
}

func TestParseUpstreamSpecReadsTheDenyPolicy(t *testing.T) {
	spec, err := ParseUpstreamSpec("things.mcp.kdl", []byte(fullSetSpec("https://example.test/mcp", `accept "mystery" reason="Reviewed, it reads."`)))
	if err != nil {
		t.Fatalf("ParseUpstreamSpec: %v", err)
	}
	p := spec.Options().Policy
	if !p.ServeAll || len(spec.Tools) != 0 {
		t.Fatalf("policy = %+v tools = %v, want serve all with no allowlist", p, spec.Tools)
	}
	if len(p.Denies) != 1 || p.Denies[0] != (ToolDeny{Tool: "delete_thing", Class: DenyIrreversibleDelete, Reason: "Deletes a thing with no undo."}) {
		t.Fatalf("denies = %+v", p.Denies)
	}
	if len(p.Accepts) != 1 || p.Accepts[0].Tool != "mystery" {
		t.Fatalf("accepts = %+v", p.Accepts)
	}
}

func TestParseUpstreamSpecFailsClosedOnTheDenyPolicy(t *testing.T) {
	const url = `url "https://example.test/mcp"`
	cases := map[string]struct{ src, want string }{
		"deny beside an allowlist": {`deny "x" class="money" reason="r"
mcp-upstream "t/t" { ` + url + `; can "y" }`, "needs `serve all`"},
		"serve all beside can": {`serve all
mcp-upstream "t/t" { ` + url + `; can "y" }`, "takes no allowlist"},
		"unknown class":       {"serve all\ndeny \"x\" class=\"rude\" reason=\"r\"\nmcp-upstream \"t/t\" { " + url + " }", "not one of"},
		"missing class":       {"serve all\ndeny \"x\" reason=\"r\"\nmcp-upstream \"t/t\" { " + url + " }", "not one of"},
		"empty reason":        {"serve all\ndeny \"x\" class=\"money\" reason=\" \"\nmcp-upstream \"t/t\" { " + url + " }", "non-empty reason"},
		"no reason":           {"serve all\ndeny \"x\" class=\"money\"\nmcp-upstream \"t/t\" { " + url + " }", "non-empty reason"},
		"accept no reason":    {"accept \"x\"\nmcp-upstream \"t/t\" { " + url + "; can \"x\" }", "non-empty reason"},
		"deny and accept":     {"serve all\ndeny \"x\" class=\"money\" reason=\"r\"\naccept \"x\" reason=\"r\"\nmcp-upstream \"t/t\" { " + url + " }", "one decision per tool"},
		"duplicate deny":      {"serve all\ndeny \"x\" class=\"money\" reason=\"r\"\ndeny \"x\" class=\"money\" reason=\"r\"\nmcp-upstream \"t/t\" { " + url + " }", "one decision per tool"},
		"serve something":     {"serve some\nmcp-upstream \"t/t\" { " + url + " }", "exactly `serve all`"},
		"unknown property":    {"serve all\ndeny \"x\" class=\"money\" reason=\"r\" why=\"w\"\nmcp-upstream \"t/t\" { " + url + " }", "unknown `deny` property"},
		"confirm on a denied": {fullSetSpec("https://example.test/mcp", `confirm "delete_thing"`), "which `deny` refuses"},
	}
	for name, tc := range cases {
		t.Run(name, func(t *testing.T) {
			_, err := ParseUpstreamSpec("t.mcp.kdl", []byte(tc.src))
			if err == nil || !strings.Contains(err.Error(), tc.want) {
				t.Fatalf("err = %v, want it to contain %q", err, tc.want)
			}
		})
	}
}

// An empty allowlist without the opt-in still refuses, so nothing widens by omission.
func TestProxyWithoutServeAllStillRefusesAnEmptyAllowlist(t *testing.T) {
	ts := hintedUpstream(t)
	defer ts.Close()
	_, err := NewProxyWithOptions(context.Background(), "things", "", ts.URL+"/mcp", nil, ProxyOptions{})
	if err == nil || !strings.Contains(err.Error(), "allowlist is empty") {
		t.Fatalf("err = %v, want the empty allowlist refused", err)
	}
}

func TestProxyServesTheFullSetMinusDenies(t *testing.T) {
	ts := hintedUpstream(t)
	defer ts.Close()
	spec, err := ParseUpstreamSpec("things.mcp.kdl", []byte(fullSetSpec(ts.URL+"/mcp", "")))
	if err != nil {
		t.Fatalf("ParseUpstreamSpec: %v", err)
	}
	s, err := NewProxyWithOptions(context.Background(), "things", "things.mcp.kdl", spec.URL, spec.Tools, spec.Options())
	if err != nil {
		t.Fatalf("NewProxyWithOptions: %v", err)
	}
	defer func() { _ = s.Close() }()
	if got := strings.Join(s.ToolNames(), ","); got != "get_thing,mystery,mcp_beaver_info" {
		t.Fatalf("ToolNames = %q, want every upstream tool but the denied one", got)
	}
	client := newFullSetClient(t, s)
	if listed := client.listed(); strings.Contains(listed, "delete_thing") {
		t.Fatalf("tools/list carries the denied tool: %s", listed)
	}
	text, isErr := client.call("delete_thing", `{}`)
	if !isErr || !strings.Contains(text, "denied on this server (irreversible-delete): Deletes a thing with no undo.") {
		t.Fatalf("delete_thing = %q isError=%v, want the deny refusal naming class and reason", text, isErr)
	}
	if res := string(client.rpc("tools/call", `{"name":"mystery","arguments":{}}`).Result); strings.Contains(res, `"isError":true`) {
		t.Fatalf("mystery = %s, want it served", res)
	}
	// An unlisted name nobody denied keeps the allowlist refusal.
	if text, _ := client.call("nope", `{}`); !strings.Contains(text, "is not on this server's allowlist") {
		t.Fatalf("nope = %q", text)
	}
}

func TestProxyFullSetRefusesADenyListThatLeavesNothing(t *testing.T) {
	ts := hintedUpstream(t)
	defer ts.Close()
	policy := DenyPolicy{ServeAll: true}
	for _, name := range []string{"get_thing", "delete_thing", "mystery"} {
		policy.Denies = append(policy.Denies, ToolDeny{Tool: name, Class: DenyMoney, Reason: "r"})
	}
	_, err := NewProxyWithOptions(context.Background(), "things", "", ts.URL+"/mcp", nil, ProxyOptions{Policy: policy})
	if err == nil || !strings.Contains(err.Error(), "no upstream tool outside the deny list") {
		t.Fatalf("err = %v", err)
	}
}

func TestFullSetHoldsADestructiveToolListedAtStartup(t *testing.T) {
	upstream := mcp.NewServer(&mcp.Implementation{Name: "up", Version: "0.1.0"}, nil)
	find, findHandler := readOnlyTool("find", `{"type":"object","properties":{}}`, "found")
	mcp.AddTool(upstream, find, findHandler)
	wipe, wipeHandler := destructiveTool("wipe")
	mcp.AddTool(upstream, wipe, wipeHandler)
	archive, archiveHandler := destructiveTool("archive")
	mcp.AddTool(upstream, archive, archiveHandler)
	upstreamTS := newUpstreamServer(t, upstream)
	t.Cleanup(upstreamTS.Close)
	policy := DenyPolicy{ServeAll: true, Accepts: []ToolAccept{{Tool: "archive", Reason: "Archive is undoable."}}}
	s, err := NewProxyWithOptions(context.Background(), "proxy", "", upstreamTS.URL+"/mcp", nil, ProxyOptions{Policy: policy, HTTPClient: upstreamTS.Client()})
	if err != nil {
		t.Fatalf("NewProxyWithOptions: %v", err)
	}
	t.Cleanup(func() { _ = s.Close() })
	client := newFullSetClient(t, s)

	if listed := client.listed(); strings.Contains(listed, `"wipe"`) || !strings.Contains(listed, `"archive"`) {
		t.Fatalf("tools/list = %s, want the accepted tool and not the unreviewed one", listed)
	}
	if text, isErr := client.call("wipe", `{}`); !isErr || !strings.Contains(text, "is withheld") {
		t.Fatalf("wipe = %q isError=%v, want the held refusal", text, isErr)
	}
}

func newFullSetClient(t *testing.T, s *Server) *driftClient {
	t.Helper()
	ts := httptest.NewServer(s.Handler())
	t.Cleanup(ts.Close)
	initResp := postToServer(t, ts.Client(), ts.URL+"/mcp", "", `{"jsonrpc":"2.0","id":1,"method":"initialize","params":{"protocolVersion":"2025-03-26","capabilities":{},"clientInfo":{"name":"mcp-beaver-test","version":"0.1.0"}}}`)
	id := initResp.Header.Get("Mcp-Session-Id")
	if out := decodeRPCResponse(t, initResp); out.Error != nil {
		t.Fatalf("initialize error: %+v", out.Error)
	}
	return &driftClient{t: t, ts: ts, sessionID: id, id: 1}
}

func destructiveTool(name string) (*mcp.Tool, mcp.ToolHandlerFor[map[string]any, any]) {
	yes := true
	tool, handler := readOnlyTool(name, `{"type":"object","properties":{}}`, name+"-ran")
	tool.Annotations = &mcp.ToolAnnotations{DestructiveHint: &yes}
	return tool, handler
}

// A tool the upstream adds after startup passes through unless it carries
// destructiveHint=true, which holds it until a guardfile names it.
func TestFullSetHoldsANewDestructiveTool(t *testing.T) {
	var logged bytes.Buffer
	var logMu sync.Mutex
	previous := logger
	logger = slog.New(slog.NewTextHandler(&lockedWriter{w: &logged, mu: &logMu}, &slog.HandlerOptions{Level: slog.LevelWarn}))
	t.Cleanup(func() { logger = previous })

	upstream := mcp.NewServer(&mcp.Implementation{Name: "up", Version: "0.1.0"}, nil)
	find, findHandler := readOnlyTool("find", `{"type":"object","properties":{}}`, "found")
	mcp.AddTool(upstream, find, findHandler)
	upstreamTS := newUpstreamServer(t, upstream)
	t.Cleanup(upstreamTS.Close)
	policy := DenyPolicy{ServeAll: true, Accepts: []ToolAccept{{Tool: "archive", Reason: "Archive is undoable."}}}
	s, err := NewProxyWithOptions(context.Background(), "proxy", "", upstreamTS.URL+"/mcp", nil, ProxyOptions{Policy: policy, HTTPClient: upstreamTS.Client()})
	if err != nil {
		t.Fatalf("NewProxyWithOptions: %v", err)
	}
	t.Cleanup(func() { _ = s.Close() })
	client := newFullSetClient(t, s)

	wipe, wipeHandler := destructiveTool("wipe")
	mcp.AddTool(upstream, wipe, wipeHandler)
	archive, archiveHandler := destructiveTool("archive")
	mcp.AddTool(upstream, archive, archiveHandler)
	fresh, freshHandler := readOnlyTool("fresh", `{"type":"object","properties":{}}`, "fresh-ran")
	mcp.AddTool(upstream, fresh, freshHandler)

	// Any call re-lists the upstream, which is where a new tool is seen.
	if text, isErr := client.call("find", `{}`); isErr || text != "found" {
		t.Fatalf("find = %q isError=%v", text, isErr)
	}
	listed := client.listed()
	if strings.Contains(listed, `"wipe"`) {
		t.Fatalf("tools/list carries the held tool: %s", listed)
	}
	if !strings.Contains(listed, `"fresh"`) || !strings.Contains(listed, `"archive"`) {
		t.Fatalf("tools/list = %s, want the new non-destructive and the accepted tools", listed)
	}
	if text, isErr := client.call("fresh", `{}`); isErr || text != "fresh-ran" {
		t.Fatalf("fresh = %q isError=%v", text, isErr)
	}
	if text, isErr := client.call("archive", `{}`); isErr || text != "archive-ran" {
		t.Fatalf("archive = %q isError=%v", text, isErr)
	}
	text, isErr := client.call("wipe", `{}`)
	if !isErr || !strings.Contains(text, "is withheld") || !strings.Contains(text, "destructiveHint") {
		t.Fatalf("wipe = %q isError=%v, want the held refusal", text, isErr)
	}
	// A second listing does not log the same hold twice.
	_, _ = client.call("find", `{}`)
	logMu.Lock()
	defer logMu.Unlock()
	if n := strings.Count(logged.String(), "upstream tool withheld"); n != 1 || !strings.Contains(logged.String(), "wipe") {
		t.Fatalf("logged %d holds: %s", n, logged.String())
	}
}

type lockedWriter struct {
	w  *bytes.Buffer
	mu *sync.Mutex
}

func (l *lockedWriter) Write(p []byte) (int, error) {
	l.mu.Lock()
	defer l.mu.Unlock()
	return l.w.Write(p)
}

func hinted(name, description string, readOnly bool, destructive *bool) *mcp.Tool {
	return &mcp.Tool{Name: name, Description: description, Annotations: &mcp.ToolAnnotations{ReadOnlyHint: readOnly, DestructiveHint: destructive}}
}

func TestDenyCheckSuggestsAClassForEachLookalike(t *testing.T) {
	yes := true
	tools := []*mcp.Tool{
		hinted("send_email", "Sends an email.", false, nil),
		hinted("create_refund", "", false, nil),
		hinted("purge_project", "", false, nil),
		hinted("archive", "Removes the item permanently.", false, nil),
		hinted("wipe", "", false, &yes),
		hinted("list_messages", "Lists messages and posts.", true, nil),
		hinted("search", "Search everything.", false, nil),
		hinted("charge_card", "", false, nil),
		hinted("tweet", "", false, nil),
	}
	policy := DenyPolicy{
		ServeAll: true,
		Denies:   []ToolDeny{{Tool: "charge_card", Class: DenyMoney, Reason: "r"}},
		Accepts:  []ToolAccept{{Tool: "tweet", Reason: "r"}},
	}
	got := map[string]DenyClass{}
	for _, f := range DenyCheck(tools, policy, nil) {
		got[f.Tool] = f.Class
	}
	want := map[string]DenyClass{
		"send_email":    DenySendAsOwner,
		"create_refund": DenyMoney,
		"purge_project": DenyIrreversibleDelete,
		"archive":       DenyIrreversibleDelete,
		"wipe":          DenyIrreversibleDelete,
	}
	if len(got) != len(want) {
		t.Fatalf("findings = %v, want %v", got, want)
	}
	for tool, class := range want {
		if got[tool] != class {
			t.Fatalf("%s = %q, want %q (all: %v)", tool, got[tool], class, got)
		}
	}
}

func TestDenyCheckOnAnAllowlistReadsOnlyServedTools(t *testing.T) {
	tools := []*mcp.Tool{hinted("delete_a", "", false, nil), hinted("delete_b", "", false, nil)}
	got := DenyCheck(tools, DenyPolicy{}, []string{"delete_b"})
	if len(got) != 1 || got[0].Tool != "delete_b" || got[0].Signals[0] != `name "delete"` {
		t.Fatalf("findings = %+v", got)
	}
}

func TestParseToolsFixtureReadsEachShape(t *testing.T) {
	for name, raw := range map[string]string{
		"response": `{"jsonrpc":"2.0","id":1,"result":{"tools":[{"name":"a","inputSchema":{"type":"object"}}]}}`,
		"result":   `{"tools":[{"name":"a","inputSchema":{"type":"object"}}]}`,
		"array":    `[{"name":"a","inputSchema":{"type":"object"}}]`,
	} {
		tools, err := ParseToolsFixture([]byte(raw))
		if err != nil || len(tools) != 1 || tools[0].Name != "a" {
			t.Fatalf("%s: tools=%v err=%v", name, tools, err)
		}
	}
	if _, err := ParseToolsFixture([]byte(`{"nothing":1}`)); err == nil {
		t.Fatalf("a fixture with no tools parsed")
	}
}

func TestDenyFlagsParse(t *testing.T) {
	d, err := ParseDenyFlag("pay=money:Moves money.")
	if err != nil || d != (ToolDeny{Tool: "pay", Class: DenyMoney, Reason: "Moves money."}) {
		t.Fatalf("deny = %+v err=%v", d, err)
	}
	if _, err := ParseDenyFlag("pay=money"); err == nil {
		t.Fatalf("a deny without a reason separator parsed")
	}
	a, err := ParseAcceptFlag("archive=Undoable.")
	if err != nil || a.Tool != "archive" || a.Reason != "Undoable." {
		t.Fatalf("accept = %+v err=%v", a, err)
	}
	if err := ValidateDenyPolicy(DenyPolicy{ServeAll: true, Denies: []ToolDeny{d}}, nil); err != nil {
		t.Fatalf("ValidateDenyPolicy: %v", err)
	}
}
