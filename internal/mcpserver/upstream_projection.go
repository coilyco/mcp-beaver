package mcpserver

import (
	"fmt"
	"sort"
	"strings"

	"github.com/modelcontextprotocol/go-sdk/mcp"
)

// maxDescriptionPrefixLen bounds the prefix, which rides on every served tool.
// A model reads each description every turn, so this is a budget, and one
// sentence naming the account fits well inside it.
const maxDescriptionPrefixLen = 200

// maxToolDescriptionLen bounds one `tool-description`, which replaces the
// upstream's text for a tool and is read by the model on every turn.
const maxToolDescriptionLen = 500

const toolDescriptionNode = "tool-description"

// projectServed is what a client sees of one served tool, as opposed to what
// the upstream published. Two things differ, both operator-stated:
//
//   - A pinned argument leaves the input schema (properties and required). A
//     value the server fixes is not the caller's to choose, and advertising it
//     invites the model to pick one and be refused (COI-3871). The call path
//     is untouched: withArgPins still injects the pin, and a caller that sends
//     the pinned value anyway still passes.
//   - The description prefix names the scope the server acts in, on every tool,
//     so a roster holding two accounts' connectors cannot be confused by a tool
//     that never says which one it is.
//   - A `tool-description` replaces the upstream's text for one tool, and the
//     prefix still leads it.
//
// The accepted-contract snapshot, the drift fingerprint and the undeclared
// argument guard all stay on the upstream's own tool. This is projection only,
// so a drift verdict never depends on what an operator chose to hide.
func projectServed(tool *mcp.Tool, pins []ArgPin, prefix, override string) *mcp.Tool {
	if tool == nil {
		return nil
	}
	out := cloneTool(tool)
	if schema, ok := withoutPinnedArgs(tool.InputSchema, pins); ok {
		out.InputSchema = schema
	}
	body := strings.TrimSpace(tool.Description)
	if override = strings.TrimSpace(override); override != "" {
		body = override
		out.Description = override
	}
	if prefix = strings.TrimSpace(prefix); prefix != "" {
		out.Description = prefix
		if body != "" {
			out.Description = prefix + " " + body
		}
	}
	return out
}

// parseToolDescriptions reads each top-level `tool-description` node on an
// `mcp-upstream` guardfile, keyed by tool:
//
//	tool-description "search_traces" "Search traces in the staging dataset."
//
// A tool states it once. It is a proxy-only sibling, since a REST guardfile
// writes its own descriptions.
func parseToolDescriptions(sources []guardSource) (map[string]string, error) {
	nodes, err := parseInlineNodes(sources, toolDescriptionNode)
	if err != nil {
		return nil, err
	}
	var out map[string]string
	for _, sn := range nodes {
		n := sn.node
		if n.Name() != toolDescriptionNode {
			continue
		}
		if len(n.Properties()) > 0 || len(n.Children().Nodes) > 0 || len(n.Arguments()) != 2 {
			return nil, fmt.Errorf("mcp-beaver: `%s` takes a tool name and one text argument and nothing else, as `%s \"search\" \"Search the index.\"` (fail-closed)", toolDescriptionNode, toolDescriptionNode)
		}
		tool, text := n.Arg(0).String(), strings.TrimSpace(n.Arg(1).String())
		if tool == "" || text == "" {
			return nil, fmt.Errorf("mcp-beaver: `%s` needs a non-empty tool name and text", toolDescriptionNode)
		}
		if len(text) > maxToolDescriptionLen {
			return nil, fmt.Errorf("mcp-beaver: `%s` for %q is %d characters, over the %d-character budget a description carries every turn", toolDescriptionNode, tool, len(text), maxToolDescriptionLen)
		}
		if _, dup := out[tool]; dup {
			return nil, fmt.Errorf("mcp-beaver: duplicate `%s` for tool %q (fail-closed)", toolDescriptionNode, tool)
		}
		if out == nil {
			out = map[string]string{}
		}
		out[tool] = text
	}
	return out, nil
}

// validateToolDescriptions rejects a `tool-description` naming a tool outside
// the allowlist. A rewrite attached to nothing would leave the author believing
// a tool reads one way while clients read another.
func validateToolDescriptions(descriptions map[string]string, allowlist []string) error {
	served := make(map[string]bool, len(allowlist))
	for _, tool := range allowlist {
		served[tool] = true
	}
	names := make([]string, 0, len(descriptions))
	for tool := range descriptions {
		names = append(names, tool)
	}
	sort.Strings(names)
	for _, tool := range names {
		if !served[tool] {
			return fmt.Errorf("mcp-beaver: `%s` names tool %q, which is not in the allowlist: nothing would apply it", toolDescriptionNode, tool)
		}
	}
	return nil
}

// withoutPinnedArgs returns a copy of an input schema minus the pinned
// arguments, and whether anything changed. It copies rather than edits,
// because the schema the upstream handed over is also the accepted contract.
func withoutPinnedArgs(schema any, pins []ArgPin) (any, bool) {
	if len(pins) == 0 {
		return nil, false
	}
	doc, err := schemaObject(schema)
	if err != nil {
		return nil, false
	}
	pinned := make(map[string]bool, len(pins))
	for _, pin := range pins {
		pinned[pin.Arg] = true
	}
	changed := false
	if props, ok := doc["properties"].(map[string]any); ok {
		for name := range pinned {
			if _, has := props[name]; has {
				delete(props, name)
				changed = true
			}
		}
	}
	if required, ok := doc["required"].([]any); ok {
		kept := make([]any, 0, len(required))
		for _, name := range required {
			if s, isString := name.(string); isString && pinned[s] {
				changed = true
				continue
			}
			kept = append(kept, name)
		}
		if len(kept) == 0 {
			delete(doc, "required")
		} else {
			doc["required"] = kept
		}
	}
	if !changed {
		return nil, false
	}
	return doc, true
}

// parseDescriptionPrefix reads the optional top-level `description-prefix`
// node on an `mcp-upstream` guardfile:
//
//	description-prefix "Acts as kai@coilyco.ai."
//
// It is a proxy-only sibling. A REST guardfile writes its own tool
// descriptions, so a prefix there would have nothing to prefix.
func parseDescriptionPrefix(sources []guardSource) (string, error) {
	nodes, err := parseInlineNodes(sources, "description-prefix")
	if err != nil {
		return "", err
	}
	found := false
	text := ""
	for _, sn := range nodes {
		n := sn.node
		if n.Name() != "description-prefix" {
			continue
		}
		if found {
			return "", fmt.Errorf("mcp-beaver: duplicate `description-prefix` node (fail-closed)")
		}
		found = true
		if len(n.Properties()) > 0 || len(n.Children().Nodes) > 0 {
			return "", fmt.Errorf("mcp-beaver: `description-prefix` takes one text argument and nothing else (fail-closed)")
		}
		if text, err = oneStringArg(n, "description-prefix"); err != nil {
			return "", err
		}
		text = strings.TrimSpace(text)
		if text == "" {
			return "", fmt.Errorf("mcp-beaver: `description-prefix` needs non-empty text")
		}
		if len(text) > maxDescriptionPrefixLen {
			return "", fmt.Errorf("mcp-beaver: `description-prefix` is %d characters, over the %d-character budget every tool carries", len(text), maxDescriptionPrefixLen)
		}
	}
	return text, nil
}
