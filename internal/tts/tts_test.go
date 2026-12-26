package tts

import (
	"context"
	"encoding/json"
	"net/http"
	"net/http/httptest"
	"strings"
	"testing"
)

func TestSynthesize(t *testing.T) {
	var path string
	var body map[string]any
	srv := httptest.NewServer(http.HandlerFunc(func(w http.ResponseWriter, r *http.Request) {
		path = r.URL.Path
		json.NewDecoder(r.Body).Decode(&body)
		w.Write([]byte("AUDIO"))
	}))
	defer srv.Close()

	c := NewClient(srv.URL+"/v1/", "af_heart", "opus")
	audio, ct, err := c.Synthesize(context.Background(), "  Hello there.  ")
	if err != nil {
		t.Fatal(err)
	}
	if string(audio) != "AUDIO" || ct != "audio/ogg" {
		t.Errorf("audio=%q ct=%q", audio, ct)
	}
	if path != "/v1/audio/speech" || body["model"] != "kokoro" || body["voice"] != "af_heart" ||
		body["response_format"] != "opus" || body["input"] != "Hello there." {
		t.Errorf("path=%q body=%v", path, body)
	}
}

func TestSynthesizeDefaultsAndLimits(t *testing.T) {
	var body map[string]any
	srv := httptest.NewServer(http.HandlerFunc(func(w http.ResponseWriter, r *http.Request) {
		json.NewDecoder(r.Body).Decode(&body)
		w.Write([]byte("A"))
	}))
	defer srv.Close()
	c := NewClient(srv.URL+"/v1", "v", "")
	_, ct, err := c.Synthesize(context.Background(), strings.Repeat("é", 5000))
	if err != nil || ct != "audio/mpeg" || body["response_format"] != "mp3" {
		t.Fatalf("ct=%q err=%v body=%v", ct, err, body["response_format"])
	}
	if n := len([]rune(body["input"].(string))); n != maxChars {
		t.Errorf("input runes = %d, want %d", n, maxChars)
	}
	if _, _, err := c.Synthesize(context.Background(), "   "); err == nil {
		t.Error("empty text must error")
	}
}

func TestSynthesizeErrors(t *testing.T) {
	srv := httptest.NewServer(http.HandlerFunc(func(w http.ResponseWriter, r *http.Request) {
		w.WriteHeader(500)
		w.Write([]byte("voice missing"))
	}))
	defer srv.Close()
	if _, _, err := NewClient(srv.URL+"/v1", "v", "mp3").Synthesize(context.Background(), "hi"); err == nil || !strings.Contains(err.Error(), "voice missing") {
		t.Errorf("err = %v", err)
	}
	empty := httptest.NewServer(http.HandlerFunc(func(w http.ResponseWriter, r *http.Request) {}))
	defer empty.Close()
	if _, _, err := NewClient(empty.URL+"/v1", "v", "mp3").Synthesize(context.Background(), "hi"); err == nil {
		t.Error("empty audio must error")
	}
}
