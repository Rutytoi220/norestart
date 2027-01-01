package config

import (
	"encoding/json"
	"errors"
	"fmt"
	"os"
	"path/filepath"
	"runtime"
	"strings"
)

// Config is the top-level norestart configuration file (norestart.json).
type Config struct {
	Listen string      `json:"listen,omitempty"` // default: 127.0.0.1:4747
	Socket string      `json:"socket,omitempty"` // optional Unix socket path (default on Unix: $XDG_RUNTIME_DIR/norestart/norestart.sock)
	NoTCP  bool        `json:"no_tcp,omitempty"` // disable TCP loopback listener
	Token  string      `json:"token,omitempty"`  // optional shared token for HTTP/SSE
	Apps   []AppConfig `json:"apps"`
}

// AppConfig defines how norestart watches and live-applies changes for one app.
type AppConfig struct {
	Name              string      `json:"name"`
	Watch             []string    `json:"watch"`
	Include           []string    `json:"include,omitempty"`
	Exclude           []string    `json:"exclude,omitempty"`
	DebounceMs        int         `json:"debounce_ms,omitempty"`         // default: 250
	IntervalMs        int         `json:"interval_ms,omitempty"`         // poll interval default: 400
	HashDedupe        bool        `json:"hash_dedupe,omitempty"`         // skip reloads when file bytes didn't actually change
	Poll              bool        `json:"poll,omitempty"`                // force polling watcher instead of native inotify
	ValidateCmd       string      `json:"validate_cmd,omitempty"`        // optional pre-reload validation command
	ValidateTimeoutMs int         `json:"validate_timeout_ms,omitempty"` // default: 5000
	Command           []string    `json:"command,omitempty"`             // optional command for `norestart run`
	Cwd               string      `json:"cwd,omitempty"`
	Apply             []ApplyStep `json:"apply"`
}

// ApplyStep defines a single strategy for applying changes without restarting.
type ApplyStep struct {
	Type    string            `json:"type"`              // "bus", "http", "signal", "cmd", "restart"
	URL     string            `json:"url,omitempty"`     // for type=http
	Headers map[string]string `json:"headers,omitempty"` // for type=http
	Signal  string            `json:"signal,omitempty"`  // for type=signal (e.g. SIGHUP, SIGUSR1)
	Process string            `json:"process,omitempty"` // for type=signal (process name substring via pkill)
	Cmd     string            `json:"cmd,omitempty"`     // for type=cmd
}

const DefaultListen = "127.0.0.1:4747"
const DefaultValidateTimeoutMs = 5000

// DefaultFileNames lists config filenames searched by default.
var DefaultFileNames = []string{
	"norestart.json",
	".norestart.json",
}

// DefaultExcludePatterns returns ignore patterns that prevent event storms in noisy app/browser profiles.
func DefaultExcludePatterns() []string {
	return []string{
		".git",
		"node_modules",
		"*.swp",
		"*.swo",
		"*.tmp",
		"*~",
		".DS_Store",
		"cache2",
		"*.sqlite-wal",
		"*.sqlite-shm",
	}
}

// DefaultSocketPath returns the default Unix domain socket path on Unix systems,
// or "" on Windows.
func DefaultSocketPath() string {
	if runtime.GOOS == "windows" {
		return ""
	}
	if xdg := strings.TrimSpace(os.Getenv("XDG_RUNTIME_DIR")); xdg != "" {
		return filepath.Join(xdg, "norestart", "norestart.sock")
	}
	uid := os.Getuid()
	return filepath.Join(os.TempDir(), fmt.Sprintf("norestart-%d", uid), "norestart.sock")
}

// Load reads and validates a JSON config file.
func Load(path string) (*Config, error) {
	data, err := os.ReadFile(path)
	if err != nil {
		return nil, fmt.Errorf("read config %s: %w", path, err)
	}
	var cfg Config
	if err := json.Unmarshal(data, &cfg); err != nil {
		return nil, fmt.Errorf("parse config %s: %w", path, err)
	}
	cfg.ApplyDefaults()
	if err := cfg.Validate(); err != nil {
		return nil, err
	}
	return &cfg, nil
}

// Save writes config as formatted JSON.
func Save(path string, cfg *Config) error {
	if err := os.MkdirAll(filepath.Dir(path), 0o755); err != nil {
		return err
	}
	data, err := json.MarshalIndent(cfg, "", "  ")
	if err != nil {
		return err
	}
	data = append(data, '\n')
	return os.WriteFile(path, data, 0o644)
}

// FindDefault returns the first existing default config file in cwd.
func FindDefault() (string, error) {
	for _, name := range DefaultFileNames {
		if _, err := os.Stat(name); err == nil {
			return name, nil
		}
	}
	return "", errors.New("no norestart.json found (run `norestart init` to create one)")
}

// ApplyDefaults fills sensible defaults.
func (c *Config) ApplyDefaults() {
	if c.Listen == "" {
		c.Listen = DefaultListen
	}
	for i := range c.Apps {
		if c.Apps[i].DebounceMs <= 0 {
			c.Apps[i].DebounceMs = 250
		}
		if c.Apps[i].IntervalMs <= 0 {
			c.Apps[i].IntervalMs = 400
		}
		if c.Apps[i].ValidateTimeoutMs <= 0 {
			c.Apps[i].ValidateTimeoutMs = DefaultValidateTimeoutMs
		}
		if len(c.Apps[i].Exclude) == 0 {
			c.Apps[i].Exclude = DefaultExcludePatterns()
		}
		if len(c.Apps[i].Apply) == 0 {
			c.Apps[i].Apply = []ApplyStep{{Type: "bus"}}
		}
	}
}

// Validate checks config invariants.
func (c *Config) Validate() error {
	if len(c.Apps) == 0 {
		return errors.New("config must define at least one app in \"apps\"")
	}
	seen := make(map[string]bool)
	for i, app := range c.Apps {
		if strings.TrimSpace(app.Name) == "" {
			return fmt.Errorf("apps[%d]: name is required", i)
		}
		if seen[app.Name] {
			return fmt.Errorf("apps[%d]: duplicate app name %q", i, app.Name)
		}
		seen[app.Name] = true
		if len(app.Watch) == 0 {
			return fmt.Errorf("app %q: watch must contain at least one path", app.Name)
		}
		for j, step := range app.Apply {
			switch strings.ToLower(step.Type) {
			case "bus", "sdk", "restart":
			case "http":
				if step.URL == "" {
					return fmt.Errorf("app %q apply[%d]: http step requires url", app.Name, j)
				}
			case "signal":
				if step.Signal == "" {
					return fmt.Errorf("app %q apply[%d]: signal step requires signal", app.Name, j)
				}
			case "cmd":
				if step.Cmd == "" {
					return fmt.Errorf("app %q apply[%d]: cmd step requires cmd", app.Name, j)
				}
			default:
				return fmt.Errorf("app %q apply[%d]: unknown apply type %q", app.Name, j, step.Type)
			}
		}
	}
	return nil
}

// ExpandPath expands leading ~ and environment variables.
func ExpandPath(p string) string {
	p = os.ExpandEnv(p)
	if p == "~" || strings.HasPrefix(p, "~/") {
		if home, err := os.UserHomeDir(); err == nil {
			if p == "~" {
				return home
			}
			return filepath.Join(home, p[2:])
		}
	}
	return p
}
