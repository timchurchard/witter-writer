package config

import (
	"os"
	"path/filepath"
	"testing"
)

func TestLoadDefaultsAndPrecedence(t *testing.T) {
	t.Setenv("LISTEN_ADDR", "")
	t.Setenv("LLM_MODEL", "from-env")
	t.Setenv("WHISPER_MODE", "")
	env := filepath.Join(t.TempDir(), ".env")
	os.WriteFile(env, []byte("# c\nLLM_MODEL=from-file\nKOKORO_VOICE=\"bf_emma\"\nexport DATA_DIR=/x\n"), 0o644)

	c, err := Load(env)
	if err != nil {
		t.Fatal(err)
	}
	if c.ListenAddr != "127.0.0.1:8080" {
		t.Errorf("ListenAddr = %q, want loopback default", c.ListenAddr)
	}
	if c.LLMModel != "from-env" {
		t.Errorf("env must beat file, got %q", c.LLMModel)
	}
	if c.KokoroVoice != "bf_emma" || c.DataDir != "/x" {
		t.Errorf("file values wrong: %q %q", c.KokoroVoice, c.DataDir)
	}
	if _, err := Load(filepath.Join(t.TempDir(), "missing")); err != nil {
		t.Errorf("missing .env must be ok: %v", err)
	}
}

func TestLoadRejectsBadModes(t *testing.T) {
	t.Setenv("WHISPER_MODE", "bogus")
	if _, err := Load(""); err == nil {
		t.Error("want error for bad WHISPER_MODE")
	}
}

func TestListenAddressRules(t *testing.T) {
	cases := []struct {
		name string
		env  map[string]string
		ok   bool
	}{
		{"default is dev on loopback", map[string]string{}, true},
		{"dev on ipv6 loopback", map[string]string{"LISTEN_ADDR": "[::1]:8080"}, true},
		{"dev on localhost", map[string]string{"LISTEN_ADDR": "localhost:8080"}, true},
		{"dev on all interfaces refused", map[string]string{"LISTEN_ADDR": "0.0.0.0:8080"}, false},
		{"dev on bare port refused", map[string]string{"LISTEN_ADDR": ":8080"}, false},
		{"dev on a LAN address refused", map[string]string{"LISTEN_ADDR": "192.168.1.5:8080"}, false},
		{"dev on all interfaces with explicit override", map[string]string{"LISTEN_ADDR": "0.0.0.0:8080", "ALLOW_INSECURE_DEV": "1"}, true},
		{"override must be exactly 1", map[string]string{"LISTEN_ADDR": "0.0.0.0:8080", "ALLOW_INSECURE_DEV": "true"}, false},
		{"negative rate refused", map[string]string{"RATE_LIMIT_PER_SEC": "-1"}, false},
		{"non-numeric rate refused", map[string]string{"CAPTURE_PER_MINUTE": "lots"}, false},
	}
	keys := []string{"LISTEN_ADDR", "ALLOW_INSECURE_DEV", "RATE_LIMIT_PER_SEC", "CAPTURE_PER_MINUTE"}
	for _, c := range cases {
		t.Run(c.name, func(t *testing.T) {
			for _, k := range keys {
				t.Setenv(k, "")
			}
			for k, v := range c.env {
				t.Setenv(k, v)
			}
			_, err := Load("")
			if (err == nil) != c.ok {
				t.Errorf("err = %v, want ok=%v", err, c.ok)
			}
		})
	}
}

func TestListsAreNormalised(t *testing.T) {
	t.Setenv("ALLOWED_HOSTS", " a.test , ,b.test")
	c, err := Load("")
	if err != nil {
		t.Fatal(err)
	}
	if len(c.AllowedHosts) != 2 || c.AllowedHosts[0] != "a.test" || c.AllowedHosts[1] != "b.test" {
		t.Errorf("hosts %v", c.AllowedHosts)
	}
}

func TestDailyCapRules(t *testing.T) {
	for _, key := range []string{"MAX_CAPTURES_PER_DAY", "MAX_AUDIO_MINUTES_PER_DAY"} {
		t.Setenv(key, "")
	}
	if _, err := Load(""); err != nil {
		t.Fatalf("defaults: %v", err)
	}
	t.Setenv("MAX_CAPTURES_PER_DAY", "-5")
	if _, err := Load(""); err == nil {
		t.Error("negative daily cap should be refused")
	}
}
