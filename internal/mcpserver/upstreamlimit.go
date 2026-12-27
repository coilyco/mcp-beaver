package mcpserver

import (
	"fmt"
	"net/http"
	"strconv"
	"strings"
	"sync"
	"time"
)

// maxLimitHold bounds how long a 429 keeps the proxy from asking again. An
// upstream's Retry-After can be a whole quota window (Linear sends 3600), and
// holding that long would refuse calls after the quota came back.
const maxLimitHold = 30 * time.Second

// upstreamLimit remembers that the upstream answered 429, so a tool call inside
// the hold fails at once with a retry hint and sends nothing upstream. The SDK
// reports a 429 as the bare words "Too Many Requests" and drops the body and
// every header, so the hint is made here, where Retry-After is still visible.
type upstreamLimit struct {
	mu    sync.Mutex
	until time.Time
	said  time.Duration
	now   func() time.Time
}

func newUpstreamLimit() *upstreamLimit { return &upstreamLimit{now: time.Now} }

// trip starts a hold from the upstream's Retry-After, capped at maxLimitHold.
func (l *upstreamLimit) trip(retryAfter time.Duration) {
	hold := retryAfter
	if hold <= 0 {
		hold = 5 * time.Second
	}
	if hold > maxLimitHold {
		hold = maxLimitHold
	}
	l.mu.Lock()
	defer l.mu.Unlock()
	if until := l.now().Add(hold); until.After(l.until) {
		l.until, l.said = until, retryAfter
	}
}

// refusal is the tool error for a call made inside the hold, nil outside it.
func (l *upstreamLimit) refusal() error {
	if l == nil {
		return nil
	}
	l.mu.Lock()
	defer l.mu.Unlock()
	left := l.until.Sub(l.now())
	if left <= 0 {
		return nil
	}
	return limitError(left, l.said)
}

// explain turns the SDK's bare 429 error into the hint, and leaves any other
// error alone. The hold is looked up after the call, so a 429 that raced
// another caller's still reads as one.
func (l *upstreamLimit) explain(err error) error {
	if l == nil || err == nil || !strings.Contains(err.Error(), http.StatusText(http.StatusTooManyRequests)) {
		return err
	}
	l.mu.Lock()
	left, said := l.until.Sub(l.now()), l.said
	l.mu.Unlock()
	if left <= 0 {
		left = time.Second
	}
	return limitError(left, said)
}

func limitError(left, said time.Duration) error {
	msg := fmt.Sprintf("the upstream rate limit is exhausted, retry in about %d s", int(left.Seconds()+0.5))
	if said > 0 {
		msg += fmt.Sprintf(" (the upstream asked for %d s, and this proxy asks again sooner)", int(said.Seconds()))
	}
	return fmt.Errorf("%s", msg)
}

// retryAfter reads the header as seconds or an HTTP date, zero when absent or
// unreadable.
func retryAfter(h http.Header, now time.Time) time.Duration {
	v := strings.TrimSpace(h.Get("Retry-After"))
	if v == "" {
		return 0
	}
	if secs, err := strconv.Atoi(v); err == nil && secs > 0 {
		return time.Duration(secs) * time.Second
	}
	if when, err := http.ParseTime(v); err == nil && when.After(now) {
		return when.Sub(now)
	}
	return 0
}
