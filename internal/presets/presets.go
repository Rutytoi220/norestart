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
		Description: "Watch Vesktop themes/settings CSS & JSON for live reload (note: Vencord custom plugins are compile-time and require rebuild + restart)",
		Config: config.AppConfig{
			Name:       "vesktop",
			Watch:      []string{"~/.config/vesktop/settings", "~/.config/vesktop/themes", "~/.config/vesktop/plugins"},
			Include:    []string{"*.js", "*.ts", "*.css", "*.json"},
			Exclude:    config.DefaultExcludePatterns(),
			DebounceMs: 300,
			HashDedupe: true,
			Apply:      []config.ApplyStep{{Type: "bus"}},
		},
	},
	"floorp": {
		Name:        "floorp",
		Description: "Watch Floorp profile styles/config via SDK/bus (note: standard WebExtensions cannot reload userChrome.css without a privileged loader like fx-autoconfig)",
		Config: config.AppConfig{
			Name:       "floorp",
			Watch:      []string{"~/.floorp"},
			Include:    []string{"userChrome.css", "userContent.css", "*.js", "*.json", "*.xpi"},
			Exclude:    []string{".git", "node_modules", "*.swp", "*.tmp", "cache2", "storage", "startupCache", "thumbnails", "datareporting", "*.sqlite*", "*.sqlite-wal", "*.sqlite-shm"},
			DebounceMs: 300,
			HashDedupe: true,
			Apply:      []config.ApplyStep{{Type: "bus"}},
		},
	},
	"zen": {
		Name:        "zen",
		Description: "Watch Zen Browser (Flatpak) chrome CSS/user.js via SDK/bus (note: Zen reads userChrome.css only at startup and newer Zen doesn't use toolkit.legacyUserProfileCustomizations.stylesheets; live CSS reload needs Style Editor, Sine, or a privileged nsIStyleSheetService UserScript)",
		Config: config.AppConfig{
			Name:       "zen",
			Watch:      []string{"~/.var/app/app.zen_browser.zen/.zen"},
			Include:    []string{"userChrome.css", "userContent.css", "user.js"},
			Exclude:    []string{".git", "node_modules", "*.swp", "*.tmp", "cache2", "storage", "startupCache", "thumbnails", "datareporting", "*.sqlite*", "*.sqlite-wal", "*.sqlite-shm"},
			DebounceMs: 300,
			HashDedupe: true,
			Apply:      []config.ApplyStep{{Type: "bus"}},
		},
	},
	"dunst": {
		Name:        "dunst",
		Description: "Live-reload dunst notification daemon on dunstrc changes via reload command",
		Config: config.AppConfig{
			Name:       "dunst",
			Watch:      []string{"~/.config/dunst"},
			Include:    []string{"dunstrc", "*.conf"},
			DebounceMs: 200,
			HashDedupe: true,
			Apply:      []config.ApplyStep{{Type: "cmd", Cmd: "dunstctl reload"}},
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
