package llm

import (
	"context"
	"errors"
	"fmt"
	"net/http"
	"strings"
	"testing"
	"time"
)

// P0-2: the classification table. A caller must be able to decide between
// "retry", "compact then retry", and "give up" from the typed error alone.
func TestClassifyResponse(t *testing.T) {
	cases := []struct {
		name       string
		status     int
		header     http.Header
		body       string
		retryable  bool
		kind       ErrorKind
		retryAfter time.Duration
	}{
		{
			name: "5xx is retryable", status: http.StatusInternalServerError,
			body: "upstream exploded", retryable: true,
		},
		{
			name: "429 is retryable", status: http.StatusTooManyRequests,
			body: "slow down", retryable: true,
		},
		{
			name: "408 is retryable", status: http.StatusRequestTimeout,
			body: "timeout", retryable: true,
		},
		{
			name: "429 with Retry-After seconds", status: http.StatusTooManyRequests,
			header: http.Header{"Retry-After": []string{"7"}},
			body:   "slow down", retryable: true, retryAfter: 7 * time.Second,
		},
		{
			name: "503 with Retry-After date", status: http.StatusServiceUnavailable,
			header: http.Header{"Retry-After": []string{time.Now().UTC().Add(90 * time.Second).Format(http.TimeFormat)}},
			body:   "maintenance", retryable: true, retryAfter: 90 * time.Second,
		},
		{
			name: "401 is terminal", status: http.StatusUnauthorized,
			body: "bad key", retryable: false,
		},
		{
			name: "403 is terminal", status: http.StatusForbidden,
			body: "forbidden", retryable: false,
		},
		{
			name: "404 is terminal", status: http.StatusNotFound,
			body: "no route", retryable: false,
		},
		{
			name: "context-length 400", status: http.StatusBadRequest,
			body:      `{"error":{"message":"maximum context length of 8192 tokens exceeded"}}`,
			retryable: false, kind: KindContextLength,
		},
		{
			name: "plain 400 is terminal", status: http.StatusBadRequest,
			body: "malformed request", retryable: false, kind: KindUnknown,
		},
	}
	for _, tc := range cases {
		t.Run(tc.name, func(t *testing.T) {
			e := classifyResponse(tc.status, tc.header, []byte(tc.body))
			if e.Retryable != tc.retryable {
				t.Errorf("Retryable = %v, want %v", e.Retryable, tc.retryable)
			}
			if e.Kind != tc.kind {
				t.Errorf("Kind = %v, want %v", e.Kind, tc.kind)
			}
			if tc.retryAfter != 0 {
				// HTTP-date parsing has 1s granularity; allow slack.
				if d := e.RetryAfter - tc.retryAfter; d > time.Second || d < -time.Second {
					t.Errorf("RetryAfter = %v, want ~%v", e.RetryAfter, tc.retryAfter)
				}
			} else if e.RetryAfter != 0 {
				t.Errorf("RetryAfter = %v, want 0", e.RetryAfter)
			}
			if e.Status != tc.status {
				t.Errorf("Status = %d, want %d", e.Status, tc.status)
			}
		})
	}
}

// Error() keeps the pre-classification wording so logs and UI strings stay
// recognizable across the F1 change.
func TestAPIErrorWording(t *testing.T) {
	e := &APIError{Status: 500, Msg: "upstream exploded"}
	if got := e.Error(); got != "LLM returned status 500: upstream exploded" {
		t.Errorf("Error() = %q", got)
	}
	// Transport failures have no status: the message stands alone.
	tr := transportError(errors.New("connection reset"))
	if got := tr.Error(); !strings.Contains(got, "connection reset") {
		t.Errorf("transport Error() = %q, want the cause", got)
	}
	if !tr.Retryable || tr.Status != 0 {
		t.Errorf("transport error = %+v, want retryable with Status 0", tr)
	}
}

// The error body is diagnostic, not payload: bounded so a hostile upstream
// cannot bloat logs with a megabyte response.
func TestClassifyResponseBoundsBody(t *testing.T) {
	body := strings.Repeat("x", maxErrorBody*8)
	e := classifyResponse(http.StatusInternalServerError, nil, []byte(body))
	if len(e.Msg) > maxErrorBody+len("…") { // + ellipsis (3 bytes UTF-8)
		t.Errorf("Msg len = %d, want <= %d", len(e.Msg), maxErrorBody+len("…"))
	}
}

func TestParseRetryAfter(t *testing.T) {
	now := time.Date(2026, 6, 1, 12, 0, 0, 0, time.UTC)
	cases := []struct {
		name, value string
		want        time.Duration
	}{
		{"seconds", "42", 42 * time.Second},
		{"zero", "0", 0},
		{"negative", "-5", 0},
		{"absent", "", 0},
		{"garbage", "soon", 0},
		{"future date", now.Add(2 * time.Minute).Format(http.TimeFormat), 2 * time.Minute},
		{"past date", now.Add(-2 * time.Minute).Format(http.TimeFormat), 0},
	}
	for _, tc := range cases {
		t.Run(tc.name, func(t *testing.T) {
			h := http.Header{}
			if tc.value != "" {
				h.Set("Retry-After", tc.value)
			}
			got := parseRetryAfter(h, now)
			if d := got - tc.want; d > time.Second || d < -time.Second {
				t.Errorf("parseRetryAfter(%q) = %v, want %v", tc.value, got, tc.want)
			}
		})
	}
}

// The helpers are the caller's only interface (errors.As-based, wrapped
// errors included); APIError fields are private contract.
func TestErrorHelpers(t *testing.T) {
	retryable := &APIError{Status: 503, Retryable: true, RetryAfter: 3 * time.Second}
	terminal := &APIError{Status: 401}
	contextLen := &APIError{Status: 400, Kind: KindContextLength}
	wrapped := fmt.Errorf("chat failed: %w", retryable)

	if !IsRetryable(retryable) || !IsRetryable(wrapped) {
		t.Error("503 (wrapped) must be retryable")
	}
	if !IsRetryable(fmt.Errorf("cut: %w", ErrTruncatedStream)) {
		t.Error("truncated stream must be retryable")
	}
	if IsRetryable(terminal) {
		t.Error("401 must not be retryable")
	}
	if IsRetryable(contextLen) {
		t.Error("context-length must not be retryable as-is (compact first)")
	}
	if IsRetryable(context.Canceled) || IsRetryable(errors.New("boom")) {
		t.Error("cancellation and unknown errors must not be retryable")
	}

	if !IsContextLength(contextLen) || !IsContextLength(fmt.Errorf("chat: %w", contextLen)) {
		t.Error("context-length error must be detected (wrapped included)")
	}
	if IsContextLength(retryable) || IsContextLength(terminal) {
		t.Error("non-context-length errors must not report as context-length")
	}

	if got := RetryAfter(wrapped); got != 3*time.Second {
		t.Errorf("RetryAfter(wrapped) = %v, want 3s", got)
	}
	if got := RetryAfter(terminal); got != 0 {
		t.Errorf("RetryAfter(terminal) = %v, want 0", got)
	}
	if got := RetryAfter(errors.New("plain")); got != 0 {
		t.Errorf("RetryAfter(plain) = %v, want 0", got)
	}
}

// P0-5: stream termination is decided in one place. A completed [DONE]
// stream proves success; anything else is truncation — except a caller
// cancel, which the caller already knows about.
func TestStreamTerminationError(t *testing.T) {
	canceled, cancel := context.WithCancel(context.Background())
	cancel()

	cases := []struct {
		name       string
		ctx        context.Context
		scanErr    error
		sawDone    bool
		permissive bool
		wantErr    bool
	}{
		{name: "done", ctx: context.Background(), sawDone: true},
		{name: "permissive allows missing done", ctx: context.Background(), permissive: true},
		{
			name: "strict requires done", ctx: context.Background(),
			wantErr: true,
		},
		{
			name: "scan error is truncation", ctx: context.Background(),
			scanErr: errors.New("connection reset"), wantErr: true,
		},
		{
			name: "caller cancel is not truncation", ctx: canceled,
			scanErr: errors.New("context canceled"), sawDone: false, wantErr: false,
		},
		{
			name: "cancel wins over completed stream", ctx: canceled,
			sawDone: true, wantErr: false,
		},
	}
	for _, tc := range cases {
		t.Run(tc.name, func(t *testing.T) {
			err := streamTerminationError(tc.ctx, tc.scanErr, tc.sawDone, tc.permissive)
			if tc.wantErr {
				if !errors.Is(err, ErrTruncatedStream) {
					t.Fatalf("err = %v, want ErrTruncatedStream", err)
				}
			} else if err != nil {
				t.Fatalf("err = %v, want nil", err)
			}
		})
	}
}
