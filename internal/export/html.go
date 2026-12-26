package export

import (
	"html"
	"strconv"
	"strings"
)

const htmlStyle = `
body { font: 18px/1.6 Georgia, "Times New Roman", serif; max-width: 38em; margin: 2rem auto; padding: 0 1rem; color: #1d1d1b; }
h1, h2, h3 { line-height: 1.25; }
.book-title { text-align: center; font-size: 2.4em; margin: 3em 0 .2em; }
.author { text-align: center; font-style: italic; margin-bottom: 4em; }
.chapter { margin-top: 3em; }
li.todo { list-style: none; margin-left: -1.2em; }
.notes { margin-top: 2em; padding: .6em 1em; background: #fff7e0; border: 1px solid #f0d9a0; font-size: .9em; }
@page { margin: 2.2cm; }
@media print {
  body { font-size: 12pt; max-width: none; margin: 0; padding: 0; }
  .chapter { page-break-before: always; margin-top: 0; }
  .title-page + .chapter { page-break-before: always; }
  .notes { background: none; }
  h1, h2, h3 { page-break-after: avoid; }
  p, li { orphans: 3; widows: 3; }
}
`

// HTML writes one standalone page: inline CSS, no scripts, and a content
// security policy that forbids them even if one were pasted in. Each document
// is a chapter that starts a new printed page, so the browser's "Save as PDF"
// gives a clean manuscript. All text is escaped.
func HTML(docs []Doc, o Options) []byte {
	title := o.Title
	if title == "" && len(docs) > 0 {
		title = docs[0].Title
	}
	var b strings.Builder
	b.WriteString("<!DOCTYPE html>\n<html lang=\"en\">\n<head>\n<meta charset=\"utf-8\">\n")
	b.WriteString("<meta http-equiv=\"Content-Security-Policy\" content=\"default-src 'none'; style-src 'unsafe-inline'\">\n")
	b.WriteString("<meta name=\"viewport\" content=\"width=device-width, initial-scale=1\">\n")
	b.WriteString("<title>" + html.EscapeString(title) + "</title>\n")
	if o.Author != "" {
		b.WriteString("<meta name=\"author\" content=\"" + html.EscapeString(o.Author) + "\">\n")
	}
	b.WriteString("<style>" + htmlStyle + "</style>\n</head>\n<body>\n")
	if o.Book {
		b.WriteString("<header class=\"title-page\">\n<h1 class=\"book-title\">" + html.EscapeString(title) + "</h1>\n")
		if o.Author != "" {
			b.WriteString("<p class=\"author\">by " + html.EscapeString(o.Author) + "</p>\n")
		}
		b.WriteString("</header>\n")
	}
	for _, d := range docs {
		b.WriteString("<section class=\"chapter\">\n")
		if !d.HasOwnTitle() {
			b.WriteString("<h1>" + html.EscapeString(d.Title) + "</h1>\n")
		}
		writeHTMLBlocks(&b, d.Body)
		if o.IncludeNotes && len(d.Notes) > 0 {
			b.WriteString("<aside class=\"notes\">\n<h2>Editorial Notes</h2>\n")
			writeHTMLBlocks(&b, d.Notes)
			b.WriteString("</aside>\n")
		}
		b.WriteString("</section>\n")
	}
	b.WriteString("</body>\n</html>\n")
	return []byte(b.String())
}

func writeHTMLBlocks(b *strings.Builder, blocks []Block) {
	for _, g := range Groups(blocks) {
		switch g.Kind {
		case Heading:
			tag := "h" + strconv.Itoa(g.Level)
			b.WriteString("<" + tag + ">" + html.EscapeString(g.Items[0].Text) + "</" + tag + ">\n")
		case Paragraph:
			b.WriteString("<p>" + html.EscapeString(g.Items[0].Text) + "</p>\n")
		case Bullet, Numbered:
			tag := "ul"
			if g.Kind == Numbered {
				tag = "ol"
			}
			b.WriteString("<" + tag + ">\n")
			for _, it := range g.Items {
				cls := ""
				if it.Todo {
					cls = " class=\"todo\""
				}
				b.WriteString("<li" + cls + ">" + html.EscapeString(Glyph(it)+it.Text) + "</li>\n")
			}
			b.WriteString("</" + tag + ">\n")
		}
	}
}
