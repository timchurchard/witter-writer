// Package export turns the live Markdown documents into files a writer can
// take elsewhere: Markdown, plain text, a zip of the originals, and later HTML,
// DOCX and EPUB. It only reads Layer 3 text. It records nothing, and it never
// sees events, audio or user ids, so none of that can leak into a file.
//
// The parser understands the same small Markdown subset as the app's own
// renderer (web/app.js renderBlocks): headings 1 to 3, bullet and numbered
// lists, todo bullets and paragraphs. Anything else is literal text, exactly as
// it looks on screen. Every writer escapes what it emits.
package export

import (
	"path"
	"regexp"
	"strings"
	"time"
	"unicode"
)

// Kind is the type of a Block.
type Kind int

const (
	Paragraph Kind = iota
	Heading        // Level 1 to 3
	Bullet
	Numbered
)

// Block is one paragraph, heading or list item.
type Block struct {
	Kind  Kind
	Level int    // heading level
	Text  string // one line, no markers
	// Todo is set for "[ ]" and "[x]" items. Done says which.
	Todo, Done bool
}

// Doc is one document, parsed.
type Doc struct {
	Path  string
	Title string
	Body  []Block
	Notes []Block // the Editorial Notes section, without its heading
	// Raw is the cleaned Markdown body (no markers); RawNotes the notes text.
	Raw, RawNotes string
}

// Options choose what a file contains.
type Options struct {
	Title        string
	Author       string
	IncludeNotes bool
	// Book is true for several documents joined into one file.
	Book bool
	// Modified is the "last modified" time written into an EPUB. Zero is fine.
	Modified time.Time
}

const notesMarker = "\n## Editorial Notes"

var (
	commentRe = regexp.MustCompile(`[ \t]*<!--[\s\S]*?-->[ \t]*`)
	blankRe   = regexp.MustCompile(`\n{3,}`)
	headingRe = regexp.MustCompile(`^(#{1,3})\s+(.*)$`)
	bulletRe  = regexp.MustCompile(`^\s*[-*]\s+(.*)$`)
	orderedRe = regexp.MustCompile(`^\s*\d+[.)]\s+(.*)$`)
	todoRe    = regexp.MustCompile(`^\[( |x|X)\]\s+(.*)$`)
)

// Clean removes provenance markers and any other HTML comment, normalises line
// ends and collapses runs of blank lines.
func Clean(s string) string {
	s = strings.ReplaceAll(s, "\r\n", "\n")
	s = commentRe.ReplaceAllString(s, "")
	return strings.TrimSpace(blankRe.ReplaceAllString(s, "\n\n"))
}

// splitNotes separates the story from the "## Editorial Notes" section.
func splitNotes(raw string) (body, notes string) {
	i := strings.Index(raw, notesMarker)
	if i < 0 {
		return raw, ""
	}
	return raw[:i], strings.TrimPrefix(strings.TrimLeft(raw[i:], "\n"), "## Editorial Notes")
}

// ParseDoc cleans and parses one document's raw text.
func ParseDoc(p, raw string) Doc {
	body, notes := splitNotes(raw)
	d := Doc{Path: p, Raw: Clean(body), RawNotes: Clean(notes)}
	d.Body = ParseBlocks(d.Raw)
	d.Notes = ParseBlocks(d.RawNotes)
	d.Title = d.heading()
	return d
}

// heading is the first level-1 heading if the document opens with one, else a
// title made from the file name.
func (d Doc) heading() string {
	if len(d.Body) > 0 && d.Body[0].Kind == Heading && d.Body[0].Level == 1 {
		return d.Body[0].Text
	}
	return LabelFor(d.Path)
}

// HasOwnTitle reports whether the document opens with its own # heading.
func (d Doc) HasOwnTitle() bool {
	return len(d.Body) > 0 && d.Body[0].Kind == Heading && d.Body[0].Level == 1
}

// LabelFor is a readable name for a path: chapter_01.md becomes "Chapter 01".
func LabelFor(p string) string {
	name := strings.ReplaceAll(strings.TrimSuffix(path.Base(p), ".md"), "_", " ")
	if name == "" || name == "." {
		return p
	}
	return strings.ToUpper(name[:1]) + name[1:]
}

// ParseBlocks splits cleaned Markdown into blocks. Lines of one paragraph are
// joined with a space, like the app's renderer does for soft wraps.
func ParseBlocks(md string) []Block {
	var out []Block
	var para []string
	flush := func() {
		if len(para) > 0 {
			out = append(out, Block{Kind: Paragraph, Text: strings.Join(para, " ")})
		}
		para = nil
	}
	for _, raw := range strings.Split(md, "\n") {
		line := strings.TrimRight(raw, " \t")
		if strings.TrimSpace(line) == "" {
			flush()
			continue
		}
		if m := headingRe.FindStringSubmatch(line); m != nil {
			flush()
			out = append(out, Block{Kind: Heading, Level: len(m[1]), Text: strings.TrimSpace(m[2])})
			continue
		}
		kind, item := Kind(-1), ""
		if m := bulletRe.FindStringSubmatch(line); m != nil {
			kind, item = Bullet, m[1]
		} else if m := orderedRe.FindStringSubmatch(line); m != nil {
			kind, item = Numbered, m[1]
		}
		if kind >= 0 {
			flush()
			b := Block{Kind: kind, Text: strings.TrimSpace(item)}
			if m := todoRe.FindStringSubmatch(item); m != nil {
				b.Todo, b.Done, b.Text = true, m[1] != " ", strings.TrimSpace(m[2])
			}
			out = append(out, b)
			continue
		}
		para = append(para, strings.TrimSpace(line))
	}
	flush()
	return out
}

// NaturalLess orders paths so that chapter_2 comes before chapter_10.
func NaturalLess(a, b string) bool {
	a, b = strings.ToLower(a), strings.ToLower(b)
	for a != "" && b != "" {
		if isDigit(a[0]) && isDigit(b[0]) {
			na, ra := digits(a)
			nb, rb := digits(b)
			if na != nb {
				return len(na) < len(nb) || (len(na) == len(nb) && na < nb)
			}
			a, b = ra, rb
			continue
		}
		if a[0] != b[0] {
			return a[0] < b[0]
		}
		a, b = a[1:], b[1:]
	}
	return len(a) < len(b)
}

func isDigit(c byte) bool { return c >= '0' && c <= '9' }

// digits splits a leading run of digits, without leading zeros, from the rest.
func digits(s string) (num, rest string) {
	i := 0
	for i < len(s) && isDigit(s[i]) {
		i++
	}
	return strings.TrimLeft(s[:i], "0"), s[i:]
}

// SafeName makes a file name from a title: letters, digits, spaces, dashes and
// underscores only, no leading dot, at most 60 characters. It is never empty.
func SafeName(title string) string {
	var b strings.Builder
	for _, r := range title {
		switch {
		case r < 128 && (unicode.IsLetter(r) || unicode.IsDigit(r)):
			b.WriteRune(r)
		case r == ' ' || r == '-' || r == '_':
			b.WriteRune(r)
		}
	}
	s := strings.Trim(strings.Join(strings.Fields(b.String()), " "), " -_.")
	if len(s) > 60 {
		s = strings.TrimSpace(s[:60])
	}
	if s == "" {
		return "export"
	}
	return s
}
