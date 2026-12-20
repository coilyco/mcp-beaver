package mcpserver

import (
	"net/http"
	"net/http/httptest"
	"testing"

	"go.opentelemetry.io/otel/codes"
	"go.opentelemetry.io/otel/sdk/trace/tracetest"
)

func refusalSpans(spans tracetest.SpanStubs) []tracetest.SpanStub {
	var out []tracetest.SpanStub
	for _, s := range spans {
		if s.Name == "mcp refused" {
			out = append(out, s)
		}
	}
	return out
}

// A refusal gets its own span, marked the way umbra marks one, and an upstream
// failure never does. COI-5420.
func TestRefusalsEmitARefusedSpanAndFailuresDoNot(t *testing.T) {
	harness := useInMemoryTelemetry(t)
	t.Setenv("MCP_BEAVER_TEST_TOKEN", "refusal-token")
	upstream := httptest.NewServer(http.HandlerFunc(func(w http.ResponseWriter, _ *http.Request) {
		_, _ = w.Write([]byte(`{"ok":true}`))
	}))
	defer upstream.Close()
	s, err := New("test", "test.mcp.kdl", []byte(roundTripSpec(upstream.URL)))
	if err != nil {
		t.Fatal(err)
	}
	ts := httptest.NewServer(s.Handler())
	defer ts.Close()
	sessionID := initializeTelemetrySession(t, ts)

	call := func(body string) {
		t.Helper()
		out := decodeRPCResponse(t, postToServer(t, ts.Client(), ts.URL+"/mcp", sessionID, body))
		if out.Error != nil {
			t.Fatalf("JSON-RPC error: %+v", out.Error)
		}
	}
	// A granted call that the policy restriction rejects is a tool error but not
	// one of the refusal sites, so it must leave no refused span.
	call(`{"jsonrpc":"2.0","id":2,"method":"tools/call","params":{"name":"get_thing","arguments":{"owner":"outside-policy","id":"42"}}}`)
	if n := len(refusalSpans(harness.exporter.GetSpans())); n != 0 {
		t.Fatalf("a restriction failure produced %d refused spans, want 0", n)
	}
	call(`{"jsonrpc":"2.0","id":3,"method":"tools/call","params":{"name":"delete_thing","arguments":{}}}`)
	call(`{"jsonrpc":"2.0","id":4,"method":"tools/call","params":{"name":"get_thing","arguments":{"owner":"coilyco-flight-deck","id":"42","searchText":"x"}}}`)

	got := map[string]tracetest.SpanStub{}
	for _, span := range refusalSpans(harness.exporter.GetSpans()) {
		got[spanAttribute(span, "guard.rule")] = span
	}
	for rule, tool := range map[string]string{"allowlist": "delete_thing", "undeclared-arg": "get_thing"} {
		span, ok := got[rule]
		if !ok {
			t.Fatalf("no refused span for rule %q, have %v", rule, got)
		}
		if span.Status.Code != codes.Ok {
			t.Errorf("%s: status = %v, want Ok because a refusal is not an error", rule, span.Status.Code)
		}
		for key, want := range map[string]string{
			"umbra.outcome": "refused", "umbra.verb": "mcp." + tool,
			"guard.layer": "beaver", "gen_ai.tool.name": tool,
		} {
			if have := spanAttribute(span, key); have != want {
				t.Errorf("%s: %s = %q, want %q", rule, key, have, want)
			}
		}
		if !spanBool(span, "umbra.refused") {
			t.Errorf("%s: umbra.refused is not true", rule)
		}
	}
}

func spanBool(span tracetest.SpanStub, key string) bool {
	for _, kv := range span.Attributes {
		if string(kv.Key) == key {
			return kv.Value.AsBool()
		}
	}
	return false
}
