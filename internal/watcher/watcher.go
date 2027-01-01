package watcher

import (
	"context"
	"crypto/sha256"
	"io"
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
	hash    [sha256.Size]byte
	hashed  bool
}

// Options configures a Watcher.
type Options struct {
	Paths      []string
	Include    []string
	Exclude    []string
	Interval   time.Duration
	Debounce   time.Duration
	HashDedupe bool // skip modify events when file contents are byte-for-byte identical
	Poll       bool // force polling backend even on Linux (e.g. NFS/FUSE/VM mounts)
}

const maxHashBytes = 4 * 1024 * 1024 // 4 MiB cap to keep watching fast on large assets

// Watch monitors the configured paths using native Linux inotify by default,
// or polling on non-Linux systems and when opts.Poll is true.
func Watch(ctx context.Context, opts Options, onChange func(Change)) error {
	if opts.Interval <= 0 {
		opts.Interval = 400 * time.Millisecond
	}
	if opts.Debounce <= 0 {
		opts.Debounce = 250 * time.Millisecond
	}
	if len(opts.Exclude) == 0 {
		opts.Exclude = config.DefaultExcludePatterns()
	}
	if opts.Poll {
		return watchPoll(ctx, opts, onChange)
	}
	return watchNative(ctx, opts, onChange)
}

func flushPending(pending map[string]string, onChange func(Change)) {
	if len(pending) == 0 {
		return
	}
	paths := make([]string, 0, len(pending))
	kinds := make(map[string]bool)
	for p, k := range pending {
		paths = append(paths, p)
		kinds[k] = true
		delete(pending, p)
	}
	sort.Strings(paths)
	kind := "mixed"
	if len(kinds) == 1 {
		for k := range kinds {
			kind = k
		}
	}
	onChange(Change{
		Kind:      kind,
		Paths:     paths,
		Timestamp: time.Now().UTC(),
	})
}

func fileHash(path string) ([sha256.Size]byte, bool) {
	var zero [sha256.Size]byte
	fi, err := os.Stat(path)
	if err != nil || fi.IsDir() || fi.Size() > maxHashBytes {
		return zero, false
	}
	f, err := os.Open(path)
	if err != nil {
		return zero, false
	}
	defer f.Close()
	h := sha256.New()
	if _, err := io.Copy(h, f); err != nil {
		return zero, false
	}
	var sum [sha256.Size]byte
	copy(sum[:], h.Sum(nil))
	return sum, true
}

func snapshot(roots, include, exclude []string, computeHash bool) map[string]fileState {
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
			st := fileState{size: info.Size(), modTime: info.ModTime().UnixNano()}
			if computeHash {
				if h, ok := fileHash(abs); ok {
					st.hash, st.hashed = h, true
				}
			}
			state[abs] = st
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
			st := fileState{size: fi.Size(), modTime: fi.ModTime().UnixNano()}
			if computeHash {
				if h, ok := fileHash(abs); ok {
					st.hash, st.hashed = h, true
				}
			}
			state[abs] = st
			return nil
		})
	}
	return state
}

func shouldTrack(path string, include, exclude []string) bool {
	if matchExclude(path, exclude) {
		return false
	}
	if len(include) > 0 && !matchInclude(path, include) {
		return false
	}
	return true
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
