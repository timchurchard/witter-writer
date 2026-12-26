package export

import (
	"archive/zip"
	"bytes"
	"fmt"
	"strings"
)

// Markdown writes the documents as one Markdown file. A single document is its
// cleaned text. Several are joined with a horizontal rule, under the book
// title when there is one. Notes follow their document when asked for.
func Markdown(docs []Doc, o Options) []byte {
	var parts []string
	if o.Book && o.Title != "" {
		head := "# " + o.Title
		if o.Author != "" {
			head += "\n\nby " + o.Author
		}
		parts = append(parts, head)
	}
	for _, d := range docs {
		part := d.Raw
		if o.IncludeNotes && d.RawNotes != "" {
			part += "\n\n## Editorial Notes\n\n" + d.RawNotes
		}
		parts = append(parts, part)
	}
	return []byte(strings.Join(parts, "\n\n---\n\n") + "\n")
}

// Text writes plain text: headings as lines, lists with simple markers.
func Text(docs []Doc, o Options) []byte {
	var b strings.Builder
	if o.Book && o.Title != "" {
		b.WriteString(o.Title + "\n")
		if o.Author != "" {
			b.WriteString("by " + o.Author + "\n")
		}
		b.WriteString("\n\n")
	}
	for i, d := range docs {
		if i > 0 {
			b.WriteString("\n\n")
		}
		writeText(&b, d.Body)
		if o.IncludeNotes && len(d.Notes) > 0 {
			b.WriteString("\nEditorial Notes\n\n")
			writeText(&b, d.Notes)
		}
	}
	return []byte(strings.TrimRight(b.String(), "\n") + "\n")
}

func writeText(b *strings.Builder, blocks []Block) {
	n := 0
	for i, bl := range blocks {
		if bl.Kind != Numbered {
			n = 0
		}
		switch bl.Kind {
		case Heading:
			b.WriteString(bl.Text + "\n")
		case Paragraph:
			b.WriteString(bl.Text + "\n")
		case Bullet, Numbered:
			prefix := "- "
			if bl.Kind == Numbered {
				n++
				prefix = fmt.Sprintf("%d. ", n)
			}
			if bl.Todo {
				box := "[ ] "
				if bl.Done {
					box = "[x] "
				}
				prefix += box
			}
			b.WriteString(prefix + bl.Text + "\n")
		}
		// A blank line between blocks, except inside a run of list items.
		if i+1 < len(blocks) && !(isList(bl) && isList(blocks[i+1]) && bl.Kind == blocks[i+1].Kind) {
			b.WriteString("\n")
		}
	}
}

func isList(b Block) bool { return b.Kind == Bullet || b.Kind == Numbered }

// Zip packs each document as its own Markdown file at its original path.
func Zip(docs []Doc, o Options) ([]byte, error) {
	var buf bytes.Buffer
	zw := zip.NewWriter(&buf)
	seen := map[string]bool{}
	for _, d := range docs {
		if err := checkEntryName(d.Path, seen); err != nil {
			return nil, err
		}
		w, err := zw.Create(d.Path)
		if err != nil {
			return nil, err
		}
		body := d.Raw
		if o.IncludeNotes && d.RawNotes != "" {
			body += "\n\n## Editorial Notes\n\n" + d.RawNotes
		}
		if _, err := w.Write([]byte(body + "\n")); err != nil {
			return nil, err
		}
	}
	if err := zw.Close(); err != nil {
		return nil, err
	}
	return buf.Bytes(), nil
}

// checkEntryName refuses a zip entry name that is absolute, climbs out with
// "..", has a backslash or an empty segment, or repeats an earlier name.
func checkEntryName(name string, seen map[string]bool) error {
	if name == "" || strings.HasPrefix(name, "/") || strings.Contains(name, "\\") || seen[name] {
		return fmt.Errorf("export: bad entry name %q", name)
	}
	for _, seg := range strings.Split(name, "/") {
		if seg == "" || seg == "." || seg == ".." {
			return fmt.Errorf("export: bad entry name %q", name)
		}
	}
	seen[name] = true
	return nil
}
