package audio

import (
	"bytes"
	"context"
	"encoding/binary"
	"os"
	"os/exec"
	"path/filepath"
	"testing"
)

func needFFmpeg(t *testing.T) {
	t.Helper()
	if _, err := exec.LookPath("ffmpeg"); err != nil {
		t.Skip("ffmpeg not installed")
	}
}

// makeAudio generates a 1 s sine tone in the container implied by name.
func makeAudio(t *testing.T, name string, extra ...string) []byte {
	t.Helper()
	p := filepath.Join(t.TempDir(), name)
	args := append([]string{"-loglevel", "error", "-y", "-f", "lavfi", "-i", "sine=frequency=440:duration=1"}, extra...)
	args = append(args, p)
	if out, err := exec.Command("ffmpeg", args...).CombinedOutput(); err != nil {
		t.Fatalf("ffmpeg: %v %s", err, out)
	}
	b, err := os.ReadFile(p)
	if err != nil {
		t.Fatal(err)
	}
	return b
}

func TestToWav16kMono(t *testing.T) {
	needFFmpeg(t)
	inputs := map[string][]byte{
		"webm": makeAudio(t, "a.webm", "-c:a", "libopus"),
		"mp4":  makeAudio(t, "a.mp4", "-c:a", "aac"),
		"wav":  makeAudio(t, "a.wav", "-ar", "44100", "-ac", "2"),
	}
	for name, in := range inputs {
		wav, err := Converter{}.ToWav16kMono(context.Background(), in)
		if err != nil {
			t.Errorf("%s: %v", name, err)
			continue
		}
		if len(wav) < 44 || string(wav[:4]) != "RIFF" || string(wav[8:12]) != "WAVE" {
			t.Errorf("%s: not a WAV", name)
			continue
		}
		channels := binary.LittleEndian.Uint16(wav[22:24])
		rate := binary.LittleEndian.Uint32(wav[24:28])
		bits := binary.LittleEndian.Uint16(wav[34:36])
		if channels != 1 || rate != 16000 || bits != 16 {
			t.Errorf("%s: channels=%d rate=%d bits=%d, want 1/16000/16", name, channels, rate, bits)
		}
		if len(wav) < 16000*2/2 { // at least ~0.5 s of audio
			t.Errorf("%s: output too short (%d bytes)", name, len(wav))
		}
	}
}

func TestToOggOpus(t *testing.T) {
	needFFmpeg(t)
	in := makeAudio(t, "a.webm", "-c:a", "libopus")
	ogg, err := Converter{}.ToOggOpus(context.Background(), in)
	if err != nil {
		t.Fatal(err)
	}
	if !bytes.HasPrefix(ogg, []byte("OggS")) || !bytes.Contains(ogg[:200], []byte("OpusHead")) {
		t.Error("output is not Ogg/Opus")
	}
}

func TestConvertErrorsAndCleanup(t *testing.T) {
	needFFmpeg(t)
	tmp := t.TempDir()
	t.Setenv("TMPDIR", tmp)

	if _, err := (Converter{}).ToWav16kMono(context.Background(), nil); err == nil {
		t.Error("empty input must error")
	}
	if _, err := (Converter{}).ToWav16kMono(context.Background(), []byte("definitely not audio")); err == nil {
		t.Error("garbage input must error")
	}
	if _, err := (Converter{Bin: "no-such-ffmpeg-binary"}).ToOggOpus(context.Background(), []byte("x")); err == nil {
		t.Error("missing binary must error")
	}
	left, _ := os.ReadDir(tmp)
	if len(left) != 0 {
		t.Errorf("temp files left behind: %v", left)
	}
}
