package mcpserver

import (
	"context"
	"encoding/json"
	"fmt"
	"net/http"
	"sort"
	"strings"

	"github.com/modelcontextprotocol/go-sdk/mcp"
)

const (
	stampNode          = "stamp"
	stampDefaultPrefix = "Origin: "
	stampMaxValue      = 80
	maxStampPrefix     = 40
	whenWritten        = "written"
)

// ArgStamp appends one line naming the caller to a string argument of a proxied tool:
//
//	stamp "PostComment" argument="body" header="x-agent-origin" prefix="Seat: "
//
// `when="written"` stamps only an argument the caller sent as non-empty text, and passes an
// absent, null, empty or non-string one through untouched. Without it an absent argument
// becomes the line alone, which would overwrite what the upstream keeps for it.
//
// A pin fixes an argument from the server's own sources and refuses a caller's value, so it
// cannot add to a body the caller wrote. A stamp is that addition: the upstream sees the text
// the caller sent and, after a blank line, who sent it, read from a header the caller's MCP
// client states. An upstream that records every write as one account (a shared key) then
// carries the actor in the body. A call with no such header is forwarded unchanged.
type ArgStamp struct {
	Tool, Argument, Header, Prefix, When string
}

// parseStamps reads top-level `stamp` nodes on an `mcp-upstream` guardfile.
func parseStamps(sources []guardSource) ([]ArgStamp, error) {
	nodes, err := parseInlineNodes(sources, stampNode)
	if err != nil {
		return nil, err
	}
	var out []ArgStamp
	seen := map[string]bool{}
	for _, sn := range nodes {
		n := sn.node
		if n.Name() != stampNode {
			continue
		}
		tool, err := oneStringArg(n, stampNode)
		if err != nil {
			return nil, err
		}
		if len(n.Children().Nodes) > 0 {
			return nil, fmt.Errorf("mcp-beaver: `%s` takes no children (fail-closed)", stampNode)
		}
		stamp := ArgStamp{Tool: tool, Prefix: stampDefaultPrefix}
		for key, value := range n.Properties() {
			switch key {
			case "argument":
				stamp.Argument = value.String()
			case "header":
				stamp.Header = value.String()
			case "prefix":
				stamp.Prefix = value.String()
			case "when":
				stamp.When = value.String()
			default:
				return nil, fmt.Errorf("mcp-beaver: `%s` %q property %q is unknown (want argument, header, prefix, when; fail-closed)", stampNode, tool, key)
			}
		}
		if stamp.Argument == "" || stamp.Header == "" {
			return nil, fmt.Errorf("mcp-beaver: `%s` %q needs argument=\"...\" and header=\"...\"", stampNode, tool)
		}
		if stamp.When != "" && stamp.When != whenWritten {
			return nil, fmt.Errorf("mcp-beaver: `%s` %q when must be %q (fail-closed)", stampNode, tool, whenWritten)
		}
		stamp.Header = http.CanonicalHeaderKey(stamp.Header)
		if why, reserved := reservedForwardHeaders[strings.ToLower(stamp.Header)]; reserved {
			return nil, fmt.Errorf("mcp-beaver: `%s` %q header %q is refused: %s (fail-closed)", stampNode, tool, stamp.Header, why)
		}
		if len(stamp.Prefix) > maxStampPrefix || strings.ContainsAny(stamp.Prefix, "\r\n") {
			return nil, fmt.Errorf("mcp-beaver: `%s` %q prefix must be one line of at most %d characters", stampNode, tool, maxStampPrefix)
		}
		key := tool + "\x00" + stamp.Argument
		if seen[key] {
			return nil, fmt.Errorf("mcp-beaver: duplicate `%s` for %q argument %q (fail-closed)", stampNode, tool, stamp.Argument)
		}
		seen[key] = true
		out = append(out, stamp)
	}
	return out, nil
}

// validateStamps rejects a stamp naming a tool nobody serves, since the operator would believe
// a write carries its actor while nothing applies it.
func validateStamps(stamps []ArgStamp, allowlist []string) error {
	served := make(map[string]bool, len(allowlist))
	for _, tool := range allowlist {
		served[tool] = true
	}
	for _, stamp := range stamps {
		if !served[stamp.Tool] {
			return fmt.Errorf("mcp-beaver: `%s` names tool %q, which this server does not serve: nothing would apply it", stampNode, stamp.Tool)
		}
	}
	return nil
}

// stampsByTool groups stamps for dispatch, in a stable order.
func stampsByTool(stamps []ArgStamp) map[string][]ArgStamp {
	if len(stamps) == 0 {
		return nil
	}
	out := map[string][]ArgStamp{}
	for _, stamp := range stamps {
		out[stamp.Tool] = append(out[stamp.Tool], stamp)
	}
	for _, group := range out {
		sort.Slice(group, func(i, j int) bool { return group[i].Argument < group[j].Argument })
	}
	return out
}

// stampValue is a header's value cut to the characters a seat name or session id uses, so a
// caller cannot put markup, a newline or a link in the line the upstream stores.
func stampValue(raw string) string {
	var kept strings.Builder
	for _, r := range raw {
		switch {
		case r >= 'a' && r <= 'z', r >= 'A' && r <= 'Z', r >= '0' && r <= '9', strings.ContainsRune("._:@-", r):
			kept.WriteRune(r)
		}
		if kept.Len() == stampMaxValue {
			break
		}
	}
	return kept.String()
}

// withStamps appends each stamp's line to its argument before the call goes upstream. The
// line is the last thing in the argument, so a body that already ends with it is left alone,
// and an argument the caller left out becomes the line alone.
func withStamps(stamps []ArgStamp, next mcp.ToolHandler) mcp.ToolHandler {
	if len(stamps) == 0 {
		return next
	}
	return func(ctx context.Context, req *mcp.CallToolRequest) (*mcp.CallToolResult, error) {
		inbound, _ := ctx.Value(inboundHeadersKey{}).(http.Header)
		if req != nil && req.Extra != nil && req.Extra.Header != nil {
			inbound = req.Extra.Header
		}
		var lines []ArgStamp
		values := map[string]string{}
		for _, stamp := range stamps {
			if value := stampValue(inbound.Get(stamp.Header)); value != "" {
				lines = append(lines, stamp)
				values[stamp.Argument] = stamp.Prefix + value
			}
		}
		if len(lines) == 0 {
			return next(ctx, req)
		}
		args := map[string]any{}
		if len(req.Params.Arguments) > 0 {
			if err := unmarshalArguments(req.Params.Arguments, &args); err != nil {
				return toolError(fmt.Errorf("invalid tool arguments: %w", err)), nil
			}
		}
		changed := false
		for _, stamp := range lines {
			line := values[stamp.Argument]
			if stamp.When == whenWritten {
				if text, ok := args[stamp.Argument].(string); !ok || strings.TrimSpace(text) == "" {
					continue
				}
			}
			changed = true
			switch current := args[stamp.Argument].(type) {
			case nil:
				args[stamp.Argument] = line
			case string:
				if !strings.HasSuffix(strings.TrimRight(current, " \t\r\n"), "\n"+line) && strings.TrimSpace(current) != line {
					args[stamp.Argument] = strings.TrimRight(current, " \t\r\n") + "\n\n" + line
				}
			default:
				recordRefusal(ctx, req.Params.Name, "stamp-not-a-string")
				return toolError(fmt.Errorf("mcp-beaver: %s must be a string on this server", stamp.Argument)), nil
			}
		}
		if !changed {
			return next(ctx, req)
		}
		raw, err := json.Marshal(args)
		if err != nil {
			return toolError(err), nil
		}
		cloned := *req
		params := *req.Params
		params.Arguments = raw
		cloned.Params = &params
		return next(ctx, &cloned)
	}
}
