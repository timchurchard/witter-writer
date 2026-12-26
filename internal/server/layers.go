package server

import (
	"net/http"
	"sort"
	"strings"
	"time"

	"github.com/timchurchard/witter-writer/internal/middleware"
	"github.com/timchurchard/witter-writer/internal/rebuild"
	"github.com/timchurchard/witter-writer/internal/storage"
)

const (
	layersRecentBlobs  = 20
	layersRecentEvents = 50
	// A single-document view can reach further back: only its own captures show.
	layersDocBlobs  = 200
	layersDocEvents = 200
)

type layerAudio struct {
	ID   string    `json:"id"`
	Time time.Time `json:"time"`
	Size int64     `json:"size"`
	Kind string    `json:"kind"` // "input" or "answer"
}

type layerText struct {
	ID   string `json:"id"`
	Text string `json:"text"`
}

type layerTranscript struct {
	ID       string `json:"id"`
	Markdown string `json:"markdown"`
}

// handleLayers returns the newest Layer 0/1/2 items for the inspector tab.
// With ?doc=<path> only events that targeted that document are returned.
func (s *Server) handleLayers(w http.ResponseWriter, r *http.Request) {
	ctx, user := r.Context(), middleware.UserID(r.Context())
	doc := r.URL.Query().Get("doc")
	blobLimit, eventLimit := layersRecentBlobs, layersRecentEvents
	if doc != "" {
		blobLimit, eventLimit = layersDocBlobs, layersDocEvents
	}

	audioBlobs, err := s.Blobs.List(ctx, user, dirAudio)
	if err != nil {
		s.fail(w, r, 500, "could not list audio", err)
		return
	}
	ttsBlobs, err := s.Blobs.List(ctx, user, dirTTS)
	if err != nil {
		s.fail(w, r, 500, "could not list audio", err)
		return
	}
	textBlobs, err := s.Blobs.List(ctx, user, dirText)
	if err != nil {
		s.fail(w, r, 500, "could not list text", err)
		return
	}
	transBlobs, err := s.Blobs.List(ctx, user, dirTrans)
	if err != nil {
		s.fail(w, r, 500, "could not list transcripts", err)
		return
	}
	events, err := s.Events.List(ctx, user)
	if err != nil {
		s.fail(w, r, 500, "could not list events", err)
		return
	}

	var audios []layerAudio
	for _, b := range audioBlobs {
		audios = append(audios, layerAudio{ID: base(b.Path), Time: b.ModTime, Size: b.Size, Kind: "input"})
	}
	for _, b := range ttsBlobs {
		audios = append(audios, layerAudio{ID: base(b.Path), Time: b.ModTime, Size: b.Size, Kind: "answer"})
	}
	sort.Slice(audios, func(i, j int) bool { return audios[i].ID > audios[j].ID })
	if len(audios) > blobLimit {
		audios = audios[:blobLimit]
	}

	texts := []layerText{}
	for _, b := range newest(textBlobs, blobLimit) {
		if data, err := s.Blobs.Get(ctx, user, b.Path); err == nil {
			texts = append(texts, layerText{ID: base(b.Path), Text: string(data)})
		}
	}
	transcripts := []layerTranscript{}
	for _, b := range newest(transBlobs, blobLimit) {
		if !strings.HasSuffix(b.Path, ".md") {
			continue
		}
		if data, err := s.Blobs.Get(ctx, user, b.Path); err == nil {
			transcripts = append(transcripts, layerTranscript{ID: base(b.Path), Markdown: string(data)})
		}
	}

	recent := make([]storage.Event, 0, eventLimit)
	for i := len(events) - 1; i >= 0 && len(recent) < eventLimit; i-- {
		if doc != "" && events[i].TargetDoc != doc {
			continue
		}
		recent = append(recent, events[i])
	}
	if audios == nil {
		audios = []layerAudio{}
	}
	writeJSON(w, http.StatusOK, map[string]any{
		"audio": audios, "text": texts, "transcripts": transcripts, "events": recent,
		"pending_asks": pendingAskIDs(events),
	})
}

// pendingAskIDs lists the ask_filing events still waiting for an answer.
func pendingAskIDs(events []storage.Event) []string {
	ids := []string{}
	for _, a := range rebuild.Pending(events) {
		ids = append(ids, a.Event.EventID)
	}
	return ids
}

func base(p string) string {
	if i := strings.LastIndex(p, "/"); i >= 0 {
		return p[i+1:]
	}
	return p
}

// newest returns up to n blobs, newest first (names start with a timestamp).
func newest(in []storage.BlobInfo, n int) []storage.BlobInfo {
	out := make([]storage.BlobInfo, 0, n)
	for i := len(in) - 1; i >= 0 && len(out) < n; i-- {
		out = append(out, in[i])
	}
	return out
}
