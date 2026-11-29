// Package plugins embeds redistributable plugin bundles directly into binaries.
package plugins

import (
	"embed"
	"io/fs"
)

//go:embed agy-usage-tracker/plugin.json agy-usage-tracker/hooks.json agy-usage-tracker/README.md agy-usage-tracker/assets/logo.svg
var agyPluginRaw embed.FS

// AgyUsageTrackerFS returns the embedded agy-usage-tracker plugin root filesystem.
func AgyUsageTrackerFS() fs.FS {
	sub, err := fs.Sub(agyPluginRaw, "agy-usage-tracker")
	if err != nil {
		panic(err)
	}
	return sub
}
