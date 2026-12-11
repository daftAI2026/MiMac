// Package providers embeds the provider and model marks used in settings.
package providers

import "embed"

// Files embeds color artwork for ui.Image and currentColor marks for ui.Icon.
//
//go:embed *.svg
var Files embed.FS
