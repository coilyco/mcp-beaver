package mcpserver

import (
	"context"
	"io"
	"net/http"
	"net/http/httptest"
	"strings"
	"testing"

	"github.com/modelcontextprotocol/go-sdk/mcp"
)

func TestParseServeFilesAndResponseLimit(t *testing.T) {
	parse := func(nodes string) (*UpstreamSpec, error) {
		return ParseUpstreamSpec("files.mcp.kdl", []byte(nodes+`
mcp-upstream "test/files" {
    url "http://127.0.0.1:8000/mcp"
    can "read"
}
`))
	}
	spec, err := parse("serve-files \"/attachments/\"\nresponse-limit bytes=4096")
	if err != nil {
		t.Fatalf("parse: %v", err)
	}
	if opts := spec.Options(); opts.ServeFiles != "/attachments/" || opts.ResponseLimit != 4096 {
		t.Errorf("options = %q %d, want the prefix and the limit", opts.ServeFiles, opts.ResponseLimit)
	}
	for _, node := range []string{
		`serve-files "/"`, `serve-files "attachments/"`, `serve-files "/attachments"`, `serve-files "/a/../"`,
		`serve-files "/mcp/"`, `serve-files "/api/x/"`, `serve-files "/admin/"`, "serve-files \"/a/\"\nserve-files \"/b/\"",
		`response-limit`, `response-limit bytes=0`, `response-limit bytes=-1`, `response-limit bytes="4MiB"`, `response-limit 4096`,
	} {
		if _, err := parse(node); err == nil {
			t.Errorf("%s was accepted, want fail-closed", node)
		}
	}
}

// A prefix that reached the upstream's own MCP endpoint would route a caller
// around the allowlist.
func TestFilesProxyRefusesTheMCPEndpoint(t *testing.T) {
	for upstream, prefix := range map[string]string{
		"http://host:8000/v1/mcp": "/v1/",
		"http://host:8000/svc":    "/svc/files/",
	} {
		if _, err := newFilesProxy(upstream, prefix); err == nil {
			t.Errorf("newFilesProxy(%q, %q) was accepted", upstream, prefix)
		}
	}
	if _, err := newFilesProxy("http://host:8000/mcp", "/attachments/"); err != nil {
		t.Errorf("an ordinary prefix was refused: %v", err)
	}
}

func filesAndLimitProxy(t *testing.T, limit int64) *httptest.Server {
	t.Helper()
	sdk := upstreamTool(t, "read", "read upstream", `{"type":"object","properties":{"size":{"type":"integer"}}}`,
		func(_ context.Context, _ *mcp.CallToolRequest, args map[string]any) (*mcp.CallToolResult, any, error) {
			size, _ := args["size"].(float64)
			return &mcp.CallToolResult{Content: []mcp.Content{&mcp.TextContent{Text: strings.Repeat("a", int(size))}}}, nil, nil
		})
	inner := newUpstreamServer(t, sdk)
	front := httptest.NewServer(http.HandlerFunc(func(w http.ResponseWriter, r *http.Request) {
		if strings.HasPrefix(r.URL.Path, "/attachments/") {
			if r.Header.Get("Authorization") != "" {
				t.Error("the caller's Authorization reached the upstream")
			}
			w.Header().Set("Content-Type", "application/pdf")
			_, _ = io.WriteString(w, "%PDF "+r.URL.Path)
			return
		}
		out := r.Clone(r.Context())
		out.RequestURI = ""
		out.URL.Scheme, out.URL.Host = "http", strings.TrimPrefix(inner.URL, "http://")
		resp, err := http.DefaultTransport.RoundTrip(out)
		if err != nil {
			return
		}
		defer func() { _ = resp.Body.Close() }()
		for key, values := range resp.Header {
			w.Header()[key] = values
		}
		w.WriteHeader(resp.StatusCode)
		flusher, _ := w.(http.Flusher)
		buf := make([]byte, 4096)
		for {
			n, err := resp.Body.Read(buf)
			if n > 0 {
				_, _ = w.Write(buf[:n])
				flusher.Flush()
			}
			if err != nil {
				return
			}
		}
	}))
	s, err := NewProxyWithOptions(context.Background(), "proxy", "", front.URL+"/mcp", []string{"read"},
		ProxyOptions{ServeFiles: "/attachments/", ResponseLimit: limit})
	if err != nil {
		t.Fatalf("NewProxyWithOptions: %v", err)
	}
	ts := httptest.NewServer(s.Handler())
	t.Cleanup(func() {
		ts.Close()
		_ = s.Close()
		front.CloseClientConnections()
		front.Close()
		inner.Close()
	})
	return ts
}

func TestFilesProxyPassesOnlyReadsUnderThePrefix(t *testing.T) {
	ts := filesAndLimitProxy(t, 0)
	get := func(method, path string) (int, string) {
		req, err := http.NewRequest(method, ts.URL+path, nil)
		if err != nil {
			t.Fatal(err)
		}
		req.Header.Set("Authorization", "Bearer caller")
		resp, err := ts.Client().Do(req)
		if err != nil {
			t.Fatalf("%s %s: %v", method, path, err)
		}
		defer func() { _ = resp.Body.Close() }()
		body, _ := io.ReadAll(resp.Body)
		return resp.StatusCode, string(body)
	}
	if code, body := get(http.MethodGet, "/attachments/abc"); code != http.StatusOK || body != "%PDF /attachments/abc" {
		t.Errorf("GET = %d %q, want the upstream's file", code, body)
	}
	if code, _ := get(http.MethodPost, "/attachments/abc"); code != http.StatusMethodNotAllowed {
		t.Errorf("POST = %d, want 405", code)
	}
	for _, path := range []string{"/attachments/..%2Fmcp", "/attachments/%2e%2e/mcp", "/other/abc"} {
		if code, body := get(http.MethodGet, path); code == http.StatusOK && strings.HasPrefix(body, "%PDF") {
			t.Errorf("GET %s reached the upstream: %q", path, body)
		}
	}
}

func TestResponseLimitRefusesOneCallAndKeepsTheSession(t *testing.T) {
	ts := filesAndLimitProxy(t, 8192)
	session := connectSDKClient(t, ts, nil)
	call := func(size int) *mcp.CallToolResult {
		res, err := session.CallTool(context.Background(), &mcp.CallToolParams{Name: "read", Arguments: map[string]any{"size": size}})
		if err != nil {
			t.Fatalf("call %d: %v", size, err)
		}
		return res
	}
	text := func(res *mcp.CallToolResult) string { return res.Content[0].(*mcp.TextContent).Text }
	if res := call(100); res.IsError || len(text(res)) != 100 {
		t.Fatalf("a small reply was changed: %+v", res)
	}
	if res := call(1 << 20); !res.IsError || !strings.Contains(text(res), "response-limit") {
		t.Fatalf("an oversize reply was served: isError=%v len=%d", res.IsError, len(text(res)))
	}
	if res := call(100); res.IsError || len(text(res)) != 100 {
		t.Errorf("the call after a refusal failed: %q", text(res))
	}
}
