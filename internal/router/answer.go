package router

import (
	"context"
	"fmt"
	"regexp"
	"strings"

	"github.com/timchurchard/witter-writer/internal/llm"
)

// NamedDoc is a Layer 3 document supplied as query context.
type NamedDoc struct {
	Path    string
	Content string
}

var markerRe = regexp.MustCompile(`[ \t]*<!-- ev:[^>]*-->\n?`)

// StripMarkers removes hidden event markers so the LLM sees clean Markdown.
func StripMarkers(s string) string { return markerRe.ReplaceAllString(s, "\n") }

const answerPrompt = `You are the co-author assistant for a fiction writer.
Answer the question using ONLY the project documents provided. Be concise
(1 to 4 sentences, plain text, no Markdown) because the answer may be read
aloud. If the documents do not contain the answer, say so briefly; for
"what should happen next" questions you may suggest an idea, but say it is a
suggestion.`

// Answer answers a read-only question from the supplied documents.
func Answer(ctx context.Context, c llm.Client, userID, question string, docs []NamedDoc) (string, error) {
	var b strings.Builder
	for _, d := range docs {
		fmt.Fprintf(&b, "=== %s ===\n%s\n\n", d.Path, strings.TrimSpace(StripMarkers(d.Content)))
	}
	resp, err := c.Chat(ctx, userID, llm.Request{
		Messages: []llm.Message{
			{Role: "system", Content: answerPrompt},
			{Role: "user", Content: "PROJECT DOCUMENTS:\n" + b.String() + "QUESTION: " + question},
		},
		Temperature: 0.4,
	})
	if err != nil {
		return "", err
	}
	return strings.TrimSpace(resp.Content), nil
}
