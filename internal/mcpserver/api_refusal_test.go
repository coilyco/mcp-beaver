package mcpserver

import (
	"net/http"
	"net/http/httptest"
	"sync/atomic"
	"testing"
)

// A rule's refusal is a 403 on /api and an allowed verb beside it is a 200. The
// MCP result is the same isError body either way, and no upstream is called.
func TestAPIAnswersAWithheldVerbWith403AndAnAllowedVerbWith200(t *testing.T) {
	t.Setenv("MCP_BEAVER_TEST_TOKEN", "api-test-token")
	var calls atomic.Int32
	upstream := httptest.NewServer(http.HandlerFunc(func(w http.ResponseWriter, _ *http.Request) {
		calls.Add(1)
		w.Header().Set("Content-Type", "application/json")
		_, _ = w.Write([]byte(`{"ok":true}`))
	}))
	defer upstream.Close()
	s, err := New("test", "test.mcp.kdl", []byte(`withhold "edit_issue-comment" {
    reason "Comment edits are withheld here for audit-trail integrity."
    alternative "create_thing"
}

`+roundTripSpec(upstream.URL)))
	if err != nil {
		t.Fatalf("New: %v", err)
	}
	ts := httptest.NewServer(s.Handler())
	defer ts.Close()

	allowed := postAPI(t, ts.Client(), ts.URL+"/api/get_thing", "application/json", `{"owner":"coilyco-flight-deck","id":"42"}`)
	if allowed.StatusCode != http.StatusOK {
		t.Fatalf("allowed verb status = %d, want 200; body = %v", allowed.StatusCode, decodeAPIResult(t, allowed))
	}
	before := calls.Load()

	refused := postAPI(t, ts.Client(), ts.URL+"/api/edit_issue-comment", "application/json", `{}`)
	if refused.StatusCode != http.StatusForbidden {
		t.Fatalf("withheld verb status = %d, want 403", refused.StatusCode)
	}
	body := decodeAPIResult(t, refused)
	structured, _ := body["structuredContent"].(map[string]any)
	if body["isError"] != true || structured["error"] != withheldErrorCode || structured["alternative"] != "create_thing" {
		t.Errorf("body = %v, want the unchanged isError result naming %s and its alternative", body, withheldErrorCode)
	}
	if calls.Load() != before {
		t.Errorf("upstream calls = %d after the refusal, want %d", calls.Load(), before)
	}
}

// A tool that fails is still a 502, so a client can tell a refusal from a break.
func TestAPIKeepsAToolFailureAt502(t *testing.T) {
	t.Setenv("MCP_BEAVER_TEST_TOKEN", "api-test-token")
	upstream := httptest.NewServer(http.HandlerFunc(func(w http.ResponseWriter, _ *http.Request) {
		http.Error(w, "boom", http.StatusInternalServerError)
	}))
	defer upstream.Close()
	s, err := New("test", "test.mcp.kdl", []byte(roundTripSpec(upstream.URL)))
	if err != nil {
		t.Fatalf("New: %v", err)
	}
	ts := httptest.NewServer(s.Handler())
	defer ts.Close()

	resp := postAPI(t, ts.Client(), ts.URL+"/api/get_thing", "application/json", `{"owner":"coilyco-flight-deck","id":"42"}`)
	if body := decodeAPIResult(t, resp); resp.StatusCode != http.StatusBadGateway || body["isError"] != true {
		t.Fatalf("status/body = %d %v, want 502 and isError=true", resp.StatusCode, body)
	}
}

func TestRefusalStatus(t *testing.T) {
	for rule, want := range map[string]int{
		"withheld":            http.StatusForbidden,
		"policy-denied":       http.StatusForbidden,
		"undeclared-arg":      http.StatusForbidden,
		"upstream-rate-limit": http.StatusTooManyRequests,
	} {
		if got := refusalStatus(rule); got != want {
			t.Errorf("refusalStatus(%q) = %d, want %d", rule, got, want)
		}
	}
}
