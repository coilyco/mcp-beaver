package pullcore

import (
	"context"
	"fmt"
	"net/http"
	"strings"
)

// BrowserAllowed and the BrowserBlocked prefix are the two values a record
// stores for whether a browser page may handshake with a server.
const (
	BrowserAllowed       = "allowed"
	BrowserBlockedPrefix = "blocked: "
)

// browserHeaders are the request headers an MCP client sends beyond the
// CORS-safelisted ones, so a preflight that does not allow all three stops the
// handshake before it starts.
var browserHeaders = []string{"content-type", "mcp-protocol-version", "mcp-session-id"}

// CheckBrowser sends the preflight a browser at origin would send before its
// first MCP POST and reports BrowserAllowed or "blocked: <why>". A page cannot
// see its own preflight, only a TypeError after it, so this is how a record
// learns the reason ahead of the reader. It does not read Access-Control-
// Expose-Headers, which only the real response carries, so allowed means the
// handshake can start and a live pull still has to succeed.
func CheckBrowser(ctx context.Context, client *http.Client, endpoint, origin string) string {
	if client == nil {
		client = http.DefaultClient
	}
	req, err := http.NewRequestWithContext(ctx, http.MethodOptions, endpoint, nil)
	if err != nil {
		return BrowserBlockedPrefix + "bad endpoint"
	}
	req.Header.Set("Origin", origin)
	req.Header.Set("Access-Control-Request-Method", http.MethodPost)
	req.Header.Set("Access-Control-Request-Headers", strings.Join(browserHeaders, ", "))
	resp, err := client.Do(req)
	if err != nil {
		return BrowserBlockedPrefix + "no preflight answer"
	}
	_ = resp.Body.Close()
	if resp.StatusCode < 200 || resp.StatusCode > 299 {
		return fmt.Sprintf("%spreflight answered HTTP %d", BrowserBlockedPrefix, resp.StatusCode)
	}
	allowOrigin := resp.Header.Get("Access-Control-Allow-Origin")
	if allowOrigin != "*" && allowOrigin != origin {
		if allowOrigin == "" {
			return BrowserBlockedPrefix + "no Access-Control-Allow-Origin"
		}
		return BrowserBlockedPrefix + "origin not allowed"
	}
	if methods := resp.Header.Get("Access-Control-Allow-Methods"); methods != "" && !listHas(methods, "POST", "*") {
		return BrowserBlockedPrefix + "POST not allowed"
	}
	allowed := resp.Header.Get("Access-Control-Allow-Headers")
	for _, header := range browserHeaders {
		if !listHas(allowed, header, "*") {
			return BrowserBlockedPrefix + header + " header not allowed"
		}
	}
	return BrowserAllowed
}

// listHas reports whether a comma-separated header value names want or the
// wildcard, case-insensitively.
func listHas(value, want, wildcard string) bool {
	for _, item := range strings.Split(value, ",") {
		item = strings.TrimSpace(item)
		if strings.EqualFold(item, want) || item == wildcard {
			return true
		}
	}
	return false
}
