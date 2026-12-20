package mcpserver

import (
	"encoding/json"
	"errors"
	"fmt"
	"regexp"
	"strconv"
	"strings"

	"github.com/coilyco/umbra/http/opcore"
	"github.com/modelcontextprotocol/go-sdk/mcp"
)

// splitArgs routes each supplied argument onto the opcore Args location its
// schema property names. Path and query values reach the URL, body values do
// not. An argument with no matching property is dropped - the tool surface is
// exactly the schema.
func splitArgs(schema opcore.Schema, in map[string]any) opcore.Args {
	a := opcore.Args{
		Path:        map[string]string{},
		Query:       map[string]string{},
		QueryValues: map[string]any{},
		Body:        map[string]any{},
	}
	for name, val := range in {
		prop, ok := schema.Properties[name]
		if !ok {
			continue
		}
		switch prop.Location {
		case opcore.LocationPath:
			a.Path[name] = scalarString(val)
		case opcore.LocationQuery:
			a.QueryValues[name] = val
		case opcore.LocationBody, opcore.LocationForm:
			a.Body[name] = val
		}
	}
	return a
}

// scalarString renders a path scalar as the string opcore fills into the URL.
// Query values retain their JSON types in Args.QueryValues so opcore can enforce
// typed scalar and repeated-array contracts before assembling the request.
func scalarString(v any) string {
	if s, ok := v.(string); ok {
		return s
	}
	return fmt.Sprintf("%v", v)
}

// keepBodyDigits restores whole numbers a float64 would change. Not for a `sql`
// grant: umbra checks a parameter's bounds only on a float64, so another type
// would bind past `maximum`.
func keepBodyDigits(body map[string]any, arguments json.RawMessage) {
	var sent map[string]json.RawMessage
	if json.Unmarshal(arguments, &sent) != nil {
		return
	}
	for name := range body {
		if exact, ok := decodeExact(sent[name]); ok {
			body[name] = exact
		}
	}
}

// keepNumberDigits rewrites numbers bound for the URL from the literal the caller
// sent. A float64 round trip prints a large ID as an exponent or as its neighbour.
func keepNumberDigits(args opcore.Args, arguments json.RawMessage) {
	var sent map[string]json.RawMessage
	if json.Unmarshal(arguments, &sent) != nil {
		return
	}
	for name := range args.Path {
		if n, ok := plainNumber(sent[name]); ok {
			args.Path[name] = string(n)
		}
	}
	for name, value := range args.QueryValues {
		if n, ok := plainNumber(sent[name]); ok {
			args.QueryValues[name] = n
			continue
		}
		list, ok := value.([]any)
		var items []json.RawMessage
		if !ok || json.Unmarshal(sent[name], &items) != nil {
			continue
		}
		for i, item := range items {
			if n, ok := plainNumber(item); ok && i < len(list) {
				list[i] = n
			}
		}
	}
}

// plainNumber reads a JSON number literal as plain decimal, keeping every digit
// of a whole number. Anything else reports false.
func plainNumber(raw json.RawMessage) (json.Number, bool) {
	if len(raw) == 0 || (raw[0] != '-' && (raw[0] < '0' || raw[0] > '9')) {
		return "", false
	}
	if s := string(raw); !strings.ContainsAny(s, ".eE") {
		return json.Number(s), true
	}
	f, err := strconv.ParseFloat(string(raw), 64)
	if err != nil {
		return "", false
	}
	return json.Number(strconv.FormatFloat(f, 'f', -1, 64)), true
}

// toolSuccess wraps the upstream payload in the coverage-first envelope. The
// text content carries the SAME envelope rather than the bare upstream body:
// the two used to disagree, and the text half is what a head-slicing consumer
// cuts, so leading the structured half alone would have left the caveat where
// it always got destroyed (mcp-beaver#68).
func toolSuccess(resp opcore.Response, desc opcore.Descriptor, next *nextPage) *mcp.CallToolResult {
	result := exactResult(resp.Decoded, resp.Raw)
	if result == nil {
		text := string(resp.Raw)
		if text == "" {
			text = resp.Status
		}
		result = text
	}
	cov := newCoverage(resp, result)
	cov.Next = next
	// A `max-rows` bound means this runtime really did cut the result, and
	// umbra states that at the END of the payload - the position #68 exists
	// because a slicing consumer destroys it. Lift it to the front.
	if desc.SQL != nil {
		cov.Truncated = sqlResultTruncated(result)
	}
	payload := toolPayload{Coverage: cov, Result: result}
	encoded, err := json.Marshal(payload)
	if err != nil {
		return toolError(fmt.Errorf("serialize tool result: %w", err))
	}
	return &mcp.CallToolResult{
		Content:           []mcp.Content{&mcp.TextContent{Text: string(encoded)}},
		StructuredContent: payload,
	}
}

// sqlResultTruncated reads umbra's own truncation statement off a sql result.
// Keyed on the declared grant kind by the caller, never on sniffing a field
// name out of an arbitrary upstream payload.
func sqlResultTruncated(result any) bool {
	obj, ok := result.(map[string]any)
	if !ok {
		return false
	}
	cut, _ := obj["truncated"].(bool)
	return cut
}

// transportQuery matches the query in net/http's `Get "url": cause` form, where
// a request that never landed still names every query parameter it carried.
var transportQuery = regexp.MustCompile(`((?:Get|Post|Put|Patch|Delete|Head) "[^"?]*\?)[^"]*"`)

// toolError redacts and shortens before the caller sees it. The log line was
// redacted and the caller's copy was not. See docs/refusals.md.
func toolError(err error) *mcp.CallToolResult {
	out := &mcp.CallToolResult{}
	said := transportQuery.ReplaceAllString(err.Error(), `${1}<redacted>"`)
	if said = shortenErrorBody(redactSecretPaths(said)); said != err.Error() {
		err = errors.New(said)
	}
	out.SetError(err)
	return out
}

// allowlistRefusal is what a caller gets for a tool the allowlist never granted.
//
// A tool-error result rather than a JSON-RPC error: the spec's Error Handling
// section puts "Unknown tool" under protocol errors with -32602, and no code
// there says "policy refused this", so every code reads as a broken server or a
// malformed call. A tool-error result is the channel clients hand to the model,
// and the one this runtime already uses for its other refusals. See
// docs/refusals.md.
func allowlistRefusal(tool string) *mcp.CallToolResult {
	return toolError(fmt.Errorf(
		"tool %q is not on this server's allowlist. The allowlist refused the call, and nothing was sent upstream", tool))
}

// schemaNames is the declared argument surface of a generated tool. The schema
// is umbra's own projection of the operation, so it is closed by construction:
// a name it does not carry is a name the tool does not have.
func schemaNames(schema opcore.Schema) map[string]bool {
	out := make(map[string]bool, len(schema.Properties))
	for name := range schema.Properties {
		out[name] = true
	}
	return out
}
