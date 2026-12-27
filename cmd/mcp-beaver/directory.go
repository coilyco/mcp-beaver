package main

import (
	"context"
	"flag"
	"fmt"
	"io"
	"os"
	"time"

	"github.com/coilyco/mcp-beaver/internal/directory"
	"github.com/coilyco/mcp-beaver/internal/mcpserver"
)

// runDirectory sweeps the registry and writes the directory: `sweep.json`,
// one guardfile per answering server, and the two pages. With `--from` it
// renders an earlier sweep offline instead. See docs/directory.md.
func runDirectory(ctx context.Context, out io.Writer, argv []string) error {
	fs := flag.NewFlagSet("directory", flag.ContinueOnError)
	registry := fs.String("registry", mcpserver.DefaultRegistry, "MCP registry base URL")
	scopeFlag := fs.String("scope", "", "which tools each guardfile allows, as `scope`: read-only (the default), read-write, or all")
	limit := fs.Int("limit", 0, "probe at most this many listed servers, in registry order; 0 means every one")
	concurrency := fs.Int("concurrency", 0, "upstreams probed at once; 0 means 8")
	timeout := fs.Duration("timeout", 0, "deadline per upstream, handshake and list together; 0 means 30s")
	names := fs.String("names", "", "sweep only the registry names in this file, one per line, and write a page per server and a sitemap (needs --base-url)")
	baseURL := fs.String("base-url", "", "the address the pages are served from, for the sitemap and the browser preflight")
	from := fs.String("from", "", "render from this earlier sweep.json instead of reaching the registry")
	outDir := fs.String("o", "", "directory to write into (required)")
	if err := fs.Parse(reorderFlagsFirst(argv)); err != nil {
		return err
	}
	if fs.NArg() != 0 {
		return fmt.Errorf("directory takes no positional argument; name the output with -o <dir>")
	}
	if *outDir == "" {
		return fmt.Errorf("directory needs -o <dir> to write into")
	}
	if *names != "" && (*limit != 0 || *from != "") {
		return fmt.Errorf("--names takes the list from its file, so it cannot combine with --limit or --from")
	}
	base := ""
	if *baseURL != "" {
		parsed, err := directory.ParseBaseURL(*baseURL)
		if err != nil {
			return err
		}
		base = parsed
	}
	var rec directory.Record
	if *names != "" {
		if base == "" {
			return fmt.Errorf("--names needs --base-url, because a sitemap lists absolute addresses")
		}
		scope, err := mcpserver.ParseScope(*scopeFlag)
		if err != nil {
			return err
		}
		list, err := directory.ReadNames(*names)
		if err != nil {
			return err
		}
		rec, err = sweepCurated(ctx, *registry, scope, list, base, mcpserver.SweepOptions{Concurrency: *concurrency, Timeout: *timeout, Progress: os.Stderr})
		if err != nil {
			return err
		}
	} else if *from != "" {
		loaded, err := directory.ReadRecord(*from)
		if err != nil {
			return err
		}
		rec = loaded
		if *scopeFlag != "" {
			scope, err := mcpserver.ParseScope(*scopeFlag)
			if err != nil {
				return err
			}
			rec.Scope = string(scope)
		}
		if base != "" {
			rec.BaseURL = base
		}
		if rec.Curated && rec.BaseURL == "" {
			return fmt.Errorf("%s is a curated record with no base URL, so pass --base-url", *from)
		}
	} else {
		scope, err := mcpserver.ParseScope(*scopeFlag)
		if err != nil {
			return err
		}
		entries, err := mcpserver.EnumerateRegistry(ctx, mcpserver.EnumerateOptions{Registry: *registry, Limit: *limit})
		if err != nil {
			return err
		}
		swept := mcpserver.Sweep(ctx, entries, mcpserver.SweepOptions{Concurrency: *concurrency, Timeout: *timeout, Progress: os.Stderr})
		rec = directory.FromSweep(*registry, scope, swept, time.Now())
	}
	summary, err := directory.Write(*outDir, rec)
	if err != nil {
		return err
	}
	if _, err = fmt.Fprintf(out, "directory: %d listed, %d answered, %d refused, %d tools, %d allowed at %s -> %s\n",
		summary.Listed, summary.Answered, summary.Refused, summary.Tools, summary.Allowed, rec.Scope, *outDir); err != nil {
		return err
	}
	if summary.Pages > 0 {
		_, err = fmt.Fprintf(out, "directory: %d server pages and sitemap.xml for %s\n", summary.Pages, rec.BaseURL)
	}
	return err
}

// sweepCurated looks each name up, sweeps the ones the registry can front,
// and keeps the list's own order. A name it cannot front stays in the record
// with its reason, so a curated page exists for every name asked for.
func sweepCurated(ctx context.Context, registry string, scope mcpserver.Scope, names []string, base string, opts mcpserver.SweepOptions) (directory.Record, error) {
	named := mcpserver.ResolveNames(ctx, mcpserver.EnumerateOptions{Registry: registry}, names)
	var probe []mcpserver.RegistryEntry
	for _, n := range named {
		if n.Refusal == "" {
			probe = append(probe, n.RegistryEntry)
		}
	}
	done := map[string]mcpserver.SweptServer{}
	for _, s := range mcpserver.Sweep(ctx, probe, opts) {
		done[s.Name] = s
	}
	swept := make([]mcpserver.SweptServer, 0, len(named))
	for _, n := range named {
		if n.Refusal != "" {
			swept = append(swept, mcpserver.SweptServer{RegistryEntry: n.RegistryEntry, State: n.Refusal})
			continue
		}
		swept = append(swept, done[n.Name])
	}
	rec := directory.FromSweep(registry, scope, swept, time.Now())
	rec.Curate(base)
	if err := rec.CheckBrowsers(ctx, nil); err != nil {
		return rec, err
	}
	return rec, nil
}
