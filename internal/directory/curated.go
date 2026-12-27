package directory

import (
	"bufio"
	"context"
	"embed"
	"encoding/xml"
	"fmt"
	"html/template"
	"net/http"
	"net/url"
	"os"
	"path/filepath"
	"strings"
	"time"

	"github.com/coilyco/mcp-beaver/internal/mcpserver"
	"github.com/coilyco/mcp-beaver/internal/pullcore"
)

// PagesDir is the subdirectory the per-server pages land in.
const PagesDir = "servers"

// HydrateFile is the page script `Write` copies beside the pages. It loads
// pull.wasm and wasm_exec.js from its own directory, which `just directory-wasm`
// builds, and a page whose assets are missing keeps its snapshot.
const HydrateFile = "hydrate.js"

//go:embed templates/server.html templates/hydrate.js
var curatedFS embed.FS

// ReadNames reads a curated list: one registry name per line, blank lines and
// `#` comments ignored, a repeated name kept once in its first position.
func ReadNames(path string) ([]string, error) {
	f, err := os.Open(path) //nolint:gosec // operator-supplied names file
	if err != nil {
		return nil, fmt.Errorf("mcp-beaver: read names %q: %w", path, err)
	}
	defer func() { _ = f.Close() }()
	var names []string
	seen := map[string]bool{}
	scanner := bufio.NewScanner(f)
	for scanner.Scan() {
		line := strings.TrimSpace(scanner.Text())
		if i := strings.Index(line, " #"); i >= 0 {
			line = strings.TrimSpace(line[:i])
		}
		if line == "" || strings.HasPrefix(line, "#") || seen[line] {
			continue
		}
		seen[line] = true
		names = append(names, line)
	}
	if err := scanner.Err(); err != nil {
		return nil, fmt.Errorf("mcp-beaver: read names %q: %w", path, err)
	}
	if len(names) == 0 {
		return nil, fmt.Errorf("mcp-beaver: names file %q lists no registry name", path)
	}
	return names, nil
}

// ParseBaseURL checks the address the pages are served from, which a sitemap
// needs whole and a preflight needs the origin of.
func ParseBaseURL(raw string) (string, error) {
	u, err := url.Parse(raw)
	if err != nil || (u.Scheme != "http" && u.Scheme != "https") || u.Host == "" || u.RawQuery != "" || u.Fragment != "" {
		return "", fmt.Errorf("mcp-beaver: --base-url %q must be an absolute http or https address with no query", raw)
	}
	return strings.TrimRight(u.String(), "/"), nil
}

// Curate marks the record as a curated list served from baseURL.
func (r *Record) Curate(baseURL string) {
	r.Curated = true
	r.BaseURL = baseURL
}

// CheckBrowsers records, for each answering server, whether a browser page
// at the record's origin may start the handshake. A page cannot read its own
// preflight, so the sweep reads it once and the page quotes the reason.
func (r *Record) CheckBrowsers(ctx context.Context, client *http.Client) error {
	u, err := url.Parse(r.BaseURL)
	if err != nil || u.Host == "" {
		return fmt.Errorf("mcp-beaver: a curated record needs a base URL, got %q", r.BaseURL)
	}
	origin := u.Scheme + "://" + u.Host
	for i := range r.Servers {
		if !r.Servers[i].Answered() {
			continue
		}
		ctx, cancel := context.WithTimeout(ctx, 10*time.Second)
		r.Servers[i].Browser = pullcore.CheckBrowser(ctx, client, r.Servers[i].URL, origin)
		cancel()
	}
	return nil
}

// PageName maps a registry name onto its page, the way GuardfileName maps it
// onto its guardfile.
func PageName(name string) string {
	return strings.TrimSuffix(GuardfileName(name), ".mcp.kdl") + ".html"
}

// ToolRow is one tool on a server page.
type ToolRow struct {
	Name, Description, Hint string
	Allowed                 bool
}

// ServerView is what templates/server.html renders.
type ServerView struct {
	Name, Description, URL, Repository, Published, State string
	Stamp, StampISO, Scope, Coverage, KDL, File          string
	Canonical, Index                                     string
	Browser                                              string
	Answered, Hydrate                                    bool
	Tools                                                []ToolRow
	Total, ReadOnly, Mutating, Silent, Allowed           int
}

func serverView(rec Record, server Server, scope mcpserver.Scope, kdl string) ServerView {
	pulled := server.pulled()
	c := countHints(server.Tools)
	view := ServerView{
		Name: server.Name, Description: server.Description, URL: server.URL,
		Repository: server.Repository, Published: server.Published, State: server.State,
		Stamp: stamp(rec), StampISO: rec.GeneratedAt.UTC().Format(time.RFC3339), Scope: string(scope),
		Coverage: pulled.Coverage().Kind, KDL: kdl,
		File:      "../" + GuardfilesDir + "/" + GuardfileName(server.Name),
		Canonical: rec.BaseURL + "/" + PagesDir + "/" + PageName(server.Name),
		Index:     "../index.html", Browser: server.Browser, Answered: server.Answered(),
		Total: c.Tools, ReadOnly: c.ReadOnly, Mutating: c.Mutating, Silent: c.Silent,
	}
	// A page hydrates only when the server answered and its preflight passed.
	view.Hydrate = view.Answered && server.Browser == pullcore.BrowserAllowed
	allowed := map[string]bool{}
	for _, tool := range pulled.Select(scope) {
		allowed[tool.Name] = true
	}
	view.Allowed = len(allowed)
	for _, tool := range server.Tools {
		hint := "undeclared"
		switch {
		case tool.ReadOnly == nil:
		case *tool.ReadOnly:
			hint = "read-only"
		default:
			hint = "mutating"
		}
		view.Tools = append(view.Tools, ToolRow{Name: tool.Name, Description: tool.Description, Hint: hint, Allowed: allowed[tool.Name]})
	}
	return view
}

// writeCurated lands one page per listed server, the sitemap, and the script.
func writeCurated(dir string, rec Record, scope mcpserver.Scope, kdl map[string]string) (int, error) {
	if err := os.MkdirAll(filepath.Join(dir, PagesDir), 0o755); err != nil { //nolint:gosec // operator-chosen output directory
		return 0, fmt.Errorf("mcp-beaver: create %q: %w", dir, err)
	}
	for _, server := range rec.Servers {
		page := filepath.Join(dir, PagesDir, PageName(server.Name))
		if err := renderPageFS(curatedFS, page, "templates/server.html", serverView(rec, server, scope, kdl[server.Name])); err != nil {
			return 0, err
		}
	}
	script, err := curatedFS.ReadFile("templates/hydrate.js")
	if err != nil {
		return 0, err
	}
	if err := writeFile(filepath.Join(dir, HydrateFile), script); err != nil {
		return 0, err
	}
	sitemap, err := Sitemap(rec)
	if err != nil {
		return 0, err
	}
	if err := writeFile(filepath.Join(dir, "sitemap.xml"), sitemap); err != nil {
		return 0, err
	}
	return len(rec.Servers), nil
}

func renderPageFS(fsys embed.FS, path, name string, data any) error {
	tmpl, err := template.ParseFS(fsys, name)
	if err != nil {
		return fmt.Errorf("mcp-beaver: template %s: %w", name, err)
	}
	var b strings.Builder
	if err := tmpl.Execute(&b, data); err != nil {
		return fmt.Errorf("mcp-beaver: render %s: %w", name, err)
	}
	return writeFile(path, []byte(b.String()))
}

type sitemapURL struct {
	Loc     string `xml:"loc"`
	LastMod string `xml:"lastmod"`
}

type sitemapSet struct {
	XMLName xml.Name     `xml:"urlset"`
	NS      string       `xml:"xmlns,attr"`
	URLs    []sitemapURL `xml:"url"`
}

// Sitemap lists the index, the guardfiles page, and one URL per server, each
// dated by the sweep that wrote its snapshot.
func Sitemap(rec Record) ([]byte, error) {
	if rec.BaseURL == "" {
		return nil, fmt.Errorf("mcp-beaver: a sitemap needs --base-url")
	}
	day := rec.GeneratedAt.UTC().Format("2006-01-02")
	set := sitemapSet{NS: "http://www.sitemaps.org/schemas/sitemap/0.9"}
	set.URLs = append(set.URLs, sitemapURL{rec.BaseURL + "/", day}, sitemapURL{rec.BaseURL + "/guardfiles.html", day})
	for _, server := range rec.Servers {
		set.URLs = append(set.URLs, sitemapURL{rec.BaseURL + "/" + PagesDir + "/" + PageName(server.Name), day})
	}
	out, err := xml.MarshalIndent(set, "", " ")
	if err != nil {
		return nil, err
	}
	return append([]byte(xml.Header), append(out, '\n')...), nil
}
