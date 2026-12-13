// Package web embeds the HTML templates and the built frontend bundles.
package web

import "embed"

// Templates holds the server-rendered page templates.
//
//go:embed templates/*.html
var Templates embed.FS

// Static holds static assets. The dist folder inside it is produced by
// `task generate:web` and is not checked in.
//
//go:embed all:static
var Static embed.FS
