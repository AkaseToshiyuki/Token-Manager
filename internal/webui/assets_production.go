//go:build webui

package webui

import "embed"

//go:embed dist/*
var embeddedAssets embed.FS

const embeddedRoot = "dist"
