package main

import (
	"context"
	"net/http"
	"sync/atomic"
	"time"

	"github.com/coilyco/mcp-beaver/internal/mcpserver"
)

// An upstream that needs a consented token cannot be dialled until a person
// has signed in, and the sign-in needs this process listening. So the listener
// comes first and the proxy is built once the store holds a token.

// Variables so a test need not wait out the production cadence.
var (
	signInPoll  = 2 * time.Second
	signInRetry = 10 * time.Second
)

// swapHandler serves one handler and then, atomically, another.
type swapHandler struct{ current atomic.Pointer[http.Handler] }

func (s *swapHandler) set(h http.Handler) { s.current.Store(&h) }

func (s *swapHandler) ServeHTTP(w http.ResponseWriter, r *http.Request) {
	(*s.current.Load()).ServeHTTP(w, r)
}

// serveUpstreamAfterSignIn listens with only the sign-in routes, waits for a
// token, then connects and swaps the full proxy in. It returns when the
// listener does, and never exits for an upstream that is still refusing.
func serveUpstreamAfterSignIn(
	ctx context.Context,
	addr string,
	pending *mcpserver.PendingLogin,
	preflight func(context.Context) error,
	connect func(context.Context) (*mcpserver.Server, error),
	ready func(*mcpserver.Server),
) error {
	runCtx, stop := context.WithCancel(ctx)
	defer stop()
	gate := &swapHandler{}
	gate.set(pending.Handler())
	served := make(chan error, 1)
	go func() {
		err := serveHTTP(runCtx, addr, gate)
		stop()
		served <- err
	}()
	mcpserver.Log().Info("waiting for a person to sign in", "mode", "upstream", "addr", addr)

	srv, err := connectOnceSignedIn(runCtx, pending, preflight, connect)
	if err != nil {
		stop()
		listenErr := <-served
		_ = pending.Close()
		switch {
		case listenErr != nil:
			return listenErr
		case ctx.Err() != nil:
			return nil
		}
		return err
	}
	defer func() { _ = srv.Close() }()
	ready(srv)
	gate.set(srv.Handler())
	return <-served
}

// connectOnceSignedIn retries for as long as the process runs. A refused
// token sends the person back through sign-in, so giving up would only trade a
// waiting pod for a crash loop.
func connectOnceSignedIn(
	ctx context.Context,
	pending *mcpserver.PendingLogin,
	preflight func(context.Context) error,
	connect func(context.Context) (*mcpserver.Server, error),
) (*mcpserver.Server, error) {
	for {
		if err := pending.WaitSignedIn(ctx, signInPoll); err != nil {
			return nil, err
		}
		err := preflight(ctx)
		if err == nil {
			var srv *mcpserver.Server
			if srv, err = connect(ctx); err == nil {
				return srv, nil
			}
		}
		mcpserver.Log().Warn("signed in, but the upstream did not connect", "error", err.Error())
		select {
		case <-ctx.Done():
			return nil, ctx.Err()
		case <-time.After(signInRetry):
		}
	}
}
