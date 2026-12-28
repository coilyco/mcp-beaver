package mcpserver

import (
	"bytes"
	"context"
	"crypto/sha256"
	"encoding/base64"
	"encoding/json"
	"fmt"
	"io"
	"net/http"
	"net/http/httptest"
	"net/url"
	"strings"
	"sync"
	"testing"
	"time"

	"github.com/modelcontextprotocol/go-sdk/mcp"
)

// fakeHosted is a hosted MCP that is its own authorization server: it issues
// clients on request, runs PKCE, rotates its refresh token on every use, and
// serves its tool only to the newest access token.
type fakeHosted struct {
	*httptest.Server
	mu          sync.Mutex
	register    []map[string]any
	registerErr string
	secret      string
	method      string
	challenge   string
	clientID    string
	issued      int
	refresh     string
	access      string
	expiresIn   int
	exchanges   []url.Values
	refreshes   []url.Values
	tokenAuth   []string
	mcpAuth     []string
}

func newFakeHosted(t *testing.T) *fakeHosted {
	t.Helper()
	f := &fakeHosted{expiresIn: 3600}
	tool := upstreamTool(t, "notion-search", "search", `{"type":"object","properties":{"q":{"type":"string"}}}`,
		func(_ context.Context, _ *mcp.CallToolRequest, args map[string]any) (*mcp.CallToolResult, any, error) {
			q, _ := args["q"].(string)
			return &mcp.CallToolResult{Content: []mcp.Content{&mcp.TextContent{Text: "found:" + q}}}, nil, nil
		})
	inner := mcp.NewStreamableHTTPHandler(func(*http.Request) *mcp.Server { return tool }, &mcp.StreamableHTTPOptions{JSONResponse: true})
	mux := http.NewServeMux()
	mux.HandleFunc("/register", f.serveRegister)
	mux.HandleFunc("/token", f.serveToken)
	mux.HandleFunc("/mcp", func(w http.ResponseWriter, r *http.Request) {
		f.mu.Lock()
		got := r.Header.Get("Authorization")
		f.mcpAuth = append(f.mcpAuth, got)
		good := f.access != "" && got == "Bearer "+f.access
		f.mu.Unlock()
		if !good {
			http.Error(w, "Unauthorized", http.StatusUnauthorized)
			return
		}
		inner.ServeHTTP(w, r)
	})
	f.Server = httptest.NewServer(mux)
	t.Cleanup(f.Close)
	return f
}

func (f *fakeHosted) serveRegister(w http.ResponseWriter, r *http.Request) {
	f.mu.Lock()
	defer f.mu.Unlock()
	var body map[string]any
	_ = json.NewDecoder(r.Body).Decode(&body)
	f.register = append(f.register, body)
	w.Header().Set("Content-Type", "application/json")
	if f.registerErr != "" {
		w.WriteHeader(http.StatusBadRequest)
		_, _ = fmt.Fprintf(w, `{"error":%q,"error_description":"client-secret-leak-canary"}`, f.registerErr)
		return
	}
	f.clientID = fmt.Sprintf("issued-client-%d", len(f.register))
	issued := map[string]any{"client_id": f.clientID, "redirect_uris": body["redirect_uris"]}
	if f.secret != "" {
		issued["client_secret"] = f.secret
		issued["token_endpoint_auth_method"] = f.method
	}
	w.WriteHeader(http.StatusCreated)
	_ = json.NewEncoder(w).Encode(issued)
}

func (f *fakeHosted) serveToken(w http.ResponseWriter, r *http.Request) {
	f.mu.Lock()
	defer f.mu.Unlock()
	_ = r.ParseForm()
	f.tokenAuth = append(f.tokenAuth, r.Header.Get("Authorization"))
	good := false
	switch r.PostForm.Get("grant_type") {
	case "authorization_code":
		f.exchanges = append(f.exchanges, r.PostForm)
		sum := sha256.Sum256([]byte(r.PostForm.Get("code_verifier")))
		good = r.PostForm.Get("code") == "good-code" && base64.RawURLEncoding.EncodeToString(sum[:]) == f.challenge
	case "refresh_token":
		f.refreshes = append(f.refreshes, r.PostForm)
		good = r.PostForm.Get("refresh_token") == f.refresh
	}
	w.Header().Set("Content-Type", "application/json")
	if !good {
		w.WriteHeader(http.StatusBadRequest)
		_, _ = io.WriteString(w, `{"error":"invalid_grant"}`)
		return
	}
	f.issued++
	f.refresh = fmt.Sprintf("refresh-secret-%d", f.issued)
	f.access = fmt.Sprintf("access-secret-%d", f.issued)
	_, _ = fmt.Fprintf(w, `{"access_token":%q,"token_type":"bearer","refresh_token":%q,"expires_in":%d,"workspace_id":"ignored-extra-field"}`,
		f.access, f.refresh, f.expiresIn)
}

func (f *fakeHosted) spec(store, extra string) string {
	return `mcp-upstream "hosted" {
    url "` + f.URL + `/mcp"
    transport streamable-http
    can "notion-search"
}

oauth2-client "hosted" {
    grant "authorization_code"
    authorize-url "` + f.URL + `/authorize"
    token-url "` + f.URL + `/token"
    registration-url "` + f.URL + `/register"
    resource "` + f.URL + `"
    redirect-url "https://beaver.example.com/oauth/callback"
    scope "default"
    ` + store + extra + `
}

upstream-header "Authorization" "Bearer {oauth2:hosted}"
`
}

// signedInProxy runs the whole path a deployment runs: the pending listener,
// one browser consent, then the proxy connecting with the stored token.
func signedInProxy(t *testing.T, f *fakeHosted, store string) (*Server, *httptest.Server) {
	t.Helper()
	server := fmt.Sprintf("hosted%d", time.Now().UnixNano())
	spec, err := ParseUpstreamSpec("hosted.mcp.kdl", []byte(f.spec(`store redis literal "`+store+`"`, "")))
	if err != nil {
		t.Fatalf("ParseUpstreamSpec: %v", err)
	}
	pending, err := NewPendingLogin(server, spec.Providers)
	if err != nil || pending == nil {
		t.Fatalf("NewPendingLogin: %v, %v", pending, err)
	}
	gate := httptest.NewServer(pending.Handler())
	t.Cleanup(gate.Close)

	browse(t, f, gate)

	ctx, cancel := context.WithTimeout(context.Background(), 10*time.Second)
	defer cancel()
	if err := pending.WaitSignedIn(ctx, 20*time.Millisecond); err != nil {
		t.Fatalf("WaitSignedIn: %v", err)
	}
	srv, err := NewProxyWithOptions(context.Background(), server, "hosted.mcp.kdl", spec.URL, spec.Tools, spec.Options())
	if err != nil {
		t.Fatalf("NewProxyWithOptions: %v", err)
	}
	t.Cleanup(func() { _ = srv.Close() })
	ts := httptest.NewServer(srv.Handler())
	t.Cleanup(ts.Close)
	return srv, ts
}

// browse is the person: open the login route, follow it to the provider, and
// land on the callback with the code.
func browse(t *testing.T, f *fakeHosted, gate *httptest.Server) {
	t.Helper()
	noFollow := &http.Client{CheckRedirect: func(*http.Request, []*http.Request) error { return http.ErrUseLastResponse }}
	resp, err := noFollow.Get(gate.URL + oauthLoginPath)
	if err != nil {
		t.Fatalf("login: %v", err)
	}
	_ = resp.Body.Close()
	if resp.StatusCode != http.StatusFound {
		t.Fatalf("login status %d", resp.StatusCode)
	}
	link, err := url.Parse(resp.Header.Get("Location"))
	if err != nil || !strings.HasPrefix(link.String(), f.URL+"/authorize?") {
		t.Fatalf("login sent the browser to %q", resp.Header.Get("Location"))
	}
	query := link.Query()
	f.mu.Lock()
	f.challenge = query.Get("code_challenge")
	issued := f.clientID
	f.mu.Unlock()
	switch {
	case query.Get("client_id") != issued || issued == "":
		t.Fatalf("authorize URL names client %q, issued %q", query.Get("client_id"), issued)
	case query.Get("resource") != f.URL:
		t.Fatalf("authorize URL lacks the resource: %q", link)
	case query.Get("code_challenge_method") != "S256" || query.Get("response_type") != "code":
		t.Fatalf("authorize URL lacks PKCE: %q", link)
	case query.Get("redirect_uri") != "https://beaver.example.com/oauth/callback":
		t.Fatalf("authorize URL redirect_uri: %q", query.Get("redirect_uri"))
	}
	if got := callback(t, gate, query.Get("state"), "good-code"); got != http.StatusOK {
		t.Fatalf("callback status %d", got)
	}
}

func callNotion(t *testing.T, ts *httptest.Server, q string) string {
	t.Helper()
	resp := postAPI(t, ts.Client(), ts.URL+"/api/notion-search", "application/json", `{"q":"`+q+`"}`)
	body := decodeAPIResult(t, resp)
	content, _ := body["content"].([]any)
	if len(content) == 0 {
		t.Fatalf("no content: %v", body)
	}
	first, _ := content[0].(map[string]any)
	text, _ := first["text"].(string)
	return text
}

func TestRegisteredClientSignsInOnceForEverySeat(t *testing.T) {
	store := redisURL(t)
	f := newFakeHosted(t)
	logged := &bytes.Buffer{}
	SetLogOutput(logged, "debug")
	t.Cleanup(func() { SetLogOutput(newDiscard(), "error") })

	_, ts := signedInProxy(t, f, store)

	// Two seats, two HTTP clients, one consent.
	for _, seat := range []string{"first", "second"} {
		if got := callNotion(t, ts, seat); got != "found:"+seat {
			t.Fatalf("%s seat got %q", seat, got)
		}
	}
	f.mu.Lock()
	defer f.mu.Unlock()
	if len(f.register) != 1 {
		t.Fatalf("registered %d times, want once", len(f.register))
	}
	reg := f.register[0]
	if reg["token_endpoint_auth_method"] != "none" || fmt.Sprint(reg["redirect_uris"]) != "[https://beaver.example.com/oauth/callback]" {
		t.Fatalf("registration asked for %v", reg)
	}
	if len(f.exchanges) != 1 {
		t.Fatalf("code exchanged %d times", len(f.exchanges))
	}
	ex := f.exchanges[0]
	if ex.Get("client_id") != f.clientID || ex.Get("resource") != f.URL || ex.Get("client_secret") != "" || ex.Get("redirect_uri") != "https://beaver.example.com/oauth/callback" {
		t.Fatalf("exchange form: %v", ex)
	}
	if f.tokenAuth[0] != "" {
		t.Fatalf("a public client sent credentials in a header: %q", f.tokenAuth[0])
	}
	var good int
	for _, got := range f.mcpAuth {
		if got == "Bearer "+f.access {
			good++
		}
	}
	if good < 2 {
		t.Fatalf("upstream saw %v, want the stored token on every call", f.mcpAuth)
	}
	for _, secret := range []string{"access-secret", "refresh-secret"} {
		if strings.Contains(logged.String(), secret) {
			t.Fatalf("log carries %q:\n%s", secret, logged.String())
		}
	}
}

func TestRegisteredClientRefreshesWithTheIssuedClient(t *testing.T) {
	store := redisURL(t)
	f := newFakeHosted(t)
	// Inside the refresh skew, so every call rotates.
	f.expiresIn = 30
	_, ts := signedInProxy(t, f, store)

	for i := range 2 {
		if got := callNotion(t, ts, fmt.Sprint(i)); got != fmt.Sprintf("found:%d", i) {
			t.Fatalf("call %d: %q", i, got)
		}
	}
	f.mu.Lock()
	defer f.mu.Unlock()
	if len(f.refreshes) == 0 {
		t.Fatal("no refresh reached the token endpoint")
	}
	for _, form := range f.refreshes {
		if form.Get("client_id") != f.clientID {
			t.Fatalf("refresh named client %q, issued %q", form.Get("client_id"), f.clientID)
		}
	}
	if len(f.register) != 1 {
		t.Fatalf("a refresh registered again: %d", len(f.register))
	}
}

func TestRegisteredClientIsSharedAcrossReplicas(t *testing.T) {
	store := redisURL(t)
	f := newFakeHosted(t)
	spec, err := ParseUpstreamSpec("hosted.mcp.kdl", []byte(f.spec(`store redis literal "`+store+`"`, "")))
	if err != nil {
		t.Fatal(err)
	}
	server := fmt.Sprintf("replicas%d", time.Now().UnixNano())
	var gates []*httptest.Server
	for range 2 {
		pending, err := NewPendingLogin(server, spec.Providers)
		if err != nil {
			t.Fatal(err)
		}
		gate := httptest.NewServer(pending.Handler())
		t.Cleanup(gate.Close)
		gates = append(gates, gate)
	}
	// Sign in through the first, then ask the second: it must find the
	// account held rather than register and mint a second consent.
	browse(t, f, gates[0])
	resp, err := http.Get(gates[1].URL + oauthLoginPath)
	if err != nil {
		t.Fatal(err)
	}
	_ = resp.Body.Close()
	if resp.StatusCode != http.StatusConflict {
		t.Fatalf("second replica status %d, want the account reported held", resp.StatusCode)
	}
	f.mu.Lock()
	defer f.mu.Unlock()
	if len(f.register) != 1 {
		t.Fatalf("registered %d times across two replicas", len(f.register))
	}
}

func TestRegistrationFailuresNameStatusAndCodeOnly(t *testing.T) {
	store := redisURL(t)
	f := newFakeHosted(t)
	f.registerErr = "invalid_redirect_uri"
	spec, err := ParseUpstreamSpec("hosted.mcp.kdl", []byte(f.spec(`store redis literal "`+store+`"`, "")))
	if err != nil {
		t.Fatal(err)
	}
	pending, err := NewPendingLogin(fmt.Sprintf("refused%d", time.Now().UnixNano()), spec.Providers)
	if err != nil {
		t.Fatal(err)
	}
	logged := &bytes.Buffer{}
	SetLogOutput(logged, "debug")
	t.Cleanup(func() { SetLogOutput(newDiscard(), "error") })
	gate := httptest.NewServer(pending.Handler())
	defer gate.Close()

	resp, err := http.Get(gate.URL + oauthLoginPath)
	if err != nil {
		t.Fatal(err)
	}
	body, _ := io.ReadAll(resp.Body)
	_ = resp.Body.Close()
	if resp.StatusCode != http.StatusBadGateway {
		t.Fatalf("status %d", resp.StatusCode)
	}
	if !strings.Contains(logged.String(), "HTTP 400, invalid_redirect_uri") {
		t.Fatalf("log lacks the status and code:\n%s", logged.String())
	}
	if strings.Contains(logged.String(), "client-secret-leak-canary") || strings.Contains(string(body), "canary") {
		t.Fatalf("the provider's description leaked:\n%s\n%s", logged.String(), body)
	}
}

func TestRegisteredClientKeepsAnIssuedSecret(t *testing.T) {
	store := redisURL(t)
	f := newFakeHosted(t)
	f.secret, f.method = "issued-client-secret", "client_secret_basic"
	_, ts := signedInProxy(t, f, store)
	if got := callNotion(t, ts, "x"); got != "found:x" {
		t.Fatalf("got %q", got)
	}
	f.mu.Lock()
	defer f.mu.Unlock()
	if !strings.HasPrefix(f.tokenAuth[0], "Basic ") {
		t.Fatalf("an issued secret was not presented as the provider asked: %q", f.tokenAuth[0])
	}
}

func TestRegisteredClientRefusesAChangedRedirect(t *testing.T) {
	store := redisURL(t)
	f := newFakeHosted(t)
	server := fmt.Sprintf("moved%d", time.Now().UnixNano())
	first, err := ParseUpstreamSpec("hosted.mcp.kdl", []byte(f.spec(`store redis literal "`+store+`"`, "")))
	if err != nil {
		t.Fatal(err)
	}
	pending, err := NewPendingLogin(server, first.Providers)
	if err != nil {
		t.Fatal(err)
	}
	if _, err := pending.logins["hosted"].registered(context.Background()); err != nil {
		t.Fatalf("register: %v", err)
	}
	moved := strings.Replace(f.spec(`store redis literal "`+store+`"`, ""), "beaver.example.com", "elsewhere.example.com", 1)
	second, err := ParseUpstreamSpec("hosted.mcp.kdl", []byte(moved))
	if err != nil {
		t.Fatal(err)
	}
	again, err := NewPendingLogin(server, second.Providers)
	if err != nil {
		t.Fatal(err)
	}
	if _, err := again.logins["hosted"].registered(context.Background()); err == nil || !strings.Contains(err.Error(), "another redirect-url") {
		t.Fatalf("a changed redirect-url was accepted: %v", err)
	}
}

func TestRegistrationBuildErrors(t *testing.T) {
	f := newFakeHosted(t)
	good := f.spec(`store redis env "UNSET_AT_LINT"`, "")
	if _, err := ParseUpstreamSpec("hosted.mcp.kdl", []byte(good)); err != nil {
		t.Fatalf("lint must not need the store environment: %v", err)
	}
	for want, spec := range map[string]string{
		"the provider issues the client":    strings.Replace(good, "scope", "client-id \"a\"\n    scope", 1),
		"issues the client and it takes no": strings.Replace(good, "scope", "client-secret env \"X\"\n    scope", 1),
		"https `registration-url`":          strings.Replace(good, `registration-url "`+f.URL, `registration-url "http://vendor.example`, 1),
		"https `resource`":                  strings.Replace(good, `resource "`+f.URL, `resource "http://vendor.example`, 1),
		"or a `registration-url`":           strings.Replace(good, `registration-url "`+f.URL+`/register"`, "", 1),
		"needs `store redis":                strings.Replace(good, `store redis env "UNSET_AT_LINT"`, "", 1),
		"declares `resource` twice":         strings.Replace(good, "scope", "resource \"https://v.example\"\n    scope", 1),
	} {
		if _, err := ParseUpstreamSpec("hosted.mcp.kdl", []byte(spec)); err == nil || !strings.Contains(err.Error(), want) {
			t.Errorf("want error containing %q, got %v", want, err)
		}
	}
}

func TestPendingLoginRefusesEveryOtherRoute(t *testing.T) {
	f := newFakeHosted(t)
	spec, err := ParseUpstreamSpec("hosted.mcp.kdl", []byte(f.spec(`store redis env "UNSET_AT_LINT"`, "")))
	if err != nil {
		t.Fatal(err)
	}
	pending, err := NewPendingLogin("hosted", spec.Providers)
	if err != nil {
		t.Fatal(err)
	}
	gate := httptest.NewServer(pending.Handler())
	defer gate.Close()

	if resp, err := http.Get(gate.URL + "/healthz"); err != nil || resp.StatusCode != http.StatusOK {
		t.Fatalf("healthz: %v %v", resp, err)
	}
	resp, err := http.Post(gate.URL+"/mcp", "application/json", strings.NewReader("{}"))
	if err != nil {
		t.Fatal(err)
	}
	body, _ := io.ReadAll(resp.Body)
	_ = resp.Body.Close()
	if resp.StatusCode != http.StatusServiceUnavailable || !strings.Contains(string(body), "https://beaver.example.com/oauth/login") {
		t.Fatalf("/mcp answered %d %q", resp.StatusCode, body)
	}
	if resp, err := http.Post(gate.URL+oauthLoginPath, "text/plain", nil); err != nil || resp.StatusCode != http.StatusMethodNotAllowed {
		t.Fatalf("POST login: %v %v", resp, err)
	}
}

func TestNewPendingLoginIsNilWithoutALogin(t *testing.T) {
	spec, err := ParseUpstreamSpec("plain.mcp.kdl", []byte(upstreamSpecFull))
	if err != nil {
		t.Fatal(err)
	}
	if pending, err := NewPendingLogin("plain", spec.Providers); pending != nil || err != nil {
		t.Fatalf("a spec with no login got a pending listener: %v %v", pending, err)
	}
}
