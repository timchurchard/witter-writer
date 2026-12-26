package stt

import (
	"context"
	"io"
	"net/http"
	"net/http/httptest"
	"strings"
	"testing"
)

func TestTranscribeInference(t *testing.T) {
	var path, fileBody string
	fields := map[string]string{}
	srv := httptest.NewServer(http.HandlerFunc(func(w http.ResponseWriter, r *http.Request) {
		path = r.URL.Path
		if err := r.ParseMultipartForm(1 << 20); err != nil {
			t.Error(err)
		}
		for k, v := range r.MultipartForm.Value {
			fields[k] = v[0]
		}
		f, _, err := r.FormFile("file")
		if err != nil {
			t.Error(err)
			return
		}
		b, _ := io.ReadAll(f)
		fileBody = string(b)
		w.Write([]byte(`{"text":" Felix  hesitated at the gate. [BLANK_AUDIO]\n"}`))
	}))
	defer srv.Close()

	got, err := NewClient(srv.URL+"/", ModeInference).Transcribe(context.Background(), []byte("WAVDATA"))
	if err != nil {
		t.Fatal(err)
	}
	if got != "Felix hesitated at the gate." {
		t.Errorf("text = %q", got)
	}
	if path != "/inference" || fileBody != "WAVDATA" || fields["response_format"] != "json" || fields["temperature"] != "0.0" {
		t.Errorf("path=%q file=%q fields=%v", path, fileBody, fields)
	}
}

func TestTranscribeOpenAIMode(t *testing.T) {
	var path, model string
	srv := httptest.NewServer(http.HandlerFunc(func(w http.ResponseWriter, r *http.Request) {
		path = r.URL.Path
		r.ParseMultipartForm(1 << 20)
		model = r.FormValue("model")
		w.Write([]byte(`{"text":"hello"}`))
	}))
	defer srv.Close()
	got, err := NewClient(srv.URL, ModeOpenAI).Transcribe(context.Background(), []byte("x"))
	if err != nil || got != "hello" || path != "/v1/audio/transcriptions" || model != "whisper-1" {
		t.Errorf("got=%q err=%v path=%q model=%q", got, err, path, model)
	}
}

func TestTranscribeErrors(t *testing.T) {
	srv := httptest.NewServer(http.HandlerFunc(func(w http.ResponseWriter, r *http.Request) {
		switch r.Header.Get("X-None") {
		default:
			if strings.Contains(r.URL.Path, "boom") {
				return
			}
			w.WriteHeader(503)
			w.Write([]byte("model loading"))
		}
	}))
	defer srv.Close()
	if _, err := NewClient(srv.URL, ModeInference).Transcribe(context.Background(), []byte("x")); err == nil || !strings.Contains(err.Error(), "503") {
		t.Errorf("err = %v", err)
	}
	if _, err := NewClient(srv.URL, "bogus").Transcribe(context.Background(), []byte("x")); err == nil {
		t.Error("unknown mode must error")
	}
	if _, err := NewClient("http://127.0.0.1:1", ModeInference).Transcribe(context.Background(), []byte("x")); err == nil {
		t.Error("connection failure must error")
	}
}

func TestTranscribeSilenceIsEmpty(t *testing.T) {
	srv := httptest.NewServer(http.HandlerFunc(func(w http.ResponseWriter, r *http.Request) {
		w.Write([]byte(`{"text":" [BLANK_AUDIO]"}`))
	}))
	defer srv.Close()
	got, err := NewClient(srv.URL, ModeInference).Transcribe(context.Background(), []byte("x"))
	if err != nil || got != "" {
		t.Errorf("got=%q err=%v, want empty", got, err)
	}
}
