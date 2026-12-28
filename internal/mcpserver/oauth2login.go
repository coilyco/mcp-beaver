package mcpserver

import (
	"context"
	"encoding/json"
	"errors"
	"fmt"
	"io"
	"net/http"
	"net/url"
	"sort"
	"strings"
	"sync"
	"time"

	kdl "github.com/calico32/kdl-go"
	"github.com/redis/go-redis/v9"
	"golang.org/x/oauth2"

	"github.com/coilyco/umbra/pkg/tokenmint"
	"github.com/coilyco/umbra/pkg/valuesource"
)

// The `authorization_code` grant: a person signs in once through /oauth/callback
// and Redis holds the tokens. One upstream account per deployment, since this
// runtime has no caller identity. See docs/oauth2.md.

const (
	grantAuthorizationCode = "authorization_code"
	oauthCallbackPath      = "/oauth/callback"
	oauthLoginPath         = "/oauth/login"

	loginKeyPrefix   = "mcp-beaver:oauth2:"
	loginStateTTL    = 10 * time.Minute
	loginRefreshSkew = time.Minute
	loginLockTTL     = 30 * time.Second
	loginLockPoll    = 100 * time.Millisecond
	loginHTTPTimeout = 20 * time.Second
	maxStateLength   = 200
	maxRegistration  = 64 << 10
)

var (
	errStoreUnreachable = errors.New("the token store is unreachable, so nothing was sent upstream")
	errNotSignedIn      = errors.New("not signed in")
)

// loginClient is one declared `oauth2-client` using grant authorization_code.
type loginClient struct {
	name         string
	authorizeURL string
	tokenURL     string
	redirectURL  string
	clientID     string
	clientIDFrom valuesource.Source
	clientSecret valuesource.Source
	scopes       []string
	authStyle    string
	store        *redisStore
	// registrationURL asks the provider for a client id (RFC 7591) instead of
	// stating one. resource is the RFC 8707 indicator some providers require.
	registrationURL string
	resource        string
}

func isLoginNode(n *kdl.Node) bool {
	for _, child := range n.Children().Nodes {
		if child.Name() == "grant" && len(child.Arguments()) == 1 && child.Arg(0).String() == grantAuthorizationCode {
			return true
		}
	}
	return false
}

// parseLoginClients reads the `oauth2-client` nodes parseOAuth2Clients skips.
func parseLoginClients(sources []guardSource) ([]loginClient, error) {
	nodes, err := parseInlineNodes(sources, "oauth2-client")
	if err != nil {
		return nil, err
	}
	var out []loginClient
	for _, sn := range nodes {
		if sn.node.Name() != "oauth2-client" || !isLoginNode(sn.node) {
			continue
		}
		client, err := parseLoginClient(sn.node)
		if err != nil {
			return nil, err
		}
		out = append(out, client)
	}
	return out, nil
}

func parseLoginClient(n *kdl.Node) (loginClient, error) {
	name, err := oneStringArg(n, "oauth2-client")
	if err != nil {
		return loginClient{}, err
	}
	fail := func(format string, args ...any) (loginClient, error) {
		return loginClient{}, fmt.Errorf("mcp-beaver: `oauth2-client` %q "+format, append([]any{name}, args...)...)
	}
	if len(n.Properties()) > 0 {
		return fail("takes no properties, only children")
	}
	c := loginClient{name: name}
	seen := map[string]bool{}
	for _, child := range n.Children().Nodes {
		if child.Name() != "scope" && seen[child.Name()] {
			return fail("declares `%s` twice", child.Name())
		}
		seen[child.Name()] = true
		switch child.Name() {
		case "grant":
		case "authorize-url":
			c.authorizeURL, err = oneStringArg(child, child.Name())
		case "token-url":
			c.tokenURL, err = oneStringArg(child, child.Name())
		case "redirect-url":
			c.redirectURL, err = oneStringArg(child, child.Name())
		case "registration-url":
			c.registrationURL, err = oneStringArg(child, child.Name())
		case "resource":
			c.resource, err = oneStringArg(child, child.Name())
		case "client-id":
			var id tokenmint.Client
			id.Name = name
			err = parseClientID(child, &id)
			c.clientID, c.clientIDFrom = id.ClientID, id.ClientIDSource
		case "client-secret":
			c.clientSecret, err = parseValueSource(child, name)
		case "scope":
			for i := range child.Arguments() {
				c.scopes = append(c.scopes, child.Arg(i).String())
			}
		case "auth-style":
			c.authStyle, err = oneStringArg(child, child.Name())
			if err == nil && c.authStyle != tokenmint.AuthStyleBasic && c.authStyle != tokenmint.AuthStylePost {
				return fail("auth-style %q is not %s or %s (fail-closed)", c.authStyle, tokenmint.AuthStyleBasic, tokenmint.AuthStylePost)
			}
		case "store":
			c.store, err = parseRateLimitStore(child)
		default:
			return fail("unknown child %q for grant %s (fail-closed)", child.Name(), grantAuthorizationCode)
		}
		if err != nil {
			return loginClient{}, err
		}
	}
	switch {
	case !secureTokenURL(c.authorizeURL):
		return fail("needs an https `authorize-url`")
	case strings.ContainsAny(c.authorizeURL, "#\""):
		return fail("`authorize-url` may not carry a fragment or a quote")
	case !secureTokenURL(c.tokenURL):
		return fail("needs an https `token-url`")
	case !secureTokenURL(c.redirectURL) || !strings.HasSuffix(c.redirectURL, oauthCallbackPath):
		return fail("needs an https `redirect-url` ending in %s", oauthCallbackPath)
	case c.registrationURL != "" && (c.clientID != "" || c.clientIDFrom.Provider != "" || c.clientSecret.Provider != "" || c.authStyle != ""):
		return fail("states `registration-url`, so the provider issues the client and it takes no `client-id`, `client-secret` or `auth-style`")
	case c.registrationURL != "" && (!secureTokenURL(c.registrationURL) || strings.ContainsAny(c.registrationURL, "#\"")):
		return fail("needs an https `registration-url` with no fragment or quote")
	case c.registrationURL == "" && c.clientID == "" && c.clientIDFrom.Provider == "":
		return fail("needs a `client-id`, or a `registration-url` to be issued one")
	case c.resource != "" && (!secureTokenURL(c.resource) || strings.ContainsAny(c.resource, "#\"")):
		return fail("needs an https `resource` with no fragment or quote")
	case c.store == nil:
		return fail("needs `store redis <provider> \"<address>\"`: without one a sign-in is lost on restart")
	}
	return c, nil
}

// loginSession is the running half of one loginClient.
type loginSession struct {
	loginClient
	key       string
	statePfx  string
	clientKey string
	server    string

	mu        sync.Mutex // one refresh at a time in this process
	dial      sync.Once
	closeOnce sync.Once
	store     *redis.Client
	err       error
}

type storedToken struct {
	Access  string    `json:"access"`
	Refresh string    `json:"refresh,omitempty"`
	Expiry  time.Time `json:"expiry,omitzero"`
}

type pendingLogin struct {
	Verifier string `json:"verifier"`
}

func newLoginSessions(server string, clients []loginClient) map[string]*loginSession {
	out := newUnboundLoginSessions(clients)
	for _, l := range out {
		_ = l.bind(server)
	}
	return out
}

// newUnboundLoginSessions is for a guardfile parse, which does not yet know the
// server name the store keys carry. bind names it before the first use.
func newUnboundLoginSessions(clients []loginClient) map[string]*loginSession {
	out := make(map[string]*loginSession, len(clients))
	for _, c := range clients {
		registerDeclaredURL(c.authorizeURL)
		if c.registrationURL != "" {
			registerDeclaredURL(c.registrationURL)
		}
		out[c.name] = &loginSession{loginClient: c}
	}
	return out
}

// bind derives the store keys from the server name. It runs before any serving
// starts, so the keys are plain fields. A second name is refused.
func (l *loginSession) bind(server string) error {
	if l.server != "" && l.server != server {
		return fmt.Errorf("mcp-beaver: `oauth2-client` %q is already bound to server %q", l.name, l.server)
	}
	prefix := loginKeyPrefix + server + ":" + l.name
	l.server, l.key, l.statePfx, l.clientKey = server, prefix+":token", prefix+":state:", prefix+":client"
	return nil
}

// redis resolves the store URL on first use, so `lint` needs no environment.
// Its errors never carry the URL, which holds the store password.
func (l *loginSession) redis() (*redis.Client, error) {
	l.dial.Do(func() {
		raw, err := resolveStoreURL(l.loginClient.store)
		if err != nil {
			l.err = errStoreUnreachable
			return
		}
		opts, err := redis.ParseURL(raw)
		if err != nil {
			l.err = errStoreUnreachable
			return
		}
		l.store = redis.NewClient(opts)
	})
	return l.store, l.err
}

// close is safe to repeat. The client stays set, so a late call fails as an
// unreachable store instead of dereferencing nil.
func (l *loginSession) close() (err error) {
	l.closeOnce.Do(func() {
		if l.store != nil {
			err = l.store.Close()
		}
	})
	return err
}

// config is read per use, so a rotated client secret needs no restart.
func (l *loginSession) config(ctx context.Context) (*oauth2.Config, error) {
	if l.registrationURL != "" {
		return l.registeredConfig(ctx)
	}
	read := func(source valuesource.Source, what string) (string, error) {
		v, err := valuesource.Resolve(ctx, valuesource.Builtins(), source.Provider, source.Address)
		if err != nil || v == "" {
			return "", fmt.Errorf("the %s could not be read", what)
		}
		return v, nil
	}
	cfg := &oauth2.Config{
		ClientID:    l.clientID,
		RedirectURL: l.redirectURL,
		Scopes:      l.scopes,
		Endpoint:    oauth2.Endpoint{AuthURL: l.authorizeURL, TokenURL: l.tokenURL, AuthStyle: oauth2.AuthStyleInHeader},
	}
	var err error
	if cfg.ClientID == "" {
		if cfg.ClientID, err = read(l.clientIDFrom, "client id"); err != nil {
			return nil, err
		}
	}
	// No secret is a public PKCE client, which sends its id in the form.
	if l.clientSecret.Provider == "" {
		cfg.Endpoint.AuthStyle = oauth2.AuthStyleInParams
		return cfg, nil
	}
	if l.authStyle == tokenmint.AuthStylePost {
		cfg.Endpoint.AuthStyle = oauth2.AuthStyleInParams
	}
	cfg.ClientSecret, err = read(l.clientSecret, "client secret")
	return cfg, err
}

func (l *loginSession) load(ctx context.Context) (storedToken, bool, error) {
	if l.key == "" {
		return storedToken{}, false, errors.New("mcp-beaver: the login client is not bound to a server")
	}
	store, err := l.redis()
	if err != nil {
		return storedToken{}, false, err
	}
	raw, err := store.Get(ctx, l.key).Bytes()
	if errors.Is(err, redis.Nil) {
		return storedToken{}, false, nil
	}
	if err != nil {
		return storedToken{}, false, errStoreUnreachable
	}
	var tok storedToken
	if err := json.Unmarshal(raw, &tok); err != nil || tok.Access == "" {
		// Left in place it would block every new sign-in.
		if err := store.Del(ctx, l.key).Err(); err != nil {
			return storedToken{}, false, errStoreUnreachable
		}
		return storedToken{}, false, nil
	}
	return tok, true, nil
}

func (t storedToken) fresh() bool {
	return t.Expiry.IsZero() || time.Until(t.Expiry) > loginRefreshSkew
}

// token is the `value oauth2 "<name>"` read. With nobody signed in it refuses
// with the URL to open, rather than waiting for a browser.
func (l *loginSession) token(ctx context.Context) (string, error) {
	l.mu.Lock()
	defer l.mu.Unlock()
	tok, ok, err := l.load(ctx)
	switch {
	case err != nil:
		return "", err
	case !ok:
		return "", l.signIn(ctx)
	case tok.fresh():
		return tok.Access, nil
	}
	return l.refresh(ctx)
}

// consentURL mints a single-use state and PKCE verifier and returns the URL.
func (l *loginSession) consentURL(ctx context.Context) (string, error) {
	cfg, err := l.config(ctx)
	if err != nil {
		return "", err
	}
	store, err := l.redis()
	if err != nil {
		return "", err
	}
	state := l.name + "." + oauth2.GenerateVerifier()
	verifier := oauth2.GenerateVerifier()
	pending, err := json.Marshal(pendingLogin{Verifier: verifier})
	if err != nil {
		return "", err
	}
	if err := store.Set(ctx, l.statePfx+state, pending, loginStateTTL).Err(); err != nil {
		return "", errStoreUnreachable
	}
	opts := append([]oauth2.AuthCodeOption{oauth2.S256ChallengeOption(verifier)}, l.resourceOption()...)
	return cfg.AuthCodeURL(state, opts...), nil
}

// signIn names the consent URL in a refusal a caller can act on.
func (l *loginSession) signIn(ctx context.Context) error {
	link, err := l.consentURL(ctx)
	if err != nil {
		return err
	}
	return fmt.Errorf("%w. A person opens %s in a browser within %s, then this call is retried", errNotSignedIn, link, loginStateTTL)
}

// resourceOption is the RFC 8707 indicator, on the consent and the exchange.
func (l *loginSession) resourceOption() []oauth2.AuthCodeOption {
	if l.resource == "" {
		return nil
	}
	return []oauth2.AuthCodeOption{oauth2.SetAuthURLParam("resource", l.resource)}
}

// signedIn reads the store without minting a state, for a poll.
func (l *loginSession) signedIn(ctx context.Context) (bool, error) {
	_, ok, err := l.load(ctx)
	return ok, err
}

var releaseLock = redis.NewScript(`if redis.call('GET', KEYS[1]) == ARGV[1] then return redis.call('DEL', KEYS[1]) end return 0`)

// refresh holds a store lock, since two replicas presenting one rotating
// refresh token can get the whole grant revoked.
func (l *loginSession) refresh(ctx context.Context) (string, error) {
	store, err := l.redis()
	if err != nil {
		return "", err
	}
	// Once the provider rotates the token, a caller going away must not lose it.
	ctx, cancel := context.WithTimeout(context.WithoutCancel(ctx), loginLockTTL)
	defer cancel()

	lock, owner := l.key+":lock", oauth2.GenerateVerifier()
	for {
		got, err := store.SetNX(ctx, lock, owner, loginLockTTL).Result()
		if err != nil {
			return "", errStoreUnreachable
		}
		if got {
			break
		}
		select {
		case <-ctx.Done():
			return "", errors.New("another refresh did not finish in time")
		case <-time.After(loginLockPoll):
		}
	}
	defer func() { _ = releaseLock.Run(ctx, store, []string{lock}, owner).Err() }()

	tok, ok, err := l.load(ctx)
	switch {
	case err != nil:
		return "", err
	case !ok:
		return "", l.signIn(ctx)
	case tok.fresh():
		return tok.Access, nil
	}
	if tok.Refresh == "" {
		return "", l.forget(ctx)
	}
	cfg, err := l.config(ctx)
	if err != nil {
		return "", err
	}
	next, err := cfg.TokenSource(tokenContext(ctx), &oauth2.Token{RefreshToken: tok.Refresh}).Token()
	if err != nil {
		if tokenErrorCode(err) == "invalid_grant" {
			return "", l.forget(ctx)
		}
		return "", fmt.Errorf("token refresh failed: %s", tokenErrorCode(err))
	}
	raw, err := json.Marshal(storedToken{Access: next.AccessToken, Refresh: next.RefreshToken, Expiry: next.Expiry})
	if err != nil {
		return "", err
	}
	if err := store.Set(ctx, l.key, raw, 0).Err(); err != nil {
		logger.Error("oauth2 refreshed token could not be stored; a person may need to sign in again", "oauth2_client", l.name)
		return "", errStoreUnreachable
	}
	return next.AccessToken, nil
}

// forget drops a dead grant and asks for a new sign-in.
func (l *loginSession) forget(ctx context.Context) error {
	store, err := l.redis()
	if err != nil || store.Del(ctx, l.key).Err() != nil {
		return errStoreUnreachable
	}
	return l.signIn(ctx)
}

func tokenContext(ctx context.Context) context.Context {
	return context.WithValue(ctx, oauth2.HTTPClient, &http.Client{Timeout: loginHTTPTimeout})
}

// tokenErrorCode is the only part of a failed exchange that leaves the process.
func tokenErrorCode(err error) string {
	var retrieve *oauth2.RetrieveError
	if errors.As(err, &retrieve) && retrieve.ErrorCode != "" {
		return retrieve.ErrorCode
	}
	return "the token endpoint did not return a token"
}

// complete consumes the state once and stores what the code exchanges for. It
// never overwrites a sign-in, so a stale URL cannot swap the account.
func (l *loginSession) complete(ctx context.Context, query url.Values) (int, string) {
	const unknown = "Unknown or expired sign-in attempt. Retry the tool call for a new link."
	store, err := l.redis()
	if err != nil {
		return http.StatusServiceUnavailable, "The token store is unreachable."
	}
	raw, err := store.GetDel(ctx, l.statePfx+query.Get("state")).Bytes()
	if errors.Is(err, redis.Nil) {
		return http.StatusBadRequest, unknown
	}
	if err != nil {
		return http.StatusServiceUnavailable, "The token store is unreachable."
	}
	var pending pendingLogin
	if err := json.Unmarshal(raw, &pending); err != nil {
		return http.StatusBadRequest, unknown
	}
	if query.Get("error") != "" || query.Get("code") == "" {
		return http.StatusBadRequest, "The provider did not grant access."
	}
	// Before the exchange: a second grant can revoke the first at the provider.
	const taken = "This server is already signed in."
	if held, err := store.Exists(ctx, l.key).Result(); err != nil {
		return http.StatusServiceUnavailable, "The token store is unreachable."
	} else if held > 0 {
		return http.StatusConflict, taken
	}
	cfg, err := l.config(ctx)
	if err != nil {
		return http.StatusInternalServerError, "This server's client credentials could not be read."
	}
	opts := append([]oauth2.AuthCodeOption{oauth2.VerifierOption(pending.Verifier)}, l.resourceOption()...)
	tok, err := cfg.Exchange(tokenContext(ctx), query.Get("code"), opts...)
	if err != nil {
		logger.Warn("oauth2 code exchange failed", "oauth2_client", l.name, "code", tokenErrorCode(err))
		return http.StatusBadGateway, "The code exchange failed."
	}
	encoded, err := json.Marshal(storedToken{Access: tok.AccessToken, Refresh: tok.RefreshToken, Expiry: tok.Expiry})
	if err != nil {
		return http.StatusInternalServerError, "The token could not be stored."
	}
	stored, err := store.SetNX(ctx, l.key, encoded, 0).Result()
	if err != nil {
		return http.StatusServiceUnavailable, "The token store is unreachable."
	}
	if !stored {
		return http.StatusConflict, taken
	}
	return http.StatusOK, "Signed in. You can close this tab."
}

func (s *Server) serveOAuthCallback(w http.ResponseWriter, r *http.Request) {
	serveOAuthCallback(s.logins, w, r)
}

// serveOAuthCallback answers the browser in plain text and echoes nothing back.
func serveOAuthCallback(logins map[string]*loginSession, w http.ResponseWriter, r *http.Request) {
	plainHeaders(w)
	if r.Method != http.MethodGet {
		w.WriteHeader(http.StatusMethodNotAllowed)
		return
	}
	query := r.URL.Query()
	state := query.Get("state")
	var session *loginSession
	if at := strings.LastIndex(state, "."); at > 0 && len(state) <= maxStateLength {
		session = logins[state[:at]]
	}
	status, message := http.StatusBadRequest, "Unknown or expired sign-in attempt. Retry the tool call for a new link."
	if session != nil {
		status, message = session.complete(r.Context(), query)
	}
	w.WriteHeader(status)
	_, _ = io.WriteString(w, message+"\n")
}

// withLogins layers signed-in clients under the same `oauth2` provider name.
func (p ProviderSet) withLogins(logins map[string]*loginSession) (ProviderSet, error) {
	if len(logins) == 0 {
		return p, nil
	}
	names := append([]string(nil), p.names...)
	for name := range logins {
		for _, minted := range p.names {
			if name == minted {
				return ProviderSet{}, fmt.Errorf("mcp-beaver: duplicate `oauth2-client` %q", name)
			}
		}
		names = append(names, name)
	}
	sort.Strings(names)
	mint := p.providers[oauth2Provider]
	read := func(ctx context.Context, name string) (string, error) {
		if l := logins[name]; l != nil {
			return l.token(ctx)
		}
		if mint == nil {
			return "", fmt.Errorf("no `oauth2-client` %q is declared", name)
		}
		return mint(ctx, name)
	}
	return ProviderSet{
		providers: valuesource.Merge(map[string]valuesource.Provider{oauth2Provider: read}),
		names:     names,
		logins:    logins,
	}, nil
}
