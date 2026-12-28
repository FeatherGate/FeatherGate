package web

import "embed"

// Dist contains the production Vue bundle. Vite replaces the placeholder at build time.
//
//go:embed all:dist
var Dist embed.FS
