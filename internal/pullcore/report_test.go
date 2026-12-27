package pullcore

import (
	"context"
	"encoding/json"
	"net/http"
	"net/http/httptest"
	"strings"
	"testing"
	"time"

	"github.com/modelcontextprotocol/go-sdk/mcp"
)

func upstream(t *testing.T) *httptest.Server {
	t.Helper()
	srv := mcp.NewServer(&mcp.Implementation{Name: "upstream", Version: "0.1.0"}, nil)
	for _, tc := range []struct {
		name        string
		annotations *mcp.ToolAnnotations
	}{
		{"get_thing", &mcp.ToolAnnotations{ReadOnlyHint: true}},
		{"delete_thing", &mcp.ToolAnnotations{ReadOnlyHint: false}},
		{"mystery", nil},
	} {
		mcp.AddTool(srv, &mcp.Tool{
			Name: tc.name, Description: "the " + tc.name + " tool",
			InputSchema: json.RawMessage(`{"type":"object","properties":{}}`),
			Annotations: tc.annotations,
		}, func(context.Context, *mcp.CallToolRequest, map[string]any) (*mcp.CallToolResult, any, error) {
			return &mcp.CallToolResult{}, nil, nil
		})
	}
	mux := http.NewServeMux()
	mux.Handle("/mcp", mcp.NewStreamableHTTPHandler(func(*http.Request) *mcp.Server { return srv },
		&mcp.StreamableHTTPOptions{JSONResponse: true}))
	return httptest.NewServer(mux)
}

func registry(t *testing.T, remote string) *httptest.Server {
	t.Helper()
	return httptest.NewServer(http.HandlerFunc(func(w http.ResponseWriter, r *http.Request) {
		if !strings.HasSuffix(r.URL.EscapedPath(), "/test%2Fthings/versions/latest") {
			http.NotFound(w, r)
			return
		}
		_ = json.NewEncoder(w).Encode(map[string]any{
			"server": map[string]any{
				"name": "test/things", "description": " Things. ",
				"remotes":    []map[string]string{{"type": "streamable-http", "url": remote}},
				"repository": map[string]string{"url": "https://example.test/things"},
			},
			"_meta": map[string]any{"io.modelcontextprotocol.registry/official": map[string]any{
				"status": "active", "publishedAt": "2026-03-04T05:06:07Z",
			}},
		})
	}))
}

// A name resolves through the registry and an endpoint is taken as given, and
// both end in one report whose tools say which the scope allows.
func TestFetchReportsTheHintsAndTheScope(t *testing.T) {
	up := upstream(t)
	defer up.Close()
	reg := registry(t, up.URL+"/mcp")
	defer reg.Close()
	at := time.Date(2026, 12, 27, 8, 0, 0, 0, time.UTC)

	for _, target := range []string{"test/things", up.URL + "/mcp"} {
		report, err := Fetch(context.Background(), target, ScopeReadWrite, reg.URL, nil, "test", at)
		if err != nil {
			t.Fatalf("Fetch(%q): %v", target, err)
		}
		if report.URL != up.URL+"/mcp" || report.Coverage != "partial" || report.Annotated != 2 || report.Silent != 1 || report.Allowed != 2 {
			t.Fatalf("Fetch(%q) = %+v", target, report)
		}
		var allowed []string
		for _, tool := range report.Tools {
			if tool.Allowed {
				allowed = append(allowed, tool.Name)
			}
		}
		if got := strings.Join(allowed, ","); got != "delete_thing,get_thing" {
			t.Fatalf("Fetch(%q) allowed %q", target, got)
		}
		if !strings.Contains(report.Guardfile, `can "get_thing"`) || strings.Contains(report.Guardfile, "mystery") {
			t.Fatalf("guardfile does not follow the scope:\n%s", report.Guardfile)
		}
	}
}

func TestLookupCarriesPublishedAndRepository(t *testing.T) {
	reg := registry(t, "https://remote.test/mcp")
	defer reg.Close()
	entry, err := Lookup(context.Background(), http.DefaultClient, reg.URL, "test/things")
	if err != nil {
		t.Fatalf("Lookup: %v", err)
	}
	if entry.Published != "2026-03-04" || entry.Repository != "https://example.test/things" || entry.Description != "Things." {
		t.Fatalf("entry = %+v", entry)
	}
}

func preflight(t *testing.T, status int, headers map[string]string) string {
	t.Helper()
	srv := httptest.NewServer(http.HandlerFunc(func(w http.ResponseWriter, r *http.Request) {
		if r.Method != http.MethodOptions || r.Header.Get("Origin") != "https://page.test" ||
			r.Header.Get("Access-Control-Request-Method") != "POST" ||
			!strings.Contains(r.Header.Get("Access-Control-Request-Headers"), "mcp-session-id") {
			t.Errorf("not the preflight a browser sends: %s %v", r.Method, r.Header)
		}
		for k, v := range headers {
			w.Header().Set(k, v)
		}
		w.WriteHeader(status)
	}))
	defer srv.Close()
	return CheckBrowser(context.Background(), nil, srv.URL, "https://page.test")
}

// A preflight has to pass on every count a browser checks, and each way it
// can fail has its own reason on the page.
func TestCheckBrowserNamesWhyAPreflightFails(t *testing.T) {
	all := "content-type, Mcp-Protocol-Version, MCP-Session-Id"
	for _, tc := range []struct {
		name    string
		status  int
		headers map[string]string
		want    string
	}{
		{"wildcard", 204, map[string]string{"Access-Control-Allow-Origin": "*", "Access-Control-Allow-Headers": all}, BrowserAllowed},
		{"exact origin", 200, map[string]string{"Access-Control-Allow-Origin": "https://page.test", "Access-Control-Allow-Headers": "*", "Access-Control-Allow-Methods": "GET, POST"}, BrowserAllowed},
		{"no origin header", 204, map[string]string{"Access-Control-Allow-Headers": all}, "blocked: no Access-Control-Allow-Origin"},
		{"other origin", 204, map[string]string{"Access-Control-Allow-Origin": "https://else.test", "Access-Control-Allow-Headers": all}, "blocked: origin not allowed"},
		{"method refused", 405, nil, "blocked: preflight answered HTTP 405"},
		{"session header missing", 204, map[string]string{"Access-Control-Allow-Origin": "*", "Access-Control-Allow-Headers": "content-type, mcp-protocol-version"}, "blocked: mcp-session-id header not allowed"},
		{"post missing", 204, map[string]string{"Access-Control-Allow-Origin": "*", "Access-Control-Allow-Headers": all, "Access-Control-Allow-Methods": "GET"}, "blocked: POST not allowed"},
	} {
		if got := preflight(t, tc.status, tc.headers); got != tc.want {
			t.Errorf("%s: got %q, want %q", tc.name, got, tc.want)
		}
	}
	if got := CheckBrowser(context.Background(), nil, "http://127.0.0.1:1/mcp", "https://page.test"); got != "blocked: no preflight answer" {
		t.Errorf("unreachable: got %q", got)
	}
}
