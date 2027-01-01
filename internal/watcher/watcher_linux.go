//go:build linux

package watcher

import (
	"context"
	"io/fs"
	"os"
	"path/filepath"
	"strings"
	"syscall"
	"time"
	"unsafe"

	"github.com/Rutytoi220/norestart/internal/config"
)

const inotifyMask = syscall.IN_CLOSE_WRITE |
	syscall.IN_MOVED_TO |
	syscall.IN_CREATE |
	syscall.IN_DELETE |
	syscall.IN_ATTRIB

// watchNative uses Linux inotify via stdlib syscall (zero external deps, CGO-free).
// Falls back to watchPoll automatically if InotifyInit1 fails.
func watchNative(ctx context.Context, opts Options, onChange func(Change)) error {
	fd, err := syscall.InotifyInit1(syscall.IN_CLOEXEC | syscall.IN_NONBLOCK)
	if err != nil {
		return watchPoll(ctx, opts, onChange)
	}
	defer syscall.Close(fd)

	expanded := make([]string, 0, len(opts.Paths))
	for _, p := range opts.Paths {
		abs, err := filepath.Abs(config.ExpandPath(p))
		if err != nil {
			abs = config.ExpandPath(p)
		}
		expanded = append(expanded, abs)
	}

	wdToPath := make(map[int]string)
	pathToWd := make(map[string]int)

	addWatch := func(dir string) {
		if _, exists := pathToWd[dir]; exists {
			return
		}
		wd, err := syscall.InotifyAddWatch(fd, dir, inotifyMask)
		if err != nil {
			return
		}
		wdToPath[wd] = dir
		pathToWd[dir] = wd
	}

	addTree := func(root string) {
		info, err := os.Stat(root)
		if err != nil {
			return
		}
		if !info.IsDir() {
			addWatch(filepath.Dir(root))
			return
		}
		_ = filepath.WalkDir(root, func(path string, d fs.DirEntry, err error) error {
			if err != nil {
				return nil
			}
			if !d.IsDir() {
				return nil
			}
			if path != root && matchExclude(path, opts.Exclude) {
				return filepath.SkipDir
			}
			addWatch(path)
			return nil
		})
	}

	// Build initial state cache for hash_dedupe and overflow rescans.
	known := snapshot(expanded, opts.Include, opts.Exclude, opts.HashDedupe)
	for _, root := range expanded {
		addTree(root)
	}

	// If no directories could be watched (e.g. path doesn't exist yet), fall back to polling.
	if len(wdToPath) == 0 {
		return watchPoll(ctx, opts, onChange)
	}

	// Track explicit single-file watches so events for siblings in the same dir are ignored.
	watchedDirs := make(map[string]bool)
	watchedFiles := make(map[string]bool)
	for _, root := range expanded {
		if info, err := os.Stat(root); err == nil {
			if info.IsDir() {
				watchedDirs[root] = true
			} else {
				watchedFiles[root] = true
			}
		}
	}

	inScope := func(path string) bool {
		if watchedFiles[path] {
			return true
		}
		for d := range watchedDirs {
			if path == d || strings.HasPrefix(path, d+string(filepath.Separator)) {
				return true
			}
		}
		return false
	}

	var (
		buf          = make([]byte, 32*1024)
		pending      = make(map[string]string)
		debounceTick *time.Timer
		debounceCh   <-chan time.Time
		pollTick     = time.NewTicker(25 * time.Millisecond)
	)
	defer pollTick.Stop()

	scheduleFlush := func() {
		if debounceTick != nil {
			debounceTick.Stop()
		}
		debounceTick = time.NewTimer(opts.Debounce)
		debounceCh = debounceTick.C
	}

	recordChange := func(path, kind string) {
		if !inScope(path) || !shouldTrack(path, opts.Include, opts.Exclude) {
			return
		}
		if kind == "remove" {
			delete(known, path)
			pending[path] = "remove"
			scheduleFlush()
			return
		}
		fi, err := os.Stat(path)
		if err != nil || fi.IsDir() {
			return
		}
		st := fileState{size: fi.Size(), modTime: fi.ModTime().UnixNano()}
		old, existed := known[path]
		if opts.HashDedupe {
			if existed && old.size == st.size && old.hashed {
				h, ok := fileHash(path)
				if !ok {
					// Preserve cached hash on transient read error mid-atomic-save.
					st.hash, st.hashed = old.hash, true
					known[path] = st
					return
				}
				st.hash, st.hashed = h, true
				if h == old.hash {
					known[path] = st
					return
				}
			} else {
				if h, ok := fileHash(path); ok {
					st.hash, st.hashed = h, true
				}
			}
		}
		known[path] = st
		if existed {
			if _, already := pending[path]; !already {
				pending[path] = "modify"
			}
		} else {
			pending[path] = kind
		}
		scheduleFlush()
	}

	rescanOverflow := func() {
		for _, root := range expanded {
			addTree(root)
		}
		curr := snapshot(expanded, opts.Include, opts.Exclude, false)
		changed := false
		for p, st := range curr {
			old, ok := known[p]
			if !ok {
				if opts.HashDedupe {
					if h, ok := fileHash(p); ok {
						st.hash, st.hashed = h, true
						curr[p] = st
					}
				}
				pending[p] = "create"
				changed = true
			} else if old.size != st.size || old.modTime != st.modTime {
				if opts.HashDedupe && old.size == st.size && old.hashed {
					if h, ok := fileHash(p); ok {
						st.hash, st.hashed = h, true
						curr[p] = st
						if h == old.hash {
							continue
						}
					} else {
						st.hash, st.hashed = old.hash, true
						curr[p] = st
						continue
					}
				}
				if _, exists := pending[p]; !exists {
					pending[p] = "modify"
				}
				changed = true
			} else if opts.HashDedupe && old.hashed {
				st.hash, st.hashed = old.hash, true
				curr[p] = st
			}
		}
		for p := range known {
			if _, ok := curr[p]; !ok {
				pending[p] = "remove"
				changed = true
			}
		}
		known = curr
		if changed {
			scheduleFlush()
		}
	}

	for {
		select {
		case <-ctx.Done():
			if debounceTick != nil {
				debounceTick.Stop()
			}
			for wd := range wdToPath {
				_, _ = syscall.InotifyRmWatch(fd, uint32(wd))
			}
			return ctx.Err()

		case <-debounceCh:
			debounceCh = nil
			flushPending(pending, onChange)

		case <-pollTick.C:
			for {
				n, err := syscall.Read(fd, buf)
				if err == syscall.EAGAIN || err == syscall.EWOULDBLOCK || n <= 0 {
					break
				}
				if err != nil {
					break
				}
				offset := 0
				for offset+syscall.SizeofInotifyEvent <= n {
					raw := (*syscall.InotifyEvent)(unsafe.Pointer(&buf[offset]))
					wd := int(raw.Wd)
					mask := raw.Mask
					nameLen := int(raw.Len)
					offset += syscall.SizeofInotifyEvent

					var name string
					if nameLen > 0 && offset+nameLen <= n {
						nameBytes := buf[offset : offset+nameLen]
						if idx := strings.IndexByte(string(nameBytes), 0); idx >= 0 {
							name = string(nameBytes[:idx])
						} else {
							name = string(nameBytes)
						}
						offset += nameLen
					}

					if mask&syscall.IN_Q_OVERFLOW != 0 {
						rescanOverflow()
						continue
					}

					dir, ok := wdToPath[wd]
					if !ok {
						continue
					}

					if mask&syscall.IN_IGNORED != 0 {
						delete(wdToPath, wd)
						delete(pathToWd, dir)
						continue
					}

					fullPath := dir
					if name != "" {
						fullPath = filepath.Join(dir, name)
					}

					if mask&syscall.IN_ISDIR != 0 {
						if mask&(syscall.IN_CREATE|syscall.IN_MOVED_TO) != 0 && !matchExclude(fullPath, opts.Exclude) {
							addTree(fullPath)
							// Emit events for any files already placed inside the new subdir before the watch attached.
							_ = filepath.WalkDir(fullPath, func(p string, d fs.DirEntry, err error) error {
								if err != nil {
									return nil
								}
								if d.IsDir() {
									if p != fullPath && matchExclude(p, opts.Exclude) {
										return filepath.SkipDir
									}
									return nil
								}
								if _, exists := known[p]; !exists {
									recordChange(p, "create")
								}
								return nil
							})
						}
						continue
					}

					switch {
					case mask&syscall.IN_DELETE != 0:
						recordChange(fullPath, "remove")
					case mask&(syscall.IN_CREATE|syscall.IN_MOVED_TO) != 0:
						recordChange(fullPath, "create")
					case mask&(syscall.IN_CLOSE_WRITE|syscall.IN_ATTRIB) != 0:
						recordChange(fullPath, "modify")
					}
				}
			}
		}
	}
}
