package mcpserver

import (
	"errors"
	"net/http"
	"net/http/httptest"
	"strings"
	"testing"
	"time"
)

func TestRetryAfterReadsSecondsAndDates(t *testing.T) {
	now := time.Date(2026, 12, 27, 5, 0, 0, 0, time.UTC)
	cases := map[string]time.Duration{
		"":     0,
		"3600": time.Hour,
		"-5":   0,
		"soon": 0,
		now.Add(90 * time.Second).Format(http.TimeFormat): 90 * time.Second,
		now.Add(-time.Minute).Format(http.TimeFormat):     0,
	}
	for header, want := range cases {
		h := http.Header{}
		if header != "" {
			h.Set("Retry-After", header)
		}
		if got := retryAfter(h, now); got != want {
			t.Errorf("Retry-After %q = %v, want %v", header, got, want)
		}
	}
}

// Linear sends a whole quota window (3600), which must not become the hold.
func TestLimitHoldIsCappedAndExpires(t *testing.T) {
	now := time.Date(2026, 12, 27, 5, 0, 0, 0, time.UTC)
	l := &upstreamLimit{now: func() time.Time { return now }}
	if l.refusal() != nil {
		t.Fatal("a fresh limit refused a call")
	}
	l.trip(time.Hour)
	err := l.refusal()
	if err == nil || !strings.Contains(err.Error(), "retry in about 30 s") || !strings.Contains(err.Error(), "asked for 3600 s") {
		t.Fatalf("refusal during the hold: %v", err)
	}
	now = now.Add(31 * time.Second)
	if l.refusal() != nil {
		t.Fatal("the hold outlived its cap")
	}
}

// The hold only ever extends, so a short 429 cannot cut a longer one short.
func TestLimitHoldOnlyExtends(t *testing.T) {
	now := time.Date(2026, 12, 27, 5, 0, 0, 0, time.UTC)
	l := &upstreamLimit{now: func() time.Time { return now }}
	l.trip(20 * time.Second)
	l.trip(2 * time.Second)
	if err := l.refusal(); err == nil || !strings.Contains(err.Error(), "retry in about 20 s") {
		t.Fatalf("a shorter 429 shortened the hold: %v", err)
	}
}

func TestExplainRewritesOnlyTheBare429(t *testing.T) {
	l := newUpstreamLimit()
	l.trip(10 * time.Second)
	other := errors.New("connection reset")
	if got := l.explain(other); got != other {
		t.Fatalf("an unrelated error was rewritten: %v", got)
	}
	bare := errors.New(`calling "tools/call": rejected by transport: sending "tools/call": Too Many Requests`)
	if got := l.explain(bare); !strings.Contains(got.Error(), "retry in about") {
		t.Fatalf("the 429 kept no hint: %v", got)
	}
	var none *upstreamLimit
	if none.refusal() != nil || none.explain(bare) != bare {
		t.Fatal("a nil limit changed behavior")
	}
}

// The transport trips the limit from a real 429 and still hands the response on.
func TestDiagnosticsTransportTripsOnA429(t *testing.T) {
	upstream := httptest.NewServer(http.HandlerFunc(func(w http.ResponseWriter, _ *http.Request) {
		w.Header().Set("Retry-After", "3600")
		http.Error(w, "rate limit exceeded", http.StatusTooManyRequests)
	}))
	defer upstream.Close()
	l := newUpstreamLimit()
	resp, err := withUpstreamDiagnostics(upstream.Client(), l).Get(upstream.URL)
	if err != nil {
		t.Fatal(err)
	}
	resp.Body.Close()
	if resp.StatusCode != http.StatusTooManyRequests {
		t.Fatalf("status %d", resp.StatusCode)
	}
	if err := l.refusal(); err == nil || !strings.Contains(err.Error(), "asked for 3600 s") {
		t.Fatalf("the 429 did not start a hold: %v", err)
	}
}
