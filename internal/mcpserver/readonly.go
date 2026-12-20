package mcpserver

import (
	"fmt"
	"net/http"
	"strings"

	"github.com/coilyco/umbra/http/opcore"
	"github.com/modelcontextprotocol/go-sdk/mcp"
)

// readOnlyConfig maps a projected tool name to why it changes no state.
type readOnlyConfig map[string]string

// parseReadOnly reads top-level `read-only` nodes, siblings of `wrap`:
//
//	read-only "create_noul_decision" reason="Returns a typed answer, stores nothing."
//
// The hint otherwise comes from the HTTP method alone, so a POST that only
// reads could never say so (COI-5449). The reason is required: a client may
// run a read-only tool without asking, so the claim is written down.
func parseReadOnly(sources []guardSource) (readOnlyConfig, error) {
	nodes, err := parseInlineNodes(sources, "read-only")
	if err != nil {
		return nil, err
	}
	out := readOnlyConfig{}
	for _, sn := range nodes {
		n := sn.node
		if n.Name() != "read-only" {
			continue
		}
		tool, err := oneStringArg(n, "read-only")
		if err != nil {
			return nil, err
		}
		if _, dup := out[tool]; dup {
			return nil, fmt.Errorf("mcp-beaver: duplicate `read-only` for tool %q", tool)
		}
		if len(n.Children().Nodes) > 0 {
			return nil, fmt.Errorf("mcp-beaver: `read-only` %q takes no children, only reason=", tool)
		}
		reason := ""
		for key, value := range n.Properties() {
			if key != "reason" {
				return nil, fmt.Errorf("mcp-beaver: unknown `read-only` property %q (want reason; fail-closed)", key)
			}
			reason = strings.TrimSpace(value.String())
		}
		if reason == "" {
			return nil, fmt.Errorf("mcp-beaver: `read-only` %q needs a non-empty reason=", tool)
		}
		out[tool] = reason
	}
	if len(out) == 0 {
		return nil, nil
	}
	return out, nil
}

// applyReadOnly marks each declared tool `readOnlyHint: true`. It refuses a
// name no grant mints, a destructive grant, and a method that is already
// read-only, so a stale or mistaken line cannot sit unnoticed.
func applyReadOnly(cfg readOnlyConfig, descs []opcore.Descriptor, tools []*mcp.Tool) error {
	if cfg == nil {
		return nil
	}
	granted := make(map[string]opcore.Descriptor, len(descs))
	for _, d := range descs {
		granted[toolName(d)] = d
	}
	for name := range cfg {
		d, ok := granted[name]
		if !ok {
			return fmt.Errorf("mcp-beaver: `read-only` names %q, which is not a grant-backed tool this spec serves", name)
		}
		if d.Destructive || strings.EqualFold(d.Method, http.MethodDelete) {
			return fmt.Errorf("mcp-beaver: `read-only` names %q, a destructive grant", name)
		}
		if isReadOnlyMethod(d.Method) {
			return fmt.Errorf("mcp-beaver: `read-only` names %q, which %s already marks read-only", name, d.Method)
		}
	}
	for _, tool := range tools {
		markReadOnly(cfg, tool)
	}
	return nil
}

// markReadOnly sets the hint on a declared tool. Both the listed surface and
// the registered one are built from the grant, so each needs it.
func markReadOnly(cfg readOnlyConfig, tool *mcp.Tool) {
	if _, ok := cfg[tool.Name]; ok {
		tool.Annotations.ReadOnlyHint = true
	}
}
