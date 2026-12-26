// Package feed derives writing sessions from the Layer 2 event log for the
// home screen. Sessions are never stored: Sessions is a pure function of the
// events, so the feed can always be recomputed.
package feed

import (
	"encoding/json"
	"sort"
	"strings"
	"time"
	"unicode/utf8"

	"github.com/timchurchard/witter-writer/internal/rebuild"
	"github.com/timchurchard/witter-writer/internal/storage"
)

const (
	// DefaultGap is the quiet time that ends a session.
	DefaultGap = 30 * time.Minute

	maxExcerpts   = 4
	excerptLength = 140
)

// DocTouch counts the events that changed one document in a session.
type DocTouch struct {
	Path  string `json:"path"`
	Count int    `json:"count"`
}

// Excerpt is a short piece of text added during a session.
type Excerpt struct {
	Doc  string `json:"doc"`
	Type string `json:"type"`
	Text string `json:"text"`
}

// Session is a run of events with no gap longer than the session gap.
type Session struct {
	ID       string     `json:"id"` // event id of the last event; changes when the session grows
	Start    time.Time  `json:"start"`
	End      time.Time  `json:"end"`
	Captures int        `json:"captures"` // distinct voice/text captures
	Docs     []DocTouch `json:"docs"`
	Created  []string   `json:"created"` // documents and folders made from the tree
	Excerpts []Excerpt  `json:"excerpts"`
	Prompt   string     `json:"prompt,omitempty"` // filled in by the server
}

// Sessions groups events into sessions and returns the newest first, at most
// limit of them (all when limit <= 0). A gap <= 0 uses DefaultGap.
func Sessions(events []storage.Event, gap time.Duration, limit int) []Session {
	if gap <= 0 {
		gap = DefaultGap
	}
	evs := append([]storage.Event(nil), events...)
	sort.SliceStable(evs, func(i, j int) bool { return evs[i].Timestamp.Before(evs[j].Timestamp) })

	out := []Session{}
	var cur *Session
	var last time.Time
	captures := map[string]bool{}
	touched := map[string]int{}

	finish := func() {
		if cur == nil {
			return
		}
		cur.Captures = len(captures)
		for p, n := range touched {
			cur.Docs = append(cur.Docs, DocTouch{Path: p, Count: n})
		}
		sort.Slice(cur.Docs, func(i, j int) bool {
			if cur.Docs[i].Count != cur.Docs[j].Count {
				return cur.Docs[i].Count > cur.Docs[j].Count
			}
			return cur.Docs[i].Path < cur.Docs[j].Path
		})
		out = append(out, *cur)
		cur = nil
	}

	for _, ev := range evs {
		// A held question or a dismissal is not work on a document.
		if ev.ActionType == rebuild.ActionAskFiling || ev.ActionType == rebuild.ActionDismissFiling {
			continue
		}
		if cur == nil || ev.Timestamp.Sub(last) > gap {
			finish()
			cur = &Session{Start: ev.Timestamp, Docs: []DocTouch{}, Created: []string{}, Excerpts: []Excerpt{}}
			captures = map[string]bool{}
			touched = map[string]int{}
		}
		last = ev.Timestamp
		cur.End = ev.Timestamp
		cur.ID = ev.EventID

		switch ev.ActionType {
		case rebuild.ActionCreateDoc:
			cur.Created = append(cur.Created, ev.TargetDoc)
			touched[ev.TargetDoc]++
		case rebuild.ActionRewriteDoc:
			touched[ev.TargetDoc]++
		case rebuild.ActionCompleteTodo, rebuild.ActionReopenTodo:
			touched[rebuild.TodosDoc]++
			if src := ev.SourceLayer0ID; src != "" && src != rebuild.SourceAI && src != "ui" {
				captures[src] = true
			}
		case rebuild.ActionCreateDir:
			cur.Created = append(cur.Created, ev.TargetDoc+"/")
		case rebuild.ActionAddTodo, rebuild.ActionAddNote, rebuild.ActionAppendProse:
			doc := ev.TargetDoc
			if ev.ActionType == rebuild.ActionAddTodo {
				doc = rebuild.TodosDoc
			}
			touched[doc]++
			if ev.SourceLayer0ID != "" && ev.SourceLayer0ID != rebuild.SourceAI {
				captures[ev.SourceLayer0ID] = true
			}
			if len(cur.Excerpts) < maxExcerpts {
				var pl rebuild.Payload
				if json.Unmarshal(ev.Payload, &pl) == nil {
					if t := excerpt(pl.Text); t != "" {
						cur.Excerpts = append(cur.Excerpts, Excerpt{Doc: doc, Type: ev.ActionType, Text: t})
					}
				}
			}
		}
	}
	finish()

	// Newest first.
	for i, j := 0, len(out)-1; i < j; i, j = i+1, j-1 {
		out[i], out[j] = out[j], out[i]
	}
	if limit > 0 && len(out) > limit {
		out = out[:limit]
	}
	return out
}

func excerpt(s string) string {
	s = strings.Join(strings.Fields(s), " ")
	if utf8.RuneCountInString(s) <= excerptLength {
		return s
	}
	r := []rune(s)
	return string(r[:excerptLength-1]) + "…"
}
