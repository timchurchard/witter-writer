// Package tts calls a Kokoro-FastAPI server (OpenAI-compatible
// /v1/audio/speech).
package tts

import (
	"bytes"
	"context"
	"encoding/json"
	"errors"
	"fmt"
	"io"
	"net/http"
	"strings"
	"time"
)

// maxChars caps spoken text so a runaway answer cannot stall the server.
const maxChars = 4000

// Synthesizer turns text into audio.
type Synthesizer interface {
	// Synthesize returns the audio bytes and their MIME type.
	Synthesize(ctx context.Context, text string) ([]byte, string, error)
}

// Client implements Synthesizer over HTTP.
type Client struct {
	BaseURL string // includes /v1, e.g. http://localhost:8880/v1
	Voice   string
	Format  string // "mp3" or "opus"
	HTTP    *http.Client
}

// NewClient returns a Kokoro client.
func NewClient(baseURL, voice, format string) *Client {
	return &Client{
		BaseURL: strings.TrimRight(baseURL, "/"),
		Voice:   voice,
		Format:  format,
		HTTP:    &http.Client{Timeout: 2 * time.Minute},
	}
}

// ContentType maps a response_format to a MIME type.
func ContentType(format string) string {
	switch format {
	case "opus":
		return "audio/ogg"
	case "wav":
		return "audio/wav"
	default:
		return "audio/mpeg"
	}
}

// Synthesize implements Synthesizer.
func (c *Client) Synthesize(ctx context.Context, text string) ([]byte, string, error) {
	text = strings.TrimSpace(text)
	if text == "" {
		return nil, "", errors.New("tts: empty text")
	}
	if r := []rune(text); len(r) > maxChars {
		text = string(r[:maxChars])
	}
	format := c.Format
	if format == "" {
		format = "mp3"
	}
	buf, err := json.Marshal(map[string]any{
		"model":           "kokoro",
		"input":           text,
		"voice":           c.Voice,
		"response_format": format,
	})
	if err != nil {
		return nil, "", err
	}
	req, err := http.NewRequestWithContext(ctx, http.MethodPost, c.BaseURL+"/audio/speech", bytes.NewReader(buf))
	if err != nil {
		return nil, "", err
	}
	req.Header.Set("Content-Type", "application/json")
	res, err := c.HTTP.Do(req)
	if err != nil {
		return nil, "", fmt.Errorf("tts: request: %w", err)
	}
	defer res.Body.Close()
	raw, err := io.ReadAll(io.LimitReader(res.Body, 64<<20))
	if err != nil {
		return nil, "", err
	}
	if res.StatusCode/100 != 2 {
		msg := strings.TrimSpace(string(raw))
		if len(msg) > 300 {
			msg = msg[:300]
		}
		return nil, "", fmt.Errorf("tts: status %d: %s", res.StatusCode, msg)
	}
	if len(raw) == 0 {
		return nil, "", errors.New("tts: empty audio reply")
	}
	return raw, ContentType(format), nil
}
