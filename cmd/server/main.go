// Command server runs Witter Writer: one binary serving the API and the
// embedded web UI.
package main

import (
	"context"
	"errors"
	"flag"
	"fmt"
	"log/slog"
	"net"
	"net/http"
	"os"
	"os/signal"
	"strings"
	"syscall"
	"time"

	"github.com/timchurchard/witter-writer/internal/audio"
	"github.com/timchurchard/witter-writer/internal/config"
	"github.com/timchurchard/witter-writer/internal/llm"
	"github.com/timchurchard/witter-writer/internal/middleware"
	"github.com/timchurchard/witter-writer/internal/server"
	"github.com/timchurchard/witter-writer/internal/storage"
	"github.com/timchurchard/witter-writer/internal/stt"
	"github.com/timchurchard/witter-writer/internal/tts"
	"github.com/timchurchard/witter-writer/web"
)

// newLogger writes JSON lines by default. LOG_FORMAT=text gives key=value lines
// for a terminal. It is read from the process environment, not from the .env
// file, because the logger is needed before the config loads.
func newLogger(format string) *slog.Logger {
	if strings.EqualFold(format, "text") {
		return slog.New(slog.NewTextHandler(os.Stderr, nil))
	}
	return slog.New(slog.NewJSONHandler(os.Stderr, nil))
}

func main() {
	envFile := flag.String("env", ".env", "path to .env file (optional)")
	health := flag.Bool("healthcheck", false, "probe /healthz on LISTEN_ADDR and exit 0 or 1 (container health check)")
	flag.Parse()
	if *health {
		os.Exit(healthcheck())
	}
	log := newLogger(os.Getenv("LOG_FORMAT"))

	cfg, err := config.Load(*envFile)
	if err != nil {
		log.Error("config", "err", err)
		os.Exit(1)
	}
	ctx, stop := signal.NotifyContext(context.Background(), os.Interrupt, syscall.SIGTERM)
	defer stop()
	speechIn, speechOut, err := buildSpeech(cfg)
	if err != nil {
		log.Error("speech", "err", err)
		os.Exit(1)
	}
	st, closeStorage, err := buildStorage(cfg)
	if err != nil {
		log.Error("storage", "err", err)
		os.Exit(1)
	}
	defer closeStorage()

	authn, clientCfg, csp := buildAuth(cfg, log)

	srv := &server.Server{
		Blobs: st.Blobs, Events: st.Events, Docs: st.Docs, Locks: st.Locks,
		Quota: st.Quota, Ready: st.Ready,
		Limits: storage.Limits{MaxCaptures: cfg.MaxCapturesPerDay, MaxAudioSeconds: cfg.MaxAudioMinutesPerDay * 60},
		LLM: &llm.Logged{
			Next:   llm.NewHTTPClient(cfg.LLMBaseURL, cfg.LLMAPIKey, cfg.LLMModel).WithEffort(cfg.LLMEffort),
			Logger: log, Model: cfg.LLMModel,
		},
		STT:    speechIn,
		TTS:    speechOut,
		Audio:  audio.Converter{Bin: cfg.FFmpegBin},
		Static: web.FS(),
		Logger: log,

		Auth:           authn,
		ClientConfig:   clientCfg,
		CSP:            csp,
		RequestTimeout: cfg.RequestTimeout,
		APILimiter:     limiter(cfg.RateLimitPerSec, cfg.RateLimitBurst),
		CaptureLimiter: limiter(cfg.CapturePerMinute/60, cfg.CaptureBurst),
	}

	httpSrv := &http.Server{
		Addr:              cfg.ListenAddr,
		Handler:           srv.Routes(),
		ReadHeaderTimeout: 10 * time.Second,
		ReadTimeout:       60 * time.Second, // slow uploads: audio is at most 9 MB
		IdleTimeout:       120 * time.Second,
	}
	go func() {
		<-ctx.Done()
		shutCtx, cancel := context.WithTimeout(context.Background(), 10*time.Second)
		defer cancel()
		_ = httpSrv.Shutdown(shutCtx)
	}()

	log.Info("listening", "addr", cfg.ListenAddr, "data", cfg.DataDir, "llm", cfg.LLMProvider+":"+cfg.LLMModel)
	if err := httpSrv.ListenAndServe(); err != nil && !errors.Is(err, http.ErrServerClosed) {
		log.Error("server", "err", err)
		os.Exit(1)
	}
}

// buildAuth returns the authenticator, the /config.json the browser reads and
// the CSP. There is no real authentication: the user selector only separates
// workspaces on a machine you control.
func buildAuth(cfg *config.Config, log *slog.Logger) (middleware.Authenticator, map[string]string, string) {
	log.Warn("anyone who can reach this port can act as any user. Keep it on loopback.",
		"listen", cfg.ListenAddr, "insecure_override", cfg.AllowInsecureDev)
	return middleware.DevAuth{AllowedHosts: cfg.AllowedHosts}, map[string]string{"authMode": "dev"}, middleware.CSP()
}

// limiter returns nil (unlimited) when the rate is zero.
func limiter(perSec float64, burst int) *middleware.Limiter {
	if perSec <= 0 || burst <= 0 {
		return nil
	}
	return middleware.NewLimiter(perSec, burst, nil)
}

// healthcheck is the container HEALTHCHECK: the image has no curl.
func healthcheck() int {
	addr := os.Getenv("LISTEN_ADDR")
	if addr == "" {
		addr = "127.0.0.1:8080"
	}
	_, port, err := net.SplitHostPort(addr)
	if err != nil {
		return 1
	}
	c := http.Client{Timeout: 3 * time.Second}
	resp, err := c.Get(fmt.Sprintf("http://127.0.0.1:%s/healthz", port))
	if err != nil {
		return 1
	}
	defer resp.Body.Close()
	if resp.StatusCode != http.StatusOK {
		return 1
	}
	return 0
}

// stores is the set of persistence implementations the server runs on.
type stores struct {
	Blobs  storage.BlobStore
	Events storage.EventStore
	Docs   storage.DocStore
	Locks  storage.Locker
	Quota  storage.Quotas
	Ready  func(context.Context) error
}

// buildStorage keeps everything in DATA_DIR, with in-process locks and quotas.
func buildStorage(cfg *config.Config) (*stores, func(), error) {
	fs, err := storage.NewFS(cfg.DataDir)
	if err != nil {
		return nil, nil, err
	}
	return &stores{Blobs: fs.Blobs, Events: fs.Events, Docs: fs.Docs, Locks: storage.NewUserLocks(), Quota: storage.NewMemQuotas()}, func() {}, nil
}

// buildSpeech returns the Whisper and Kokoro clients.
func buildSpeech(cfg *config.Config) (stt.Transcriber, tts.Synthesizer, error) {
	return stt.NewClient(cfg.WhisperURL, cfg.WhisperMode), tts.NewClient(cfg.KokoroURL, cfg.KokoroVoice, cfg.KokoroFormat), nil
}
