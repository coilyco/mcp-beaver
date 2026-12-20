package mcpserver

import (
	"net/http"
	"net/http/httptest"
	"testing"
)

// A numeric path argument reaches the URL with the digits the caller sent.
func TestNumericPathArgumentKeepsItsDigits(t *testing.T) {
	t.Setenv("MCP_BEAVER_TEST_TOKEN", "x")
	for _, sent := range []string{"50651822449", "1234567890123456789"} {
		got := make(chan string, 1)
		upstream := httptest.NewServer(http.HandlerFunc(func(w http.ResponseWriter, r *http.Request) {
			got <- r.URL.EscapedPath()
			w.Header().Set("Content-Type", "application/json")
			_, _ = w.Write([]byte(`{}`))
		}))
		s, err := New("test", "test.mcp.kdl", []byte(roundTripSpec(upstream.URL)))
		if err != nil {
			t.Fatalf("New: %v", err)
		}
		ts := httptest.NewServer(s.Handler())
		resp := postToServer(t, ts.Client(), ts.URL+"/mcp", "", `{"jsonrpc":"2.0","id":1,"method":"tools/call",`+
			`"params":{"name":"get_thing","arguments":{"owner":"coilyco-a","id":`+sent+`}}}`)
		_ = resp.Body.Close()
		select {
		case path := <-got:
			if want := "/owners/coilyco-a/things/" + sent; path != want {
				t.Errorf("upstream path = %s, want %s", path, want)
			}
		default:
			t.Errorf("upstream was not called for id %s", sent)
		}
		ts.Close()
		upstream.Close()
	}
}
