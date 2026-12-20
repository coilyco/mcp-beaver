package mcpserver

import (
	"crypto/sha256"
	"encoding/base64"
	"encoding/json"
	"fmt"
	"io"
	"net/http"
	"net/http/httptest"
	"net/url"
	"regexp"
	"strings"
	"sync"
	"testing"
	"time"
)

// fakeIssuer is an authorization server that rotates its refresh token on every
// use and refuses a stale one, the strictest shape a provider takes.
type fakeIssuer struct {
	*httptest.Server
	mu        sync.Mutex
	challenge string
	refresh   string
	issued    int
	upstream  []string
}

func newFakeIssuer(t *testing.T) *fakeIssuer {
	t.Helper()
	f := &fakeIssuer{}
	f.Server = httptest.NewServer(http.HandlerFunc(func(w http.ResponseWriter, r *http.Request) {
		f.mu.Lock()
		defer f.mu.Unlock()
		if r.URL.Path == "/v1/things" {
			f.upstream = append(f.upstream, r.Header.Get("Authorization"))
			_, _ = io.WriteString(w, `{"ok":true}`)
			return
		}
		_ = r.ParseForm()
		good := false
		switch r.PostForm.Get("grant_type") {
		case "authorization_code":
			sum := sha256.Sum256([]byte(r.PostForm.Get("code_verifier")))
			good = r.PostForm.Get("code") == "good-code" && base64.RawURLEncoding.EncodeToString(sum[:]) == f.challenge
		case "refresh_token":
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
		// Inside the refresh skew, so the next call has to refresh.
		_, _ = fmt.Fprintf(w, `{"access_token":"access-%d","token_type":"Bearer","refresh_token":%q,"expires_in":30}`, f.issued, f.refresh)
	}))
	t.Cleanup(f.Close)
	return f
}

func loginSpec(f *fakeIssuer, name, store string) string {
	return `oauth2-client "` + name + `" {
    grant "authorization_code"
    authorize-url "` + f.URL + `/v1/authorize"
    token-url "` + f.URL + `/token"
    redirect-url "http://127.0.0.1/oauth/callback"
    client-id "beaver"
    client-secret env "MCP_BEAVER_TEST_CLIENT_SECRET"
    scope "things.read"
    ` + store + `
}
wrap ward mcp test {
    base-url "` + f.URL + `/v1"
    auth bearer { value oauth2 "` + name + `" }
    can list things {
        path "/things"
    }
}`
}

func serveLogin(t *testing.T, spec string) *httptest.Server {
	t.Helper()
	t.Setenv("MCP_BEAVER_TEST_CLIENT_SECRET", "client-secret-value")
	resetSecretPaths()
	t.Cleanup(resetSecretPaths)
	s, err := New("test", "test.mcp.kdl", []byte(spec))
	if err != nil {
		t.Fatalf("New: %v", err)
	}
	t.Cleanup(func() { _ = s.Close() })
	ts := httptest.NewServer(s.Handler())
	t.Cleanup(ts.Close)
	return ts
}

func callThings(t *testing.T, ts *httptest.Server) string {
	t.Helper()
	resp, err := http.Post(ts.URL+"/api/list_things", "application/json", strings.NewReader("{}"))
	if err != nil {
		t.Fatalf("call: %v", err)
	}
	defer func() { _ = resp.Body.Close() }()
	var out struct {
		Content []struct{ Text string } `json:"content"`
	}
	if err := json.NewDecoder(resp.Body).Decode(&out); err != nil || len(out.Content) == 0 {
		t.Fatalf("decode reply: %v", err)
	}
	return out.Content[0].Text
}

var signInURL = regexp.MustCompile(`opens (\S+) in a browser`)

// offeredLink reads the sign-in URL out of a refusal and lets the fake issuer
// remember its PKCE challenge, as a real one would.
func offeredLink(t *testing.T, f *fakeIssuer, reply string) url.Values {
	t.Helper()
	found := signInURL.FindStringSubmatch(reply)
	if found == nil {
		t.Fatalf("no sign-in URL in %q", reply)
	}
	if !strings.HasPrefix(found[1], f.URL+"/v1/authorize?") {
		t.Fatalf("sign-in URL was altered: %q", found[1])
	}
	parsed, err := url.Parse(found[1])
	if err != nil {
		t.Fatalf("parse: %v", err)
	}
	query := parsed.Query()
	if query.Get("code_challenge_method") != "S256" || query.Get("state") == "" {
		t.Fatalf("sign-in URL lacks PKCE or state: %q", found[1])
	}
	f.mu.Lock()
	f.challenge = query.Get("code_challenge")
	f.mu.Unlock()
	return query
}

func callback(t *testing.T, ts *httptest.Server, state, code string) int {
	t.Helper()
	resp, err := http.Get(ts.URL + oauthCallbackPath + "?" + url.Values{"state": {state}, "code": {code}}.Encode())
	if err != nil {
		t.Fatalf("callback: %v", err)
	}
	defer func() { _ = resp.Body.Close() }()
	body, _ := io.ReadAll(resp.Body)
	if strings.Contains(string(body), state) || strings.Contains(string(body), "secret") {
		t.Fatalf("callback page echoes input: %s", body)
	}
	return resp.StatusCode
}

func TestAuthorizationCodeSignInAndRotation(t *testing.T) {
	store := redisURL(t)
	f := newFakeIssuer(t)
	name := fmt.Sprintf("acct%d", time.Now().UnixNano())
	ts := serveLogin(t, loginSpec(f, name, `store redis literal "`+store+`"`))

	refused := callThings(t, ts)
	// examples/widgets/sign-in.html anchors on exactly this opening.
	if want := "no value source resolved: oauth2 " + name + ": not signed in. A person opens "; !strings.HasPrefix(refused, want) {
		t.Fatalf("refusal no longer opens with %q: %s", want, refused)
	}
	first := offeredLink(t, f, refused)
	second := offeredLink(t, f, callThings(t, ts))
	// offeredLink left the issuer holding the second challenge.
	if got := callback(t, ts, name+".forged", "good-code"); got != http.StatusBadRequest {
		t.Fatalf("forged state: %d", got)
	}
	if got := callback(t, ts, second.Get("state"), "good-code"); got != http.StatusOK {
		t.Fatalf("sign-in: %d", got)
	}
	if got := callback(t, ts, second.Get("state"), "good-code"); got != http.StatusBadRequest {
		t.Fatalf("replayed state: %d", got)
	}
	if got := callback(t, ts, first.Get("state"), "good-code"); got != http.StatusConflict {
		t.Fatalf("a stale link replaced the sign-in: %d", got)
	}
	f.mu.Lock()
	exchanges := f.issued
	f.mu.Unlock()
	if exchanges != 1 {
		t.Fatalf("a refused link still reached the token endpoint: %d grants", exchanges)
	}

	// Each refresh only succeeds if the previous rotation was written back.
	for i := range 2 {
		if reply := callThings(t, ts); !strings.Contains(reply, `"ok":true`) {
			t.Fatalf("call %d after sign-in: %s", i, reply)
		}
	}
	f.mu.Lock()
	sent := append([]string(nil), f.upstream...)
	f.refresh = "revoked"
	f.mu.Unlock()
	if len(sent) != 2 || sent[0] == sent[1] || !strings.HasPrefix(sent[0], "Bearer access-") {
		t.Fatalf("upstream saw %v", sent)
	}

	reply := callThings(t, ts)
	offeredLink(t, f, reply)
	for _, secret := range []string{"refresh-secret", "client-secret-value", "access-"} {
		if strings.Contains(reply, secret) {
			t.Fatalf("refusal carries %q: %s", secret, reply)
		}
	}
}

func TestAuthorizationCodeStoreOutageRefuses(t *testing.T) {
	f := newFakeIssuer(t)
	ts := serveLogin(t, loginSpec(f, "acct", `store redis literal "redis://:store-password@127.0.0.1:1/0"`))
	reply := callThings(t, ts)
	if !strings.Contains(reply, "token store is unreachable") {
		t.Fatalf("reply: %s", reply)
	}
	if strings.Contains(reply, "store-password") || strings.Contains(reply, "127.0.0.1:1/") {
		t.Fatalf("reply names the store: %s", reply)
	}
	if len(f.upstream) != 0 {
		t.Fatalf("sent upstream without a token: %v", f.upstream)
	}
}

func TestAuthorizationCodeBuildErrors(t *testing.T) {
	f := newFakeIssuer(t)
	good := loginSpec(f, "acct", `store redis env "UNSET_AT_LINT"`)
	if _, err := New("test", "test.mcp.kdl", []byte(good)); err != nil {
		t.Fatalf("lint must not need the store environment: %v", err)
	}
	for want, spec := range map[string]string{
		"needs `store redis":  loginSpec(f, "acct", ""),
		"`redirect-url`":      strings.Replace(good, "/oauth/callback", "/done", 1),
		"https `token-url`":   strings.Replace(good, `token-url "`+f.URL, `token-url "http://vendor.example`, 1),
		"duplicate":           `oauth2-client "acct" { token-url "https://v.example/t"; client-id "a"; client-secret env "X" }` + "\n" + good,
		"names oauth2 client": strings.Replace(good, `value oauth2 "acct"`, `value oauth2 "typo"`, 1),
		"`auth param key`": strings.Replace(good, `auth bearer { value oauth2 "acct" }`,
			"auth query-param {\n        param \"key\" {\n            value {\n                env \"UNSET\"\n                oauth2 \"typo\"\n            }\n        }\n    }", 1),
		"unknown child": strings.Replace(good, "scope ", "refresh-token env ", 1),
	} {
		if _, err := New("test", "test.mcp.kdl", []byte(spec)); err == nil || !strings.Contains(err.Error(), want) {
			t.Errorf("want error containing %q, got %v", want, err)
		}
	}
}
