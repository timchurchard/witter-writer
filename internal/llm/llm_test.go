package llm

import (
	"bytes"
	"context"
	"encoding/json"
	"log/slog"
	"net/http"
	"net/http/httptest"
	"strings"
	"testing"
)

func TestHTTPClientChat(t *testing.T) {
	var gotAuth string
	var gotBody map[string]any
	srv := httptest.NewServer(http.HandlerFunc(func(w http.ResponseWriter, r *http.Request) {
		if r.URL.Path != "/v1/chat/completions" {
			t.Errorf("path = %s", r.URL.Path)
		}
		gotAuth = r.Header.Get("Authorization")
		json.NewDecoder(r.Body).Decode(&gotBody)
		w.Write([]byte(`{"model":"m1","choices":[{"message":{"role":"assistant","content":"hi"}}],"usage":{"prompt_tokens":3,"completion_tokens":2,"total_tokens":5}}`))
	}))
	defer srv.Close()

	c := NewHTTPClient(srv.URL+"/v1/", "key", "m1")
	resp, err := c.Chat(context.Background(), "alice", Request{
		Messages: []Message{{Role: "user", Content: "yo"}}, JSON: true, Temperature: 0.2,
	})
	if err != nil {
		t.Fatal(err)
	}
	if resp.Content != "hi" || resp.Usage.TotalTokens != 5 || resp.Model != "m1" {
		t.Errorf("resp = %+v", resp)
	}
	if gotAuth != "Bearer key" {
		t.Errorf("auth = %q", gotAuth)
	}
	rf, _ := gotBody["response_format"].(map[string]any)
	if rf["type"] != "json_object" || gotBody["model"] != "m1" || gotBody["stream"] != false {
		t.Errorf("body = %v", gotBody)
	}
}

func TestHTTPClientErrors(t *testing.T) {
	srv := httptest.NewServer(http.HandlerFunc(func(w http.ResponseWriter, r *http.Request) {
		if r.Header.Get("X-Case") == "" {
			w.WriteHeader(500)
			w.Write([]byte(`{"error":{"message":"model not found"}}`))
		}
	}))
	defer srv.Close()
	c := NewHTTPClient(srv.URL, "", "m")
	if _, err := c.Chat(context.Background(), "u", Request{}); err == nil || !strings.Contains(err.Error(), "model not found") {
		t.Errorf("err = %v", err)
	}
}

func TestLoggedRecordsUsageNotContent(t *testing.T) {
	var buf bytes.Buffer
	lg := slog.New(slog.NewTextHandler(&buf, nil))
	l := &Logged{Logger: lg, Model: "fallback", Next: Func(func(ctx context.Context, u string, r Request) (*Response, error) {
		return &Response{Content: "SECRET REPLY", Usage: Usage{PromptTokens: 7, CompletionTokens: 1, TotalTokens: 8}}, nil
	})}
	if _, err := l.Chat(context.Background(), "alice", Request{Messages: []Message{{Role: "user", Content: "SECRET PROMPT"}}}); err != nil {
		t.Fatal(err)
	}
	out := buf.String()
	for _, want := range []string{"user_id=alice", "model=fallback", "total_tokens=8"} {
		if !strings.Contains(out, want) {
			t.Errorf("log missing %q: %s", want, out)
		}
	}
	if strings.Contains(out, "SECRET") {
		t.Errorf("log leaked content: %s", out)
	}
}

func TestEffortControlsTemperature(t *testing.T) {
	for _, tc := range []struct {
		effort   string
		wantTemp bool
		wantEff  string
	}{{"", true, ""}, {"none", true, "none"}, {"low", false, "low"}, {"high", false, "high"}} {
		var got map[string]any
		srv := httptest.NewServer(http.HandlerFunc(func(w http.ResponseWriter, r *http.Request) {
			json.NewDecoder(r.Body).Decode(&got)
			w.Write([]byte(`{"choices":[{"message":{"content":"x"}}]}`))
		}))
		c := NewHTTPClient(srv.URL, "", "m").WithEffort(tc.effort)
		if _, err := c.Chat(context.Background(), "u", Request{Messages: []Message{{Role: "user", Content: "hi"}}, Temperature: 0}); err != nil {
			t.Fatal(err)
		}
		srv.Close()
		_, hasTemp := got["temperature"]
		eff, _ := got["reasoning_effort"].(string)
		if hasTemp != tc.wantTemp || eff != tc.wantEff {
			t.Errorf("effort %q: temp sent=%v effort=%q", tc.effort, hasTemp, eff)
		}
	}
}
