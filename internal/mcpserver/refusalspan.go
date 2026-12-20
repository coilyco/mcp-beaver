package mcpserver

import (
	"context"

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
