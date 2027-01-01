package watcher

import (
	"context"
	"io/fs"
	"os"
	"path/filepath"
	"sort"
	"strings"
	"time"

	"github.com/Rutytoi220/norestart/internal/config"
)

// Change describes a batched file change event.
type Change struct {
	Kind      string    `json:"event"` // "create", "modify", "remove", "mixed"
	Paths     []string  `json:"paths"`
	Timestamp time.Time `json:"timestamp"`
}

type fileState struct {
	size    int64
	modTime int64
}

// Options configures a Watcher.
type Options struct {
	Paths      []string
	Include    []string
	Exclude    []string
	Interval   time.Duration
	Debounce   time.Duration
}

// Watch polls the configured paths and emits debounced Change batches.
// It uses zero external dependencies and works uniformly on Linux, macOS, and Windows.
func Watch(ctx context.Context, opts Options, onChange func(Change)) error {
	if opts.Interval <= 0 {
		opts.Interval = 400 * time.Millisecond
	}
	if opts.Debounce <= 0 {
		opts.Debounce = 250 * time.Millisecond
	}

	expanded := make([]string, 0, len(opts.Paths))
	for _, p := range opts.Paths {
		expanded = append(expanded, config.ExpandPath(p))
	}

	prev := snapshot(expanded, opts.Include, opts.Exclude)
	ticker := time.NewTicker(opts.Interval)
	defer ticker.Stop()

	var (
		pending      = make(map[string]string) // path -> kind
		debounceTick *time.Timer
		debounceCh   <-chan time.Time
	)

	flush := func() {
		if len(pending) == 0 {
			return
		}
		paths := make([]string, 0, len(pending))
		kinds := make(map[string]bool)
		for p, k := range pending {
			paths = append(paths, p)
			kinds[k] = true
		}
		sort.Strings(paths)
		kind := "mixed"
		if len(kinds) == 1 {
			for k := range kinds {
				kind = k
			}
		}
		pending = make(map[string]string)
		onChange(Change{
			Kind:      kind,
			Paths:     paths,
			Timestamp: time.Now().UTC(),
		})
	}

	for {
		select {
		case <-ctx.Done():
			if debounceTick != nil {
				debounceTick.Stop()
			}
			return ctx.Err()

		case <-debounceCh:
			debounceCh = nil
			flush()

		case <-ticker.C:
			curr := snapshot(expanded, opts.Include, opts.Exclude)
			changed := false

			for p, st := range curr {
				old, ok := prev[p]
				if !ok {
					pending[p] = "create"
					changed = true
				} else if old.size != st.size || old.modTime != st.modTime {
					if _, exists := pending[p]; !exists {
						pending[p] = "modify"
					}
					changed = true
				}
			}
			for p := range prev {
				if _, ok := curr[p]; !ok {
					pending[p] = "remove"
					changed = true
				}
			}

			prev = curr
			if changed {
				if debounceTick != nil {
					debounceTick.Stop()
				}
				debounceTick = time.NewTimer(opts.Debounce)
				debounceCh = debounceTick.C
			}
		}
	}
}

func snapshot(roots, include, exclude []string) map[string]fileState {
	state := make(map[string]fileState)
	for _, root := range roots {
		info, err := os.Stat(root)
		if err != nil {
			continue
		}
		if !info.IsDir() {
			if matchExclude(root, exclude) {
				continue
			}
			if len(include) > 0 && !matchInclude(root, include) {
				continue
			}
			abs, err := filepath.Abs(root)
			if err != nil {
				abs = root
			}
			state[abs] = fileState{size: info.Size(), modTime: info.ModTime().UnixNano()}
			continue
		}

		_ = filepath.WalkDir(root, func(path string, d fs.DirEntry, err error) error {
			if err != nil {
				return nil
			}
			if d.IsDir() {
				if path != root && matchExclude(path, exclude) {
					return filepath.SkipDir
				}
				return nil
			}
			if matchExclude(path, exclude) {
				return nil
			}
			if len(include) > 0 && !matchInclude(path, include) {
				return nil
			}
			fi, err := d.Info()
			if err != nil {
				return nil
			}
			abs, err := filepath.Abs(path)
			if err != nil {
				abs = path
			}
			state[abs] = fileState{size: fi.Size(), modTime: fi.ModTime().UnixNano()}
			return nil
		})
	}
	return state
}

func matchExclude(path string, patterns []string) bool {
	base := filepath.Base(path)
	for _, pat := range patterns {
		if pat == base {
			return true
		}
		if ok, _ := filepath.Match(pat, base); ok {
			return true
		}
		if strings.Contains(path, string(filepath.Separator)+pat+string(filepath.Separator)) {
			return true
		}
	}
	return false
}

func matchInclude(path string, patterns []string) bool {
	base := filepath.Base(path)
	for _, pat := range patterns {
		if ok, _ := filepath.Match(pat, base); ok {
			return true
		}
		if ok, _ := filepath.Match(pat, path); ok {
			return true
		}
	}
	return false
}
