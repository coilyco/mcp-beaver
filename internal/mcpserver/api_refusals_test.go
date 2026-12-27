package mcpserver

import (
	"context"
	"encoding/base64"
	"encoding/json"
	"net/http"
	"net/http/httptest"
	"strings"
	"testing"

	"github.com/modelcontextprotocol/go-sdk/mcp"
)

func apiStatus(t *testing.T, ts *httptest.Server, tool, body string) int {
	t.Helper()
	resp := postAPI(t, ts.Client(), ts.URL+"/api/"+tool, "application/json", body)
	defer resp.Body.Close()
	return resp.StatusCode
}

func TestAPIAnswersABlankArgumentWith403AndARealWriteWith200(t *testing.T) {
	upstream, writes := writeCountingUpstream(t)
	ts, _ := serveSpec(t, cachedSpec(upstream.URL, `reject-empty-argument "create_thing" field="title"`))

	if got := apiStatus(t, ts, "create_thing", `{"title":"ramen"}`); got != http.StatusOK {
		t.Fatalf("a real write status = %d, want 200", got)
	}
	if got := apiStatus(t, ts, "create_thing", `{"title":""}`); got != http.StatusForbidden {
		t.Fatalf("a blank write status = %d, want 403", got)
	}
	if got := writes.Load(); got != 1 {
		t.Errorf("upstream writes = %d, want 1: only the real write", got)
	}
}

// The call ran and the answer was discarded, so it is not a refusal of the request.
func TestAPIKeepsAnEmptyAnswerAt502(t *testing.T) {
	upstream := bodyUpstream(t, `{}`)
	ts, _ := serveSpec(t, cachedSpec(upstream.URL, `reject-empty "get_thing"`))

	if got := apiStatus(t, ts, "get_thing", `{"id":"42"}`); got != http.StatusBadGateway {
		t.Fatalf("an empty answer status = %d, want 502", got)
	}
}

func TestAPIAnswersAMissingRequiredHeaderWith403(t *testing.T) {
	var rec originRecorder
	upstream := rec.server(t)
	ts := forwardServer(t, upstream.URL, `forward-header "x-agent-origin" required=#true`)

	if got := apiStatus(t, ts, "get_thing", `{"id":"1"}`); got != http.StatusForbidden {
		t.Fatalf("a call without the header status = %d, want 403", got)
	}
	req, err := http.NewRequestWithContext(context.Background(), http.MethodPost, ts.URL+"/api/get_thing", strings.NewReader(`{"id":"1"}`))
	if err != nil {
		t.Fatal(err)
	}
	req.Header.Set("Content-Type", "application/json")
	req.Header.Set("X-Agent-Origin", "eng-platform/beetle-ox:fixture")
	resp, err := ts.Client().Do(req)
	if err != nil {
		t.Fatal(err)
	}
	resp.Body.Close()
	if resp.StatusCode != http.StatusOK {
		t.Fatalf("a call with the header status = %d, want 200", resp.StatusCode)
	}
}

func TestAPIAnswersAPinOverrideWith403AndTheMatchingValueWith200(t *testing.T) {
	pins := []ArgPin{{Tool: "browse", Arg: "scope", Provider: literalProvider, Source: "sirens-deep"}}
	ts, done := pinnedProxy(t, pins)
	defer done()

	if got := apiStatus(t, ts, "browse", `{"q":"ramen","scope":"sirens-deep"}`); got != http.StatusOK {
		t.Fatalf("the pinned value status = %d, want 200", got)
	}
	if got := apiStatus(t, ts, "browse", `{"q":"ramen","scope":"kube-system"}`); got != http.StatusForbidden {
		t.Fatalf("an override status = %d, want 403", got)
	}
}

// A call the S3 policy refuses marks itself refused, and malformed base64 is
// bad input rather than a rule, so it does not.
func TestS3PolicyRefusalsAreMarkedAndBadInputIsNot(t *testing.T) {
	policy := testS3Policy()
	put := func(key, b64, ctype string) (*mcp.CallToolResult, bool) {
		args, err := json.Marshal(map[string]string{"key": key, "content_base64": b64, "content_type": ctype})
		if err != nil {
			t.Fatal(err)
		}
		ctx, mark := withRefusalMark(context.Background())
		res, err := s3PutHandler(&fakeS3{}, policy)(ctx, &mcp.CallToolRequest{Params: &mcp.CallToolParamsRaw{Arguments: args}})
		if err != nil {
			t.Fatal(err)
		}
		_, refused := mark.refused()
		return res, refused
	}
	small := base64.StdEncoding.EncodeToString([]byte("hello"))
	big := base64.StdEncoding.EncodeToString([]byte(strings.Repeat("x", 64)))
	for name, c := range map[string]struct{ key, b64, ctype string }{
		"content type": {"note.html", small, "text/html"},
		"size cap":     {"big.png", big, "image/png"},
		"empty object": {"empty.png", "", "image/png"},
		"key rule":     {"/abs.png", small, "image/png"},
	} {
		if res, refused := put(c.key, c.b64, c.ctype); !res.IsError || !refused {
			t.Errorf("%s: isError=%v refused=%v, want both true", name, res.IsError, refused)
		}
	}
	if res, refused := put("bad.png", "not!base64!", "image/png"); !res.IsError || refused {
		t.Errorf("malformed base64: isError=%v refused=%v, want an error that is not a refusal", res.IsError, refused)
	}
}
