package llm

// Error classification (F1 / P0-2). Everything the chat path can fail on is
// funneled through two typed shapes so callers can decide — without string
// matching — between "retry with backoff", "compact the thread and retry",
// and "give up":
//
//   - APIError: a non-2xx HTTP response (Status > 0) or a transport-level
//     failure before any response (Status == 0). Carries the parsed
//     Retry-After, a Retryable flag, and Kind for context-length 400s.
//   - ErrTruncatedStream: the SSE stream ended before proving completion
//     (see llm.go's stream goroutine). Always retryable.
//
// Callers use the errors.As-based helpers below; nothing outside this
// package should inspect APIError fields directly.

import (
	"errors"
	"fmt"
	"net/http"
	"strconv"
	"strings"
	"time"
)

// ErrTruncatedStream marks a stream that ended without proof of completion:
// a read error, a connection cut, or EOF before the `data: [DONE]`
// sentinel (P0-5). Anything streamed before it is partial and must not be
// treated as a final answer. It is retryable — see IsRetryable.
var ErrTruncatedStream = errors.New("llm: truncated stream")

// ErrorKind distinguishes the one non-obvious recoverable failure: a
// request that no longer fits the model's context window and needs the
// *caller* to shrink the conversation (compaction) before retrying.
type ErrorKind uint8

const (
	// KindUnknown is any failure without a more specific classification.
	KindUnknown ErrorKind = iota
	// KindContextLength is a 400 whose body says the prompt exceeds the
	// model's context window. Retryable only after the caller compacts.
	KindContextLength
)

// APIError is the typed error for chat-completion failures. Error() keeps
// the pre-classification wording ("LLM returned status …: body") so logs
// and UI strings stay recognizable.
type APIError struct {
	// Status is the HTTP status; 0 for transport failures (connection
	// refused/reset, idle-watchdog abort) that never got a response.
	Status int
	// RetryAfter is the server's Retry-After, parsed from the header
	// (both seconds and HTTP-date forms). 0 when absent or unparseable.
	RetryAfter time.Duration
	// Retryable reports whether an identical request may succeed later:
	// 408/429/5xx, and transport failures. Terminal statuses (401/403 and
	// other 4xx) and context-length 400s are not retryable as-is.
	Retryable bool
	// Kind flags context-length-exceeded responses (see ErrorKind).
	Kind ErrorKind
	// Msg is the (truncated) response body or transport message.
	Msg string
}

func (e *APIError) Error() string {
	if e.Status > 0 {
		msg := fmt.Sprintf("LLM returned status %d", e.Status)
		if e.Msg != "" {
			msg += ": " + e.Msg
		}
		return msg
	}
	if e.Msg != "" {
		return e.Msg
	}
	return "LLM request failed"
}

// maxErrorBody bounds how much of a response body is kept for logs and
// error strings — a non-2xx body is diagnostic, not payload.
const maxErrorBody = 1024

// classifyResponse builds the APIError for a non-2xx chat response.
// Classification table (P0-2):
//
//	408, 429, 5xx  → Retryable (Retry-After honored when present)
//	400 + body indicating context-length exceeded → Kind=KindContextLength
//	401, 403       → terminal
//	other 4xx      → terminal
func classifyResponse(status int, header http.Header, body []byte) *APIError {
	msg := strings.TrimSpace(string(body))
	e := &APIError{Status: status}
	switch {
	case status == http.StatusRequestTimeout ||
		status == http.StatusTooManyRequests ||
		status >= 500:
		e.Retryable = true
		e.RetryAfter = parseRetryAfter(header, time.Now())
	case status == http.StatusBadRequest && looksLikeContextLength(msg):
		e.Kind = KindContextLength
	}
	// Keep the body for diagnosis, but bounded.
	if len(msg) > maxErrorBody {
		msg = msg[:maxErrorBody] + "…"
	}
	e.Msg = msg
	return e
}

// transportError builds the APIError for a failure with no HTTP response
// (connect refused/reset, idle-watchdog abort). Transport failures are
// transient by nature → retryable. Callers must check ctx themselves for
// cancellation — a canceled context is not an API failure.
func transportError(err error) *APIError {
	return &APIError{
		Retryable: true,
		Msg:       fmt.Sprintf("LLM request failed: %v", err),
	}
}

// contextLengthMarkers are case-insensitive substrings that identify a
// context-length-exceeded 400 across the upstreams OpenAI-compatible
// servers proxy (OpenAI error codes, Anthropic/llama.cpp phrasings).
var contextLengthMarkers = []string{
	"context_length_exceeded",
	"context length exceeded",
	"maximum context length",
	"max context length",
	"context length",
	"context window",
	"prompt is too long",
	"prompt too long",
	"input is too long",
	"too many tokens",
	"maximum context",
}

func looksLikeContextLength(body string) bool {
	lower := strings.ToLower(body)
	for _, m := range contextLengthMarkers {
		if strings.Contains(lower, m) {
			return true
		}
	}
	return false
}

// parseRetryAfter parses the Retry-After header in both RFC forms: delta
// seconds ("120") and HTTP-date ("Wed, 21 Oct 2026 07:28:00 GMT"). Returns
// 0 for an absent, unparseable, or already-past value (retry now).
func parseRetryAfter(h http.Header, now time.Time) time.Duration {
	v := strings.TrimSpace(h.Get("Retry-After"))
	if v == "" {
		return 0
	}
	if secs, err := strconv.Atoi(v); err == nil {
		if secs <= 0 {
			return 0
		}
		return time.Duration(secs) * time.Second
	}
	if t, err := http.ParseTime(v); err == nil {
		if d := t.Sub(now); d > 0 {
			return d
		}
		return 0
	}
	return 0
}

// IsRetryable reports whether retrying the same request may succeed:
// transport failures, 408/429/5xx, and truncated streams. Terminal
// statuses, context-length errors (compact first), and caller
// cancellation are not retryable.
func IsRetryable(err error) bool {
	if errors.Is(err, ErrTruncatedStream) {
		return true
	}
	var api *APIError
	return errors.As(err, &api) && api.Retryable
}

// IsContextLength reports whether err is a context-length-exceeded
// response: the caller should force a compaction and retry (P0-2).
func IsContextLength(err error) bool {
	var api *APIError
	return errors.As(err, &api) && api.Kind == KindContextLength
}

// RetryAfter returns the server-imposed wait before a retry, or 0 when the
// error carries none. Callers cap it before sleeping.
func RetryAfter(err error) time.Duration {
	var api *APIError
	if errors.As(err, &api) {
		return api.RetryAfter
	}
	return 0
}
