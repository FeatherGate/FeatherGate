// Package brand embeds the console icons independently of the Vite bundle.
package brand

import "embed"

//go:embed favicon.svg favicon.ico apple-touch-icon.png
var Icons embed.FS
