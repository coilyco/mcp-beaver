package mcpserver

import (
	"bytes"
	"context"
	"encoding/pem"
	"io"
	"net/http"
	"net/http/httptest"
	"os"
	"path/filepath"
	"strings"
	"sync"
	"testing"

	"github.com/coilyco/mcp-beaver/internal/telemetry"
	"go.opentelemetry.io/otel"
	tracenoop "go.opentelemetry.io/otel/trace/noop"
)

// A real tools/call, through the real exporter, to a stand-in for Sentry.
func TestSentryTraceCarriesNoArgumentOrResult(t *testing.T) {
	var mu sync.Mutex
	var sent bytes.Buffer
	var paths, auths []string
	ingest := httptest.NewTLSServer(http.HandlerFunc(func(_ http.ResponseWriter, r *http.Request) {
		mu.Lock()
		defer mu.Unlock()
		paths = append(paths, r.URL.Path)
		auths = append(auths, r.Header.Get("X-Sentry-Auth"))
		_, _ = io.Copy(&sent, r.Body)
	}))
	defer ingest.Close()
	upstream := httptest.NewServer(http.HandlerFunc(func(w http.ResponseWriter, _ *http.Request) {
		w.Header().Set("Content-Type", "application/json")
		_, _ = w.Write([]byte(`{"body":"RESULT-SENTINEL"}`))
	}))
	defer upstream.Close()

	cert := filepath.Join(t.TempDir(), "ingest.pem")
	block := &pem.Block{Type: "CERTIFICATE", Bytes: ingest.Certificate().Raw}
	if err := os.WriteFile(cert, pem.EncodeToMemory(block), 0o600); err != nil {
		t.Fatal(err)
	}
	for _, name := range []string{
		"OTEL_SDK_DISABLED", "OTEL_TRACES_EXPORTER", "OTEL_METRICS_EXPORTER",
		"OTEL_EXPORTER_OTLP_ENDPOINT", "OTEL_EXPORTER_OTLP_TRACES_ENDPOINT",
		"OTEL_EXPORTER_OTLP_METRICS_ENDPOINT", "OTEL_EXPORTER_OTLP_COMPRESSION",
		"SENTRY_TRACES_SAMPLE_RATE",
	} {
		t.Setenv(name, "")
	}
	t.Setenv("OTEL_EXPORTER_OTLP_CERTIFICATE", cert)
	t.Setenv("SENTRY_DSN", "https://publickey@"+strings.TrimPrefix(ingest.URL, "https://")+"/7")
	runtime, err := telemetry.Setup(context.Background(), "test")
	if err != nil || runtime.SentryTraceErr != nil {
		t.Fatalf("Setup: %v, %v", err, runtime.SentryTraceErr)
	}
	t.Cleanup(func() { otel.SetTracerProvider(tracenoop.NewTracerProvider()) })

	s, err := New("test", "test.mcp.kdl", []byte(`
wrap ward mcp test {
    base-url "`+upstream.URL+`"
    auth bearer { value literal "TOKEN-SENTINEL" }
    can get thing { path "/things/{id}"; }
}`))
	if err != nil {
		t.Fatalf("New: %v", err)
	}
	ts := httptest.NewServer(s.Handler())
	defer ts.Close()
	resp := postToServer(t, ts.Client(), ts.URL+"/mcp", "",
		`{"jsonrpc":"2.0","id":1,"method":"tools/call","params":{"name":"get_thing","arguments":{"id":"ARGUMENT-SENTINEL"}}}`)
	if got := string(decodeRPCResponse(t, resp).Result); !strings.Contains(got, "RESULT-SENTINEL") {
		t.Fatalf("the call did not reach the upstream: %s", got)
	}
	if err := runtime.Shutdown(context.Background()); err != nil {
		t.Fatalf("Shutdown: %v", err)
	}

	mu.Lock()
	defer mu.Unlock()
	if len(paths) == 0 || paths[0] != "/api/7/integration/otlp/v1/traces/" {
		t.Fatalf("ingest paths = %v", paths)
	}
	if !strings.Contains(auths[0], "sentry_key=publickey") {
		t.Fatalf("auth header = %q", auths[0])
	}
	body := sent.String()
	if !strings.Contains(body, "tools/call get_thing") {
		t.Fatal("no tools/call span reached Sentry")
	}
	host := strings.TrimPrefix(upstream.URL, "http://")
	for _, secret := range []string{"ARGUMENT-SENTINEL", "RESULT-SENTINEL", "TOKEN-SENTINEL", host} {
		if strings.Contains(body, secret) {
			t.Errorf("%q reached Sentry", secret)
		}
	}
}
