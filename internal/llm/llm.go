package llm

import (
	"bufio"
	"bytes"
	"context"
	"encoding/json"
	"fmt"
	"io"
	"net"
	"net/http"
	"strings"
	"sync"
	"time"

	"simplgent/internal/tools"
)

// Timeout policy (F2 / P0-3). Two layers with deliberately different scales:
//
//   - idleTimeout (per request, default 60s): the primary stall defense.
//     A watchdog cancels the request context when no bytes arrive for the
//     window — from request start (first-byte deadline) through every chunk
//     read afterwards (the deadline resets per read; it is not a cap on
//     generation time). A server that accepts the connection and then goes
//     quiet can no longer hang the caller, while a long generation with a
//     steady token stream is never cut off.
//   - Client.Timeout (default 30m): a transport-level safety net bounding
//     the *entire* exchange including body reads. It fires only in
//     pathological cases (e.g. a server dripping one chunk just inside the
//     idle window forever). It is intentionally generous: Timeout is a
//     total cap, so a tighter value such as 5m would kill legitimate long
//     streaming generations mid-answer. When it does fire, the body read
//     fails and the stream closes — truncation handling is F5's concern.
const (
	// defaultClientTimeout bounds a whole HTTP exchange (headers + body).
	defaultClientTimeout = 30 * time.Minute
	// defaultStreamIdleTimeout is the no-bytes window — to first byte and
	// between chunks — before ChatStream's watchdog aborts the request.
	defaultStreamIdleTimeout = 60 * time.Second
	// defaultModelsTimeout bounds the /v1/models context-window lookup so
	// a hung endpoint cannot park a turn (it previously had no ctx at all).
	defaultModelsTimeout = 10 * time.Second
)

// Client communicates with simpllm over a Unix socket.
type Client struct {
	socketPath string
	client     *http.Client
	// AllowMissingDone relaxes strict SSE termination checking (P0-5).
	// Default false = strict: a stream that ends without the
	// `data: [DONE]` sentinel is reported as ErrTruncatedStream instead of
	// being accepted as a complete answer. The target here is OpenAI-style
	// SSE (simpllm), which always sends [DONE], so strict is the default;
	// set this only for a provider that legitimately terminates without
	// the sentinel. Read errors are truncation regardless of this flag.
	AllowMissingDone bool
	// idleTimeout is ChatStream's no-bytes watchdog window
	// (defaultStreamIdleTimeout; overridable in tests).
	idleTimeout time.Duration
	// contextWindowCache stores per-model context window sizes fetched from
	// simpllm's /v1/models endpoint. Key is the model name. Guarded by
	// contextWindowMu since child threads call the client concurrently.
	contextWindowMu    sync.Mutex
	contextWindowCache map[string]int
}

type Message struct {
	Role       string     `json:"role"`
	Content    string     `json:"-"`
	ToolCalls  []ToolCall `json:"tool_calls,omitempty"`
	ToolCallID string     `json:"tool_call_id,omitempty"`
}

func (m Message) MarshalJSON() ([]byte, error) {
	type msg struct {
		Role       string     `json:"role"`
		Content    any        `json:"content"`
		ToolCalls  []ToolCall `json:"tool_calls,omitempty"`
		ToolCallID string     `json:"tool_call_id,omitempty"`
	}
	v := msg{
		Role:       m.Role,
		ToolCalls:  m.ToolCalls,
		ToolCallID: m.ToolCallID,
	}
	if len(m.ToolCalls) > 0 && m.Content == "" {
		v.Content = nil
	} else {
		v.Content = m.Content
	}
	return json.Marshal(v)
}

type ToolCall struct {
	ID       string       `json:"id"`
	Type     string       `json:"type"`
	Function FunctionCall `json:"function"`
}

type FunctionCall struct {
	Name      string `json:"name"`
	Arguments string `json:"arguments"`
}

// ChatOption adjusts a ChatStream request without changing its signature.
type chatRequest struct {
	Model         string                 `json:"model"`
	Messages      []Message              `json:"messages"`
	Tools         []tools.ToolDefinition `json:"tools,omitempty"`
	Stream        bool                   `json:"stream"`
	StreamOptions *streamOptions         `json:"stream_options,omitempty"`
	MaxTokens     *int                   `json:"max_tokens,omitempty"`

	ReasoningEffort string `json:"reasoning_effort,omitempty"`
}

// ChatOption mutates a request before it is marshalled. Options keep the
// ChatStream signature stable as rare knobs (like a completion cap for
// short, single-shot calls) arrive.
type ChatOption func(*chatRequest)

// WithMaxTokens caps the completion at n tokens. Used by callers that want a
// bounded answer (e.g. a thread title) and must not pay for a full-length
// generation. n <= 0 leaves the server's default.
func WithMaxTokens(n int) ChatOption {
	return func(r *chatRequest) {
		if n > 0 {
			r.MaxTokens = &n
		}
	}
}

type streamOptions struct {
	IncludeUsage bool `json:"include_usage"`
}

type StreamChunk struct {
	Choices []StreamChoice `json:"choices"`
	Usage   *Usage         `json:"usage,omitempty"`
	// Err is a terminal error marker (P0-5): when non-nil the chunk carries
	// no content, arrives as the last chunk before the channel closes, and
	// means everything streamed so far is partial — the caller must not
	// treat it as a final answer. It is the only way a stream reports
	// failure after ChatStream has already returned a channel.
	Err error `json:"-"`
}

type Usage struct {
	PromptTokens     int `json:"prompt_tokens"`
	CompletionTokens int `json:"completion_tokens"`
	TotalTokens      int `json:"total_tokens"`
}

type StreamChoice struct {
	Delta        StreamDelta `json:"delta"`
	FinishReason string      `json:"finish_reason"`
}

type StreamDelta struct {
	Role      string           `json:"role,omitempty"`
	Content   string           `json:"content,omitempty"`
	ToolCalls []StreamToolCall `json:"tool_calls,omitempty"`

	// ReasoningContent is the model's thinking, streamed before its answer.
	// Reasoning is the same under the name some servers use instead.
	ReasoningContent string `json:"reasoning_content,omitempty"`
	Reasoning        string `json:"reasoning,omitempty"`
}

// Thinking returns the delta's thinking text under either field name.
func (d StreamDelta) Thinking() string {
	return d.ReasoningContent + d.Reasoning
}

type StreamToolCall struct {
	Index    int          `json:"index"`
	ID       string       `json:"id,omitempty"`
	Type     string       `json:"type,omitempty"`
	Function FunctionCall `json:"function,omitempty"`
}

func NewClient(socketPath string) *Client {
	return &Client{
		socketPath: socketPath,
		client: &http.Client{
			// Total-request safety net — see the timeout policy comment at
			// the top of this file. The per-chunk watchdog below is the
			// primary stall defense; this only bounds the pathological case.
			Timeout: defaultClientTimeout,
			Transport: &http.Transport{
				DialContext: func(_ context.Context, _, _ string) (net.Conn, error) {
					return net.Dial("unix", socketPath)
				},
			},
		},
		idleTimeout:        defaultStreamIdleTimeout,
		contextWindowCache: make(map[string]int),
	}
}

// GetModelContextWindow fetches the context window for a model from
// simpllm's /v1/models/{model} endpoint. Results are cached per model name.
// Returns 0 if the model is unknown or the endpoint is unreachable.
func (c *Client) GetModelContextWindow(model string) int {
	c.contextWindowMu.Lock()
	cw, ok := c.contextWindowCache[model]
	c.contextWindowMu.Unlock()
	if ok {
		return cw
	}

	// Bounded lookup (F2): previously a bare NewRequest with no context, so
	// a hung endpoint parked the calling turn indefinitely.
	ctx, cancel := context.WithTimeout(context.Background(), defaultModelsTimeout)
	defer cancel()
	httpReq, err := http.NewRequestWithContext(ctx, "GET", "http://localhost/v1/models/"+model, nil)
	if err != nil {
		return 0
	}
	resp, err := c.client.Do(httpReq)
	if err != nil {
		return 0
	}
	defer resp.Body.Close()

	if resp.StatusCode != http.StatusOK {
		return 0
	}

	var detail struct {
		ContextWindow int `json:"context_window"`
	}
	if err := json.NewDecoder(resp.Body).Decode(&detail); err != nil {
		return 0
	}

	c.contextWindowMu.Lock()
	c.contextWindowCache[model] = detail.ContextWindow
	c.contextWindowMu.Unlock()
	return detail.ContextWindow
}

// ChatStream streams a chat completion. Canceling ctx aborts the request and
// closes the returned channel. reasoningEffort ("low", "medium", "high") asks
// a reasoning model to think first; empty leaves the server's default.
// opts adjust the request (see ChatOption).
func (c *Client) ChatStream(ctx context.Context, model string, messages []Message, toolDefs []tools.ToolDefinition, threadID, reasoningEffort string, opts ...ChatOption) (<-chan StreamChunk, error) {
	req := chatRequest{
		Model:           model,
		Messages:        messages,
		Tools:           toolDefs,
		Stream:          true,
		StreamOptions:   &streamOptions{IncludeUsage: true},
		ReasoningEffort: reasoningEffort,
	}
	for _, opt := range opts {
		opt(&req)
	}

	body, err := json.Marshal(req)
	if err != nil {
		return nil, err
	}

	// reqCtx is the request-scoped context the watchdog cancels on a stall;
	// it derives from the caller's ctx so turn cancellation still aborts.
	reqCtx, cancelReq := context.WithCancel(ctx)
	httpReq, err := http.NewRequestWithContext(reqCtx, "POST", "http://localhost/v1/chat/completions", bytes.NewReader(body))
	if err != nil {
		cancelReq()
		return nil, err
	}
	httpReq.Header.Set("Content-Type", "application/json")
	if threadID != "" {
		httpReq.Header.Set("x-opencode-session", threadID)
	}

	idle := c.idleTimeout
	if idle <= 0 {
		idle = defaultStreamIdleTimeout
	}
	// Watchdog starts before Do so its window covers connect + first byte;
	// every body read resets it (see idleResetReader below).
	resetWatchdog, stopWatchdog := startIdleWatchdog(cancelReq, idle)

	resp, err := c.client.Do(httpReq)
	if err != nil {
		stopWatchdog()
		cancelReq()
		// Caller cancellation (the turn was stopped) is not an LLM
		// failure: surface the context error so callers can tell a stop
		// from a fault. Everything else — connect refused/reset, idle-
		// watchdog abort of reqCtx — is transient: retryable (P0-2).
		if ctx.Err() != nil {
			return nil, ctx.Err()
		}
		return nil, transportError(err)
	}

	if resp.StatusCode != http.StatusOK {
		stopWatchdog()
		cancelReq()
		// Diagnostic read only — bounded: the body classifies the failure
		// (P0-2), it is not payload.
		respBody, _ := io.ReadAll(io.LimitReader(resp.Body, maxErrorBody*4))
		resp.Body.Close()
		return nil, classifyResponse(resp.StatusCode, resp.Header, respBody)
	}

	ch := make(chan StreamChunk)
	go func() {
		defer close(ch)
		defer resp.Body.Close()
		// Release the request context and watchdog when the stream ends for
		// any reason: [DONE], read error (incl. watchdog or caller cancel),
		// or an early return below.
		defer cancelReq()
		defer stopWatchdog()

		scanner := bufio.NewScanner(&idleResetReader{r: resp.Body, reset: resetWatchdog})
		scanner.Buffer(make([]byte, 1024*1024), 1024*1024)

		// P0-5: the stream must prove it ended intact. [DONE] is that proof
		// for OpenAI-style SSE; anything else — a read error, a cut
		// connection, EOF before the sentinel — is truncation and must not
		// be read as a final answer.
		sawDone := false
		for scanner.Scan() {
			line := scanner.Text()
			if line == "" || !strings.HasPrefix(line, "data: ") {
				continue
			}
			data := strings.TrimPrefix(line, "data: ")
			if data == "[DONE]" {
				sawDone = true
				break
			}

			var chunk StreamChunk
			if err := json.Unmarshal([]byte(data), &chunk); err != nil {
				continue
			}
			select {
			case ch <- chunk:
			case <-ctx.Done():
				return
			}
		}
		if err := streamTerminationError(ctx, scanner.Err(), sawDone, c.AllowMissingDone); err != nil {
			// Last chunk before close: carries the error, no content. The
			// send yields to caller cancellation so an abandoned stream
			// cannot park this goroutine.
			select {
			case ch <- StreamChunk{Err: err}:
			case <-ctx.Done():
			}
		}
	}()

	return ch, nil
}

// streamTerminationError decides whether a finished scan proved a complete
// stream (nil) or was truncated (ErrTruncatedStream). A canceled caller
// context is never truncation — the caller already knows it stopped.
func streamTerminationError(callerCtx context.Context, scanErr error, sawDone, permissive bool) error {
	if callerCtx.Err() != nil {
		return nil
	}
	switch {
	case scanErr != nil:
		return fmt.Errorf("%w: %v", ErrTruncatedStream, scanErr)
	case !sawDone && !permissive:
		return fmt.Errorf("%w: EOF before the [DONE] sentinel", ErrTruncatedStream)
	}
	return nil
}

// startIdleWatchdog cancels cancel when no progress is reported for idle.
// The timer starts immediately (first-byte deadline) and reset must be
// called on every chunk read so the window slides with the stream instead
// of capping total generation time. stop ends the watchdog; both callbacks
// are safe to call once each from a single owner (ChatStream's request and
// stream goroutine respectively).
func startIdleWatchdog(cancel context.CancelFunc, idle time.Duration) (reset, stop func()) {
	resetCh := make(chan struct{}, 1)
	stopCh := make(chan struct{})
	go func() {
		timer := time.NewTimer(idle)
		defer timer.Stop()
		for {
			select {
			case <-resetCh:
				if !timer.Stop() {
					select {
					case <-timer.C:
					default:
					}
				}
				timer.Reset(idle)
			case <-timer.C:
				// No bytes for the window: abort the request. The transport
				// unblocks resp.Body reads, the stream goroutine closes the
				// channel, and the caller sees a normal error/close.
				cancel()
				return
			case <-stopCh:
				return
			}
		}
	}()
	reset = func() {
		// Non-blocking: one pending reset is enough — it is consumed no
		// earlier than the read that queued it, which is the latest one.
		select {
		case resetCh <- struct{}{}:
		default:
		}
	}
	stop = func() { close(stopCh) }
	return reset, stop
}

// idleResetReader reports progress to the watchdog on every non-empty read,
// so the idle deadline resets per chunk (and per first byte of the body).
type idleResetReader struct {
	r     io.Reader
	reset func()
}

func (r *idleResetReader) Read(p []byte) (int, error) {
	n, err := r.r.Read(p)
	if n > 0 {
		r.reset()
	}
	return n, err
}
