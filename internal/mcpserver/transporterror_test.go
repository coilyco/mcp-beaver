package mcpserver

import (
	"io"
	"net/http"
	"net/http/httptest"
	"strings"
	"testing"
)

// A request that never lands must not hand its query string back to the caller.
func TestTransportErrorReplyCarriesNoQuery(t *testing.T) {
	t.Setenv("MCP_BEAVER_TEST_KEY", "key-that-must-stay")
	dead := httptest.NewServer(http.NotFoundHandler())
	dead.Close()
	s, err := New("test", "test.mcp.kdl", []byte(`wrap ward mcp test {
    base-url "`+dead.URL+`"
    auth query-param {
        param "key" { value env "MCP_BEAVER_TEST_KEY"; }
    }
    can list things {
        path "/things"
    }
}`))
	if err != nil {
		t.Fatalf("New: %v", err)
	}
	ts := httptest.NewServer(s.Handler())
	defer ts.Close()
	resp := postToServer(t, ts.Client(), ts.URL+"/mcp", "",
		`{"jsonrpc":"2.0","id":1,"method":"tools/call","params":{"name":"list_things","arguments":{}}}`)
	defer func() { _ = resp.Body.Close() }()
	body, err := io.ReadAll(resp.Body)
	if err != nil {
		t.Fatalf("read reply: %v", err)
	}
	reply := string(body)
	if strings.Contains(reply, "key-that-must-stay") {
		t.Fatalf("reply carries the query credential: %s", reply)
	}
	if !strings.Contains(reply, "connection refused") || !strings.Contains(reply, "/things?") {
		t.Fatalf("reply lost the path or the cause: %s", reply)
	}
}
