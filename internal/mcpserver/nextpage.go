package mcpserver

import (
	"context"
	"encoding/json"
	"net/http"
	"net/url"
	"slices"
	"strconv"
	"strings"

	"github.com/coilyco/umbra/http/guardfile"
	"github.com/coilyco/umbra/http/opcore"
)

// nextPage says the upstream's `link:` header named a further page. It carries
// only arguments this tool declares, never the URL, which can hold a query-auth
// credential or a secret path segment.
type nextPage struct {
	Arguments map[string]any `json:"arguments"`
}

type linkKey struct{}

// captureLinks returns a context under which the runtime's transport records the
// last response's `link:` headers.
func captureLinks(ctx context.Context) (context.Context, *[]string) {
	links := new([]string)
	return context.WithValue(ctx, linkKey{}, links), links
}

func withLinkCapture(client *http.Client) *http.Client {
	wrapped := *client
	base := client.Transport
	if base == nil {
		base = http.DefaultTransport
	}
	wrapped.Transport = linkTransport{base: base}
	return &wrapped
}

type linkTransport struct{ base http.RoundTripper }

func (t linkTransport) RoundTrip(req *http.Request) (*http.Response, error) {
	resp, err := t.base.RoundTrip(req)
	if links, ok := req.Context().Value(linkKey{}).(*[]string); ok && resp != nil {
		*links = resp.Header.Values("Link")
	}
	return resp, err
}

// authQueryNames lists the query parameters that carry a credential.
func authQueryNames(auth guardfile.Auth) []string {
	names := make([]string, 0, len(auth.Params))
	for _, param := range auth.Params {
		names = append(names, param.Name)
	}
	return names
}

func nextPageFrom(links []string, desc opcore.Descriptor, secret []string) *nextPage {
	target, ok := relNext(links)
	if !ok {
		return nil
	}
	parsed, err := url.Parse(target)
	if err != nil {
		return nil
	}
	query := parsed.Query()
	schema := desc.InputSchema()
	next := &nextPage{Arguments: map[string]any{}}
	for _, field := range desc.QueryFlags {
		wire := field.UpstreamName
		if wire == "" {
			wire = field.Name
		}
		prop, declared := schema.Properties[field.Name]
		if !declared || prop.Location != opcore.LocationQuery || slices.Contains(secret, wire) {
			continue
		}
		values := query[wire]
		if len(values) == 0 {
			values = query[wire+"[]"]
		}
		if len(values) == 0 {
			continue
		}
		if field.Type == "array" {
			items := make([]any, len(values))
			for i, v := range values {
				items[i] = argumentValue(field.Items, v)
			}
			next.Arguments[field.Name] = items
			continue
		}
		next.Arguments[field.Name] = argumentValue(field.Type, values[0])
	}
	return next
}

// argumentValue gives a query string the JSON type the tool's schema declares.
func argumentValue(kind, value string) any {
	switch kind {
	case "integer", "number":
		if _, err := strconv.ParseFloat(value, 64); err == nil && json.Valid([]byte(value)) {
			return json.Number(value)
		}
	case "boolean":
		if b, err := strconv.ParseBool(value); err == nil {
			return b
		}
	}
	return value
}

// relNext returns the target of the first RFC 8288 link whose rel includes
// next. A target sits inside <>, so its own commas do not split the list.
func relNext(headers []string) (string, bool) {
	for _, header := range headers {
		for {
			_, rest, ok := strings.Cut(header, "<")
			if !ok {
				break
			}
			target, rest, ok := strings.Cut(rest, ">")
			if !ok {
				break
			}
			params, _, _ := strings.Cut(rest, "<")
			for _, param := range strings.Split(params, ";") {
				name, value, _ := strings.Cut(param, "=")
				if !strings.EqualFold(strings.TrimSpace(name), "rel") {
					continue
				}
				value = strings.Trim(strings.TrimRight(strings.TrimSpace(value), ", "), `"`)
				if slices.Contains(strings.Fields(strings.ToLower(value)), "next") {
					return target, true
				}
			}
			header = rest
		}
	}
	return "", false
}
