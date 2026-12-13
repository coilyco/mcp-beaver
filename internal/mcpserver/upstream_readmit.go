package mcpserver

import (
	"fmt"
	"strings"
)

// readmitTextNode opts one proxy into re-admitting reworded read-only tools.
// See docs/upstream-controls.md.
const readmitTextNode = "readmit-text"

func parseReadmitText(sources []guardSource) (bool, error) {
	nodes, err := parseInlineNodes(sources, readmitTextNode)
	if err != nil {
		return false, err
	}
	found := false
	for _, sn := range nodes {
		n := sn.node
		if n.Name() != readmitTextNode {
			continue
		}
		if found {
			return false, fmt.Errorf("mcp-beaver: duplicate `%s` node (fail-closed)", readmitTextNode)
		}
		found = true
		reason, ok := n.Properties()["reason"]
		if !ok || len(n.Properties()) != 1 || len(n.Arguments()) > 0 || len(n.Children().Nodes) > 0 ||
			strings.TrimSpace(reason.String()) == "" {
			return false, fmt.Errorf("mcp-beaver: `%s` takes exactly a non-empty reason=\"...\" (fail-closed)", readmitTextNode)
		}
	}
	return found, nil
}

// withoutSchemaText drops the prose keywords from a JSON schema, so two schemas
// that differ only in wording compare equal. Property and definition names are
// kept even when one is spelled like a keyword, and enum, const, and default are
// values rather than schemas, so nothing inside them is touched.
func withoutSchemaText(schema map[string]any) map[string]any {
	out := make(map[string]any, len(schema))
	for key, value := range schema {
		switch key {
		case "description", "title", "examples", "$comment":
		case "enum", "const", "default":
			out[key] = value
		case "properties", "patternProperties", "$defs", "definitions", "dependentSchemas":
			named, ok := value.(map[string]any)
			if !ok {
				out[key] = value
				continue
			}
			kept := make(map[string]any, len(named))
			for name, sub := range named {
				kept[name] = withoutNestedText(sub)
			}
			out[key] = kept
		default:
			out[key] = withoutNestedText(value)
		}
	}
	return out
}

func withoutNestedText(value any) any {
	switch typed := value.(type) {
	case map[string]any:
		return withoutSchemaText(typed)
	case []any:
		out := make([]any, len(typed))
		for i, item := range typed {
			out[i] = withoutNestedText(item)
		}
		return out
	default:
		return value
	}
}
