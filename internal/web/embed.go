// Package web embeds the zero-dependency static Web UI assets into the server binary.
package web

import "embed"

// StaticFS contains index.html, styles.css, charts.js, and app.js.
//
//go:embed static/*
var StaticFS embed.FS
