package storage

import (
	"path"
	"path/filepath"
	"strings"
)

// CleanPath validates a user-supplied relative path and returns it in canonical
// slash form ("book/../a.md" becomes "a.md"). Every backend uses it, so they all
// accept and reject exactly the same paths. It is purely lexical.
func CleanPath(rel string) (string, error) {
	if rel == "" || strings.ContainsRune(rel, 0) || strings.HasPrefix(rel, "/") {
		return "", ErrInvalidPath
	}
	cleaned := path.Clean(rel)
	if cleaned == "." || cleaned == ".." || strings.HasPrefix(cleaned, "../") {
		return "", ErrInvalidPath
	}
	return cleaned, nil
}

// CleanBlobPath is CleanPath plus the BlobStore rule: blobs live only under
// layer0_raw or layer1_transcripts.
func CleanBlobPath(p string) (string, error) {
	cleaned, err := CleanPath(p)
	if err != nil {
		return "", err
	}
	top, _, _ := strings.Cut(cleaned, "/")
	if top != dirRaw && top != dirTranscript {
		return "", ErrInvalidPath
	}
	return cleaned, nil
}

// CleanDocPath validates a Layer 3 document path.
func CleanDocPath(p string) (string, error) { return CleanPath(p) }

// safeJoin joins rel onto root and guarantees the result stays inside root.
func safeJoin(root, rel string) (string, error) {
	cleaned, err := CleanPath(rel)
	if err != nil {
		return "", err
	}
	return filepath.Join(root, filepath.FromSlash(cleaned)), nil
}
