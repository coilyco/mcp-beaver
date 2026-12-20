package mcpserver

import (
	"net/http"
	"net/http/httptest"
	"strings"
	"testing"
)

// Numbers bound for the URL arrive in plain decimal with the caller's digits.
func TestNumericURLArgumentsKeepTheirDigits(t *testing.T) {
	const spec = `wrap ward mcp test {
    base-url "%URL%"
    auth none
    can get thing {
        path "/things/{id}"
        query {
            field "at" type="number"
            field "after" type="integer"
            array "ids" items="integer"
        }
    }
}`
	for name, tc := range map[string]struct{ args, want string }{
		"large path id":  {`{"id":50651822449}`, "/things/50651822449"},
		"past 2^53":      {`{"id":1234567890123456789,"after":1234567890123456789}`, "/things/1234567890123456789?after=1234567890123456789"},
		"fraction":       {`{"id":1,"at":1700000060.5}`, "/things/1?at=1700000060.5"},
		"float spelling": {`{"id":1,"after":10.0}`, "/things/1?after=10"},
		"array":          {`{"id":1,"ids":[1234567890123456789,2]}`, "/things/1?ids=1234567890123456789&ids=2"},
	} {
		t.Run(name, func(t *testing.T) {
			got := make(chan string, 1)
			upstream := httptest.NewServer(http.HandlerFunc(func(w http.ResponseWriter, r *http.Request) {
				got <- r.URL.RequestURI()
				w.Header().Set("Content-Type", "application/json")
				_, _ = w.Write([]byte(`{}`))
			}))
			defer upstream.Close()
			s, err := New("test", "test.mcp.kdl", []byte(strings.Replace(spec, "%URL%", upstream.URL, 1)))
			if err != nil {
				t.Fatalf("New: %v", err)
			}
			ts := httptest.NewServer(s.Handler())
			defer ts.Close()
			resp := postToServer(t, ts.Client(), ts.URL+"/mcp", "",
				`{"jsonrpc":"2.0","id":1,"method":"tools/call","params":{"name":"get_thing","arguments":`+tc.args+`}}`)
			_ = resp.Body.Close()
			select {
			case uri := <-got:
				if uri != tc.want {
					t.Errorf("upstream request = %s, want %s", uri, tc.want)
				}
			default:
				t.Errorf("upstream was not called for %s", tc.args)
			}
		})
	}
}
