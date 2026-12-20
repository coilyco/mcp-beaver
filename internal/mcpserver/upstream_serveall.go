package mcpserver

import (
	"fmt"

	"github.com/modelcontextprotocol/go-sdk/mcp"
)

const heldReason = "states destructiveHint=true; name it with accept or deny"

// resolveFullSet turns the first listing into the `serve all` allowlist: every
// tool minus the denies and the unaccepted destructive ones. See docs/upstream.md.
func (p *proxyBackend) resolveFullSet(tools []*mcp.Tool) error {
	p.allowlist = nil
	for _, tool := range tools {
		if tool == nil || tool.Name == "" || p.initial[tool.Name] || p.held[tool.Name] {
			continue
		}
		if _, denied := p.policy.denied(tool.Name); denied {
			p.initial[tool.Name] = true
			continue
		}
		// Left out of initial, so a listing that drops the hint admits it.
		if destructive(tool) && !p.policy.accepted(tool.Name) {
			p.held[tool.Name] = true
			logger.Warn("upstream tool withheld", "tool", boundedName(tool.Name), "reason", heldReason)
			continue
		}
		p.initial[tool.Name] = true
		p.allowlist = append(p.allowlist, tool.Name)
	}
	if len(p.allowlist) == 0 {
		return fmt.Errorf("mcp-beaver: `serve all` found no upstream tool outside the deny list and the destructive hold: a server exposing nothing is a statement, not a server")
	}
	return nil
}

// discovery is what one listing found beyond the snapshot, collected under the
// lock and announced after it is released.
type discovery struct {
	admitted []*mcp.Tool
	held     []string
}

// discoverLocked admits a tool the upstream added after startup, unless it
// carries destructiveHint and no `accept` names it. A held tool is re-read on
// every listing, so one that drops the hint is admitted then.
func (p *proxyBackend) discoverLocked(tools []*mcp.Tool) discovery {
	var out discovery
	if p.policy == nil || p.onNew == nil {
		return out
	}
	for _, tool := range tools {
		if tool == nil || tool.Name == "" || p.initial[tool.Name] || p.reserved[tool.Name] {
			continue
		}
		if _, known := p.baseline[tool.Name]; known {
			continue
		}
		if _, denied := p.policy.denied(tool.Name); denied {
			continue
		}
		if destructive(tool) && !p.policy.accepted(tool.Name) {
			if !p.held[tool.Name] {
				p.held[tool.Name] = true
				out.held = append(out.held, tool.Name)
			}
			continue
		}
		clone := toolSpecFromUpstream(tool)
		fp, err := fingerprintTool(clone)
		if err != nil {
			continue
		}
		delete(p.held, tool.Name)
		p.allowlist = append(p.allowlist, tool.Name)
		p.selected = append(p.selected, clone)
		p.baseline[tool.Name] = fp
		out.admitted = append(out.admitted, cloneTool(clone))
	}
	return out
}

// announceNew logs each held tool once and registers each admitted one.
func (p *proxyBackend) announceNew(d discovery) {
	for _, name := range d.held {
		logger.Warn("upstream tool withheld", "tool", boundedName(name), "reason", heldReason)
	}
	p.mu.Lock()
	onNew := p.onNew
	p.mu.Unlock()
	for _, tool := range d.admitted {
		onNew(tool)
	}
}

// setOnNew names what registers a tool the upstream added after startup.
func (p *proxyBackend) setOnNew(fn func(*mcp.Tool)) {
	p.mu.Lock()
	p.onNew = fn
	p.mu.Unlock()
}

// reserve names the tools this server mints itself, which an upstream tool
// added later may not shadow.
func (p *proxyBackend) reserve(tools []*mcp.Tool) {
	p.mu.Lock()
	defer p.mu.Unlock()
	for _, tool := range tools {
		if tool != nil {
			p.reserved[tool.Name] = true
		}
	}
}

// refusal says why an unlisted tool is refused, when the deny list knows.
func (p *proxyBackend) refusal(tool string) (string, bool) {
	p.mu.Lock()
	defer p.mu.Unlock()
	if p.policy == nil {
		return "", false
	}
	if d, ok := p.policy.denied(tool); ok {
		return denyRefusal(d), true
	}
	if p.held[tool] {
		return heldRefusal(tool), true
	}
	return "", false
}
