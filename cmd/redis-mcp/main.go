// Command redis-mcp serves the Redis data verbs over streamable HTTP on /mcp.
// It has no inbound authentication, so it listens on loopback for the
// mcp-beaver proxy in the same pod (COI-1050).
package main

import (
	"errors"
	"flag"
	"log/slog"
	"net/http"
	"os"
	"time"

	"github.com/modelcontextprotocol/go-sdk/mcp"
	"github.com/redis/go-redis/v9"

	"github.com/coilyco/mcp-beaver/internal/redismcp"
)

func main() {
	logger := slog.New(slog.NewJSONHandler(os.Stderr, nil))
	if err := run(logger); err != nil {
		logger.Error("redis-mcp stopped", "error", err.Error())
		os.Exit(1)
	}
}

func run(logger *slog.Logger) error {
	addr := flag.String("http", "127.0.0.1:8000", "HTTP listen address, loopback unless something else authenticates callers")
	flag.Parse()
	target := os.Getenv("REDIS_ADDR")
	if target == "" {
		return errors.New("REDIS_ADDR is required, as host:port")
	}
	// The password comes from the environment only, so it never enters argv.
	rdb := redis.NewClient(&redis.Options{Addr: target, Password: os.Getenv("REDIS_PASSWORD")})
	defer func() { _ = rdb.Close() }()

	server := redismcp.NewServer(rdb)
	mux := http.NewServeMux()
	mux.Handle("/mcp", mcp.NewStreamableHTTPHandler(func(*http.Request) *mcp.Server { return server }, nil))
	mux.HandleFunc("/healthz", func(w http.ResponseWriter, _ *http.Request) { w.WriteHeader(http.StatusOK) })

	logger.Info("serving redis-mcp", "addr", *addr)
	return (&http.Server{Addr: *addr, Handler: mux, ReadHeaderTimeout: 10 * time.Second}).ListenAndServe()
}
