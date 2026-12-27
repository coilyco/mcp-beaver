package mcpserver

import (
	"context"
	"net/http"
	"sync"

	"go.opentelemetry.io/otel"
	"go.opentelemetry.io/otel/attribute"
	"go.opentelemetry.io/otel/codes"
	"go.opentelemetry.io/otel/trace"
)

// recordRefusal emits one child span for a policy refusal, beside the request's
// own SERVER span. The keys match umbra's audit spans so one board query covers
// every guard layer. Status stays OK: a refusal is a successful boundary, and an
// error status would file it with a broken upstream. A tool failure is not a
// refusal and never comes through here. COI-5420.
func recordRefusal(ctx context.Context, tool, rule string) {
	markRefusal(ctx, rule)
	_, span := otel.Tracer(instrumentationScope).Start(ctx, "mcp refused",
		trace.WithSpanKind(trace.SpanKindInternal),
		trace.WithAttributes(
			attribute.String("umbra.verb", "mcp."+tool),
			attribute.String("umbra.outcome", "refused"),
			attribute.Bool("umbra.refused", true),
			attribute.Int("umbra.exit_code", 2),
			attribute.String("guard.layer", "beaver"),
			attribute.String("guard.rule", rule),
			attribute.String("gen_ai.tool.name", tool),
		))
	span.SetStatus(codes.Ok, "")
	span.End()
}

type refusalMarkKey struct{}

// refusalMark carries one call's refusal to the HTTP edge, which has only the
// result. A result with isError cannot say whether a rule refused it or a tool
// failed, and /api answers 403 for the first and 502 for the second.
type refusalMark struct {
	mu   sync.Mutex
	rule string
}

func withRefusalMark(ctx context.Context) (context.Context, *refusalMark) {
	mark := &refusalMark{}
	return context.WithValue(ctx, refusalMarkKey{}, mark), mark
}

func markRefusal(ctx context.Context, rule string) {
	if mark, ok := ctx.Value(refusalMarkKey{}).(*refusalMark); ok {
		mark.mu.Lock()
		mark.rule = rule
		mark.mu.Unlock()
	}
}

func (m *refusalMark) refused() (string, bool) {
	m.mu.Lock()
	defer m.mu.Unlock()
	return m.rule, m.rule != ""
}

// refusalStatus is the /api status for a refused call: 403, or 429 for a rate
// limit, which a client retries. The MCP result is unchanged.
func refusalStatus(rule string) int {
	if rule == "upstream-rate-limit" {
		return http.StatusTooManyRequests
	}
	return http.StatusForbidden
}
