package telemetry

import (
	"context"
	"net/http"
	"net/http/httptest"
	"strings"
	"sync/atomic"
	"testing"

	"go.opentelemetry.io/otel/attribute"
	sdktrace "go.opentelemetry.io/otel/sdk/trace"
	"go.opentelemetry.io/otel/sdk/trace/tracetest"
)

func spansNamed(t *testing.T, tools ...string) []sdktrace.ReadOnlySpan {
	t.Helper()
	recorder := tracetest.NewSpanRecorder()
	provider := sdktrace.NewTracerProvider(sdktrace.WithSpanProcessor(recorder))
	for _, tool := range tools {
		_, span := provider.Tracer("test").Start(context.Background(), "span "+tool)
		if tool != "" {
			span.SetAttributes(attribute.String(toolNameKey, tool))
		}
		span.End()
	}
	return recorder.Ended()
}

func TestSentryExporterSendsOnlyToolSpans(t *testing.T) {
	sink := tracetest.NewInMemoryExporter()
	exporter := &sentrySpanExporter{inner: sink, bound: 1 << 63}
	if err := exporter.ExportSpans(context.Background(), spansNamed(t, "", "lookup", "")); err != nil {
		t.Fatal(err)
	}
	got := sink.GetSpans()
	if len(got) != 1 || got[0].Name != "span lookup" {
		t.Fatalf("exported %d spans, want only the tool span", len(got))
	}
}

func TestSentryTraceExporterSettings(t *testing.T) {
	const dsn = "https://publickey@sentry.invalid/1"
	for _, tc := range []struct {
		name, dsn, rate, exporter string
		on, fails                 bool
	}{
		{name: "no dsn"},
		{name: "dsn", dsn: dsn, on: true},
		{name: "rate zero", dsn: dsn, rate: "0"},
		{name: "traces exporter none", dsn: dsn, exporter: "none"},
		{name: "rate out of range", dsn: dsn, rate: "2", fails: true},
		{name: "rate not a number", dsn: dsn, rate: "NaN", fails: true},
		{name: "bad dsn", dsn: "not-a-dsn", fails: true},
	} {
		t.Run(tc.name, func(t *testing.T) {
			t.Setenv("SENTRY_DSN", tc.dsn)
			t.Setenv(sentryRateEnv, tc.rate)
			t.Setenv(tracesExporterEnv, tc.exporter)
			got, err := newSentryTraceExporter(context.Background())
			if (got != nil) != tc.on || (err != nil) != tc.fails {
				t.Fatalf("exporter on=%v err=%v", got != nil, err)
			}
		})
	}
}

// The pods point OTLP at an http collector, which must not downgrade Sentry.
func TestSentryExportStaysOnTLSBesideAPlaintextCollector(t *testing.T) {
	var plaintext atomic.Int32
	server := httptest.NewServer(http.HandlerFunc(func(http.ResponseWriter, *http.Request) {
		plaintext.Add(1)
	}))
	defer server.Close()
	t.Setenv("OTEL_EXPORTER_OTLP_ENDPOINT", server.URL)
	t.Setenv("OTEL_EXPORTER_OTLP_INSECURE", "true")
	t.Setenv("SENTRY_DSN", "https://publickey@"+strings.TrimPrefix(server.URL, "http://")+"/1")
	t.Setenv(tracesExporterEnv, "")
	exporter, err := newSentryTraceExporter(context.Background())
	if err != nil {
		t.Fatal(err)
	}
	ctx, cancel := context.WithCancel(context.Background())
	defer cancel()
	err = exporter.ExportSpans(ctx, spansNamed(t, "lookup"))
	if got := plaintext.Load(); got != 0 {
		t.Fatalf("Sentry export reached the server over plaintext %d times", got)
	}
	if err == nil {
		t.Fatal("a TLS export to a plaintext server should fail")
	}
	if strings.Contains(err.Error(), strings.TrimPrefix(server.URL, "http://")) {
		t.Fatalf("export error names the ingest host: %v", err)
	}
}
