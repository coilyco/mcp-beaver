// Package pullcore is the part of `mcp-beaver pull` that needs no secrets, no
// cloud SDK, and no server: look a name up in the MCP registry, connect as an
// anonymous client, record each tool with the hint it declared, and render the
// guardfile. It imports the MCP client and umbra's grammar constants alone, so
// it is the unit that compiles to WebAssembly for the directory pages
// (docs/directory.md). The header, provider, and deny-check halves of a pull
// stay in internal/mcpserver, which wraps this.
package pullcore

import (
	"fmt"

	"github.com/coilyco/umbra/http/mcpverb"
	"github.com/modelcontextprotocol/go-sdk/mcp"
)

// DefaultRegistry is the official MCP registry, which answers unauthenticated,
// ships an OpenAPI spec, and verifies publisher identity by GitHub OIDC or DNS
// ownership, so a reverse-DNS name there is a trust signal (mcp-beaver#119).
const DefaultRegistry = "https://registry.modelcontextprotocol.io"

// RegistryStatusActive is the one lifecycle status a guardfile is generated
// from. A deprecated or deleted entry still answers, and quietly wrapping one
// would hand a consumer a surface its publisher has walked away from.
const RegistryStatusActive = "active"

// MaxBody bounds a registry or tools/list body read.
const MaxBody = 16 << 20

// AnnotationCoverage is umbra's marker, aliased so the renderer below and the
// parsed guardfile name one type rather than two that must be kept equal.
type AnnotationCoverage = mcpverb.AnnotationCoverage

// Scope selects which upstream tools a generated guardfile allows. It is an
// evidence axis before a capability one: each step is an ordered subset of
// the next, so widening adds lines without moving any.
type Scope string

const (
	// ScopeReadOnly allows tools the upstream declares `readOnlyHint: true`.
	// The default, and the only scope a proxy should deploy unread.
	ScopeReadOnly Scope = "read-only"
	// ScopeReadWrite allows tools declaring the hint either way: reads and
	// writes, both asserted by the author.
	ScopeReadWrite Scope = "read-write"
	// ScopeAll adds the tools that declare nothing, as their own step rather
	// than riding along inside a word.
	ScopeAll Scope = "all"
)

// ParseScope reads the `--scope` flag.
func ParseScope(raw string) (Scope, error) {
	switch Scope(raw) {
	case ScopeReadOnly, ScopeReadWrite, ScopeAll:
		return Scope(raw), nil
	case "":
		return ScopeReadOnly, nil
	}
	return "", fmt.Errorf("mcp-beaver: unknown scope %q (want read-only, read-write, all)", raw)
}

// Tool is one upstream tool as `tools/list` served it.
type Tool struct {
	Name        string
	Description string
	// ReadOnly is the upstream's own readOnlyHint, and nil when it declared
	// none. The distinction is the whole allow rule, and the SDK's typed view
	// folds an absent hint into false, which is why the raw list is read too.
	ReadOnly *bool
	// Listed is the SDK's view, which the deny screen reads annotations from.
	Listed *mcp.Tool
}

// Pulled is a registry entry joined to the tool surface it actually serves.
type Pulled struct {
	Name        string
	URL         string
	Description string
	// Tools is in the upstream's own `tools/list` order.
	Tools []Tool
	// Auth is a rendered `auth header-token` block, empty for an anonymous pull.
	Auth string
}

// Coverage counts the declared and silent tools, the marker every generated
// guardfile carries. A server with no tools is undeclared: nothing asserted.
func (p *Pulled) Coverage() AnnotationCoverage {
	var out AnnotationCoverage
	for _, tool := range p.Tools {
		if tool.ReadOnly == nil {
			out.Silent++
		} else {
			out.Annotated++
		}
	}
	switch {
	case out.Annotated == 0:
		out.Kind = "undeclared"
	case out.Silent == 0:
		out.Kind = "declared"
	default:
		out.Kind = "partial"
	}
	return out
}

// Select returns the tools a scope allows, in upstream order.
func (p *Pulled) Select(scope Scope) []Tool {
	var out []Tool
	for _, tool := range p.Tools {
		switch scope {
		case ScopeReadOnly:
			if tool.ReadOnly == nil || !*tool.ReadOnly {
				continue
			}
		case ScopeReadWrite:
			if tool.ReadOnly == nil {
				continue
			}
		}
		out = append(out, tool)
	}
	return out
}
