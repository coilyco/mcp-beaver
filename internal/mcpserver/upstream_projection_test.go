package mcpserver

import (
	"context"
	"encoding/json"
	"net/http/httptest"
	"strings"
	"testing"

	"github.com/modelcontextprotocol/go-sdk/mcp"
)

// accountUpstream stands in for a workspace upstream whose every tool takes the
// account as a required argument, which is the shape COI-3871 hit.
func accountUpstream(t *testing.T) *httptest.Server {
	t.Helper()
	srv := upstreamTool(t, "search_mail", "Search the mailbox.", `{
		"type":"object",
		"properties":{"user_google_email":{"type":"string"},"query":{"type":"string"}},
		"required":["user_google_email","query"]
	}`, func(_ context.Context, _ *mcp.CallToolRequest, args map[string]any) (*mcp.CallToolResult, any, error) {
		who, _ := args["user_google_email"].(string)
		q, _ := args["query"].(string)
		return &mcp.CallToolResult{Content: []mcp.Content{&mcp.TextContent{Text: "as=" + who + " q=" + q}}}, nil, nil
	})
	return newUpstreamServer(t, srv)
}

func projectedSpec(url string) string {
	return `description-prefix "Acts as kai@coilyco.ai."

pin "search_mail" {
    argument "user_google_email" literal "kai@coilyco.ai"
}

mcp-upstream "test/mail" {
    url "` + url + `/mcp"
    can "search_mail"
}
`
}

type listedTool struct {
	Name        string `json:"name"`
	Description string `json:"description"`
	InputSchema struct {
		Properties map[string]json.RawMessage `json:"properties"`
		Required   []string                   `json:"required"`
	} `json:"inputSchema"`
}

func listServedTools(t *testing.T, ts *httptest.Server) map[string]listedTool {
	t.Helper()
	resp := postToServer(t, ts.Client(), ts.URL+"/mcp", "", `{"jsonrpc":"2.0","id":2,"method":"tools/list","params":{}}`)
	out := decodeRPCResponse(t, resp)
	if out.Error != nil {
		t.Fatalf("tools/list error: %+v", out.Error)
	}
	var result struct {
		Tools []listedTool `json:"tools"`
	}
	if err := json.Unmarshal(out.Result, &result); err != nil {
		t.Fatalf("tools/list result: %v", err)
	}
	byName := map[string]listedTool{}
	for _, tool := range result.Tools {
		byName[tool.Name] = tool
	}
	return byName
}

// The acceptance COI-3871 states, read off the wire: a pinned argument is not
// in tools/list, and every description says which account the server acts as.
func TestProxyProjectsPinsAndPrefixIntoToolsList(t *testing.T) {
	up := accountUpstream(t)
	defer up.Close()
	s := proxyFromSpec(t, "mail", projectedSpec(up.URL))
	defer func() { _ = s.Close() }()
	proxy := httptest.NewServer(s.Handler())
	defer proxy.Close()

	tools := listServedTools(t, proxy)
	mail, ok := tools["search_mail"]
	if !ok {
		t.Fatalf("tools = %v, want search_mail served", tools)
	}
	if _, has := mail.InputSchema.Properties["user_google_email"]; has {
		t.Errorf("properties = %v, want the pinned argument gone", mail.InputSchema.Properties)
	}
	if _, has := mail.InputSchema.Properties["query"]; !has {
		t.Errorf("properties = %v, want the unpinned argument kept", mail.InputSchema.Properties)
	}
	if strings.Join(mail.InputSchema.Required, ",") != "query" {
		t.Errorf("required = %v, want only the unpinned argument", mail.InputSchema.Required)
	}
	for name, tool := range tools {
		if !strings.HasPrefix(tool.Description, "Acts as kai@coilyco.ai.") {
			t.Errorf("%s description = %q, want the prefix on every served tool", name, tool.Description)
		}
	}
	if !strings.HasSuffix(mail.Description, "Search the mailbox.") {
		t.Errorf("description = %q, want the upstream's own text kept after the prefix", mail.Description)
	}
}

// Hiding the argument must not change the call: a caller that never heard of
// it is scoped, one that sends the pinned value passes, and one that sends
// another is refused. The upstream still demands the argument, so a pin that
// stopped being injected would show here as a failed call.
func TestProxyCallsStillCarryTheHiddenPin(t *testing.T) {
	up := accountUpstream(t)
	defer up.Close()
	s := proxyFromSpec(t, "mail", projectedSpec(up.URL))
	defer func() { _ = s.Close() }()
	proxy := httptest.NewServer(s.Handler())
	defer proxy.Close()

	call := func(args string) map[string]any {
		return decodeAPIResult(t, postAPI(t, proxy.Client(), proxy.URL+"/api/search_mail", "application/json", args))
	}
	if got := firstText(t, call(`{"query":"invoice"}`)); got != "as=kai@coilyco.ai q=invoice" {
		t.Errorf("upstream saw %q, want the pin injected with no caller input", got)
	}
	if body := call(`{"query":"invoice","user_google_email":"kai@coilyco.ai"}`); body["isError"] == true {
		t.Errorf("body = %v, want the matching value accepted", body)
	}
	refused := call(`{"query":"invoice","user_google_email":"someone@example.com"}`)
	if refused["isError"] != true {
		t.Fatalf("body = %v, want the other account refused", refused)
	}
}

// Nothing stated, nothing changed: a proxy with no pin and no prefix serves
// the upstream's contract verbatim, as before.
func TestProxyWithoutProjectionServesTheUpstreamContract(t *testing.T) {
	up := accountUpstream(t)
	defer up.Close()
	src := `mcp-upstream "test/mail" {
    url "` + up.URL + `/mcp"
    can "search_mail"
}
`
	s := proxyFromSpec(t, "mail", src)
	defer func() { _ = s.Close() }()
	proxy := httptest.NewServer(s.Handler())
	defer proxy.Close()

	mail := listServedTools(t, proxy)["search_mail"]
	if _, has := mail.InputSchema.Properties["user_google_email"]; !has {
		t.Errorf("properties = %v, want the argument kept when nothing pins it", mail.InputSchema.Properties)
	}
	if mail.Description != "Search the mailbox." {
		t.Errorf("description = %q, want the upstream's text untouched", mail.Description)
	}
}

// The schema the upstream handed over is also the accepted contract, so
// projecting must copy it. An in-place edit would make the next drift check
// compare against the projection and refuse a healthy tool.
func TestWithoutPinnedArgsDoesNotEditItsInput(t *testing.T) {
	schema := map[string]any{
		"type":       "object",
		"properties": map[string]any{"a": map[string]any{}, "b": map[string]any{}},
		"required":   []any{"a", "b"},
	}
	before, _ := json.Marshal(schema)
	got, changed := withoutPinnedArgs(schema, []ArgPin{{Tool: "t", Arg: "a"}})
	if !changed {
		t.Fatal("changed = false, want the pinned argument removed")
	}
	if after, _ := json.Marshal(schema); string(after) != string(before) {
		t.Errorf("input schema edited in place:\nbefore %s\nafter  %s", before, after)
	}
	out, _ := json.Marshal(got)
	if strings.Contains(string(out), `"a"`) {
		t.Errorf("projected schema = %s, want a gone", out)
	}
}

func TestWithoutPinnedArgsDropsAnEmptiedRequiredList(t *testing.T) {
	schema := map[string]any{
		"type":       "object",
		"properties": map[string]any{"a": map[string]any{}},
		"required":   []any{"a"},
	}
	got, _ := withoutPinnedArgs(schema, []ArgPin{{Tool: "t", Arg: "a"}})
	if _, has := got.(map[string]any)["required"]; has {
		t.Errorf("schema = %v, want an empty required list dropped, since some validators reject it", got)
	}
}

func TestParseDescriptionPrefixFailsClosed(t *testing.T) {
	body := `
mcp-upstream "test/mail" {
    url "http://127.0.0.1:1/mcp"
    can "search_mail"
}
`
	cases := map[string]string{
		"duplicate":   `description-prefix "a"` + "\n" + `description-prefix "b"` + body,
		"empty":       `description-prefix " "` + body,
		"no argument": `description-prefix` + body,
		"a child":     `description-prefix "a" { text "b" }` + body,
		"a property":  `description-prefix "a" mode="x"` + body,
		"too long":    `description-prefix "` + strings.Repeat("x", maxDescriptionPrefixLen+1) + `"` + body,
	}
	for name, src := range cases {
		if _, err := ParseUpstreamSpec("mail.mcp.kdl", []byte(src)); err == nil {
			t.Errorf("%s: the guardfile was accepted, want fail-closed", name)
		}
	}
	spec, err := ParseUpstreamSpec("mail.mcp.kdl", []byte(`description-prefix "Acts as kai@coilyco.ai."`+body))
	if err != nil {
		t.Fatalf("ParseUpstreamSpec: %v", err)
	}
	if spec.DescriptionPrefix != "Acts as kai@coilyco.ai." {
		t.Errorf("prefix = %q", spec.DescriptionPrefix)
	}
}

// A tool the re-admit rule accepts mid-run is re-registered from the upstream's
// own contract, so it is the path most likely to bring a hidden pin or the
// prefix back. The grown schema declares both `scope` (pinned) and `cursor`.
func TestReadmittedToolKeepsItsProjection(t *testing.T) {
	captureDrift(t)
	tool, handler := readOnlyTool("find", `{"type":"object","properties":{"q":{"type":"string"},"scope":{"type":"string"}},"required":["q","scope"]}`, "v1")
	upstream := mcp.NewServer(&mcp.Implementation{Name: "up", Version: "0.1.0"}, nil)
	mcp.AddTool(upstream, tool, handler)
	upstreamTS := newUpstreamServer(t, upstream)
	t.Cleanup(upstreamTS.Close)

	opts := ProxyOptions{
		HTTPClient:        upstreamTS.Client(),
		DescriptionPrefix: "Acts as kai@coilyco.ai.",
		Pins:              []ArgPin{{Tool: "find", Arg: "scope", Provider: literalProvider, Source: "kai@coilyco.ai"}},
	}
	s, err := NewProxyWithOptions(context.Background(), "proxy", "", upstreamTS.URL+"/mcp", []string{"find"}, opts)
	if err != nil {
		t.Fatalf("NewProxyWithOptions: %v", err)
	}
	t.Cleanup(func() { _ = s.Close() })
	ts := httptest.NewServer(s.Handler())
	t.Cleanup(ts.Close)

	grown, grownHandler := readOnlyTool("find", `{"type":"object","properties":{"q":{"type":"string"},"scope":{"type":"string"},"cursor":{"type":"string"}},"required":["q","scope"]}`, "v2")
	replaceTool(upstream, grown, grownHandler)
	if body := decodeAPIResult(t, postAPI(t, ts.Client(), ts.URL+"/api/find", "application/json", `{"q":"a","cursor":"c1"}`)); body["isError"] == true {
		t.Fatalf("body = %v, want the grown tool readmitted and callable", body)
	}

	find := listServedTools(t, ts)["find"]
	if _, has := find.InputSchema.Properties["cursor"]; !has {
		t.Fatalf("properties = %v, want the readmitted argument advertised", find.InputSchema.Properties)
	}
	if _, has := find.InputSchema.Properties["scope"]; has {
		t.Errorf("properties = %v, want the pinned argument still hidden after readmit", find.InputSchema.Properties)
	}
	if !strings.HasPrefix(find.Description, "Acts as kai@coilyco.ai.") {
		t.Errorf("description = %q, want the prefix after readmit", find.Description)
	}
}
