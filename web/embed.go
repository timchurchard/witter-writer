// Package web embeds the zero-build frontend into the Go binary.
package web

import "embed"

//go:embed index.html app.js style.css favicon-32.png favicon-64.png apple-touch-icon.png logo.png
var files embed.FS

// FS is the embedded UI, rooted at the web directory.
func FS() embed.FS { return files }
