package mcpserver

import (
	"context"
	"fmt"
	"net/http"
	"strings"

	"github.com/coilyco/mcp-beaver/internal/pullcore"
	"github.com/modelcontextprotocol/go-sdk/mcp"
)

// DefaultRegistry is the official MCP registry (see pullcore.DefaultRegistry).
const DefaultRegistry = pullcore.DefaultRegistry

// registryStatusActive is the one lifecycle status a guardfile is generated from.
const registryStatusActive = pullcore.RegistryStatusActive

// Scope selects which upstream tools a generated guardfile allows.
type Scope = pullcore.Scope

const (
	// ScopeReadOnly allows tools the upstream declares `readOnlyHint: true`.
	ScopeReadOnly = pullcore.ScopeReadOnly
	// ScopeReadWrite allows tools declaring the hint either way.
	ScopeReadWrite = pullcore.ScopeReadWrite
	// ScopeAll adds the tools that declare nothing, as their own step.
	ScopeAll = pullcore.ScopeAll
)

// ParseScope reads the `--scope` flag.
func ParseScope(raw string) (Scope, error) { return pullcore.ParseScope(raw) }

// PulledTool is one upstream tool as `tools/list` served it.
type PulledTool = pullcore.Tool

// Pulled is a registry entry joined to the tool surface it actually serves.
type Pulled struct {
	Name        string
	URL         string
	Description string
	// Tools is in the upstream's own `tools/list` order.
	Tools []PulledTool
	// Headers is the credential the probe presented, so the guardfile can
	// state the same one.
	Headers []UpstreamHeader
}

// core is the secret-free view pullcore renders from, with the credential
// already written as the guardfile's `auth` block.
func (p *Pulled) core() (*pullcore.Pulled, error) {
	out := &pullcore.Pulled{Name: p.Name, URL: p.URL, Description: p.Description, Tools: p.Tools}
	if len(p.Headers) > 0 {
		auth, err := renderUpstreamAuth(p.Headers)
		if err != nil {
			return nil, err
		}
		out.Auth = auth
	}
	return out, nil
}

// PullOptions carries the optional inputs of a pull.
type PullOptions struct {
	// Registry is the base URL of the registry. Empty means DefaultRegistry.
	Registry string
	// Upstream skips the registry lookup and connects here. The name is then
	// whatever the caller says it is.
	Upstream string
	// Headers are presented to the upstream, for the half of the registry
	// that refuses anonymously.
	Headers []UpstreamHeader
	// Providers is the value registry the headers resolve through.
	Providers ProviderSet
	// HTTPClient overrides the default client, for tests.
	HTTPClient *http.Client
}

// Pull resolves a registry name to its remote, connects, and records the
// tool surface with each tool's own annotation. It reads and never calls: the
// hint is self-declared, and nothing here checks it by invoking a tool.
func Pull(ctx context.Context, name string, opts PullOptions) (*Pulled, error) {
	if strings.TrimSpace(name) == "" {
		return nil, fmt.Errorf("mcp-beaver: pull needs a registry name, e.g. `pull ac.tandem/docs-mcp`")
	}
	if err := ValidateUpstreamHeaders(opts.Headers); err != nil {
		return nil, err
	}
	base := boundedUpstreamClient(opts.HTTPClient)
	out := &Pulled{Name: name, URL: opts.Upstream, Headers: opts.Headers}
	if out.URL == "" {
		entry, err := pullcore.Lookup(ctx, base, opts.Registry, name)
		if err != nil {
			return nil, err
		}
		out.URL, out.Description = entry.URL, entry.Description
	}
	ctx, cancel := upstreamContext(ctx)
	defer cancel()
	tools, err := pullcore.Probe(ctx, out.URL, withUpstreamHeaders(base, opts.Headers, opts.Providers), Version)
	if err != nil {
		return nil, err
	}
	out.Tools = tools
	return out, nil
}

// ListUpstreamTools connects as pull does and returns the upstream's own
// tools/list, for `lint-upstream --deny-check`.
func ListUpstreamTools(ctx context.Context, endpoint string, headers []UpstreamHeader, providers ProviderSet, client *http.Client) ([]*mcp.Tool, error) {
	if err := ValidateUpstreamHeaders(headers); err != nil {
		return nil, err
	}
	if err := pullcore.ValidateURL(endpoint); err != nil {
		return nil, err
	}
	ctx, cancel := upstreamContext(ctx)
	defer cancel()
	tools, _, err := pullcore.ListTools(ctx, endpoint, withUpstreamHeaders(boundedUpstreamClient(client), headers, providers), Version)
	return tools, err
}

// Coverage counts the declared and silent tools, the marker every generated
// guardfile carries.
func (p *Pulled) Coverage() AnnotationCoverage {
	return (&pullcore.Pulled{Tools: p.Tools}).Coverage()
}

// Select returns the tools a scope allows, in upstream order.
func (p *Pulled) Select(scope Scope) []PulledTool {
	return (&pullcore.Pulled{Tools: p.Tools}).Select(scope)
}

// RenderUpstreamGuardfile writes the guardfile for a pull at one scope.
func RenderUpstreamGuardfile(p *Pulled, scope Scope) (string, error) {
	core, err := p.core()
	if err != nil {
		return "", err
	}
	return pullcore.Render(core, scope)
}

// RenderServeAllGuardfile writes `serve all` with a `deny` pre-filled for each
// tool --deny-check would report, so a risky tool starts closed until reviewed.
func RenderServeAllGuardfile(p *Pulled) (string, error) {
	core, err := p.core()
	if err != nil {
		return "", err
	}
	listed := make([]*mcp.Tool, 0, len(p.Tools))
	for _, tool := range p.Tools {
		listed = append(listed, tool.Listed)
	}
	findings := DenyCheck(listed, DenyPolicy{ServeAll: true}, nil)
	policy := []string{"serve all"}
	for _, f := range findings {
		reason := "Pre-filled by pull, not yet reviewed: " + strings.Join(f.Signals, ", ")
		policy = append(policy, fmt.Sprintf("deny %s class=%s reason=%s",
			pullcore.KDLQuote(f.Tool), pullcore.KDLQuote(string(f.Class)), pullcore.KDLQuote(reason)))
	}
	summary := fmt.Sprintf("Serves all but the %d denied below. To serve one, replace its deny with accept.", len(findings))
	return pullcore.RenderWith(core, summary, policy, nil)
}

// renderUpstreamAuth writes the header back as `auth header-token`. Only a
// `<prefix>{provider:address}` template has that shape; anything else is a
// flag the file cannot carry, and saying so beats emitting a lie.
func renderUpstreamAuth(headers []UpstreamHeader) (string, error) {
	if len(headers) != 1 {
		return "", fmt.Errorf("mcp-beaver: a guardfile states one `auth header-token`, and the pull presented %d headers", len(headers))
	}
	h := headers[0]
	var prefix strings.Builder
	var provider, address string
	for i, segment := range h.segments {
		if segment.Provider == "" {
			prefix.WriteString(segment.Literal)
			continue
		}
		if i != len(h.segments)-1 || provider != "" {
			return "", fmt.Errorf("mcp-beaver: header %q is not `<prefix>{provider:address}`, which is the shape `auth header-token` can state", h.Name)
		}
		provider, address = segment.Provider, segment.Address
	}
	var b strings.Builder
	b.WriteString("    auth header-token {\n")
	fmt.Fprintf(&b, "        header %s\n", pullcore.KDLQuote(h.Name))
	if prefix.Len() > 0 {
		fmt.Fprintf(&b, "        prefix %s\n", pullcore.KDLQuote(prefix.String()))
	}
	fmt.Fprintf(&b, "        value %s %s\n", provider, pullcore.KDLQuote(address))
	b.WriteString("    }\n")
	return b.String(), nil
}
