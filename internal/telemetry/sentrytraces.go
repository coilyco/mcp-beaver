package telemetry

import (
	"context"
	"encoding/binary"
	"errors"
	"fmt"
	"os"
	"regexp"
	"strconv"
	"strings"

	"github.com/getsentry/sentry-go"
	"go.opentelemetry.io/otel/exporters/otlp/otlptrace/otlptracehttp"
	sdktrace "go.opentelemetry.io/otel/sdk/trace"
)

const (
	sentryRateEnv = "SENTRY_TRACES_SAMPLE_RATE"
	toolNameKey   = "gen_ai.tool.name"
)

var exportURL = regexp.MustCompile(`https?://[^\s"]+`)

// newSentryTraceExporter returns nil, nil when Sentry tracing is not asked for.
func newSentryTraceExporter(ctx context.Context) (sdktrace.SpanExporter, error) {
	dsn := strings.TrimSpace(os.Getenv("SENTRY_DSN"))
	if dsn == "" || strings.EqualFold(strings.TrimSpace(os.Getenv(tracesExporterEnv)), "none") {
		return nil, nil
	}
	rate := 1.0
	if raw := strings.TrimSpace(os.Getenv(sentryRateEnv)); raw != "" {
		parsed, err := strconv.ParseFloat(raw, 64)
		if err != nil || !(parsed >= 0 && parsed <= 1) {
			return nil, fmt.Errorf("%s must be a number from 0 to 1", sentryRateEnv)
		}
		rate = parsed
	}
	if rate == 0 {
		return nil, nil
	}
	parsed, err := sentry.NewDsn(dsn)
	if err != nil {
		return nil, err
	}
	endpoint := parsed.GetAPIURL()
	endpoint.Path = strings.TrimSuffix(endpoint.Path, "/envelope/") + "/integration/otlp/v1/traces/"
	// WithEndpointURL, not sentry-go/otel/otlp: that one inherits "insecure" from
	// an http OTEL_EXPORTER_OTLP_ENDPOINT and sends the key in plaintext.
	inner, err := otlptracehttp.New(ctx,
		otlptracehttp.WithEndpointURL(endpoint.String()),
		otlptracehttp.WithHeaders(map[string]string{
			"X-Sentry-Auth": "Sentry sentry_version=7, sentry_client=sentry.go/" + sentry.SDKVersion +
				", sentry_key=" + parsed.GetPublicKey(),
		}),
	)
	if err != nil {
		return nil, redactExport(err)
	}
	return &sentrySpanExporter{inner: inner, bound: uint64(rate * (1 << 63))}, nil
}

// sentrySpanExporter forwards only spans naming a tool. List and listen polling
// is most of the volume and says little, so it stays in the OTLP backend.
type sentrySpanExporter struct {
	inner sdktrace.SpanExporter
	bound uint64
}

func (e *sentrySpanExporter) ExportSpans(ctx context.Context, spans []sdktrace.ReadOnlySpan) error {
	var kept []sdktrace.ReadOnlySpan
	for _, span := range spans {
		if e.keeps(span) {
			kept = append(kept, span)
		}
	}
	if len(kept) == 0 {
		return nil
	}
	return redactExport(e.inner.ExportSpans(ctx, kept))
}

// keeps samples on the trace ID, so one trace is kept or dropped whole.
func (e *sentrySpanExporter) keeps(span sdktrace.ReadOnlySpan) bool {
	id := span.SpanContext().TraceID()
	if binary.BigEndian.Uint64(id[8:16])>>1 >= e.bound {
		return false
	}
	for _, attr := range span.Attributes() {
		if string(attr.Key) == toolNameKey && attr.Value.AsString() != "" {
			return true
		}
	}
	return false
}

func (e *sentrySpanExporter) Shutdown(ctx context.Context) error {
	return redactExport(e.inner.Shutdown(ctx))
}

// redactExport drops the ingest URL, which names the org and project.
func redactExport(err error) error {
	if err == nil {
		return nil
	}
	if errors.Is(err, context.DeadlineExceeded) {
		return fmt.Errorf("sentry trace export: %w", context.DeadlineExceeded)
	}
	return errors.New("sentry trace export: " + exportURL.ReplaceAllString(err.Error(), "<sentry>"))
}
