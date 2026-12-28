package mcpserver

import (
	"context"
	"encoding/json"
	"net/http"
	"net/http/httptest"
	"strings"
	"testing"

	"github.com/modelcontextprotocol/go-sdk/mcp"
)

func stampSpec(extra string) string {
	return `serve all

` + extra + `
mcp-upstream "test/things" {
    url "https://example.test/mcp"
}
`
}

func TestParseStampReadsItsPropertiesAndDefaults(t *testing.T) {
	spec, err := ParseUpstreamSpec("t.mcp.kdl", []byte(stampSpec(`stamp "PostComment" argument="body" header="x-agent-origin" prefix="Seat: "
stamp "CreateIssue" argument="description" header="x-agent-origin"`)))
	if err != nil {
		t.Fatalf("ParseUpstreamSpec: %v", err)
	}
	want := []ArgStamp{
		{Tool: "PostComment", Argument: "body", Header: "X-Agent-Origin", Prefix: "Seat: "},
		{Tool: "CreateIssue", Argument: "description", Header: "X-Agent-Origin", Prefix: "Origin: "},
	}
	if len(spec.Stamps) != len(want) || spec.Stamps[0] != want[0] || spec.Stamps[1] != want[1] {
		t.Fatalf("stamps = %+v, want %+v", spec.Stamps, want)
	}
	if got := spec.Options().Stamps; len(got) != 2 {
		t.Fatalf("Options carried %d stamps, want 2", len(got))
	}
}

func TestParseStampRefusesWhatItCannotHonour(t *testing.T) {
	for name, node := range map[string]string{
		"no argument":   `stamp "PostComment" header="x-agent-origin"`,
		"no header":     `stamp "PostComment" argument="body"`,
		"unknown prop":  `stamp "PostComment" argument="body" header="x-agent-origin" suffix="x"`,
		"a credential":  `stamp "PostComment" argument="body" header="authorization"`,
		"a child":       "stamp \"PostComment\" argument=\"body\" header=\"x-agent-origin\" {\n argument \"x\"\n}",
		"a long prefix": `stamp "PostComment" argument="body" header="x-agent-origin" prefix="` + strings.Repeat("x", 41) + `"`,
		"a duplicate":   "stamp \"PostComment\" argument=\"body\" header=\"x-agent-origin\"\nstamp \"PostComment\" argument=\"body\" header=\"x-agent-origin\"",
		"a denied tool": "deny \"PostComment\" class=\"irreversible-delete\" reason=\"x\"\nstamp \"PostComment\" argument=\"body\" header=\"x-agent-origin\"",
	} {
		if _, err := ParseUpstreamSpec("t.mcp.kdl", []byte(stampSpec(node))); err == nil {
			t.Errorf("%s was accepted, want fail-closed", name)
		}
	}
}

func TestValidateStampsRefusesAToolNobodyServes(t *testing.T) {
	err := validateStamps([]ArgStamp{{Tool: "absent", Argument: "body", Header: "X-Agent-Origin"}}, []string{"PostComment"})
	if err == nil || !strings.Contains(err.Error(), "nothing would apply it") {
		t.Fatalf("err = %v, want it to name the consequence", err)
	}
}

func TestStampValueKeepsOnlyASeatsCharacters(t *testing.T) {
	for in, want := range map[string]string{
		"eng-platform-perky-beetle":      "eng-platform-perky-beetle",
		"seat\n\n[x](https://evil.test)": "seatxhttps:evil.test",
		"  spaced name  ":                "spacedname",
		"":                               "",
		"!!!":                            "",
		strings.Repeat("a", 200):         strings.Repeat("a", stampMaxValue),
	} {
		if got := stampValue(in); got != want {
			t.Errorf("stampValue(%q) = %q, want %q", in, got, want)
		}
	}
}

// seen is the arguments a stamped handler passed on.
func runStamped(t *testing.T, stamps []ArgStamp, header, arguments string) (seen string, result *mcp.CallToolResult) {
	t.Helper()
	next := func(_ context.Context, req *mcp.CallToolRequest) (*mcp.CallToolResult, error) {
		seen = string(req.Params.Arguments)
		return &mcp.CallToolResult{}, nil
	}
	ctx := context.Background()
	if header != "" {
		ctx = withInboundHeaders(ctx, http.Header{"X-Agent-Origin": []string{header}})
	}
	req := &mcp.CallToolRequest{Params: &mcp.CallToolParamsRaw{Name: "PostComment", Arguments: json.RawMessage(arguments)}}
	result, err := withStamps(stamps, next)(ctx, req)
	if err != nil {
		t.Fatalf("handler: %v", err)
	}
	return seen, result
}

func TestWithStampsAppendsTheCallersLineAfterABlankLine(t *testing.T) {
	stamps := []ArgStamp{{Tool: "PostComment", Argument: "body", Header: "X-Agent-Origin", Prefix: "Seat: "}}
	seen, _ := runStamped(t, stamps, "eng-platform-perky-beetle", `{"body":"Fixed it.\n","target":{"id":"1"}}`)
	var args map[string]any
	if err := json.Unmarshal([]byte(seen), &args); err != nil {
		t.Fatalf("upstream arguments %q: %v", seen, err)
	}
	if args["body"] != "Fixed it.\n\nSeat: eng-platform-perky-beetle" {
		t.Errorf("body = %q, want the line after a blank line", args["body"])
	}
	if args["target"] == nil {
		t.Error("another argument was dropped")
	}
}

func TestWithStampsLeavesACallWithNoHeaderByteForByte(t *testing.T) {
	stamps := []ArgStamp{{Tool: "PostComment", Argument: "body", Header: "X-Agent-Origin", Prefix: "Seat: "}}
	body := `{"body":"Fixed it.","target":{"id":"1"}}`
	if seen, _ := runStamped(t, stamps, "", body); seen != body {
		t.Errorf("a call with no header became %q", seen)
	}
	if seen, _ := runStamped(t, stamps, "!!!", body); seen != body {
		t.Errorf("a header with nothing usable in it became %q", seen)
	}
}

func TestWithStampsCreatesAnAbsentArgumentAndDoesNotRepeatItself(t *testing.T) {
	stamps := []ArgStamp{{Tool: "CreateIssue", Argument: "description", Header: "X-Agent-Origin", Prefix: "Seat: "}}
	seen, _ := runStamped(t, stamps, "sirens", `{"title":"t"}`)
	var args map[string]any
	_ = json.Unmarshal([]byte(seen), &args)
	if args["description"] != "Seat: sirens" {
		t.Errorf("description = %q, want the line alone", args["description"])
	}
	again, _ := runStamped(t, stamps, "sirens", `{"title":"t","description":"Body.\n\nSeat: sirens"}`)
	_ = json.Unmarshal([]byte(again), &args)
	if args["description"] != "Body.\n\nSeat: sirens" {
		t.Errorf("a body already ending in the line became %q", args["description"])
	}
}

func TestWithStampsRefusesANonStringArgument(t *testing.T) {
	stamps := []ArgStamp{{Tool: "PostComment", Argument: "body", Header: "X-Agent-Origin", Prefix: "Seat: "}}
	seen, result := runStamped(t, stamps, "sirens", `{"body":{"x":1}}`)
	if seen != "" || result == nil || !result.IsError {
		t.Errorf("a non-string body reached the upstream (seen %q, result %+v)", seen, result)
	}
}

// Through a real proxy, over the HTTP tool API that carries the caller's headers.
func TestStampReachesTheUpstreamThroughAProxy(t *testing.T) {
	upstreamServer := upstreamTool(t, "PostComment", "post", `{"type":"object","properties":{"body":{"type":"string"}}}`,
		func(_ context.Context, _ *mcp.CallToolRequest, args map[string]any) (*mcp.CallToolResult, any, error) {
			body, _ := args["body"].(string)
			return &mcp.CallToolResult{Content: []mcp.Content{&mcp.TextContent{Text: body}}}, nil, nil
		})
	upstream := newUpstreamServer(t, upstreamServer)
	defer upstream.Close()
	s, err := NewProxyWithOptions(context.Background(), "proxy", "", upstream.URL+"/mcp", []string{"PostComment"},
		ProxyOptions{Stamps: []ArgStamp{{Tool: "PostComment", Argument: "body", Header: "X-Agent-Origin", Prefix: "Seat: "}}, HTTPClient: upstream.Client()})
	if err != nil {
		t.Fatalf("NewProxyWithOptions: %v", err)
	}
	defer func() { _ = s.Close() }()
	ts := httptest.NewServer(s.Handler())
	defer ts.Close()
	call := func(origin string) string {
		req, _ := http.NewRequestWithContext(context.Background(), http.MethodPost, ts.URL+"/api/PostComment", strings.NewReader(`{"body":"Hello."}`))
		req.Header.Set("Content-Type", "application/json")
		if origin != "" {
			req.Header.Set("X-Agent-Origin", origin)
		}
		resp, err := ts.Client().Do(req)
		if err != nil {
			t.Fatal(err)
		}
		content, _ := decodeAPIResult(t, resp)["content"].([]any)
		first, _ := content[0].(map[string]any)
		text, _ := first["text"].(string)
		return text
	}
	if got := call("eng-platform-perky-beetle"); got != "Hello.\n\nSeat: eng-platform-perky-beetle" {
		t.Errorf("upstream saw %q, want the caller named after the body", got)
	}
	if got := call(""); got != "Hello." {
		t.Errorf("a call with no header reached the upstream as %q", got)
	}
}
