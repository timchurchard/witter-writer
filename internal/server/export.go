package server

import (
	"encoding/json"
	"errors"
	"net/http"
	"path"
	"sort"
	"strings"
	"unicode/utf8"

	"github.com/timchurchard/witter-writer/internal/export"
	"github.com/timchurchard/witter-writer/internal/middleware"
	"github.com/timchurchard/witter-writer/internal/rebuild"
	"github.com/timchurchard/witter-writer/internal/storage"
)

const (
	maxExportDocs  = 500
	maxExportBytes = 50 << 20
	maxTitleChars  = 200
)

type exportRequest struct {
	Scope        string   `json:"scope"` // doc, folder or all
	Path         string   `json:"path"`  // the document or folder
	Format       string   `json:"format"`
	IncludeNotes bool     `json:"include_notes"`
	IncludeTodos bool     `json:"include_todos"` // with "all": also todos.md and inbox.md
	Title        string   `json:"title"`
	Author       string   `json:"author"`
	Order        []string `json:"order"` // exactly these documents, in this order
}

// exportFormat knows how to write one file type.
type exportFormat struct {
	ext, contentType string
	write            func(docs []export.Doc, o export.Options) ([]byte, error)
}

var exportFormats = map[string]exportFormat{
	"md": {".md", "text/markdown; charset=utf-8", func(d []export.Doc, o export.Options) ([]byte, error) {
		return export.Markdown(d, o), nil
	}},
	"txt": {".txt", "text/plain; charset=utf-8", func(d []export.Doc, o export.Options) ([]byte, error) {
		return export.Text(d, o), nil
	}},
	"html": {".html", "text/html; charset=utf-8", func(d []export.Doc, o export.Options) ([]byte, error) {
		return export.HTML(d, o), nil
	}},
	"epub": {".epub", "application/epub+zip", export.EPUB},
	"docx": {".docx", "application/vnd.openxmlformats-officedocument.wordprocessingml.document", export.DOCX},
	"zip":  {".zip", "application/zip", export.Zip},
}

// oneLine removes control characters and surplus spaces from a title or author.
func oneLine(s string) string {
	s = strings.Map(func(r rune) rune {
		if r < 0x20 || r == 0x7f {
			return ' '
		}
		return r
	}, s)
	return strings.Join(strings.Fields(s), " ")
}

// handleExport builds a file from the caller's live documents. It reads
// Layer 3 only and records nothing.
func (s *Server) handleExport(w http.ResponseWriter, r *http.Request) {
	ctx, user := r.Context(), middleware.UserID(r.Context())
	var in exportRequest
	if err := json.NewDecoder(http.MaxBytesReader(w, r.Body, maxJSON)).Decode(&in); err != nil {
		s.fail(w, r, bodyStatus(err), "invalid JSON body", nil)
		return
	}
	format, ok := exportFormats[in.Format]
	if !ok {
		s.fail(w, r, http.StatusBadRequest, "unknown format", nil)
		return
	}
	in.Title, in.Author = oneLine(in.Title), oneLine(in.Author)
	if utf8.RuneCountInString(in.Title) > maxTitleChars || utf8.RuneCountInString(in.Author) > maxTitleChars {
		s.fail(w, r, http.StatusBadRequest, "title and author must be under 200 characters", nil)
		return
	}
	switch in.Scope {
	case "doc":
		if !rebuild.ValidDocPath(in.Path) {
			s.fail(w, r, http.StatusBadRequest, "invalid document path", nil)
			return
		}
	case "folder":
		if !rebuild.ValidDirPath(in.Path) {
			s.fail(w, r, http.StatusBadRequest, "invalid folder path", nil)
			return
		}
	case "all":
	default:
		s.fail(w, r, http.StatusBadRequest, "scope must be doc, folder or all", nil)
		return
	}
	if err := s.ensure(ctx, user); err != nil {
		s.fail(w, r, 500, "could not initialise workspace", err)
		return
	}

	list, err := s.Docs.List(ctx, user)
	if err != nil {
		s.fail(w, r, 500, "could not list documents", err)
		return
	}
	var cands []storage.DocInfo
	for _, d := range list {
		switch in.Scope {
		case "doc":
			if d.Path == in.Path {
				cands = append(cands, d)
			}
		case "folder":
			if strings.HasPrefix(d.Path, in.Path+"/") {
				cands = append(cands, d)
			}
		default:
			// Working notes and the app's own writing prompts are not part of the story.
			working := d.Path == rebuild.TodosDoc || d.Path == rebuild.InboxDoc
			if strings.HasPrefix(d.Path, "prompts/") || (working && !in.IncludeTodos) {
				continue
			}
			cands = append(cands, d)
		}
	}
	if len(cands) == 0 {
		switch in.Scope {
		case "doc":
			s.fail(w, r, http.StatusNotFound, "document not found", nil)
		case "folder":
			s.fail(w, r, http.StatusBadRequest, "that folder has no documents", nil)
		default:
			s.fail(w, r, http.StatusBadRequest, "there are no documents to export", nil)
		}
		return
	}
	sort.SliceStable(cands, func(i, j int) bool { return export.NaturalLess(cands[i].Path, cands[j].Path) })

	chosen := cands
	if len(in.Order) > 0 && in.Scope != "doc" {
		byPath := map[string]storage.DocInfo{}
		for _, d := range cands {
			byPath[d.Path] = d
		}
		chosen = chosen[:0:0]
		seen := map[string]bool{}
		for _, p := range in.Order {
			d, ok := byPath[p]
			if !ok || seen[p] {
				s.fail(w, r, http.StatusBadRequest, "the order names a document that is not part of this export", nil)
				return
			}
			seen[p] = true
			chosen = append(chosen, d)
		}
	}
	var total int64
	for _, d := range chosen {
		total += d.Size
	}
	if len(chosen) > maxExportDocs || total > maxExportBytes {
		s.fail(w, r, http.StatusRequestEntityTooLarge, "that is too much to export at once; export a folder instead", nil)
		return
	}

	// Read everything in one pass so a capture landing mid-export cannot give
	// half a document. The lock is dropped before the file is built.
	unlock, ok := s.lock(w, r, user)
	if !ok {
		return
	}
	docs := make([]export.Doc, 0, len(chosen))
	for _, c := range chosen {
		raw, err := s.Docs.Read(ctx, user, c.Path)
		if errors.Is(err, storage.ErrNotFound) {
			continue // deleted since the list
		}
		if err != nil {
			unlock()
			s.fail(w, r, 500, "could not read a document", err)
			return
		}
		docs = append(docs, export.ParseDoc(c.Path, raw))
	}
	unlock()
	if len(docs) == 0 {
		s.fail(w, r, http.StatusConflict, "the documents changed while exporting; try again", nil)
		return
	}

	title := in.Title
	if title == "" {
		switch {
		case in.Scope == "doc" || len(docs) == 1:
			title = docs[0].Title
		case in.Scope == "folder":
			title = export.LabelFor(path.Base(in.Path))
		default:
			title = "All documents"
		}
	}
	opts := export.Options{Title: title, Author: in.Author, IncludeNotes: in.IncludeNotes, Book: len(docs) > 1, Modified: s.Now().UTC()}
	body, err := format.write(docs, opts)
	if err != nil {
		s.fail(w, r, 500, "could not build the file", err)
		return
	}
	name := export.SafeName(title) + "-" + s.Now().UTC().Format("2006-01-02") + format.ext
	w.Header().Set("Content-Type", format.contentType)
	w.Header().Set("Content-Disposition", `attachment; filename="`+name+`"`)
	w.Header().Set("Cache-Control", "no-store")
	w.WriteHeader(http.StatusOK)
	_, _ = w.Write(body)
}
