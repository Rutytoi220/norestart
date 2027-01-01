package watcher

import (
	"context"
	"time"

	"github.com/Rutytoi220/norestart/internal/config"
)

// watchPoll polls the configured paths at opts.Interval and emits debounced Change batches.
// Used on non-Linux systems and whenever --poll / poll: true is set (e.g. NFS/FUSE/VM mounts).
func watchPoll(ctx context.Context, opts Options, onChange func(Change)) error {
	expanded := make([]string, 0, len(opts.Paths))
	for _, p := range opts.Paths {
		expanded = append(expanded, config.ExpandPath(p))
	}

	prev := snapshot(expanded, opts.Include, opts.Exclude, opts.HashDedupe)
	ticker := time.NewTicker(opts.Interval)
	defer ticker.Stop()

	var (
		pending      = make(map[string]string)
		debounceTick *time.Timer
		debounceCh   <-chan time.Time
	)

	for {
		select {
		case <-ctx.Done():
			if debounceTick != nil {
				debounceTick.Stop()
			}
			return ctx.Err()

		case <-debounceCh:
			debounceCh = nil
			flushPending(pending, onChange)

		case <-ticker.C:
			curr := snapshot(expanded, opts.Include, opts.Exclude, false)
			changed := false

			for p, st := range curr {
				old, ok := prev[p]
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
					// Optional content-hash dedupe: ignore mtime-only touches when bytes didn't change.
					if opts.HashDedupe && old.size == st.size && old.hashed {
						h, ok := fileHash(p)
						if !ok {
							// Preserve cached hash on transient read error mid-atomic-save; retry next tick.
							st.hash, st.hashed = old.hash, true
							curr[p] = st
							continue
						}
						st.hash, st.hashed = h, true
						curr[p] = st
						if h == old.hash {
							continue
						}
					} else if opts.HashDedupe {
						if h, ok := fileHash(p); ok {
							st.hash, st.hashed = h, true
							curr[p] = st
						}
					}
					if _, exists := pending[p]; !exists {
						pending[p] = "modify"
					}
					changed = true
				} else if opts.HashDedupe && old.hashed {
					// Preserve cached hash without re-reading unchanged files.
					st.hash, st.hashed = old.hash, true
					curr[p] = st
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
