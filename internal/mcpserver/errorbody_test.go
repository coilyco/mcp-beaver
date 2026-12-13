package mcpserver

import (
	"encoding/json"
	"net/http"
	"net/http/httptest"
	"strings"
	"testing"
)

// refusedCall drives one tool against an upstream answering 404 with body, through
// the real opcore runtime, so a change to umbra's error format fails here.
func refusedCall(t *testing.T, body string) string {
	t.Helper()
	upstream := httptest.NewServer(http.HandlerFunc(func(w http.ResponseWriter, _ *http.Request) {
		w.WriteHeader(http.StatusNotFound)
		_, _ = w.Write([]byte(body))
	}))
	t.Cleanup(upstream.Close)
	s, err := New("telegram", "telegram.mcp.kdl", []byte(telegramSpec(upstream.URL)))
	if err != nil {
		t.Fatalf("New: %v", err)
	}
	ts := httptest.NewServer(s.Handler())
	t.Cleanup(ts.Close)

	resp := postAPI(t, ts.Client(), ts.URL+"/api/create_message", "application/json", `{"text":"hi"}`)
	encoded, err := json.Marshal(decodeAPIResult(t, resp))
	if err != nil {
		t.Fatalf("marshal result: %v", err)
	}
	var decoded struct {
		Content []struct{ Text string } `json:"content"`
	}
	if err := json.Unmarshal(encoded, &decoded); err != nil || len(decoded.Content) == 0 {
		t.Fatalf("no error text in %s: %v", encoded, err)
	}
	return decoded.Content[0].Text
}

func TestRefusedCallCutsAnHTMLErrorPage(t *testing.T) {
	resetSecretPaths()
	t.Cleanup(resetSecretPaths)

	got := refusedCall(t, "<!doctype html><html>"+strings.Repeat("é", 8000)+"</html>")
	if len(got) >= 1024 {
		t.Errorf("error is %d bytes, want under 1 KB", len(got))
	}
	for _, want := range []string{"POST ", "/sendMessage -> 404 Not Found: <!doctype html>", "bytes of non-JSON body cut]"} {
		if !strings.Contains(got, want) {
			t.Errorf("error lacks %q: %s", want, got)
		}
	}
	if strings.ContainsRune(got, '�') {
		t.Errorf("the cut split a rune: %s", got)
	}
}

func TestRefusedCallKeepsAJSONErrorAndAShortBody(t *testing.T) {
	resetSecretPaths()
	t.Cleanup(resetSecretPaths)

	for name, body := range map[string]string{
		"long json":  `{"errors":["` + strings.Repeat("x", 2000) + `"]}`,
		"short text": "upstream is unhappy",
	} {
		if got := refusedCall(t, body); !strings.HasSuffix(got, "404 Not Found: "+body) {
			t.Errorf("%s: the body changed: %s", name, got)
		}
	}
}
