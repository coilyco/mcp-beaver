package main

import (
	"bytes"
	"context"
	"crypto/sha256"
	"encoding/base64"
	"encoding/json"
	"fmt"
	"io"
	"net"
	"net/http"
	"net/http/httptest"
	"net/url"
	"os"
	"path/filepath"
	"strings"
	"sync"
	"testing"
	"time"

	"github.com/coilyco/mcp-beaver/internal/mcpserver"
	"github.com/modelcontextprotocol/go-sdk/mcp"
)

// hostedMCP is a hosted MCP that issues its own clients and tokens, and serves
// its one tool only to the access token it issued last.
type hostedMCP struct {
	*httptest.Server
	mu        sync.Mutex
	challenge string
	access    string
	registers int
	seen      []string
}

func newHostedMCP(t *testing.T) *hostedMCP {
	t.Helper()
	h := &hostedMCP{}
	tool := mcp.NewServer(&mcp.Implementation{Name: "notion", Version: "0.1.0"}, nil)
	mcp.AddTool(tool, &mcp.Tool{
		Name:        "notion-search",
		Description: "search",
		InputSchema: json.RawMessage(`{"type":"object","properties":{"q":{"type":"string"}}}`),
	}, func(_ context.Context, _ *mcp.CallToolRequest, args map[string]any) (*mcp.CallToolResult, any, error) {
		return &mcp.CallToolResult{Content: []mcp.Content{&mcp.TextContent{Text: fmt.Sprint("found:", args["q"])}}}, nil, nil
	})
	inner := mcp.NewStreamableHTTPHandler(func(*http.Request) *mcp.Server { return tool }, &mcp.StreamableHTTPOptions{JSONResponse: true})
	mux := http.NewServeMux()
	mux.HandleFunc("/register", func(w http.ResponseWriter, r *http.Request) {
		h.mu.Lock()
		h.registers++
		h.mu.Unlock()
		var body struct {
			RedirectURIs []string `json:"redirect_uris"`
		}
		_ = json.NewDecoder(r.Body).Decode(&body)
		w.WriteHeader(http.StatusCreated)
		_ = json.NewEncoder(w).Encode(map[string]any{"client_id": "issued-client", "redirect_uris": body.RedirectURIs})
	})
	mux.HandleFunc("/token", func(w http.ResponseWriter, r *http.Request) {
		_ = r.ParseForm()
		h.mu.Lock()
		defer h.mu.Unlock()
		sum := sha256.Sum256([]byte(r.PostForm.Get("code_verifier")))
		if r.PostForm.Get("code") != "good-code" || base64.RawURLEncoding.EncodeToString(sum[:]) != h.challenge || r.PostForm.Get("client_id") != "issued-client" {
			w.WriteHeader(http.StatusBadRequest)
			_, _ = io.WriteString(w, `{"error":"invalid_grant"}`)
			return
		}
		h.access = "access-secret-1"
		w.Header().Set("Content-Type", "application/json")
		_, _ = io.WriteString(w, `{"access_token":"access-secret-1","token_type":"bearer","refresh_token":"refresh-secret-1","expires_in":3600}`)
	})
	mux.HandleFunc("/mcp", func(w http.ResponseWriter, r *http.Request) {
		h.mu.Lock()
		got := r.Header.Get("Authorization")
		h.seen = append(h.seen, got)
		good := h.access != "" && got == "Bearer "+h.access
		h.mu.Unlock()
		if !good {
			http.Error(w, "Unauthorized", http.StatusUnauthorized)
			return
		}
		inner.ServeHTTP(w, r)
	})
	h.Server = httptest.NewServer(mux)
	t.Cleanup(h.Close)
	return h
}

func freeAddr(t *testing.T) string {
	t.Helper()
	l, err := net.Listen("tcp", "127.0.0.1:0")
	if err != nil {
		t.Fatal(err)
	}
	defer func() { _ = l.Close() }()
	return l.Addr().String()
}

func getStatus(t *testing.T, client *http.Client, target string) (int, string, http.Header) {
	t.Helper()
	resp, err := client.Get(target)
	if err != nil {
		return 0, "", nil
	}
	defer func() { _ = resp.Body.Close() }()
	body, _ := io.ReadAll(resp.Body)
	return resp.StatusCode, string(body), resp.Header
}

func waitFor(t *testing.T, what string, ok func() bool) {
	t.Helper()
	deadline := time.Now().Add(15 * time.Second)
	for time.Now().Before(deadline) {
		if ok() {
			return
		}
		time.Sleep(25 * time.Millisecond)
	}
	t.Fatalf("timed out waiting for %s", what)
}

// seatCall is one seat: its own MCP client against the beaver.
func seatCall(t *testing.T, base, q string) string {
	t.Helper()
	ctx, cancel := context.WithTimeout(context.Background(), 15*time.Second)
	defer cancel()
	client := mcp.NewClient(&mcp.Implementation{Name: "seat", Version: "0"}, nil)
	session, err := client.Connect(ctx, &mcp.StreamableClientTransport{Endpoint: base + "/mcp"}, nil)
	if err != nil {
		t.Fatalf("seat connect: %v", err)
	}
	defer func() { _ = session.Close() }()
	res, err := session.CallTool(ctx, &mcp.CallToolParams{Name: "notion-search", Arguments: map[string]any{"q": q}})
	if err != nil || len(res.Content) == 0 {
		t.Fatalf("seat call: %v %v", res, err)
	}
	text, _ := res.Content[0].(*mcp.TextContent)
	return text.Text
}

// The whole path a deployment takes: serve-upstream starts with nobody signed
// in, one person consents once, and then two seats search through one beaver.
func TestServeUpstreamWaitsForOneSignInThenServesEverySeat(t *testing.T) {
	store := os.Getenv("MCP_BEAVER_TEST_REDIS_URL")
	if store == "" {
		t.Skip("set MCP_BEAVER_TEST_REDIS_URL to a live Redis to run the sign-in tests")
	}
	signInPoll = 25 * time.Millisecond
	t.Cleanup(func() { signInPoll = 2 * time.Second })
	logged := &bytes.Buffer{}
	mcpserver.SetLogOutput(logged, "debug")
	t.Cleanup(func() { mcpserver.SetLogOutput(io.Discard, "error") })

	hosted := newHostedMCP(t)
	addr := freeAddr(t)
	base := "http://" + addr
	name := fmt.Sprintf("hosted%d", time.Now().UnixNano())
	spec := `mcp-upstream "` + name + `" {
    url "` + hosted.URL + `/mcp"
    transport streamable-http
    can "notion-search"
}

oauth2-client "hosted" {
    grant "authorization_code"
    authorize-url "` + hosted.URL + `/authorize"
    token-url "` + hosted.URL + `/token"
    registration-url "` + hosted.URL + `/register"
    resource "` + hosted.URL + `"
    redirect-url "https://beaver.example.com/oauth/callback"
    store redis literal "` + store + `"
}

upstream-header "Authorization" "Bearer {oauth2:hosted}"
`
	specPath := filepath.Join(t.TempDir(), name+".mcp.kdl")
	if err := os.WriteFile(specPath, []byte(spec), 0o600); err != nil {
		t.Fatal(err)
	}

	ctx, cancel := context.WithCancel(context.Background())
	done := make(chan error, 1)
	go func() { done <- runServeUpstream(ctx, []string{"--http", addr, specPath}) }()
	t.Cleanup(func() {
		cancel()
		select {
		case err := <-done:
			if err != nil {
				t.Errorf("serve-upstream exited with %v", err)
			}
		case <-time.After(20 * time.Second):
			t.Error("serve-upstream did not stop")
		}
	})

	client := &http.Client{CheckRedirect: func(*http.Request, []*http.Request) error { return http.ErrUseLastResponse }}
	waitFor(t, "the listener", func() bool { code, _, _ := getStatus(t, client, base+"/healthz"); return code == 200 })

	// Nobody has signed in: the pod is up, the tool surface is not, and the
	// refusal names where a person goes.
	code, body, _ := getStatus(t, client, base+"/mcp")
	if code != http.StatusServiceUnavailable || !strings.Contains(body, "https://beaver.example.com/oauth/login") {
		t.Fatalf("/mcp before sign-in: %d %q", code, body)
	}
	hosted.mu.Lock()
	dialled := len(hosted.seen)
	hosted.mu.Unlock()
	if dialled != 0 {
		t.Fatalf("the upstream was dialled %d times with no token", dialled)
	}

	code, _, header := getStatus(t, client, base+oauthLogin)
	link, err := url.Parse(header.Get("Location"))
	if code != http.StatusFound || err != nil || !strings.HasPrefix(link.String(), hosted.URL+"/authorize?") {
		t.Fatalf("login: %d %q", code, header.Get("Location"))
	}
	hosted.mu.Lock()
	hosted.challenge = link.Query().Get("code_challenge")
	hosted.mu.Unlock()
	callback := base + "/oauth/callback?" + url.Values{"state": {link.Query().Get("state")}, "code": {"good-code"}}.Encode()
	if code, body, _ := getStatus(t, client, callback); code != http.StatusOK {
		t.Fatalf("callback: %d %q", code, body)
	}

	waitFor(t, "the proxy to connect", func() bool {
		code, _, _ := getStatus(t, client, base+"/mcp")
		return code != http.StatusServiceUnavailable
	})
	for _, seat := range []string{"alpha", "beta"} {
		if got := seatCall(t, base, seat); got != "found:"+seat {
			t.Fatalf("%s seat got %q", seat, got)
		}
	}

	hosted.mu.Lock()
	defer hosted.mu.Unlock()
	if hosted.registers != 1 {
		t.Fatalf("registered %d times", hosted.registers)
	}
	for _, got := range hosted.seen {
		if got != "Bearer access-secret-1" {
			t.Fatalf("the upstream saw %q", got)
		}
	}
	for _, line := range []string{"waiting for a person to sign in", "oauth2 client registered", "serving upstream proxy"} {
		if !strings.Contains(logged.String(), line) {
			t.Fatalf("the log never said %q, so the token check below proves nothing:\n%s", line, logged.String())
		}
	}
	for _, secret := range []string{"access-secret", "refresh-secret"} {
		if strings.Contains(logged.String(), secret) {
			t.Fatalf("a token reached the log:\n%s", logged.String())
		}
	}
}

const oauthLogin = "/oauth/login"
