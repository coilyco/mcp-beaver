package main

import (
	"context"
	"fmt"
	"io"
	"os"
	"slices"
	"strings"

	"github.com/coilyco/mcp-beaver/internal/mcpserver"
	"github.com/modelcontextprotocol/go-sdk/mcp"
)

// lintFullSet is `lint-upstream` for `serve all`. With a listing in hand it
// prints the served set, the listing minus the denies, and otherwise `*`,
// since offline it cannot know what the upstream serves.
func lintFullSet(ctx context.Context, out io.Writer, inputs proxyInputs, denyCheck bool, from string) error {
	var listed []*mcp.Tool
	if denyCheck || (inputs.upstream != "" && from == "" && inputs.name == "") {
		var err error
		if listed, err = upstreamListing(ctx, inputs, from); err != nil {
			return err
		}
	}
	if denyCheck {
		if err := reportDenyCheck(out, listed, inputs.options.Policy, nil); err != nil {
			return err
		}
	}
	if listed == nil {
		_, err := fmt.Fprintln(out, "*")
		return err
	}
	var served []string
	for _, tool := range listed {
		if !slices.ContainsFunc(inputs.options.Policy.Denies, func(d mcpserver.ToolDeny) bool { return d.Tool == tool.Name }) {
			served = append(served, tool.Name)
		}
	}
	for _, name := range sortedCopy(served) {
		if _, err := fmt.Fprintln(out, name); err != nil {
			return err
		}
	}
	return nil
}

// runDenyCheck is --deny-check against a closed allowlist: only the tools it
// serves need a decision.
func runDenyCheck(ctx context.Context, out io.Writer, inputs proxyInputs, allowlist []string, from string) error {
	listed, err := upstreamListing(ctx, inputs, from)
	if err != nil {
		return err
	}
	return reportDenyCheck(out, listed, inputs.options.Policy, allowlist)
}

func upstreamListing(ctx context.Context, inputs proxyInputs, from string) ([]*mcp.Tool, error) {
	if from != "" {
		raw, err := os.ReadFile(from) //nolint:gosec // operator-supplied fixture path
		if err != nil {
			return nil, fmt.Errorf("read tools fixture %q: %w", from, err)
		}
		return mcpserver.ParseToolsFixture(raw)
	}
	if inputs.upstream == "" {
		return nil, fmt.Errorf("--deny-check needs the upstream's tools/list: pass --upstream, a guardfile, or --from <tools.json>")
	}
	if err := mcpserver.PreflightUpstreamHeaders(ctx, inputs.headers, inputs.providers); err != nil {
		return nil, err
	}
	return mcpserver.ListUpstreamTools(ctx, inputs.upstream, inputs.headers, inputs.providers, nil)
}

// reportDenyCheck prints one line per finding, as `<tool><TAB><class><TAB>
// <signals>`, and fails when there is any.
func reportDenyCheck(out io.Writer, listed []*mcp.Tool, policy mcpserver.DenyPolicy, allowlist []string) error {
	findings := mcpserver.DenyCheck(listed, policy, allowlist)
	for _, f := range findings {
		if _, err := fmt.Fprintf(out, "%s\t%s\t%s\n", f.Tool, f.Class, strings.Join(f.Signals, ", ")); err != nil {
			return err
		}
	}
	if len(findings) == 0 {
		return nil
	}
	return fmt.Errorf(
		"deny-check: %d served tools look like send-as-owner, money, or irreversible-delete and are neither denied nor accepted. Add `deny \"<tool>\" class=\"<class>\" reason=\"...\"` or `accept \"<tool>\" reason=\"...\"` for each",
		len(findings))
}
