package export

import (
	"archive/zip"
	"bytes"
	"encoding/xml"
	"io"
	"regexp"
	"sort"
	"strings"
	"testing"
	"time"
)

const sample = "# Chapter 2\n\nFelix hesitated\nat the door. <!-- ev:ev_1 -->\n\n\n\n## A list\n- one\n* two [x] not a todo\n1. first\n2) second\n- [ ] open\n- [x] done\n\n#### too deep\n\nlast.\n\n## Editorial Notes\n\n- remember the bowl <!-- ev:ev_2 -->\n"

func TestParseDoc(t *testing.T) {
	d := ParseDoc("book/chapter_02.md", sample)
	if strings.Contains(d.Raw, "ev:") || strings.Contains(d.RawNotes, "ev:") || strings.Contains(d.Raw, "Editorial") {
		t.Fatalf("raw = %q / %q", d.Raw, d.RawNotes)
	}
	if d.Title != "Chapter 2" || !d.HasOwnTitle() {
		t.Fatalf("title = %q", d.Title)
	}
	want := []Block{
		{Kind: Heading, Level: 1, Text: "Chapter 2"},
		{Kind: Paragraph, Text: "Felix hesitated at the door."}, // soft wrap joined, marker gone
		{Kind: Heading, Level: 2, Text: "A list"},
		{Kind: Bullet, Text: "one"},
		{Kind: Bullet, Text: "two [x] not a todo"},
		{Kind: Numbered, Text: "first"},
		{Kind: Numbered, Text: "second"},
		{Kind: Bullet, Text: "open", Todo: true},
		{Kind: Bullet, Text: "done", Todo: true, Done: true},
		{Kind: Paragraph, Text: "#### too deep"}, // only levels 1 to 3 are headings, as in the app
		{Kind: Paragraph, Text: "last."},
	}
	if len(d.Body) != len(want) {
		t.Fatalf("got %d blocks: %+v", len(d.Body), d.Body)
	}
	for i, w := range want {
		if d.Body[i] != w {
			t.Errorf("block %d = %+v, want %+v", i, d.Body[i], w)
		}
	}
	if len(d.Notes) != 1 || d.Notes[0].Text != "remember the bowl" {
		t.Fatalf("notes = %+v", d.Notes)
	}
}

func TestTitleFallsBackToFileName(t *testing.T) {
	d := ParseDoc("book/chapter_03.md", "Just a paragraph.")
	if d.Title != "Chapter 03" || d.HasOwnTitle() {
		t.Fatalf("title = %q", d.Title)
	}
}

func TestNaturalLess(t *testing.T) {
	paths := []string{"b/chapter_10.md", "b/chapter_2.md", "a/z.md", "b/chapter_1.md", "b/Chapter_03.md", "b/chapter_02a.md"}
	sort.Slice(paths, func(i, j int) bool { return NaturalLess(paths[i], paths[j]) })
	want := []string{"a/z.md", "b/chapter_1.md", "b/chapter_2.md", "b/chapter_02a.md", "b/Chapter_03.md", "b/chapter_10.md"}
	for i := range want {
		if paths[i] != want[i] {
			t.Fatalf("order = %v", paths)
		}
	}
}

func TestMarkdownAndText(t *testing.T) {
	a := ParseDoc("a.md", "# One\n\nAlpha.\n\n## Editorial Notes\n\n- note a <!-- ev:x -->")
	b := ParseDoc("b.md", "# Two\n\n- x\n- y\n1. p\n2. q\n- [x] z")

	if got := string(Markdown([]Doc{a}, Options{})); got != "# One\n\nAlpha.\n" {
		t.Fatalf("single md = %q", got)
	}
	md := string(Markdown([]Doc{a, b}, Options{Title: "My Book", Author: "A. Writer", Book: true, IncludeNotes: true}))
	for _, w := range []string{"# My Book\n\nby A. Writer", "Alpha.\n\n## Editorial Notes\n\n- note a\n\n---\n\n# Two"} {
		if !strings.Contains(md, w) {
			t.Errorf("md missing %q in:\n%s", w, md)
		}
	}
	if strings.Contains(md, "ev:") {
		t.Fatal("marker in markdown")
	}
	if strings.Contains(string(Markdown([]Doc{a}, Options{})), "note a") {
		t.Fatal("notes included by default")
	}

	txt := string(Text([]Doc{a, b}, Options{Title: "My Book", Book: true}))
	want := "My Book\n\n\nOne\n\nAlpha.\n\n\nTwo\n\n- x\n- y\n\n1. p\n2. q\n\n- [x] z\n"
	if txt != want {
		t.Fatalf("text:\n%q\nwant\n%q", txt, want)
	}
}

func TestZip(t *testing.T) {
	a := ParseDoc("book/chapter_01.md", "# One\n\nAlpha. <!-- ev:x -->")
	b := ParseDoc("book/sub/notes.md", "Notes.\n\n## Editorial Notes\n\n- n")
	data, err := Zip([]Doc{a, b}, Options{IncludeNotes: true})
	if err != nil {
		t.Fatal(err)
	}
	zr, err := zip.NewReader(bytes.NewReader(data), int64(len(data)))
	if err != nil {
		t.Fatal(err)
	}
	got := map[string]string{}
	for _, f := range zr.File {
		rc, _ := f.Open()
		body, _ := io.ReadAll(rc)
		rc.Close()
		got[f.Name] = string(body)
	}
	if got["book/chapter_01.md"] != "# One\n\nAlpha.\n" || !strings.Contains(got["book/sub/notes.md"], "## Editorial Notes") || len(got) != 2 {
		t.Fatalf("zip = %q", got)
	}
}

func TestZipRefusesBadNames(t *testing.T) {
	for _, p := range []string{"../x.md", "/abs.md", "a//b.md", "a/./b.md", "a\\b.md", ""} {
		if _, err := Zip([]Doc{{Path: p}}, Options{}); err == nil {
			t.Errorf("accepted %q", p)
		}
	}
	if _, err := Zip([]Doc{{Path: "a.md"}, {Path: "a.md"}}, Options{}); err == nil {
		t.Error("accepted a duplicate name")
	}
}

func TestSafeName(t *testing.T) {
	for in, want := range map[string]string{
		"My Book":                   "My Book",
		"../../etc/passwd":          "etcpasswd",
		"a\"b\r\nX-Evil: 1":         "abX-Evil 1",
		"..hidden":                  "hidden",
		"日本語":                       "export",
		"":                          "export",
		strings.Repeat("long ", 40): strings.TrimSpace(strings.Repeat("long ", 12)),
	} {
		if got := SafeName(in); got != want {
			t.Errorf("SafeName(%q) = %q, want %q", in, got, want)
		}
	}
}

func TestHTML(t *testing.T) {
	a := ParseDoc("a.md", "# One <b>\n\nAlpha & \"omega\". <script>alert(1)</script>\n\n- x\n- [x] y\n\n## Editorial Notes\n\n- note <img src=x onerror=alert(1)>")
	b := ParseDoc("book/chapter_02.md", "No heading here.")
	out := string(HTML([]Doc{a, b}, Options{Title: `T "&" <i>`, Author: "A <b>", Book: true, IncludeNotes: true}))
	for _, bad := range []string{"<script>", "<b>", "<i>", "<img", "ev:"} {
		if strings.Contains(out, bad) {
			t.Errorf("unescaped %q in:\n%s", bad, out)
		}
	}
	for _, want := range []string{
		"<title>T &#34;&amp;&#34; &lt;i&gt;</title>", "Content-Security-Policy", "default-src 'none'",
		"<h1>One &lt;b&gt;</h1>", "<p>Alpha &amp; &#34;omega&#34;. &lt;script&gt;alert(1)&lt;/script&gt;</p>",
		"<ul>\n<li>x</li>\n<li class=\"todo\">☑ y</li>\n</ul>", "<h2>Editorial Notes</h2>", "by A &lt;b&gt;",
		"<h1>Chapter 02</h1>", // a document with no heading of its own gets one
	} {
		if !strings.Contains(out, want) {
			t.Errorf("missing %q in:\n%s", want, out)
		}
	}
	if strings.Count(out, `<section class="chapter">`) != 2 || strings.Count(out, "</section>") != 2 {
		t.Error("expected one section per document")
	}
	if strings.Contains(string(HTML([]Doc{a}, Options{})), "Editorial Notes") {
		t.Error("notes included by default")
	}
}

// unzipAll returns the parts of an OOXML or EPUB zip and fails if any .xml,
// .rels, .xhtml or .opf part is not well-formed XML.
func unzipAll(t *testing.T, data []byte) map[string]string {
	t.Helper()
	zr, err := zip.NewReader(bytes.NewReader(data), int64(len(data)))
	if err != nil {
		t.Fatal(err)
	}
	out := map[string]string{}
	for _, f := range zr.File {
		rc, _ := f.Open()
		b, _ := io.ReadAll(rc)
		rc.Close()
		out[f.Name] = string(b)
		if strings.HasSuffix(f.Name, ".xml") || strings.HasSuffix(f.Name, ".rels") || strings.HasSuffix(f.Name, ".xhtml") || strings.HasSuffix(f.Name, ".opf") || strings.HasSuffix(f.Name, ".ncx") {
			dec := xml.NewDecoder(bytes.NewReader(b))
			for {
				if _, err := dec.Token(); err != nil {
					if err != io.EOF {
						t.Errorf("%s is not well-formed XML: %v", f.Name, err)
					}
					break
				}
			}
		}
	}
	return out
}

func TestDOCX(t *testing.T) {
	a := ParseDoc("a.md", "# One\n\nAlpha & <b>beta</b> ]]> \x01 \"q\".\n\n1. first\n2. second\n\n- x\n- [x] y\n\n## Sub\n\n1. again\n\n## Editorial Notes\n\n- a note")
	b := ParseDoc("book/chapter_02.md", "No heading.")
	data, err := DOCX([]Doc{a, b}, Options{Title: "T & <T>", Author: "A. \x02 Writer", Book: true, IncludeNotes: true})
	if err != nil {
		t.Fatal(err)
	}
	parts := unzipAll(t, data)
	for _, name := range []string{"[Content_Types].xml", "_rels/.rels", "word/document.xml", "word/styles.xml", "word/numbering.xml", "word/_rels/document.xml.rels", "docProps/core.xml"} {
		if parts[name] == "" {
			t.Errorf("missing part %s", name)
		}
	}
	doc := parts["word/document.xml"]
	for _, want := range []string{
		`<w:pStyle w:val="Title"/></w:pPr><w:r><w:t xml:space="preserve">T &amp; &lt;T&gt;</w:t>`,
		`by A.  Writer`, // the control character is dropped, not escaped
		`Alpha &amp; &lt;b&gt;beta&lt;/b&gt; ]]&gt;  &quot;q&quot;.`,
		`<w:pStyle w:val="Heading1"/><w:pageBreakBefore/>`, // chapters start on a new page
		`☑ y`, `Chapter 02`, `Editorial Notes`,
	} {
		if !strings.Contains(doc, want) {
			t.Errorf("document.xml missing %q", want)
		}
	}
	if strings.Contains(doc, "<b>") || strings.Contains(doc, "\x01") {
		t.Error("unescaped or illegal characters in document.xml")
	}
	// Each numbered list is its own instance that restarts at 1.
	num := parts["word/numbering.xml"]
	if strings.Count(num, "<w:startOverride") != 2 || !strings.Contains(doc, `<w:numId w:val="3"/>`) {
		t.Errorf("numbering: %s", num)
	}
	if !strings.Contains(parts["docProps/core.xml"], "<dc:title>T &amp; &lt;T&gt;</dc:title>") {
		t.Error("core properties")
	}
	if strings.Contains(unzipAll(t, DOCXMust(t, []Doc{a}, Options{}))["word/document.xml"], "Editorial Notes") {
		t.Error("notes included by default")
	}
}

func DOCXMust(t *testing.T, d []Doc, o Options) []byte {
	t.Helper()
	b, err := DOCX(d, o)
	if err != nil {
		t.Fatal(err)
	}
	return b
}

func TestEPUB(t *testing.T) {
	a := ParseDoc("a.md", "# One <b>\n\nAlpha & <script>x</script> ]]> \x03.\n\n- x\n- [ ] y\n\n## Editorial Notes\n\n- a note")
	b := ParseDoc("book/chapter_02.md", "No heading.")
	data, err := EPUB([]Doc{a, b}, Options{Title: "T & <T>", Author: "A", Book: true, IncludeNotes: true, Modified: time.Date(2026, 1, 2, 3, 4, 5, 0, time.UTC)})
	if err != nil {
		t.Fatal(err)
	}
	// The mimetype entry is first, stored and unadorned.
	zr, err := zip.NewReader(bytes.NewReader(data), int64(len(data)))
	if err != nil {
		t.Fatal(err)
	}
	first := zr.File[0]
	if first.Name != "mimetype" || first.Method != zip.Store || len(first.Extra) != 0 {
		t.Fatalf("first entry = %+v", first.FileHeader)
	}
	parts := unzipAll(t, data)
	if parts["mimetype"] != "application/epub+zip" || !strings.Contains(parts["META-INF/container.xml"], `full-path="OEBPS/content.opf"`) {
		t.Fatal("mimetype or container wrong")
	}
	opf := parts["OEBPS/content.opf"]
	for _, want := range []string{`<dc:title>T &amp; &lt;T&gt;</dc:title>`, `<dc:creator>A</dc:creator>`, `<dc:language>en</dc:language>`,
		`dcterms:modified">2026-01-02T03:04:05Z<`, `properties="nav"`, `unique-identifier="bookid"`} {
		if !strings.Contains(opf, want) {
			t.Errorf("opf missing %q", want)
		}
	}
	// Every manifest item exists as a part, and every spine item is in the manifest.
	for _, m := range regexp.MustCompile(`<item id="([^"]+)" href="([^"]+)"`).FindAllStringSubmatch(opf, -1) {
		if parts["OEBPS/"+m[2]] == "" {
			t.Errorf("manifest item %s (%s) has no part", m[1], m[2])
		}
	}
	for _, m := range regexp.MustCompile(`<itemref idref="([^"]+)"`).FindAllStringSubmatch(opf, -1) {
		if !strings.Contains(opf, `<item id="`+m[1]+`"`) {
			t.Errorf("spine item %s not in manifest", m[1])
		}
	}
	// Chapter titles come back in the navigation document.
	nav := parts["OEBPS/nav.xhtml"]
	for _, want := range []string{`<a href="chapter_001.xhtml">One &lt;b&gt;</a>`, `<a href="chapter_002.xhtml">Chapter 02</a>`, `epub:type="toc"`} {
		if !strings.Contains(nav, want) {
			t.Errorf("nav missing %q:\n%s", want, nav)
		}
	}
	ch := parts["OEBPS/chapter_001.xhtml"]
	if strings.Contains(ch, "<script>") || strings.Contains(ch, "\x03") || !strings.Contains(ch, "Alpha &amp; &lt;script&gt;x&lt;/script&gt; ]]&gt; .") || !strings.Contains(ch, "Editorial Notes") {
		t.Errorf("chapter:\n%s", ch)
	}
	// The same input gives the same book, with the same identifier.
	again, _ := EPUB([]Doc{a, b}, Options{Title: "T & <T>", Author: "A", Book: true, IncludeNotes: true, Modified: time.Date(2026, 1, 2, 3, 4, 5, 0, time.UTC)})
	if !bytes.Equal(data, again) {
		t.Error("output is not deterministic")
	}
}
