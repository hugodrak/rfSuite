// Package web embeds the static frontend so rfSuite ships as one binary.
package web

import "embed"

//go:embed index.html css js data vendor icons
var FS embed.FS
