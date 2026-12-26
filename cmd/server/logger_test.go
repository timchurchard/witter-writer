package main

import (
	"encoding/json"
	"io"
	"os"
	"testing"
)

// capture runs fn with os.Stderr redirected and returns what was written.
func capture(t *testing.T, fn func()) string {
	t.Helper()
	r, w, err := os.Pipe()
	if err != nil {
		t.Fatal(err)
	}
	old := os.Stderr
	os.Stderr = w
	fn()
	os.Stderr = old
	_ = w.Close()
	b, _ := io.ReadAll(r)
	return string(b)
}

func TestNewLoggerFormats(t *testing.T) {
	out := capture(t, func() { newLogger("").Info("capture timings", "total_ms", 5560) })
	var m map[string]any
	if err := json.Unmarshal([]byte(out), &m); err != nil {
		t.Fatalf("default is not JSON: %q: %v", out, err)
	}
	if m["msg"] != "capture timings" || m["total_ms"] != float64(5560) || m["level"] != "INFO" {
		t.Fatalf("unexpected fields: %v", m)
	}
	if text := capture(t, func() { newLogger("TEXT").Info("x") }); json.Valid([]byte(text)) {
		t.Fatalf("LOG_FORMAT=text produced JSON: %q", text)
	}
}
