package mcpserver

import (
	"context"
	"encoding/json"
	"io"
	"net/http"
	"net/http/httptest"
	"strings"
	"testing"

	"github.com/modelcontextprotocol/go-sdk/mcp"
)

// 2^53+1 and 2^53 are one float64.
const (
	longID      = "9007199254740993"
	neighbourID = "9007199254740992"
)

func TestLongNumbersSurviveBodiesResponsesAndTheCache(t *testing.T) {
	const spec = `wrap ward mcp test {
    base-url "%URL%"
    auth none
    can create thing {
        path "/things"
        body {
            field "id" type="integer"
            array "ids" items="integer"
            object "extra" raw=#true
        }
    }
    can get thing {
        path "/things/{id}"
    }
}
cache "get_thing" ttl="15m"`
	sent := make(chan string, 4)
	upstream := httptest.NewServer(http.HandlerFunc(func(w http.ResponseWriter, r *http.Request) {
		body, _ := io.ReadAll(r.Body)
		sent <- r.URL.Path + " " + string(body)
		w.Header().Set("Content-Type", "application/json")
		_, _ = w.Write([]byte(`{"owner":` + longID + `,"count":2}`))
	}))
	defer upstream.Close()
	ts, sessionID := serveSpec(t, strings.Replace(spec, "%URL%", upstream.URL, 1))

	result := callTool(t, ts, sessionID, "2", "create_thing",
		`{"id":`+longID+`,"ids":[`+longID+`,7],"extra":{"deep":[{"n":`+longID+`}],"small":1.5}}`)
	got := <-sent
	for _, want := range []string{`"id":` + longID, `"ids":[` + longID + `,7]`, `"n":` + longID, `"small":1.5`} {
		if !strings.Contains(got, want) {
			t.Errorf("request body lacks %s: %s", want, got)
		}
	}
	if text := firstText(t, result); !strings.Contains(text, `"owner":`+longID) {
		t.Errorf("response rounded: %s", text)
	}

	callTool(t, ts, sessionID, "3", "get_thing", `{"id":`+longID+`}`)
	callTool(t, ts, sessionID, "4", "get_thing", `{"id":`+neighbourID+`}`)
	for _, want := range []string{"/things/" + longID, "/things/" + neighbourID} {
		select {
		case got := <-sent:
			if !strings.HasPrefix(got, want) {
				t.Errorf("upstream request = %q, want %s", got, want)
			}
		default:
			t.Errorf("no upstream request for %s, so a neighbour's cached answer was served", want)
		}
	}
}

func TestProxiedCallsKeepLongNumbers(t *testing.T) {
	got := make(chan string, 1)
	srv := mcp.NewServer(&mcp.Implementation{Name: "up", Version: "0.1.0"}, nil)
	srv.AddTool(&mcp.Tool{Name: "lookup", InputSchema: json.RawMessage(
		`{"type":"object","properties":{"id":{"type":"integer"},"who":{"type":"string"}}}`)},
		func(_ context.Context, req *mcp.CallToolRequest) (*mcp.CallToolResult, error) {
			got <- string(req.Params.Arguments)
			return &mcp.CallToolResult{Content: []mcp.Content{&mcp.TextContent{Text: "ok"}}}, nil
		})
	up := newUpstreamServer(t, srv)
	defer up.Close()

	for name, pins := range map[string]string{
		"unpinned": "",
		"pinned":   "pin \"lookup\" {\n    argument \"who\" literal \"me\"\n}\n",
	} {
		s := proxyFromSpec(t, "up", pins+`mcp-upstream "test/up" {
    url "`+up.URL+`/mcp"
    can "lookup"
}
`)
		defer func() { _ = s.Close() }()
		ts := httptest.NewServer(s.Handler())
		defer ts.Close()
		callTool(t, ts, "", "2", "lookup", `{"id":`+longID+`}`)
		if args := <-got; !strings.Contains(args, `"id":`+longID) {
			t.Errorf("%s: upstream arguments = %s", name, args)
		}
	}
}

func TestFormBodiesKeepLongNumbers(t *testing.T) {
	const spec = `wrap ward mcp test {
    base-url "%URL%"
    auth none
    can create thing {
        path "/things"
        form-encoded arrays="indexed"
        body {
            field "id" type="integer"
            array "ids" items="integer"
        }
    }
}`
	sent := make(chan string, 1)
	upstream := httptest.NewServer(http.HandlerFunc(func(w http.ResponseWriter, r *http.Request) {
		body, _ := io.ReadAll(r.Body)
		sent <- r.Header.Get("Content-Type") + " " + string(body)
		w.Header().Set("Content-Type", "application/json")
		_, _ = w.Write([]byte(`{}`))
	}))
	defer upstream.Close()
	ts, sessionID := serveSpec(t, strings.Replace(spec, "%URL%", upstream.URL, 1))

	callTool(t, ts, sessionID, "2", "create_thing", `{"id":`+longID+`,"ids":[`+longID+`,3000000000]}`)
	want := "application/x-www-form-urlencoded id=" + longID + "&ids%5B0%5D=" + longID + "&ids%5B1%5D=3000000000"
	if got := <-sent; got != want {
		t.Errorf("upstream got %q, want %q", got, want)
	}
}
