package pullcore

import (
	"bufio"
	"bytes"
	"context"
	"encoding/json"
	"fmt"
	"io"
	"net/http"
	"net/url"
	"strings"
	"sync"

	"github.com/modelcontextprotocol/go-sdk/mcp"
)

// ValidateURL refuses an endpoint the proxy could not dial. umbra runs
// the same check inside `mcp-upstream`; this covers the `--upstream` flag,
// which reaches no guardfile.
func ValidateURL(raw string) error {
	u, err := url.Parse(raw)
	if err != nil {
		return fmt.Errorf("mcp-beaver: `url %q` does not parse: %w", raw, err)
	}
	if (u.Scheme != "http" && u.Scheme != "https") || u.Host == "" {
		return fmt.Errorf("mcp-beaver: `url %q` must be an absolute http or https URL", raw)
	}
	return nil
}

// Probe connects the way the proxy connects and lists tools once, retrying one
// empty answer. Not optional: one registry server answered zero tools and then
// 25 on the same session shape, so a single reading produces false negatives.
// clientVersion names this client to the upstream.
func Probe(ctx context.Context, endpoint string, client *http.Client, clientVersion string) ([]Tool, error) {
	listed, capture, err := ListTools(ctx, endpoint, client, clientVersion)
	if err != nil {
		return nil, err
	}
	hints := capture.readOnlyHints()
	out := make([]Tool, 0, len(listed))
	for _, tool := range listed {
		out = append(out, Tool{
			Name:        tool.Name,
			Description: tool.Description,
			ReadOnly:    hints[tool.Name],
			Listed:      tool,
		})
	}
	return out, nil
}

// ListTools is the connect-and-list half of Probe, returning the SDK view and the raw capture.
func ListTools(ctx context.Context, endpoint string, client *http.Client, clientVersion string) ([]*mcp.Tool, *rawToolsCapture, error) {
	if err := ValidateURL(endpoint); err != nil {
		return nil, nil, err
	}
	capture := &rawToolsCapture{base: client.Transport}
	probing := *client
	probing.Transport = capture
	session, err := mcp.NewClient(&mcp.Implementation{Name: "mcp-beaver-pull", Version: clientVersion}, nil).
		Connect(ctx, &mcp.StreamableClientTransport{Endpoint: endpoint, HTTPClient: &probing}, nil)
	if err != nil {
		return nil, nil, fmt.Errorf("mcp-beaver: connect upstream %q: %w", endpoint, err)
	}
	defer func() { _ = session.Close() }()
	var listed []*mcp.Tool
	for attempt := 0; attempt < 2; attempt++ {
		res, err := session.ListTools(ctx, nil)
		if err != nil {
			return nil, nil, fmt.Errorf("mcp-beaver: list upstream tools: %w", err)
		}
		listed = res.Tools
		if len(listed) > 0 {
			break
		}
	}
	out := make([]*mcp.Tool, 0, len(listed))
	for _, tool := range listed {
		if tool != nil {
			out = append(out, tool)
		}
	}
	return out, capture, nil
}

// rawToolsCapture tees every `tools/list` response body the SDK reads, so the
// upstream's own JSON can answer whether `readOnlyHint` was present at all.
// The SDK reads the stream as it goes and the copy fills alongside it, so a
// stream the server holds open is never drained here.
type rawToolsCapture struct {
	base http.RoundTripper
	mu   sync.Mutex
	raw  []*bytes.Buffer
}

func (c *rawToolsCapture) RoundTrip(req *http.Request) (*http.Response, error) {
	base := c.base
	if base == nil {
		base = http.DefaultTransport
	}
	isList := false
	if req.Body != nil && req.Method == http.MethodPost {
		body, err := io.ReadAll(req.Body)
		if err != nil {
			return nil, err
		}
		_ = req.Body.Close()
		req.Body = io.NopCloser(bytes.NewReader(body))
		isList = bytes.Contains(body, []byte(`"tools/list"`))
	}
	resp, err := base.RoundTrip(req)
	if err != nil || !isList || resp.Body == nil {
		return resp, err
	}
	buf := &bytes.Buffer{}
	c.mu.Lock()
	c.raw = append(c.raw, buf)
	c.mu.Unlock()
	resp.Body = teeCloser{Reader: io.TeeReader(resp.Body, buf), closer: resp.Body}
	return resp, nil
}

type teeCloser struct {
	io.Reader
	closer io.Closer
}

func (t teeCloser) Close() error { return t.closer.Close() }

// readOnlyHints maps tool name to its declared hint, absent when the tool
// declared none. The latest list wins, matching the retry.
func (c *rawToolsCapture) readOnlyHints() map[string]*bool {
	c.mu.Lock()
	defer c.mu.Unlock()
	out := map[string]*bool{}
	for _, buf := range c.raw {
		for _, message := range jsonRPCMessages(buf.Bytes()) {
			var body struct {
				Result struct {
					Tools []struct {
						Name        string                     `json:"name"`
						Annotations map[string]json.RawMessage `json:"annotations"`
					} `json:"tools"`
				} `json:"result"`
			}
			if json.Unmarshal(message, &body) != nil || len(body.Result.Tools) == 0 {
				continue
			}
			for _, tool := range body.Result.Tools {
				raw, declared := tool.Annotations["readOnlyHint"]
				if !declared {
					out[tool.Name] = nil
					continue
				}
				var hint bool
				if json.Unmarshal(raw, &hint) != nil {
					out[tool.Name] = nil
					continue
				}
				out[tool.Name] = &hint
			}
		}
	}
	return out
}

// jsonRPCMessages splits a streamable-HTTP body into its JSON messages: the
// whole body when it is JSON, or one message per SSE event otherwise, with an
// event's `data:` lines joined the way the SSE grammar says.
func jsonRPCMessages(body []byte) [][]byte {
	trimmed := bytes.TrimSpace(body)
	if len(trimmed) > 0 && trimmed[0] == '{' {
		return [][]byte{trimmed}
	}
	var out [][]byte
	var event []string
	flush := func() {
		if len(event) > 0 {
			out = append(out, []byte(strings.Join(event, "\n")))
			event = nil
		}
	}
	scanner := bufio.NewScanner(bytes.NewReader(body))
	scanner.Buffer(make([]byte, 0, 64*1024), MaxBody)
	for scanner.Scan() {
		line := scanner.Text()
		switch {
		case line == "":
			flush()
		case strings.HasPrefix(line, "data:"):
			event = append(event, strings.TrimPrefix(strings.TrimPrefix(line, "data:"), " "))
		}
	}
	flush()
	return out
}
