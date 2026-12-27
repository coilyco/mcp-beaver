package pullcore

import (
	"context"
	"encoding/json"
	"errors"
	"fmt"
	"io"
	"net/http"
	"net/url"
	"strings"

	"github.com/coilyco/umbra/http/mcpverb"
)

// The reasons a name has no remote to front, each one short enough to be the
// state a directory page shows for it.
var (
	ErrNotListed = errors.New("not in the registry")
	ErrNotActive = errors.New("not active in the registry")
	ErrNoRemote  = errors.New("publishes no streamable-http remote")
)

// lookupError keeps Lookup's full message and still answers errors.Is.
type lookupError struct {
	msg  string
	kind error
}

func (e lookupError) Error() string { return e.msg }
func (e lookupError) Unwrap() error { return e.kind }

// Entry is one registry record joined to the remote a proxy could front.
type Entry struct {
	URL         string
	Description string
	// Published is the registry's publishedAt date, YYYY-MM-DD, or empty.
	Published string
	// Repository is the source URL the publisher declared, or empty.
	Repository string
}

// Lookup reads `/v0/servers/{name}/versions/latest` and takes the
// first streamable-HTTP remote. A `packages` entry with no remote is out of
// scope: it would have to be installed and run, and nothing here does either.
func Lookup(ctx context.Context, client *http.Client, registry, name string) (Entry, error) {
	if registry == "" {
		registry = DefaultRegistry
	}
	endpoint := strings.TrimRight(registry, "/") + "/v0/servers/" + url.PathEscape(name) + "/versions/latest"
	req, err := http.NewRequestWithContext(ctx, http.MethodGet, endpoint, nil)
	if err != nil {
		return Entry{}, fmt.Errorf("mcp-beaver: registry request: %w", err)
	}
	req.Header.Set("Accept", "application/json")
	resp, err := client.Do(req)
	if err != nil {
		return Entry{}, fmt.Errorf("mcp-beaver: registry %s: %w", endpoint, err)
	}
	defer func() { _ = resp.Body.Close() }()
	if resp.StatusCode == http.StatusNotFound {
		return Entry{}, lookupError{fmt.Sprintf("mcp-beaver: registry has no server named %q", name), ErrNotListed}
	}
	if resp.StatusCode != http.StatusOK {
		return Entry{}, fmt.Errorf("mcp-beaver: registry %s answered HTTP %d", endpoint, resp.StatusCode)
	}
	var body struct {
		Server struct {
			Name        string `json:"name"`
			Description string `json:"description"`
			Remotes     []struct {
				Type string `json:"type"`
				URL  string `json:"url"`
			} `json:"remotes"`
			Repository struct {
				URL string `json:"url"`
			} `json:"repository"`
		} `json:"server"`
		Meta struct {
			Official struct {
				Status      string `json:"status"`
				PublishedAt string `json:"publishedAt"`
			} `json:"io.modelcontextprotocol.registry/official"`
		} `json:"_meta"`
	}
	if err := json.NewDecoder(io.LimitReader(resp.Body, MaxBody)).Decode(&body); err != nil {
		return Entry{}, fmt.Errorf("mcp-beaver: registry entry for %q does not parse: %w", name, err)
	}
	if body.Meta.Official.Status != RegistryStatusActive {
		return Entry{}, lookupError{fmt.Sprintf("mcp-beaver: registry entry %q is %q, not %s", name, body.Meta.Official.Status, RegistryStatusActive), ErrNotActive}
	}
	for _, remote := range body.Server.Remotes {
		if remote.Type == mcpverb.UpstreamTransport && remote.URL != "" {
			published := body.Meta.Official.PublishedAt
			if len(published) > 10 {
				published = published[:10]
			}
			return Entry{
				URL:         remote.URL,
				Description: strings.TrimSpace(body.Server.Description),
				Published:   published,
				Repository:  body.Server.Repository.URL,
			}, nil
		}
	}
	return Entry{}, lookupError{fmt.Sprintf("mcp-beaver: registry entry %q publishes no %s remote; a packages-only server is out of scope", name, mcpverb.UpstreamTransport), ErrNoRemote}
}
