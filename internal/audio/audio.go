// Package audio wraps ffmpeg for the two conversions the app needs: compressed
// Ogg/Opus for Layer 0 archival and 16 kHz mono WAV for Whisper inference.
//
// Input is always written to a temp file first because MP4 (Safari) and some
// WebM recordings cannot be demuxed from a pipe. Temp files are removed before
// the function returns.
package audio

import (
	"bytes"
	"context"
	"errors"
	"fmt"
	"os"
	"os/exec"
	"path/filepath"
	"strings"
)

// Converter runs ffmpeg.
type Converter struct {
	Bin string // ffmpeg binary, default "ffmpeg"
}

// ToOggOpus converts any ffmpeg-readable audio to Ogg/Opus (mono, 32 kbit/s,
// plenty for speech).
func (c Converter) ToOggOpus(ctx context.Context, in []byte) ([]byte, error) {
	return c.run(ctx, in, "out.ogg", "-vn", "-ac", "1", "-c:a", "libopus", "-b:a", "32k", "-f", "ogg")
}

// ToWav16kMono converts any ffmpeg-readable audio to 16 kHz mono 16-bit PCM
// WAV, the format whisper.cpp expects.
func (c Converter) ToWav16kMono(ctx context.Context, in []byte) ([]byte, error) {
	return c.run(ctx, in, "out.wav", "-vn", "-ar", "16000", "-ac", "1", "-c:a", "pcm_s16le", "-f", "wav")
}

func (c Converter) run(ctx context.Context, in []byte, outName string, outArgs ...string) ([]byte, error) {
	if len(in) == 0 {
		return nil, errors.New("audio: empty input")
	}
	bin := c.Bin
	if bin == "" {
		bin = "ffmpeg"
	}
	dir, err := os.MkdirTemp("", "witter-writer-*")
	if err != nil {
		return nil, err
	}
	defer os.RemoveAll(dir)

	inPath := filepath.Join(dir, "in")
	outPath := filepath.Join(dir, outName)
	if err := os.WriteFile(inPath, in, 0o600); err != nil {
		return nil, err
	}
	args := append([]string{"-hide_banner", "-loglevel", "error", "-nostdin", "-y", "-i", inPath}, outArgs...)
	args = append(args, outPath)

	cmd := exec.CommandContext(ctx, bin, args...)
	var stderr bytes.Buffer
	cmd.Stderr = &stderr
	if err := cmd.Run(); err != nil {
		msg := strings.TrimSpace(stderr.String())
		if len(msg) > 300 {
			msg = msg[len(msg)-300:]
		}
		return nil, fmt.Errorf("audio: ffmpeg failed: %w: %s", err, msg)
	}
	out, err := os.ReadFile(outPath)
	if err != nil {
		return nil, err
	}
	if len(out) == 0 {
		return nil, errors.New("audio: ffmpeg produced no output")
	}
	return out, nil
}
