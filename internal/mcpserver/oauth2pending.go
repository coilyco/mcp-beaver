package mcpserver

import (
	"context"
	"errors"
	"fmt"
	"io"
	"net/http"
	"sort"
	"strings"
	"time"
)

// A proxy cannot dial an upstream that wants a token nobody has consented to
// yet, and consent needs a listener. PendingLogin is that listener: it answers
// the probe, the sign-in routes and a refusal, until a token is in the store.

// PendingLogin serves the sign-in routes of a proxy that has not connected.
type PendingLogin struct {
	names  []string
	logins map[string]*loginSession
}

// NewPendingLogin binds the guardfile's login clients to the server name and
// returns nil when it declares none, so the caller serves as before.
func NewPendingLogin(server string, providers ProviderSet) (*PendingLogin, error) {
	if len(providers.logins) == 0 {
		return nil, nil
	}
	p := &PendingLogin{logins: providers.logins}
	for name, login := range providers.logins {
		if err := login.bind(server); err != nil {
			return nil, err
		}
		p.names = append(p.names, name)
	}
	sort.Strings(p.names)
	return p, nil
}

// WaitSignedIn returns once every login client holds a token, polling the
// store so a sign-in completed on another replica counts.
func (p *PendingLogin) WaitSignedIn(ctx context.Context, every time.Duration) error {
	for {
		if p.signedIn(ctx) {
			return nil
		}
		select {
		case <-ctx.Done():
			return ctx.Err()
		case <-time.After(every):
		}
	}
}

func (p *PendingLogin) signedIn(ctx context.Context) bool {
	for _, name := range p.names {
		if ok, err := p.logins[name].signedIn(ctx); err != nil || !ok {
			return false
		}
	}
	return true
}

// Close releases the store connections, for a run that never connected.
func (p *PendingLogin) Close() error {
	var errs []error
	for _, name := range p.names {
		errs = append(errs, p.logins[name].close())
	}
	return errors.Join(errs...)
}

// Handler answers the probe and the two sign-in routes and refuses the rest.
func (p *PendingLogin) Handler() http.Handler {
	mux := http.NewServeMux()
	mux.HandleFunc("/healthz", func(w http.ResponseWriter, _ *http.Request) {
		w.Header().Set("Content-Type", "application/json")
		_, _ = w.Write([]byte(`{"status":"ok"}`))
	})
	mux.HandleFunc(oauthCallbackPath, func(w http.ResponseWriter, r *http.Request) { serveOAuthCallback(p.logins, w, r) })
	mux.HandleFunc(oauthLoginPath, func(w http.ResponseWriter, r *http.Request) { serveOAuthLogin(p.logins, w, r) })
	mux.HandleFunc("/", p.refuse)
	return mux
}

func (p *PendingLogin) refuse(w http.ResponseWriter, _ *http.Request) {
	plainHeaders(w)
	w.WriteHeader(http.StatusServiceUnavailable)
	for _, name := range p.names {
		_, _ = fmt.Fprintf(w, "Not signed in to %s. A person opens %s in a browser, then retries.\n", name, p.logins[name].loginLink(len(p.names) > 1))
	}
}

// loginLink is the sign-in route beside the declared redirect-url.
func (l *loginSession) loginLink(named bool) string {
	link := strings.TrimSuffix(l.redirectURL, oauthCallbackPath) + oauthLoginPath
	if named {
		link += "?client=" + l.name
	}
	return link
}

func plainHeaders(w http.ResponseWriter) {
	w.Header().Set("Content-Type", "text/plain; charset=utf-8")
	w.Header().Set("X-Content-Type-Options", "nosniff")
	w.Header().Set("Cache-Control", "no-store")
	w.Header().Set("Referrer-Policy", "no-referrer")
}

// serveOAuthLogin sends the browser to the provider's consent page.
func serveOAuthLogin(logins map[string]*loginSession, w http.ResponseWriter, r *http.Request) {
	plainHeaders(w)
	if r.Method != http.MethodGet {
		w.WriteHeader(http.StatusMethodNotAllowed)
		return
	}
	session := pickLogin(logins, r.URL.Query().Get("client"))
	if session == nil {
		w.WriteHeader(http.StatusBadRequest)
		_, _ = io.WriteString(w, "Name the client to sign in, as ?client=<name>.\n")
		return
	}
	link, status, message := session.begin(r.Context())
	if link != "" {
		w.Header().Set("Location", link)
	}
	w.WriteHeader(status)
	if message != "" {
		_, _ = io.WriteString(w, message+"\n")
	}
}

func pickLogin(logins map[string]*loginSession, name string) *loginSession {
	if name != "" {
		return logins[name]
	}
	if len(logins) != 1 {
		return nil
	}
	for _, only := range logins {
		return only
	}
	return nil
}

// begin starts one sign-in, refusing when one already holds the account.
func (l *loginSession) begin(ctx context.Context) (link string, status int, message string) {
	held, err := l.signedIn(ctx)
	switch {
	case err != nil:
		return "", http.StatusServiceUnavailable, "The token store is unreachable."
	case held:
		return "", http.StatusConflict, "This server is already signed in."
	}
	link, err = l.consentURL(ctx)
	if err != nil {
		logger.Warn("oauth2 sign-in could not start", "oauth2_client", l.name, "reason", err.Error())
		if errors.Is(err, errStoreUnreachable) {
			return "", http.StatusServiceUnavailable, "The token store is unreachable."
		}
		return "", http.StatusBadGateway, "Sign-in could not start. The server log says why."
	}
	return link, http.StatusFound, ""
}
