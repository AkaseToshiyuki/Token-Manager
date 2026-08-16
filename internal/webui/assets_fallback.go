//go:build !webui

package webui

import "embed"

// embeddedAssets contains a small developer fallback. Production builds use
// the webui build tag after Vite output has been copied into dist.
//
//go:embed fallback/*
var embeddedAssets embed.FS

const embeddedRoot = "fallback"
