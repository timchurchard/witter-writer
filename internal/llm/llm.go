// Package llm is a small OpenAI-compatible chat client (works with Ollama's
// /v1 endpoint and OpenAI) plus a logging wrapper that records token usage
// tagged with user_id for debugging and future per-user metering.
package llm

import (
	"bytes"
	"context"
	"encoding/json"
	"fmt"
	"io"
	"log/slog"
	"net/http"
	"strings"
	"time"
)

// Message is one chat message.
type Message struct {
	Role    string `json:"role"`
	Content string `json:"content"`
}

// Request is a chat completion request. The model comes from the client.
type Request struct {
	Messages    []Message
	JSON        bool    // ask for a JSON object response
	Temperature float64 // always sent, including 0
}

// Usage is token accounting reported by the provider.
type Usage struct {
	PromptTokens     int `json:"prompt_tokens"`
	CompletionTokens int `json:"completion_tokens"`
	TotalTokens      int `json:"total_tokens"`
}

// Response is the assistant reply.
type Response struct {
	Content string
	Usage   Usage
	Model   string
}

// Client sends chat requests on behalf of a user.
type Client interface {
	Chat(ctx context.Context, userID string, req Request) (*Response, error)
}

// HTTPClient talks to an OpenAI-compatible /chat/completions endpoint.
type HTTPClient struct {
	BaseURL string
	APIKey  string
	Model   string
	// Effort is the reasoning_effort sent to OpenAI reasoning models
	// ("none", "low", "medium", "high"). Empty omits it (Ollama, gpt-4o).
	// GPT-6 only accepts a non-default temperature with Effort "none", so
	// for any other non-empty Effort temperature is omitted.
	Effort string
	HTTP   *http.Client
}

// NewHTTPClient returns a client with a generous timeout (local models can be
// slow on first load).
func NewHTTPClient(baseURL, apiKey, model string) *HTTPClient {
	return &HTTPClient{
		BaseURL: strings.TrimRight(baseURL, "/"),
		APIKey:  apiKey,
		Model:   model,
		HTTP:    &http.Client{Timeout: 5 * time.Minute},
	}
}

// WithEffort sets the reasoning effort and returns the client.
func (c *HTTPClient) WithEffort(e string) *HTTPClient { c.Effort = e; return c }

type chatBody struct {
	Model          string            `json:"model"`
	Messages       []Message         `json:"messages"`
	Temperature    *float64          `json:"temperature,omitempty"`
	Effort         string            `json:"reasoning_effort,omitempty"`
	Stream         bool              `json:"stream"`
	ResponseFormat map[string]string `json:"response_format,omitempty"`
}

type chatReply struct {
	Model   string `json:"model"`
	Choices []struct {
		Message Message `json:"message"`
	} `json:"choices"`
	Usage Usage `json:"usage"`
	Error *struct {
		Message string `json:"message"`
	} `json:"error"`
}

// Chat implements Client.
func (c *HTTPClient) Chat(ctx context.Context, _ string, req Request) (*Response, error) {
	body := chatBody{Model: c.Model, Messages: req.Messages, Effort: c.Effort}
	if c.Effort == "" || c.Effort == "none" {
		t := req.Temperature
		body.Temperature = &t
	}
	if req.JSON {
		body.ResponseFormat = map[string]string{"type": "json_object"}
	}
	buf, err := json.Marshal(body)
	if err != nil {
		return nil, err
	}
	hr, err := http.NewRequestWithContext(ctx, http.MethodPost, c.BaseURL+"/chat/completions", bytes.NewReader(buf))
	if err != nil {
		return nil, err
	}
	hr.Header.Set("Content-Type", "application/json")
	if c.APIKey != "" {
		hr.Header.Set("Authorization", "Bearer "+c.APIKey)
	}
	res, err := c.HTTP.Do(hr)
	if err != nil {
		return nil, fmt.Errorf("llm: request: %w", err)
	}
	defer res.Body.Close()
	raw, err := io.ReadAll(io.LimitReader(res.Body, 8<<20))
	if err != nil {
		return nil, fmt.Errorf("llm: read body: %w", err)
	}
	var rep chatReply
	jerr := json.Unmarshal(raw, &rep)
	if res.StatusCode/100 != 2 {
		msg := strings.TrimSpace(string(raw))
		if jerr == nil && rep.Error != nil {
			msg = rep.Error.Message
		}
		if len(msg) > 300 {
			msg = msg[:300]
		}
		return nil, fmt.Errorf("llm: status %d: %s", res.StatusCode, msg)
	}
	if jerr != nil {
		return nil, fmt.Errorf("llm: decode reply: %w", jerr)
	}
	if len(rep.Choices) == 0 {
		return nil, fmt.Errorf("llm: reply has no choices")
	}
	return &Response{Content: rep.Choices[0].Message.Content, Usage: rep.Usage, Model: rep.Model}, nil
}

// Logged wraps a Client and logs one line per call with user_id, model,
// token usage and latency. Message content is never logged.
type Logged struct {
	Next   Client
	Logger *slog.Logger
	Model  string // used when the reply does not report a model
}

// Chat implements Client.
func (l *Logged) Chat(ctx context.Context, userID string, req Request) (*Response, error) {
	start := time.Now()
	resp, err := l.Next.Chat(ctx, userID, req)
	log := l.Logger
	if log == nil {
		log = slog.Default()
	}
	if err != nil {
		log.Warn("llm call failed", "user_id", userID, "model", l.Model, "ms", time.Since(start).Milliseconds(), "err", err)
		return nil, err
	}
	model := resp.Model
	if model == "" {
		model = l.Model
	}
	log.Info("llm call", "user_id", userID, "model", model,
		"prompt_tokens", resp.Usage.PromptTokens, "completion_tokens", resp.Usage.CompletionTokens,
		"total_tokens", resp.Usage.TotalTokens, "ms", time.Since(start).Milliseconds())
	return resp, nil
}

// Func adapts a function to Client (handy for tests).
type Func func(ctx context.Context, userID string, req Request) (*Response, error)

// Chat implements Client.
func (f Func) Chat(ctx context.Context, userID string, req Request) (*Response, error) {
	return f(ctx, userID, req)
}
