// Package stt calls a whisper.cpp server (its native /inference endpoint) or
// any OpenAI-compatible /v1/audio/transcriptions endpoint.
package stt

import (
	"bytes"
	"context"
	"encoding/json"
	"fmt"
	"io"
	"mime/multipart"
	"net/http"
	"regexp"
	"strings"
	"time"
)

// Transcriber turns 16 kHz mono WAV audio into text.
type Transcriber interface {
	Transcribe(ctx context.Context, wav []byte) (string, error)
}

// Mode selects the server API.
const (
	ModeInference = "inference" // POST {url}/inference
	ModeOpenAI    = "openai"    // POST {url}/v1/audio/transcriptions
)

// Client implements Transcriber over HTTP.
type Client struct {
	BaseURL string
	Mode    string
	HTTP    *http.Client
}

// NewClient returns a Whisper client; baseURL is the server root.
func NewClient(baseURL, mode string) *Client {
	return &Client{
		BaseURL: strings.TrimRight(baseURL, "/"),
		Mode:    mode,
		HTTP:    &http.Client{Timeout: 5 * time.Minute},
	}
}

// whisper.cpp emits markers such as [BLANK_AUDIO] or [MUSIC] for non-speech.
var noiseRe = regexp.MustCompile(`\[(?:BLANK_AUDIO|MUSIC|SILENCE|NOISE)\]`)

// Transcribe implements Transcriber. The result may be empty (no speech).
func (c *Client) Transcribe(ctx context.Context, wav []byte) (string, error) {
	var body bytes.Buffer
	mw := multipart.NewWriter(&body)
	fw, err := mw.CreateFormFile("file", "audio.wav")
	if err != nil {
		return "", err
	}
	if _, err := fw.Write(wav); err != nil {
		return "", err
	}
	var url string
	switch c.Mode {
	case ModeOpenAI:
		url = c.BaseURL + "/v1/audio/transcriptions"
		mw.WriteField("model", "whisper-1")
		mw.WriteField("response_format", "json")
	case ModeInference, "":
		url = c.BaseURL + "/inference"
		mw.WriteField("response_format", "json")
		mw.WriteField("temperature", "0.0")
	default:
		return "", fmt.Errorf("stt: unknown mode %q", c.Mode)
	}
	if err := mw.Close(); err != nil {
		return "", err
	}

	req, err := http.NewRequestWithContext(ctx, http.MethodPost, url, &body)
	if err != nil {
		return "", err
	}
	req.Header.Set("Content-Type", mw.FormDataContentType())
	res, err := c.HTTP.Do(req)
	if err != nil {
		return "", fmt.Errorf("stt: request: %w", err)
	}
	defer res.Body.Close()
	raw, err := io.ReadAll(io.LimitReader(res.Body, 4<<20))
	if err != nil {
		return "", err
	}
	if res.StatusCode/100 != 2 {
		msg := strings.TrimSpace(string(raw))
		if len(msg) > 300 {
			msg = msg[:300]
		}
		return "", fmt.Errorf("stt: status %d: %s", res.StatusCode, msg)
	}
	var out struct {
		Text  string `json:"text"`
		Error string `json:"error"`
	}
	if err := json.Unmarshal(raw, &out); err != nil {
		return "", fmt.Errorf("stt: decode reply: %w", err)
	}
	if out.Error != "" {
		return "", fmt.Errorf("stt: server error: %s", out.Error)
	}
	return Clean(out.Text), nil
}

// Clean strips non-speech markers and collapses whitespace.
func Clean(s string) string {
	s = noiseRe.ReplaceAllString(s, " ")
	return strings.Join(strings.Fields(s), " ")
}
