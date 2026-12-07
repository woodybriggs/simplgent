package llm

import (
	"bytes"
	"encoding/json"
	"fmt"
	"io"
	"net/http"
	"time"
)

// SystemOne question types.
const (
	SystemOneNoul   = "noul"   // boolean/null check
	SystemOneChoice = "choice" // pick one of Options
	SystemOneScore  = "score"  // rate against labeled Scale
)

// SystemOneQuestion describes a single typed question.
type SystemOneQuestion struct {
	Type    string   `json:"type"`
	Options []string `json:"options,omitempty"`
	Scale   []string `json:"scale,omitempty"`
}

// SystemOneRequest is the wire format for POST /v1/systemone.
type SystemOneRequest struct {
	Model     string                          `json:"model"`
	State     any                             `json:"state"`
	Questions map[string]SystemOneQuestion    `json:"questions"`
	SessionID string                          `json:"session_id,omitempty"`
}

// SystemOneResult holds the answers for one question.
// Answer is nil for noul-type questions that are false/absent, or the
// selected option / scale label for choice and score questions.
type SystemOneResult struct {
	Answer any `json:"answer"`
}

// SystemOne sends state and typed questions to a systemone model and
// returns the answers keyed by question name.
func (c *Client) SystemOne(model string, state any, questions map[string]SystemOneQuestion, sessionID string) (map[string]any, error) {
	req := SystemOneRequest{
		Model:     model,
		State:     state,
		Questions: questions,
		SessionID: sessionID,
	}
	body, err := json.Marshal(req)
	if err != nil {
		return nil, err
	}

	httpReq, err := http.NewRequest("POST", "http://localhost/v1/systemone", bytes.NewReader(body))
	if err != nil {
		return nil, err
	}
	httpReq.Header.Set("Content-Type", "application/json")
	if sessionID != "" {
		httpReq.Header.Set("x-opencode-session", sessionID)
	}

	httpClient := &http.Client{Timeout: 30 * time.Second, Transport: c.client.Transport}
	resp, err := httpClient.Do(httpReq)
	if err != nil {
		return nil, fmt.Errorf("systemone request failed: %w", err)
	}
	defer resp.Body.Close()

	respBody, err := io.ReadAll(resp.Body)
	if err != nil {
		return nil, fmt.Errorf("reading systemone response: %w", err)
	}
	if resp.StatusCode != http.StatusOK {
		return nil, fmt.Errorf("systemone returned status %d: %s", resp.StatusCode, string(respBody))
	}

	var answers map[string]any
	if err := json.Unmarshal(respBody, &answers); err != nil {
		return nil, fmt.Errorf("parsing systemone response: %w", err)
	}
	return answers, nil
}

// SystemOneChoice is a convenience for routing: sends one choice question
// and returns the selected option, or "" if the model answered noul.
func (c *Client) SystemOneChoice(model, question string, options []string, state any, sessionID string) (string, error) {
	answers, err := c.SystemOne(model, state, map[string]SystemOneQuestion{
		question: {Type: SystemOneChoice, Options: options},
	}, sessionID)
	if err != nil {
		return "", err
	}
	choice, _ := answers[question].(string)
	return choice, nil
}
