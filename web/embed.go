package web

import "embed"

// FS embeds server HTML templates and static assets into the StudyRoom binary.
//
//go:embed templates static
var FS embed.FS
