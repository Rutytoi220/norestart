package presets

import (
	"fmt"
	"sort"

	"github.com/Rutytoi220/norestart/internal/config"
)

// Preset describes a ready-to-use template for an app.
type Preset struct {
	Name        string
	Description string
	Config      config.AppConfig
}

var registry = map[string]Preset{
	"generic": {
		Name:        "generic",
		Description: "Universal watcher that broadcasts file changes to any norestart SDK",
		Config: config.AppConfig{
			Name:       "my-app",
			Watch:      []string{"./plugins", "./config"},
			DebounceMs: 250,
			Apply:      []config.ApplyStep{{Type: "bus"}},
		},
	},
	"vesktop": {
		Name:        "vesktop",
		Description: "Watch Vesktop plugins, themes, and settings for hot-reload via SDK/bus",
		Config: config.AppConfig{
			Name:       "vesktop",
			Watch:      []string{"~/.config/vesktop/settings", "~/.config/vesktop/themes", "~/.config/vesktop/plugins"},
			Include:    []string{"*.js", "*.ts", "*.css", "*.json"},
			DebounceMs: 300,
			Apply:      []config.ApplyStep{{Type: "bus"}},
		},
	},
	"floorp": {
		Name:        "floorp",
		Description: "Watch Floorp userChrome/userContent styles and extensions via SDK/bus",
		Config: config.AppConfig{
			Name:       "floorp",
			Watch:      []string{"~/.floorp"},
			Include:    []string{"userChrome.css", "userContent.css", "*.js", "*.json", "*.xpi"},
			Exclude:    []string{"cache2", "storage", "startupCache", "thumbnails", "datareporting", "*.sqlite*"},
			DebounceMs: 300,
			Apply:      []config.ApplyStep{{Type: "bus"}},
		},
	},
	"electron": {
		Name:        "electron",
		Description: "Watch any Electron app's plugins/assets and trigger hot reload via SDK/bus",
		Config: config.AppConfig{
			Name:       "electron-app",
			Watch:      []string{"./src", "./plugins", "./themes"},
			Include:    []string{"*.js", "*.ts", "*.css", "*.html", "*.json"},
			DebounceMs: 200,
			Apply:      []config.ApplyStep{{Type: "bus"}},
		},
	},
	"waybar": {
		Name:        "waybar",
		Description: "Live-reload Waybar on config or style changes using SIGUSR2",
		Config: config.AppConfig{
			Name:       "waybar",
			Watch:      []string{"~/.config/waybar"},
			Include:    []string{"config*", "*.css", "*.json*"},
			DebounceMs: 200,
			Apply:      []config.ApplyStep{{Type: "signal", Signal: "SIGUSR2", Process: "waybar"}},
		},
	},
	"hyprland": {
		Name:        "hyprland",
		Description: "Live-reload Hyprland config changes via hyprctl reload",
		Config: config.AppConfig{
			Name:       "hyprland",
			Watch:      []string{"~/.config/hypr"},
			Include:    []string{"*.conf"},
			DebounceMs: 200,
			Apply:      []config.ApplyStep{{Type: "cmd", Cmd: "hyprctl reload"}},
		},
	},
}

// List returns all presets sorted by name.
func List() []Preset {
	out := make([]Preset, 0, len(registry))
	for _, p := range registry {
		out = append(out, p)
	}
	sort.Slice(out, func(i, j int) bool {
		return out[i].Name < out[j].Name
	})
	return out
}

// Get returns a preset by name.
func Get(name string) (Preset, error) {
	p, ok := registry[name]
	if !ok {
		return Preset{}, fmt.Errorf("unknown preset %q (run `norestart presets` to list available presets)", name)
	}
	return p, nil
}
