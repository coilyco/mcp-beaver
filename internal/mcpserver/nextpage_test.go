package mcpserver

import (
	"encoding/json"
	"net/http"
	"net/http/httptest"
	"strings"
	"testing"
)

func TestRelNext(t *testing.T) {
	for header, want := range map[string]string{
		`<https://a/x?page=2>; rel="next", <https://a/x?page=9>; rel="last"`: "https://a/x?page=2",
		`<https://a/x?page=1>; rel="prev", <https://a/x?page=3>; rel=next`:   "https://a/x?page=3",
		`<https://a/x?ids=1,2>; title="more"; rel="next last"`:               "https://a/x?ids=1,2",
		`</x?after=abc>;rel="NEXT"`:                                          "/x?after=abc",
		`<https://a/x?page=1>; rel="prev"`:                                   "",
		`<https://a/x?page=1>; rel="nextish"`:                                "",
		`https://a/x; rel="next"`:                                            "",
	} {
		if got, ok := relNext([]string{header}); got != want || ok != (want != "") {
			t.Errorf("relNext(%s) = %q, %t; want %q", header, got, ok, want)
		}
	}
}

// The next link echoes the query-auth key and the pinned value, as real APIs do.
func TestNextPageCarriesOnlyDeclaredArguments(t *testing.T) {
	const spec = `wrap ward mcp test {
    base-url "%URL%"
    auth query-param { param "key" { value literal "sekrit-value"; }; }
    can list thing {
        path "/things"
        query {
            field "cursor" type="string"
            field "page" type="integer"
            field "key" type="string"
        }
    }
}`
	upstream := httptest.NewServer(http.HandlerFunc(func(w http.ResponseWriter, r *http.Request) {
		if r.URL.Query().Get("cursor") == "" {
			w.Header().Set("Link", `<https://api.invalid/things?key=sekrit-value&cursor=abc%3D&page=2&other=z>; rel="next"`)
		}
		w.Header().Set("Content-Type", "application/json")
		_, _ = w.Write([]byte(`[]`))
	}))
	defer upstream.Close()
	ts, sessionID := serveSpec(t, strings.Replace(spec, "%URL%", upstream.URL, 1))

	first := callTool(t, ts, sessionID, "2", "list_thing", `{}`)
	encoded, _ := json.Marshal(first)
	for _, leak := range []string{"sekrit", "api.invalid", "other"} {
		if strings.Contains(string(encoded), leak) {
			t.Errorf("result carries %q: %s", leak, encoded)
		}
	}
	coverage := first["structuredContent"].(map[string]any)["coverage"].(map[string]any)
	next, _ := json.Marshal(coverage["next"])
	if string(next) != `{"arguments":{"cursor":"abc=","page":2}}` {
		t.Errorf("next = %s", next)
	}

	last := callTool(t, ts, sessionID, "3", "list_thing", `{"cursor":"abc="}`)
	if _, present := last["structuredContent"].(map[string]any)["coverage"].(map[string]any)["next"]; present {
		t.Error("a last page must not report a next one")
	}
}
