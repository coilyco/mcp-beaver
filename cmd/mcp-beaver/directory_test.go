package main

import (
	"bytes"
	"context"
	"encoding/json"
	"io"
	"net/http"
	"net/http/httptest"
	"os"
	"path/filepath"
	"strings"
	"testing"
	"time"

	"github.com/coilyco/mcp-beaver/internal/directory"
)

// pagedRegistry lists four servers over two pages: one that answers, one that
// refuses with 401, one superseded version, and one packages-only entry.
func pagedRegistry(t *testing.T, answering, refusing string) *httptest.Server {
	t.Helper()
	entry := func(name, description string, latest bool, remote string) map[string]any {
		server := map[string]any{"name": name, "description": description, "repository": map[string]any{"url": "https://example.test/" + name}}
		if remote != "" {
			server["remotes"] = []map[string]string{{"type": "streamable-http", "url": remote}}
		} else {
			server["packages"] = []map[string]string{{"registryType": "npm", "identifier": name}}
		}
		return map[string]any{
			"server": server,
			"_meta": map[string]any{"io.modelcontextprotocol.registry/official": map[string]any{
				"isLatest": latest, "status": "active", "publishedAt": "2026-08-30T12:00:00Z",
			}},
		}
	}
	return httptest.NewServer(http.HandlerFunc(func(w http.ResponseWriter, r *http.Request) {
		if r.URL.Path != "/v0/servers" {
			http.NotFound(w, r)
			return
		}
		w.Header().Set("Content-Type", "application/json")
		if r.URL.Query().Get("cursor") == "" {
			_ = json.NewEncoder(w).Encode(map[string]any{
				"servers":  []any{entry("test/things", "Things.", true, answering), entry("test/old", "Old.", false, answering)},
				"metadata": map[string]any{"nextCursor": "page-two"},
			})
			return
		}
		_ = json.NewEncoder(w).Encode(map[string]any{
			"servers": []any{entry("test/locked", "Needs a token.", true, refusing), entry("test/local", "Stdio only.", true, "")},
		})
	}))
}

func TestDirectoryWritesRecordGuardfilesAndPages(t *testing.T) {
	upstream := hintedUpstream(t)
	defer upstream.Close()
	locked := httptest.NewServer(http.HandlerFunc(func(w http.ResponseWriter, _ *http.Request) {
		http.Error(w, "token required", http.StatusUnauthorized)
	}))
	defer locked.Close()
	registry := pagedRegistry(t, upstream.URL+"/mcp", locked.URL+"/mcp")
	defer registry.Close()

	dir := filepath.Join(t.TempDir(), "out")
	var out bytes.Buffer
	if err := runDirectory(context.Background(), &out, []string{"--registry", registry.URL, "-o", dir}); err != nil {
		t.Fatalf("runDirectory: %v", err)
	}
	if got := out.String(); !strings.HasPrefix(got, "directory: 2 listed, 1 answered, 1 refused, 3 tools, 1 allowed at read-only") {
		t.Fatalf("summary = %q", got)
	}

	rec, err := directory.ReadRecord(filepath.Join(dir, directory.RecordFile))
	if err != nil {
		t.Fatalf("ReadRecord: %v", err)
	}
	states := map[string]string{}
	for _, s := range rec.Servers {
		states[s.Name] = s.State
	}
	if states["test/things"] != "ok" || states["test/locked"] != "HTTP 401" || len(states) != 2 {
		t.Fatalf("states = %v", states)
	}
	for _, s := range rec.Servers {
		if s.Name == "test/things" && (len(s.Tools) != 3 || s.Tools[2].ReadOnly != nil || s.Tools[0].ReadOnly == nil) {
			t.Fatalf("record lost the hint distinction: %+v", s.Tools)
		}
		if s.Published != "2026-08-30" || s.Repository == "" {
			t.Fatalf("record lost registry facts: %+v", s)
		}
	}

	guardfiles, _ := filepath.Glob(filepath.Join(dir, directory.GuardfilesDir, "*.mcp.kdl"))
	if len(guardfiles) != 1 || filepath.Base(guardfiles[0]) != "test__things.mcp.kdl" {
		t.Fatalf("guardfiles = %v", guardfiles)
	}
	var lint bytes.Buffer
	if err := runLint(&lint, []string{guardfiles[0]}); err != nil || lint.String() != "get_thing\nmcp_beaver_info\n" {
		t.Fatalf("lint = %q, %v", lint.String(), err)
	}

	index := readString(t, filepath.Join(dir, "index.html"))
	for _, want := range []string{"test/things", "test/locked", "HTTP 401", `href="guardfiles/test__things.mcp.kdl"`, "p-partial"} {
		if !strings.Contains(index, want) {
			t.Fatalf("index.html lacks %q", want)
		}
	}
	if strings.Contains(index, "test/old") || strings.Contains(index, "test/local") {
		t.Fatalf("index.html lists an entry the sweep should have dropped")
	}
	pages := readString(t, filepath.Join(dir, "guardfiles.html"))
	for _, want := range []string{`mcp-upstream &#34;test/things&#34;`, "can &#34;get_thing&#34;", "annotation-coverage partial annotated=2 silent=1"} {
		if !strings.Contains(pages, want) {
			t.Fatalf("guardfiles.html lacks %q", want)
		}
	}

	// The record is the only input, so a second render from it, with every
	// network fixture gone, reproduces the directory byte for byte.
	upstream.Close()
	locked.Close()
	registry.Close()
	again := filepath.Join(t.TempDir(), "again")
	out.Reset()
	if err := runDirectory(context.Background(), &out, []string{"--from", filepath.Join(dir, directory.RecordFile), "-o", again}); err != nil {
		t.Fatalf("runDirectory --from: %v", err)
	}
	for _, name := range []string{directory.RecordFile, "index.html", "guardfiles.html", filepath.Join(directory.GuardfilesDir, "test__things.mcp.kdl")} {
		if readString(t, filepath.Join(dir, name)) != readString(t, filepath.Join(again, name)) {
			t.Fatalf("%s differs between the sweep and its offline re-render", name)
		}
	}

	// A wider scope from the same record adds grants without a network.
	wide := filepath.Join(t.TempDir(), "wide")
	if err := runDirectory(context.Background(), &out, []string{"--from", filepath.Join(dir, directory.RecordFile), "--scope", "all", "-o", wide}); err != nil {
		t.Fatalf("runDirectory --from --scope all: %v", err)
	}
	if text := readString(t, filepath.Join(wide, directory.GuardfilesDir, "test__things.mcp.kdl")); strings.Count(text, "\n    can ") != 3 {
		t.Fatalf("scope all wrote %q", text)
	}
}

func TestDirectoryRejectsBadArguments(t *testing.T) {
	for name, argv := range map[string][]string{
		"no output":    {"--registry", "http://127.0.0.1:1"},
		"positional":   {"something", "-o", t.TempDir()},
		"bad scope":    {"--scope", "everything", "-o", t.TempDir(), "--registry", "http://127.0.0.1:1"},
		"missing from": {"--from", filepath.Join(t.TempDir(), "absent.json"), "-o", t.TempDir()},
	} {
		if err := runDirectory(context.Background(), &bytes.Buffer{}, argv); err == nil {
			t.Fatalf("%s: accepted %v", name, argv)
		}
	}
}

func TestGuardfileNameIsOneFilePerRegistryName(t *testing.T) {
	for in, want := range map[string]string{
		"ac.tandem/docs-mcp": "ac.tandem__docs-mcp.mcp.kdl",
		"io.example/a b:c":   "io.example__a_b_c.mcp.kdl",
	} {
		if got := directory.GuardfileName(in); got != want {
			t.Fatalf("GuardfileName(%q) = %q, want %q", in, got, want)
		}
	}
}

func readString(t *testing.T, path string) string {
	t.Helper()
	data, err := os.ReadFile(path) //nolint:gosec // test fixture path
	if err != nil {
		t.Fatalf("read %s: %v", path, err)
	}
	return string(data)
}

// hungUpstream answers the handshake and then holds `tools/list` open until
// the client gives up, which is the shape that pinned a full sweep for an
// hour (mcp-beaver#123).
func hungUpstream(t *testing.T) *httptest.Server {
	t.Helper()
	inner := hintedUpstream(t)
	t.Cleanup(inner.Close)
	return httptest.NewServer(http.HandlerFunc(func(w http.ResponseWriter, r *http.Request) {
		body, _ := io.ReadAll(r.Body)
		_ = r.Body.Close()
		if bytes.Contains(body, []byte(`"tools/list"`)) {
			<-r.Context().Done()
			return
		}
		r.Body = io.NopCloser(bytes.NewReader(body))
		r.ContentLength = int64(len(body))
		inner.Config.Handler.ServeHTTP(w, r)
	}))
}

func TestDirectoryTimesOutAHungUpstreamWithoutHoldingTheSweep(t *testing.T) {
	upstream := hintedUpstream(t)
	defer upstream.Close()
	hung := hungUpstream(t)
	defer hung.Close()
	registry := pagedRegistry(t, upstream.URL+"/mcp", hung.URL+"/mcp")
	defer registry.Close()

	dir := filepath.Join(t.TempDir(), "out")
	started := time.Now()
	var out bytes.Buffer
	if err := runDirectory(context.Background(), &out, []string{"--registry", registry.URL, "--timeout", "500ms", "-o", dir}); err != nil {
		t.Fatalf("runDirectory: %v", err)
	}
	if elapsed := time.Since(started); elapsed > 10*time.Second {
		t.Fatalf("the hung upstream held the sweep for %s", elapsed)
	}
	rec, err := directory.ReadRecord(filepath.Join(dir, directory.RecordFile))
	if err != nil {
		t.Fatalf("ReadRecord: %v", err)
	}
	states := map[string]string{}
	for _, s := range rec.Servers {
		states[s.Name] = s.State
	}
	if states["test/things"] != "ok" || states["test/locked"] != "timeout" {
		t.Fatalf("states = %v", states)
	}
}

// openStreamUpstream answers the handshake and then holds the standalone GET
// SSE stream open with headers already sent, which is the shape that parked
// five workers inside the SDK's Connect on the second full sweep.
func openStreamUpstream(t *testing.T) *httptest.Server {
	t.Helper()
	inner := hintedUpstream(t)
	t.Cleanup(inner.Close)
	return httptest.NewServer(http.HandlerFunc(func(w http.ResponseWriter, r *http.Request) {
		if r.Method == http.MethodGet {
			w.Header().Set("Content-Type", "text/event-stream")
			w.WriteHeader(http.StatusOK)
			if f, ok := w.(http.Flusher); ok {
				f.Flush()
			}
			<-r.Context().Done()
			return
		}
		inner.Config.Handler.ServeHTTP(w, r)
	}))
}

func TestDirectoryTimesOutAnUpstreamThatHoldsItsStreamOpen(t *testing.T) {
	upstream := hintedUpstream(t)
	defer upstream.Close()
	open := openStreamUpstream(t)
	defer open.Close()
	registry := pagedRegistry(t, upstream.URL+"/mcp", open.URL+"/mcp")
	defer registry.Close()

	dir := filepath.Join(t.TempDir(), "out")
	started := time.Now()
	if err := runDirectory(context.Background(), &bytes.Buffer{}, []string{"--registry", registry.URL, "--timeout", "500ms", "-o", dir}); err != nil {
		t.Fatalf("runDirectory: %v", err)
	}
	if elapsed := time.Since(started); elapsed > 10*time.Second {
		t.Fatalf("the open stream held the sweep for %s", elapsed)
	}
	rec, err := directory.ReadRecord(filepath.Join(dir, directory.RecordFile))
	if err != nil {
		t.Fatalf("ReadRecord: %v", err)
	}
	for _, s := range rec.Servers {
		switch s.Name {
		case "test/things":
			if s.State != "ok" {
				t.Fatalf("answering upstream settled as %q", s.State)
			}
		case "test/locked":
			if s.State != "timeout" && s.State != "ok" {
				t.Fatalf("open-stream upstream settled as %q", s.State)
			}
		}
	}
}

// namedRegistry answers the one lookup a curated run makes, for four names:
// one that answers, one that refuses with 401, one that is not listed, and
// one that publishes no remote.
func namedRegistry(t *testing.T, answering, refusing string) *httptest.Server {
	t.Helper()
	return httptest.NewServer(http.HandlerFunc(func(w http.ResponseWriter, r *http.Request) {
		name := strings.TrimSuffix(strings.TrimPrefix(r.URL.EscapedPath(), "/v0/servers/"), "/versions/latest")
		server := map[string]any{"name": name, "description": "Described " + name + ".", "repository": map[string]any{"url": "https://example.test/" + name}}
		switch name {
		case "test%2Fthings":
			server["remotes"] = []map[string]string{{"type": "streamable-http", "url": answering}}
		case "test%2Flocked":
			server["remotes"] = []map[string]string{{"type": "streamable-http", "url": refusing}}
		case "test%2Flocal":
		default:
			http.NotFound(w, r)
			return
		}
		_ = json.NewEncoder(w).Encode(map[string]any{
			"server": server,
			"_meta":  map[string]any{"io.modelcontextprotocol.registry/official": map[string]any{"status": "active", "publishedAt": "2026-08-30T12:00:00Z"}},
		})
	}))
}

// withPreflight lets a browser page start the handshake, as a server that
// wants browser clients does.
func withPreflight(next http.Handler) http.Handler {
	return http.HandlerFunc(func(w http.ResponseWriter, r *http.Request) {
		if r.Method == http.MethodOptions {
			w.Header().Set("Access-Control-Allow-Origin", "*")
			w.Header().Set("Access-Control-Allow-Headers", "content-type, mcp-protocol-version, mcp-session-id")
			w.WriteHeader(http.StatusNoContent)
			return
		}
		next.ServeHTTP(w, r)
	})
}

func TestDirectoryNamesWritesAPagePerServerAndASitemap(t *testing.T) {
	plain := hintedUpstream(t)
	defer plain.Close()
	upstream := httptest.NewServer(withPreflight(plain.Config.Handler))
	defer upstream.Close()
	locked := httptest.NewServer(http.HandlerFunc(func(w http.ResponseWriter, _ *http.Request) {
		http.Error(w, "token required", http.StatusUnauthorized)
	}))
	defer locked.Close()
	registry := namedRegistry(t, upstream.URL+"/mcp", locked.URL+"/mcp")
	defer registry.Close()
	list := filepath.Join(t.TempDir(), "names.txt")
	if err := os.WriteFile(list, []byte("# the curated list\ntest/locked\ntest/things  # answers\n\ntest/ghost\ntest/local\ntest/things\n"), 0o600); err != nil {
		t.Fatal(err)
	}

	dir := filepath.Join(t.TempDir(), "out")
	var out bytes.Buffer
	args := []string{"--registry", registry.URL, "--names", list, "--base-url", "https://dir.example.test/beaver/", "-o", dir}
	if err := runDirectory(context.Background(), &out, args); err != nil {
		t.Fatalf("runDirectory --names: %v", err)
	}
	if got := out.String(); !strings.HasPrefix(got, "directory: 4 listed, 1 answered, 3 refused, 3 tools") || !strings.Contains(got, "4 server pages and sitemap.xml for https://dir.example.test/beaver") {
		t.Fatalf("summary = %q", got)
	}

	rec, err := directory.ReadRecord(filepath.Join(dir, directory.RecordFile))
	if err != nil {
		t.Fatalf("ReadRecord: %v", err)
	}
	var order []string
	states := map[string]string{}
	for _, s := range rec.Servers {
		order = append(order, s.Name)
		states[s.Name] = s.State
	}
	if strings.Join(order, ",") != "test/locked,test/things,test/ghost,test/local" {
		t.Fatalf("the list's own order and one entry per name: %v", order)
	}
	want := map[string]string{"test/things": "ok", "test/locked": "HTTP 401", "test/ghost": "not in the registry", "test/local": "publishes no streamable-http remote"}
	for name, state := range want {
		if states[name] != state {
			t.Fatalf("%s state = %q, want %q", name, states[name], state)
		}
	}
	if !rec.Curated || rec.BaseURL != "https://dir.example.test/beaver" {
		t.Fatalf("record is not marked curated: %+v", rec)
	}

	things := readString(t, filepath.Join(dir, directory.PagesDir, "test__things.html"))
	for _, want := range []string{
		`<link rel="canonical" href="https://dir.example.test/beaver/servers/test__things.html">`,
		`data-hydrate="1"`, `data-browser="allowed"`, `data-scope="read-only"`,
		"get_thing", "delete_thing", "mystery", `hint-undeclared`, `can &#34;get_thing&#34;`,
		`<script src="../hydrate.js" defer>`,
	} {
		if !strings.Contains(things, want) {
			t.Fatalf("test__things.html lacks %q", want)
		}
	}
	// A page that cannot hydrate says why in its own HTML and loads no script.
	lockedPage := readString(t, filepath.Join(dir, directory.PagesDir, "test__locked.html"))
	if strings.Contains(lockedPage, "hydrate.js") || strings.Contains(lockedPage, "data-hydrate") || !strings.Contains(lockedPage, "did not answer the sweep: HTTP 401") {
		t.Fatalf("test__locked.html should carry the refusal and no hydration:\n%s", lockedPage)
	}
	if ghost := readString(t, filepath.Join(dir, directory.PagesDir, "test__ghost.html")); !strings.Contains(ghost, "not in the registry") {
		t.Fatalf("test__ghost.html lacks its reason")
	}
	if script := readString(t, filepath.Join(dir, directory.HydrateFile)); !strings.Contains(script, "mcpBeaverPull") {
		t.Fatalf("hydrate.js was not written")
	}
	sitemap := readString(t, filepath.Join(dir, "sitemap.xml"))
	for _, loc := range []string{"https://dir.example.test/beaver/</loc>", "/beaver/guardfiles.html</loc>", "/beaver/servers/test__things.html</loc>", "/beaver/servers/test__ghost.html</loc>"} {
		if !strings.Contains(sitemap, loc) {
			t.Fatalf("sitemap.xml lacks %q:\n%s", loc, sitemap)
		}
	}
	if index := readString(t, filepath.Join(dir, "index.html")); !strings.Contains(index, `href="servers/test__things.html"`) {
		t.Fatalf("index.html does not link the server page")
	}

	// Pages, sitemap and script come from the record alone, so they re-render
	// offline, and the dated snapshot is the record's own date.
	upstream.Close()
	locked.Close()
	registry.Close()
	again := filepath.Join(t.TempDir(), "again")
	if err := runDirectory(context.Background(), &out, []string{"--from", filepath.Join(dir, directory.RecordFile), "-o", again}); err != nil {
		t.Fatalf("runDirectory --from: %v", err)
	}
	for _, name := range []string{"sitemap.xml", directory.HydrateFile, "index.html", filepath.Join(directory.PagesDir, "test__things.html"), filepath.Join(directory.PagesDir, "test__ghost.html")} {
		if readString(t, filepath.Join(dir, name)) != readString(t, filepath.Join(again, name)) {
			t.Fatalf("%s differs between the sweep and its offline re-render", name)
		}
	}
}

func TestDirectoryNamesRefusesWhatItCannotHonor(t *testing.T) {
	list := filepath.Join(t.TempDir(), "names.txt")
	if err := os.WriteFile(list, []byte("test/things\n"), 0o600); err != nil {
		t.Fatal(err)
	}
	dir := t.TempDir()
	for name, tc := range map[string]struct {
		args []string
		want string
	}{
		"no base url":   {[]string{"--names", list, "-o", dir}, "--names needs --base-url"},
		"with limit":    {[]string{"--names", list, "--base-url", "https://x.test", "--limit", "3", "-o", dir}, "cannot combine"},
		"relative base": {[]string{"--names", list, "--base-url", "/beaver", "-o", dir}, "absolute http or https"},
		"empty list":    {[]string{"--names", filepath.Join(dir, "missing.txt"), "--base-url", "https://x.test", "-o", dir}, "read names"},
	} {
		err := runDirectory(context.Background(), io.Discard, tc.args)
		if err == nil || !strings.Contains(err.Error(), tc.want) {
			t.Errorf("%s: err = %v, want it to contain %q", name, err, tc.want)
		}
	}
}
