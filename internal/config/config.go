// Package config loads settings from the environment, optionally seeded from
// a .env file. Real environment variables win over .env values.
package config

import (
	"bufio"
	"fmt"
	"net"
	"os"
	"strconv"
	"strings"
	"time"
)

// Config holds all runtime settings.
type Config struct {
	// ListenAddr defaults to loopback only: dev auth (X-User-ID) is an
	// unauthenticated stub and must not be exposed to a network.
	ListenAddr string
	DataDir    string

	// Extra host names accepted besides loopback, and an explicit opt-out of the
	// loopback-only listen check (for example Docker, where the published port
	// is bound to 127.0.0.1 on the host). There is no real authentication.
	AllowedHosts     []string
	AllowInsecureDev bool

	// Daily per-user caps, from the quota counters. Zero = unlimited.
	MaxCapturesPerDay     int
	MaxAudioMinutesPerDay int

	// Limits. Rates are per user.
	RateLimitPerSec  float64
	RateLimitBurst   int
	CapturePerMinute float64
	CaptureBurst     int
	RequestTimeout   time.Duration

	LLMProvider string
	LLMBaseURL  string
	LLMAPIKey   string
	LLMModel    string
	LLMEffort   string // reasoning_effort for OpenAI reasoning models; empty = omit

	WhisperURL  string
	WhisperMode string // "inference" or "openai"

	KokoroURL    string
	KokoroVoice  string
	KokoroFormat string

	FFmpegBin string
}

// Load reads dotenvPath (if it exists) and the environment.
func Load(dotenvPath string) (*Config, error) {
	file, err := parseDotenv(dotenvPath)
	if err != nil {
		return nil, err
	}
	get := func(key, def string) string {
		if v, ok := os.LookupEnv(key); ok && v != "" {
			return v
		}
		if v, ok := file[key]; ok && v != "" {
			return v
		}
		return def
	}
	c := &Config{
		ListenAddr:   get("LISTEN_ADDR", "127.0.0.1:8080"),
		DataDir:      get("DATA_DIR", "./data"),
		LLMProvider:  get("LLM_PROVIDER", "ollama"),
		LLMBaseURL:   get("LLM_BASE_URL", "http://localhost:11434/v1"),
		LLMAPIKey:    get("LLM_API_KEY", "ollama"),
		LLMModel:     get("LLM_MODEL", "mistral-nemo:latest"),
		LLMEffort:    get("LLM_EFFORT", ""),
		WhisperURL:   get("WHISPER_URL", "http://localhost:8081"),
		WhisperMode:  get("WHISPER_MODE", "inference"),
		KokoroURL:    get("KOKORO_URL", "http://localhost:8880/v1"),
		KokoroVoice:  get("KOKORO_VOICE", "af_heart"),
		KokoroFormat: get("KOKORO_FORMAT", "mp3"),
		FFmpegBin:    get("FFMPEG_BIN", "ffmpeg"),

		AllowedHosts:     splitList(get("ALLOWED_HOSTS", "")),
		AllowInsecureDev: get("ALLOW_INSECURE_DEV", "") == "1",
	}
	var perr error
	num := func(key, def string) float64 {
		v, err := strconv.ParseFloat(get(key, def), 64)
		if err != nil || v < 0 {
			perr = fmt.Errorf("config: %s must be a non-negative number, got %q", key, get(key, def))
		}
		return v
	}
	c.MaxCapturesPerDay = int(num("MAX_CAPTURES_PER_DAY", "0"))
	c.MaxAudioMinutesPerDay = int(num("MAX_AUDIO_MINUTES_PER_DAY", "0"))
	c.RateLimitPerSec = num("RATE_LIMIT_PER_SEC", "10")
	c.RateLimitBurst = int(num("RATE_LIMIT_BURST", "30"))
	c.CapturePerMinute = num("CAPTURE_PER_MINUTE", "10")
	c.CaptureBurst = int(num("CAPTURE_BURST", "5"))
	c.RequestTimeout = time.Duration(num("REQUEST_TIMEOUT_SEC", "60") * float64(time.Second))
	if perr != nil {
		return nil, perr
	}
	if !c.AllowInsecureDev && !IsLoopbackAddr(c.ListenAddr) {
		return nil, fmt.Errorf("config: there is no authentication, so LISTEN_ADDR must be a loopback address, got %q (set ALLOW_INSECURE_DEV=1 only if the port is not reachable from a network)", c.ListenAddr)
	}
	if c.WhisperMode != "inference" && c.WhisperMode != "openai" {
		return nil, fmt.Errorf("config: WHISPER_MODE must be inference or openai, got %q", c.WhisperMode)
	}
	if c.LLMProvider != "ollama" && c.LLMProvider != "openai" {
		return nil, fmt.Errorf("config: LLM_PROVIDER must be ollama or openai, got %q", c.LLMProvider)
	}
	switch c.LLMEffort {
	case "", "none", "low", "medium", "high":
	default:
		return nil, fmt.Errorf("config: LLM_EFFORT must be empty, none, low, medium or high, got %q", c.LLMEffort)
	}
	return c, nil
}

func parseDotenv(path string) (map[string]string, error) {
	out := map[string]string{}
	if path == "" {
		return out, nil
	}
	f, err := os.Open(path)
	if os.IsNotExist(err) {
		return out, nil
	}
	if err != nil {
		return nil, err
	}
	defer f.Close()
	sc := bufio.NewScanner(f)
	for sc.Scan() {
		line := strings.TrimSpace(sc.Text())
		if line == "" || strings.HasPrefix(line, "#") {
			continue
		}
		k, v, ok := strings.Cut(line, "=")
		if !ok {
			continue
		}
		k = strings.TrimSpace(strings.TrimPrefix(strings.TrimSpace(k), "export "))
		v = strings.TrimSpace(v)
		if len(v) >= 2 && (v[0] == '"' || v[0] == '\'') && v[len(v)-1] == v[0] {
			v = v[1 : len(v)-1]
		}
		out[k] = v
	}
	return out, sc.Err()
}

func splitList(v string) []string {
	var out []string
	for _, p := range strings.Split(v, ",") {
		if p = strings.TrimSpace(p); p != "" {
			out = append(out, p)
		}
	}
	return out
}

// IsLoopbackAddr reports whether a listen address binds only to loopback.
// An empty host (":8080") or 0.0.0.0 binds every interface and is not loopback.
func IsLoopbackAddr(addr string) bool {
	host, _, err := net.SplitHostPort(addr)
	if err != nil {
		return false
	}
	if host == "localhost" {
		return true
	}
	ip := net.ParseIP(host)
	return ip != nil && ip.IsLoopback()
}
