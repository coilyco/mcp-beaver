package mcpserver

import (
	"bytes"
	"encoding/json"
	"fmt"
	"io"
	"net/http"
	"net/http/httputil"
	"net/url"
	"path"
	"strings"
)

// The two controls for an upstream that deals in files: `serve-files` passes its
// download path through, and `response-limit` refuses an answer too big to hold.
// See docs/upstream-controls.md.
const (
	serveFilesNode    = "serve-files"
	responseLimitNode = "response-limit"
)

// parseServeFiles reads `serve-files "/attachments/"`.
func parseServeFiles(sources []guardSource) (string, error) {
	nodes, err := parseInlineNodes(sources, serveFilesNode)
	if err != nil {
		return "", err
	}
	prefix := ""
	for _, sn := range nodes {
		n := sn.node
		if n.Name() != serveFilesNode {
			continue
		}
		if prefix != "" {
			return "", fmt.Errorf("mcp-beaver: duplicate `%s` node (fail-closed)", serveFilesNode)
		}
		if len(n.Properties()) > 0 || len(n.Children().Nodes) > 0 {
			return "", fmt.Errorf("mcp-beaver: `%s` takes one path argument and nothing else (fail-closed)", serveFilesNode)
		}
		if prefix, err = oneStringArg(n, serveFilesNode); err != nil {
			return "", err
		}
		if err := validateFilesPrefix(prefix); err != nil {
			return "", err
		}
	}
	return prefix, nil
}

// validateFilesPrefix refuses a prefix that is not a plain subtree, or that
// would take one of the runtime's own routes.
func validateFilesPrefix(prefix string) error {
	if !strings.HasPrefix(prefix, "/") || !strings.HasSuffix(prefix, "/") || prefix == "/" ||
		path.Clean(prefix)+"/" != prefix || strings.ContainsAny(prefix, "%?#{} ") {
		return fmt.Errorf("mcp-beaver: `%s` needs a path like \"/attachments/\", got %q (fail-closed)", serveFilesNode, prefix)
	}
	for _, own := range []string{"/mcp/", apiPrefix, "/admin/", "/healthz/"} {
		if strings.HasPrefix(prefix, own) {
			return fmt.Errorf("mcp-beaver: `%s` %q is inside the runtime's own %q (fail-closed)", serveFilesNode, prefix, own)
		}
	}
	return nil
}

// parseResponseLimit reads `response-limit bytes=4194304`. Zero means no node.
func parseResponseLimit(sources []guardSource) (int64, error) {
	nodes, err := parseInlineNodes(sources, responseLimitNode)
	if err != nil {
		return 0, err
	}
	var limit int64
	for _, sn := range nodes {
		n := sn.node
		if n.Name() != responseLimitNode {
			continue
		}
		if limit != 0 {
			return 0, fmt.Errorf("mcp-beaver: duplicate `%s` node (fail-closed)", responseLimitNode)
		}
		value, ok := n.Properties()["bytes"]
		if ok && len(n.Properties()) == 1 && len(n.Arguments()) == 0 && len(n.Children().Nodes) == 0 {
			limit, err = integerValue(value)
		}
		if err != nil || limit <= 0 {
			return 0, fmt.Errorf("mcp-beaver: `%s` takes exactly bytes=<positive integer> (fail-closed)", responseLimitNode)
		}
	}
	return limit, nil
}

// newFilesProxy serves GET and HEAD under prefix from the upstream's origin. It
// sends no upstream credential and no caller header but Range, so what it can
// reach is what the upstream hands anyone holding the link.
func newFilesProxy(upstreamURL, prefix string) (http.Handler, error) {
	if err := validateFilesPrefix(prefix); err != nil {
		return nil, err
	}
	target, err := url.Parse(upstreamURL)
	if err != nil || target.Host == "" {
		return nil, fmt.Errorf("mcp-beaver: `%s` needs an upstream URL with a host", serveFilesNode)
	}
	endpoint := strings.TrimSuffix(target.Path, "/")
	if strings.HasPrefix(endpoint+"/", prefix) || (endpoint != "" && strings.HasPrefix(prefix, endpoint+"/")) {
		return nil, fmt.Errorf("mcp-beaver: `%s` %q would pass the upstream's MCP endpoint through, past the allowlist (fail-closed)", serveFilesNode, prefix)
	}
	proxy := &httputil.ReverseProxy{
		Rewrite: func(r *httputil.ProxyRequest) {
			r.Out.URL = &url.URL{Scheme: target.Scheme, Host: target.Host, Path: r.In.URL.Path}
			r.Out.Host = target.Host
			r.Out.Header = http.Header{}
			if wanted := r.In.Header.Get("Range"); wanted != "" {
				r.Out.Header.Set("Range", wanted)
			}
		},
		ModifyResponse: func(resp *http.Response) error {
			if resp.StatusCode >= 300 && resp.StatusCode < 400 {
				return fmt.Errorf("upstream redirected a file read")
			}
			resp.Header.Del("Set-Cookie")
			return nil
		},
		ErrorHandler: func(w http.ResponseWriter, _ *http.Request, err error) {
			Log().Warn("upstream file read failed", "error", err)
			http.Error(w, "upstream file read failed", http.StatusBadGateway)
		},
	}
	return http.HandlerFunc(func(w http.ResponseWriter, r *http.Request) {
		if r.Method != http.MethodGet && r.Method != http.MethodHead {
			w.Header().Set("Allow", "GET, HEAD")
			http.Error(w, "method not allowed", http.StatusMethodNotAllowed)
			return
		}
		// An escaped or unclean path could mean something else to the upstream.
		if r.URL.RawPath != "" || path.Clean(r.URL.Path) != r.URL.Path || !strings.HasPrefix(r.URL.Path, prefix) {
			http.NotFound(w, r)
			return
		}
		proxy.ServeHTTP(w, r)
	}), nil
}

// responseLimiter answers a `tools/call` whose upstream reply is over max with a
// tool error, without reading the rest. Every other exchange passes untouched.
type responseLimiter struct {
	next http.RoundTripper
	max  int64
}

func withResponseLimit(client *http.Client, max int64) *http.Client {
	if max <= 0 {
		return client
	}
	next := client.Transport
	if next == nil {
		next = http.DefaultTransport
	}
	limited := *client
	limited.Transport = responseLimiter{next: next, max: max}
	return &limited
}

func (l responseLimiter) RoundTrip(req *http.Request) (*http.Response, error) {
	id, req, err := toolCallID(req)
	if err != nil {
		return nil, err
	}
	resp, err := l.next.RoundTrip(req)
	if err != nil || id == nil || resp.StatusCode != http.StatusOK {
		return resp, err
	}
	body, err := io.ReadAll(io.LimitReader(resp.Body, l.max+1))
	closeErr := resp.Body.Close()
	if err != nil {
		return nil, err
	}
	if int64(len(body)) > l.max {
		body, err = oversizeReply(id, l.max, resp.Header.Get("Content-Type"))
		if err != nil {
			return nil, err
		}
	} else if closeErr != nil {
		return nil, closeErr
	}
	resp.Body = io.NopCloser(bytes.NewReader(body))
	resp.ContentLength = int64(len(body))
	resp.Header.Del("Content-Length")
	return resp, nil
}

// toolCallID returns the JSON-RPC id of a `tools/call` request, else nil. It
// reads the body, so the request it returns is the one to send.
func toolCallID(req *http.Request) (json.RawMessage, *http.Request, error) {
	if req.Method != http.MethodPost || req.Body == nil {
		return nil, req, nil
	}
	data, err := io.ReadAll(req.Body)
	if closeErr := req.Body.Close(); err == nil {
		err = closeErr
	}
	if err != nil {
		return nil, req, err
	}
	sent := req.Clone(req.Context())
	sent.Body = io.NopCloser(bytes.NewReader(data))
	sent.GetBody = func() (io.ReadCloser, error) { return io.NopCloser(bytes.NewReader(data)), nil }
	var message struct {
		Method string          `json:"method"`
		ID     json.RawMessage `json:"id"`
	}
	if json.Unmarshal(data, &message) != nil || message.Method != "tools/call" {
		return nil, sent, nil
	}
	return message.ID, sent, nil
}

// oversizeReply is the JSON-RPC answer given in place of the upstream's, framed
// the way the upstream framed its own.
func oversizeReply(id json.RawMessage, max int64, contentType string) ([]byte, error) {
	reply, err := json.Marshal(map[string]any{
		"jsonrpc": "2.0",
		"id":      id,
		"result": map[string]any{
			"isError": true,
			"content": []map[string]string{{
				"type": "text",
				"text": fmt.Sprintf("the upstream's answer is over this server's %d-byte `response-limit`, so it was not read. "+
					"The call may still have taken effect upstream. Ask for less, or use a tool that returns a link.", max),
			}},
		},
	})
	if err != nil {
		return nil, err
	}
	if strings.HasPrefix(contentType, "text/event-stream") {
		return []byte("event: message\ndata: " + string(reply) + "\n\n"), nil
	}
	return reply, nil
}
