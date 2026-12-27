package pullcore

import (
	"bytes"
	"strings"
	"testing"
)

// An upstream that annotates a tool without saying readOnlyHint has declared
// nothing about reads, and the SDK's typed view cannot say so.
func TestRawHintsTellSilentFromFalse(t *testing.T) {
	sse := "event: message\ndata: {\"jsonrpc\":\"2.0\",\"id\":2,\"result\":{\"tools\":[" +
		"{\"name\":\"a\",\"annotations\":{\"title\":\"A\"}}," +
		"{\"name\":\"b\",\"annotations\":{\"readOnlyHint\":false}}," +
		"{\"name\":\"c\",\"annotations\":{\"readOnlyHint\":true}}," +
		"{\"name\":\"d\"}]}}\n\n"
	capture := &rawToolsCapture{raw: []*bytes.Buffer{bytes.NewBufferString(sse)}}
	hints := capture.readOnlyHints()
	if hints["a"] != nil || hints["d"] != nil {
		t.Fatalf("a and d declared nothing: %v %v", hints["a"], hints["d"])
	}
	if hints["b"] == nil || *hints["b"] || hints["c"] == nil || !*hints["c"] {
		t.Fatalf("b/c = %v %v", hints["b"], hints["c"])
	}
	if got := len(jsonRPCMessages([]byte(`{"jsonrpc":"2.0","id":1,"result":{}}`))); got != 1 {
		t.Fatalf("plain JSON body split into %d messages", got)
	}
}

func TestKDLQuoteEscapes(t *testing.T) {
	if got := KDLQuote("a \"b\"\\c\nd"); got != `"a \"b\"\\c\nd"` {
		t.Fatalf("KDLQuote = %s", got)
	}
	if got := instructionsText(strings.Repeat("word ", 200)); len(got) > maxPulledInstructions+3 || !strings.HasSuffix(got, "...") {
		t.Fatalf("instructionsText did not cut: %d chars", len(got))
	}
}
