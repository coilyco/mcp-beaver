package pullcore

import (
	"context"
	"net/http"
	"strings"
	"time"
)

// Report is one live pull in the shape the directory pages read: the same
// tool fields `sweep.json` records, plus the guardfile at the scope asked for.
type Report struct {
	Name        string       `json:"name"`
	URL         string       `json:"url"`
	Description string       `json:"description,omitempty"`
	PulledAt    time.Time    `json:"pulled_at"`
	Scope       string       `json:"scope"`
	Coverage    string       `json:"coverage"`
	Annotated   int          `json:"annotated"`
	Silent      int          `json:"silent"`
	Allowed     int          `json:"allowed"`
	Tools       []ReportTool `json:"tools"`
	Guardfile   string       `json:"guardfile"`
}

// ReportTool is one upstream tool with its hint as declared: absent stays
// absent, and Allowed says whether the scope's guardfile can-lists it.
type ReportTool struct {
	Name        string `json:"name"`
	Description string `json:"description,omitempty"`
	ReadOnly    *bool  `json:"readOnlyHint,omitempty"`
	Allowed     bool   `json:"allowed"`
}

// BuildReport renders a pull at one scope.
func BuildReport(p *Pulled, scope Scope, at time.Time) (Report, error) {
	text, err := Render(p, scope)
	if err != nil {
		return Report{}, err
	}
	coverage := p.Coverage()
	allowed := map[string]bool{}
	selected := p.Select(scope)
	for _, tool := range selected {
		allowed[tool.Name] = true
	}
	out := Report{
		Name: p.Name, URL: p.URL, Description: p.Description,
		PulledAt: at.UTC(), Scope: string(scope),
		Coverage: coverage.Kind, Annotated: coverage.Annotated, Silent: coverage.Silent,
		Allowed: len(selected), Guardfile: text,
		Tools: make([]ReportTool, 0, len(p.Tools)),
	}
	for _, tool := range p.Tools {
		out.Tools = append(out.Tools, ReportTool{
			Name: tool.Name, Description: tool.Description, ReadOnly: tool.ReadOnly, Allowed: allowed[tool.Name],
		})
	}
	return out, nil
}

// Fetch is the whole anonymous pull the browser build runs. A target that
// starts with http:// or https:// is an upstream endpoint, anything else is a
// registry name resolved through registry (empty means DefaultRegistry).
func Fetch(ctx context.Context, target string, scope Scope, registry string, client *http.Client, clientVersion string, now time.Time) (Report, error) {
	if client == nil {
		client = &http.Client{}
	}
	p := &Pulled{Name: target}
	if strings.HasPrefix(target, "http://") || strings.HasPrefix(target, "https://") {
		p.URL = target
	} else {
		entry, err := Lookup(ctx, client, registry, target)
		if err != nil {
			return Report{}, err
		}
		p.URL, p.Description = entry.URL, entry.Description
	}
	tools, err := Probe(ctx, p.URL, client, clientVersion)
	if err != nil {
		return Report{}, err
	}
	p.Tools = tools
	return BuildReport(p, scope, now)
}
