package mcpserver

import (
	"bytes"
	"context"
	"encoding/json"
	"errors"
	"fmt"
	"io"
	"net/http"
	"regexp"
	"slices"
	"strings"

	"github.com/redis/go-redis/v9"
	"golang.org/x/oauth2"
)

// Dynamic client registration (RFC 7591) for the `authorization_code` grant. A
// hosted MCP that publishes no client id issues one to whoever asks, so the
// first sign-in registers this runtime once and the store keeps the answer.

const (
	authMethodNone  = "none"
	authMethodPost  = "client_secret_post"
	authMethodBasic = "client_secret_basic"
)

// registeredClient is what the provider issued, kept beside the token.
type registeredClient struct {
	ID          string `json:"id"`
	Secret      string `json:"secret,omitempty"`
	Method      string `json:"method"`
	RedirectURL string `json:"redirect_url"`
}

var registrationErrorCode = regexp.MustCompile(`^[a-z_]{1,40}$`)

// registeredConfig is config for a client the provider issued. No secret is a
// public PKCE client, which sends its id in the form.
func (l *loginSession) registeredConfig(ctx context.Context) (*oauth2.Config, error) {
	rc, err := l.registered(ctx)
	if err != nil {
		return nil, err
	}
	cfg := &oauth2.Config{
		ClientID:     rc.ID,
		ClientSecret: rc.Secret,
		RedirectURL:  l.redirectURL,
		Scopes:       l.scopes,
		Endpoint:     oauth2.Endpoint{AuthURL: l.authorizeURL, TokenURL: l.tokenURL, AuthStyle: oauth2.AuthStyleInParams},
	}
	if rc.Secret != "" && rc.Method != authMethodPost {
		cfg.Endpoint.AuthStyle = oauth2.AuthStyleInHeader
	}
	return cfg, nil
}

// registered reads the issued client, registering on the first use.
func (l *loginSession) registered(ctx context.Context) (registeredClient, error) {
	if l.clientKey == "" {
		return registeredClient{}, errors.New("mcp-beaver: the login client is not bound to a server")
	}
	store, err := l.redis()
	if err != nil {
		return registeredClient{}, err
	}
	raw, err := store.Get(ctx, l.clientKey).Bytes()
	switch {
	case errors.Is(err, redis.Nil):
		return l.register(ctx, store)
	case err != nil:
		return registeredClient{}, errStoreUnreachable
	}
	return l.readRegistered(raw)
}

// readRegistered fails closed on a stored client this declaration no longer fits.
func (l *loginSession) readRegistered(raw []byte) (registeredClient, error) {
	var rc registeredClient
	if err := json.Unmarshal(raw, &rc); err != nil || rc.ID == "" {
		return registeredClient{}, fmt.Errorf("the stored client for %q is unreadable: delete the key %s to register again", l.name, l.clientKey)
	}
	if rc.RedirectURL != l.redirectURL {
		return registeredClient{}, fmt.Errorf("the client registered for %q names another redirect-url: delete the key %s and the token to sign in again", l.name, l.clientKey)
	}
	return rc, nil
}

// register asks for a public client and stores what comes back. Two replicas
// can both register, and the loser takes the winner's so they agree.
func (l *loginSession) register(ctx context.Context, store *redis.Client) (registeredClient, error) {
	request := map[string]any{
		"client_name":                "mcp-beaver",
		"redirect_uris":              []string{l.redirectURL},
		"grant_types":                []string{grantAuthorizationCode, "refresh_token"},
		"response_types":             []string{"code"},
		"token_endpoint_auth_method": authMethodNone,
	}
	if len(l.scopes) > 0 {
		request["scope"] = strings.Join(l.scopes, " ")
	}
	body, err := json.Marshal(request)
	if err != nil {
		return registeredClient{}, err
	}
	req, err := http.NewRequestWithContext(ctx, http.MethodPost, l.registrationURL, bytes.NewReader(body))
	if err != nil {
		return registeredClient{}, errors.New("the registration-url could not be used")
	}
	req.Header.Set("Content-Type", "application/json")
	req.Header.Set("Accept", "application/json")
	client := &http.Client{
		Timeout:       loginHTTPTimeout,
		CheckRedirect: func(*http.Request, []*http.Request) error { return http.ErrUseLastResponse },
	}
	resp, err := client.Do(req)
	if err != nil {
		return registeredClient{}, errors.New("the registration endpoint could not be reached")
	}
	defer func() { _ = resp.Body.Close() }()
	raw, err := io.ReadAll(io.LimitReader(resp.Body, maxRegistration))
	if err != nil {
		return registeredClient{}, errors.New("the registration response could not be read")
	}
	if resp.StatusCode != http.StatusOK && resp.StatusCode != http.StatusCreated {
		return registeredClient{}, registrationRefusal(resp.StatusCode, raw)
	}
	rc, err := l.issuedClient(raw)
	if err != nil {
		return registeredClient{}, err
	}
	encoded, err := json.Marshal(rc)
	if err != nil {
		return registeredClient{}, err
	}
	stored, err := store.SetNX(ctx, l.clientKey, encoded, 0).Result()
	if err != nil {
		return registeredClient{}, errStoreUnreachable
	}
	if !stored {
		winner, err := store.Get(ctx, l.clientKey).Bytes()
		if err != nil {
			return registeredClient{}, errStoreUnreachable
		}
		return l.readRegistered(winner)
	}
	logger.Info("oauth2 client registered", "oauth2_client", l.name)
	return rc, nil
}

// registrationRefusal names the status and the RFC 7591 error code, which is
// the only part of the body that leaves the process.
func registrationRefusal(status int, raw []byte) error {
	var failure struct {
		Error string `json:"error"`
	}
	if json.Unmarshal(raw, &failure) == nil && registrationErrorCode.MatchString(failure.Error) {
		return fmt.Errorf("the provider refused client registration (HTTP %d, %s)", status, failure.Error)
	}
	return fmt.Errorf("the provider refused client registration (HTTP %d)", status)
}

// issuedClient reads the registration response, refusing one that dropped the
// redirect-url, since a code sent anywhere else could not be exchanged.
func (l *loginSession) issuedClient(raw []byte) (registeredClient, error) {
	var issued struct {
		ClientID     string   `json:"client_id"`
		ClientSecret string   `json:"client_secret"`
		Method       string   `json:"token_endpoint_auth_method"`
		RedirectURIs []string `json:"redirect_uris"`
	}
	if err := json.Unmarshal(raw, &issued); err != nil || issued.ClientID == "" {
		return registeredClient{}, errors.New("the registration response named no client_id")
	}
	if len(issued.RedirectURIs) > 0 && !slices.Contains(issued.RedirectURIs, l.redirectURL) {
		return registeredClient{}, errors.New("the registration response did not keep the redirect-url")
	}
	rc := registeredClient{ID: issued.ClientID, Secret: issued.ClientSecret, Method: issued.Method, RedirectURL: l.redirectURL}
	switch {
	case rc.Secret == "":
		rc.Method = authMethodNone
	case rc.Method == "":
		rc.Method = authMethodBasic
	}
	return rc, nil
}
