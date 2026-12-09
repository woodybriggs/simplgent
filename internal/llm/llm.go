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

	"simplgent/internal/tools"
)

// Client communicates with simpllm over a Unix socket.
type Client struct {
	socketPath string
	client     *http.Client
	// contextWindowCache stores per-model context window sizes fetched from
	// simpllm's /v1/models endpoint. Key is the model name. Guarded by
	// contextWindowMu since child threads call the client concurrently.
	contextWindowMu    sync.Mutex
	contextWindowCache map[string]int
}

type Message struct {
	Role       string           `json:"role"`
	Content    string           `json:"-"`
	ToolCalls  []ToolCall       `json:"tool_calls,omitempty"`
	ToolCallID string           `json:"tool_call_id,omitempty"`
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

type chatRequest struct {
	Model         string               `json:"model"`
	Messages      []Message            `json:"messages"`
	Tools         []tools.ToolDefinition `json:"tools,omitempty"`
	Stream        bool                 `json:"stream"`
	StreamOptions *streamOptions       `json:"stream_options,omitempty"`

	ReasoningEffort string `json:"reasoning_effort,omitempty"`
}

type streamOptions struct {
	IncludeUsage bool `json:"include_usage"`
}

type StreamChunk struct {
	Choices []StreamChoice `json:"choices"`
	Usage   *Usage         `json:"usage,omitempty"`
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
			Transport: &http.Transport{
				DialContext: func(_ context.Context, _, _ string) (net.Conn, error) {
					return net.Dial("unix", socketPath)
				},
			},
		},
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

	httpReq, err := http.NewRequest("GET", "http://localhost/v1/models/"+model, nil)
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
func (c *Client) ChatStream(ctx context.Context, model string, messages []Message, toolDefs []tools.ToolDefinition, threadID, reasoningEffort string) (<-chan StreamChunk, error) {
	req := chatRequest{
		Model:           model,
		Messages:        messages,
		Tools:           toolDefs,
		Stream:          true,
		StreamOptions:   &streamOptions{IncludeUsage: true},
		ReasoningEffort: reasoningEffort,
	}

	body, err := json.Marshal(req)
	if err != nil {
		return nil, err
	}

	httpReq, err := http.NewRequestWithContext(ctx, "POST", "http://localhost/v1/chat/completions", bytes.NewReader(body))
	if err != nil {
		return nil, err
	}
	httpReq.Header.Set("Content-Type", "application/json")
	if threadID != "" {
		httpReq.Header.Set("x-opencode-session", threadID)
	}

	resp, err := c.client.Do(httpReq)
	if err != nil {
		return nil, fmt.Errorf("LLM request failed: %w", err)
	}

	if resp.StatusCode != http.StatusOK {
		respBody, _ := io.ReadAll(resp.Body)
		resp.Body.Close()
		return nil, fmt.Errorf("LLM returned status %d: %s", resp.StatusCode, strings.TrimSpace(string(respBody)))
	}

	ch := make(chan StreamChunk)
	go func() {
		defer close(ch)
		defer resp.Body.Close()

		scanner := bufio.NewScanner(resp.Body)
		scanner.Buffer(make([]byte, 1024*1024), 1024*1024)

		for scanner.Scan() {
			line := scanner.Text()
			if line == "" || !strings.HasPrefix(line, "data: ") {
				continue
			}
			data := strings.TrimPrefix(line, "data: ")
			if data == "[DONE]" {
				return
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
	}()

	return ch, nil
}
