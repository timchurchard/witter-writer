package export

import (
	"archive/zip"
	"bytes"
	"crypto/sha256"
	"encoding/hex"
	"fmt"
	"strconv"
	"strings"
	"time"
)

const epubCSS = `body { font-family: Georgia, serif; line-height: 1.5; }
h1 { margin: 1.5em 0 .8em; } h2, h3 { margin: 1.2em 0 .5em; }
.book-title { text-align: center; font-size: 2.2em; margin-top: 30%; }
.author { text-align: center; font-style: italic; }
li.todo { list-style: none; }
.notes { border-top: 1px solid #999; margin-top: 2em; font-size: .9em; }
`

// EPUB writes an EPUB 3 book: a title page for a book, one XHTML file per
// document, a navigation document and basic metadata. The mimetype entry comes
// first and is stored uncompressed, as the format requires. All text is escaped.
func EPUB(docs []Doc, o Options) ([]byte, error) {
	title := o.Title
	if title == "" && len(docs) > 0 {
		title = docs[0].Title
	}
	modified := o.Modified
	if modified.IsZero() {
		modified = time.Unix(0, 0)
	}

	type page struct{ file, id, title, body string }
	var pages []page
	if o.Book {
		body := `<h1 class="book-title">` + xmlText(title) + `</h1>`
		if o.Author != "" {
			body += `<p class="author">by ` + xmlText(o.Author) + `</p>`
		}
		pages = append(pages, page{"title.xhtml", "title", title, body})
	}
	h := sha256.New()
	h.Write([]byte(title + "\x00" + o.Author))
	for i, d := range docs {
		var b strings.Builder
		if !d.HasOwnTitle() {
			b.WriteString("<h1>" + xmlText(d.Title) + "</h1>\n")
		}
		writeXHTMLBlocks(&b, d.Body)
		if o.IncludeNotes && len(d.Notes) > 0 {
			b.WriteString("<div class=\"notes\">\n<h2>Editorial Notes</h2>\n")
			writeXHTMLBlocks(&b, d.Notes)
			b.WriteString("</div>\n")
		}
		h.Write([]byte("\x00" + d.Path + "\x00" + d.Raw))
		pages = append(pages, page{fmt.Sprintf("chapter_%03d.xhtml", i+1), fmt.Sprintf("ch%d", i+1), d.Title, b.String()})
	}
	sum := hex.EncodeToString(h.Sum(nil))
	uuid := sum[0:8] + "-" + sum[8:12] + "-" + sum[12:16] + "-" + sum[16:20] + "-" + sum[20:32]

	xhtml := func(title, body string) string {
		return xmlDecl + `<html xmlns="http://www.w3.org/1999/xhtml" xmlns:epub="http://www.idpf.org/2007/ops" xml:lang="en" lang="en"><head><meta charset="utf-8"/><title>` +
			xmlText(title) + `</title><link rel="stylesheet" type="text/css" href="style.css"/></head><body>` + "\n" + body + `</body></html>` + "\n"
	}

	var manifest, spine, toc strings.Builder
	manifest.WriteString(`<item id="nav" href="nav.xhtml" media-type="application/xhtml+xml" properties="nav"/>` +
		`<item id="css" href="style.css" media-type="text/css"/>`)
	for _, p := range pages {
		manifest.WriteString(`<item id="` + p.id + `" href="` + p.file + `" media-type="application/xhtml+xml"/>`)
		spine.WriteString(`<itemref idref="` + p.id + `"/>`)
		toc.WriteString(`<li><a href="` + p.file + `">` + xmlText(p.title) + `</a></li>`)
	}
	creator := ""
	if o.Author != "" {
		creator = `<dc:creator>` + xmlText(o.Author) + `</dc:creator>`
	}
	opf := xmlDecl + `<package xmlns="http://www.idpf.org/2007/opf" version="3.0" unique-identifier="bookid"><metadata xmlns:dc="http://purl.org/dc/elements/1.1/">` +
		`<dc:identifier id="bookid">urn:uuid:` + uuid + `</dc:identifier><dc:title>` + xmlText(title) + `</dc:title>` + creator +
		`<dc:language>en</dc:language><meta property="dcterms:modified">` + modified.UTC().Format("2006-01-02T15:04:05Z") + `</meta></metadata>` +
		`<manifest>` + manifest.String() + `</manifest><spine>` + spine.String() + `</spine></package>`
	nav := xhtml(title, `<nav epub:type="toc" id="toc"><h1>Contents</h1><ol>`+toc.String()+`</ol></nav>`+"\n")

	var buf bytes.Buffer
	zw := zip.NewWriter(&buf)
	// The mimetype entry must be first and stored, with no extra field.
	mw, err := zw.CreateHeader(&zip.FileHeader{Name: "mimetype", Method: zip.Store})
	if err != nil {
		return nil, err
	}
	if _, err := mw.Write([]byte("application/epub+zip")); err != nil {
		return nil, err
	}
	write := func(name, data string) error {
		w, err := zw.Create(name)
		if err != nil {
			return err
		}
		_, err = w.Write([]byte(data))
		return err
	}
	files := [][2]string{
		{"META-INF/container.xml", xmlDecl + `<container version="1.0" xmlns="urn:oasis:names:tc:opendocument:xmlns:container"><rootfiles><rootfile full-path="OEBPS/content.opf" media-type="application/oebps-package+xml"/></rootfiles></container>`},
		{"OEBPS/content.opf", opf},
		{"OEBPS/nav.xhtml", nav},
		{"OEBPS/style.css", epubCSS},
	}
	for _, p := range pages {
		files = append(files, [2]string{"OEBPS/" + p.file, xhtml(p.title, p.body)})
	}
	for _, f := range files {
		if err := write(f[0], f[1]); err != nil {
			return nil, err
		}
	}
	if err := zw.Close(); err != nil {
		return nil, err
	}
	return buf.Bytes(), nil
}

// writeXHTMLBlocks is like writeHTMLBlocks but well-formed XML.
func writeXHTMLBlocks(b *strings.Builder, blocks []Block) {
	for _, g := range Groups(blocks) {
		switch g.Kind {
		case Heading:
			tag := "h" + strconv.Itoa(g.Level)
			b.WriteString("<" + tag + ">" + xmlText(g.Items[0].Text) + "</" + tag + ">\n")
		case Paragraph:
			b.WriteString("<p>" + xmlText(g.Items[0].Text) + "</p>\n")
		case Bullet, Numbered:
			tag := "ul"
			if g.Kind == Numbered {
				tag = "ol"
			}
			b.WriteString("<" + tag + ">\n")
			for _, it := range g.Items {
				cls := ""
				if it.Todo {
					cls = ` class="todo"`
				}
				b.WriteString("<li" + cls + ">" + xmlText(Glyph(it)+it.Text) + "</li>\n")
			}
			b.WriteString("</" + tag + ">\n")
		}
	}
}
