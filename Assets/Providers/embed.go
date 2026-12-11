// Package providers embeds the provider and model marks used in settings.
package providers

import "embed"

// Files contains provider and model artwork for the plugin catalog.
//
//go:embed *.svg
var Files embed.FS
