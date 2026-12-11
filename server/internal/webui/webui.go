// Package webui holds the page (built from ../../../web into dist/ by make) and the vSphere Client
// plugin manifest.
package webui

import (
	"embed"
	"encoding/json"
	"io/fs"
)

//go:embed dist
var dist embed.FS

// Files are the page's files.
func Files() fs.FS {
	f, err := fs.Sub(dist, "dist")
	if err != nil {
		panic(err)
	}
	return f
}

// Manifest is the remote plugin's plugin.json: one page in the vSphere Client's main menu.
func Manifest() []byte {
	m := map[string]any{
		"manifestVersion": "1.0.0",
		"requirements": map[string]any{
			"plugin.api.version": "1.0.0",
			"vsphere.client":     map[string]any{"version": "[8.0,)", "environments": []string{"onprem"}},
			"vcenter.server":     map[string]any{"version": "[8.0,)", "environments": []string{"onprem"}},
		},
		"configuration": map[string]any{"nameKey": "plugin.name", "icon": map[string]string{"name": "main"}},
		"global": map[string]any{"view": map[string]any{
			"navigationId": "terminal", "uri": "index.html", "navigationVisible": true,
		}},
		"definitions": map[string]any{
			"iconSpriteSheet": map[string]any{
				"uri":         "icon.png",
				"definitions": map[string]any{"main": map[string]int{"x": 0, "y": 0}},
			},
			"i18n": map[string]any{
				"locales":     []string{"en-US"},
				"definitions": map[string]any{"plugin.name": map[string]string{"en-US": "VKS Terminal"}},
			},
		},
	}
	b, err := json.MarshalIndent(m, "", "  ")
	if err != nil {
		panic(err)
	}
	return b
}
