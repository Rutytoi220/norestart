package watcher

import (
	"context"
	"os"
	"path/filepath"
	"testing"
	"time"
)

func TestWatchAtomicWriteAndDebounce(t *testing.T) {
	dir := t.TempDir()
	target := filepath.Join(dir, "theme.css")
	if err := os.WriteFile(target, []byte("body { color: black; }"), 0o644); err != nil {
		t.Fatal(err)
	}

	ctx, cancel := context.WithCancel(context.Background())
	defer cancel()

	changes := make(chan Change, 10)
	go func() {
		_ = Watch(ctx, Options{
			Paths:    []string{dir},
			Interval: 40 * time.Millisecond,
			Debounce: 120 * time.Millisecond,
		}, func(ch Change) {
			changes <- ch
		})
	}()

	// Wait briefly for initial snapshot.
	time.Sleep(80 * time.Millisecond)

	// Simulate atomic save (write .tmp then rename over target) and a second quick write.
	tmp := target + ".tmp"
	if err := os.WriteFile(tmp, []byte("body { color: red; }"), 0o644); err != nil {
		t.Fatal(err)
	}
	if err := os.Rename(tmp, target); err != nil {
		t.Fatal(err)
	}
	time.Sleep(50 * time.Millisecond)
	if err := os.WriteFile(target, []byte("body { color: blue; }"), 0o644); err != nil {
		t.Fatal(err)
	}

	select {
	case ch := <-changes:
		if len(ch.Paths) != 1 || ch.Paths[0] != target {
			t.Fatalf("expected single debounced change for %s, got %+v", target, ch)
		}
	case <-time.After(2 * time.Second):
		t.Fatal("timed out waiting for atomic write change event")
	}

	// Verify the second quick write was debounced into the same batch.
	select {
	case extra := <-changes:
		t.Fatalf("expected debounced single batch, got extra event: %+v", extra)
	case <-time.After(250 * time.Millisecond):
	}
}

func TestWatchIgnoresDefaultNoisyFiles(t *testing.T) {
	dir := t.TempDir()
	cacheDir := filepath.Join(dir, "cache2")
	gitDir := filepath.Join(dir, ".git")
	nodeDir := filepath.Join(dir, "node_modules")
	for _, d := range []string{cacheDir, gitDir, nodeDir} {
		if err := os.MkdirAll(d, 0o755); err != nil {
			t.Fatal(err)
		}
	}

	ctx, cancel := context.WithCancel(context.Background())
	defer cancel()

	changes := make(chan Change, 10)
	go func() {
		_ = Watch(ctx, Options{
			Paths:    []string{dir},
			Interval: 40 * time.Millisecond,
			Debounce: 60 * time.Millisecond,
		}, func(ch Change) {
			changes <- ch
		})
	}()

	time.Sleep(80 * time.Millisecond)

	noisyFiles := []string{
		filepath.Join(cacheDir, "entry"),
		filepath.Join(gitDir, "index"),
		filepath.Join(nodeDir, "pkg.js"),
		filepath.Join(dir, "file.swp"),
		filepath.Join(dir, "file.tmp"),
		filepath.Join(dir, "places.sqlite-wal"),
		filepath.Join(dir, "places.sqlite-shm"),
	}
	for _, f := range noisyFiles {
		if err := os.WriteFile(f, []byte("noise"), 0o644); err != nil {
			t.Fatal(err)
		}
	}

	select {
	case ch := <-changes:
		t.Fatalf("expected noisy files to be ignored, got event: %+v", ch)
	case <-time.After(300 * time.Millisecond):
	}

	// Ensure a legitimate file still triggers.
	good := filepath.Join(dir, "user.css")
	if err := os.WriteFile(good, []byte("/* ok */"), 0o644); err != nil {
		t.Fatal(err)
	}
	select {
	case ch := <-changes:
		if len(ch.Paths) != 1 || ch.Paths[0] != good {
			t.Fatalf("expected change for %s, got %+v", good, ch)
		}
	case <-time.After(2 * time.Second):
		t.Fatal("timed out waiting for non-ignored file event")
	}
}

func TestWatchHashDedupeSkipsNoOpTouch(t *testing.T) {
	dir := t.TempDir()
	target := filepath.Join(dir, "config.json")
	content := []byte(`{"theme":"violet"}`)
	if err := os.WriteFile(target, content, 0o644); err != nil {
		t.Fatal(err)
	}

	ctx, cancel := context.WithCancel(context.Background())
	defer cancel()

	changes := make(chan Change, 10)
	go func() {
		_ = Watch(ctx, Options{
			Paths:      []string{dir},
			Interval:   40 * time.Millisecond,
			Debounce:   60 * time.Millisecond,
			HashDedupe: true,
		}, func(ch Change) {
			changes <- ch
		})
	}()

	time.Sleep(80 * time.Millisecond)

	// Touch mtime without changing bytes — should be ignored.
	future := time.Now().Add(5 * time.Second)
	if err := os.Chtimes(target, future, future); err != nil {
		t.Fatal(err)
	}

	select {
	case ch := <-changes:
		t.Fatalf("expected mtime-only touch to be deduplicated, got: %+v", ch)
	case <-time.After(250 * time.Millisecond):
	}

	// Real content edit — must still trigger.
	if err := os.WriteFile(target, []byte(`{"theme":"neon"}`), 0o644); err != nil {
		t.Fatal(err)
	}
	select {
	case ch := <-changes:
		if len(ch.Paths) != 1 || ch.Paths[0] != target {
			t.Fatalf("expected change for %s, got %+v", target, ch)
		}
	case <-time.After(2 * time.Second):
		t.Fatal("timed out waiting for real content change")
	}
}

func TestWatchLargeFileFallsBackToMtimeSize(t *testing.T) {
	dir := t.TempDir()
	target := filepath.Join(dir, "big.bin")
	// Create a file strictly larger than maxHashBytes (4 MiB) using a sparse seek/write.
	f, err := os.Create(target)
	if err != nil {
		t.Fatal(err)
	}
	if _, err := f.WriteAt([]byte("x"), maxHashBytes+1); err != nil {
		f.Close()
		t.Fatal(err)
	}
	f.Close()

	ctx, cancel := context.WithCancel(context.Background())
	defer cancel()

	changes := make(chan Change, 10)
	go func() {
		_ = Watch(ctx, Options{
			Paths:      []string{dir},
			Interval:   40 * time.Millisecond,
			Debounce:   60 * time.Millisecond,
			HashDedupe: true,
		}, func(ch Change) {
			changes <- ch
		})
	}()

	time.Sleep(80 * time.Millisecond)

	// Touch mtime — because file > 4 MiB is not hashed, fallback mtime/size must still emit.
	future := time.Now().Add(5 * time.Second)
	if err := os.Chtimes(target, future, future); err != nil {
		t.Fatal(err)
	}
	select {
	case ch := <-changes:
		if len(ch.Paths) != 1 || ch.Paths[0] != target {
			t.Fatalf("expected fallback change for %s, got %+v", target, ch)
		}
	case <-time.After(2 * time.Second):
		t.Fatal("large file fell silent instead of falling back to mtime/size")
	}
}

func TestWatchPollModeAndDynamicSubdir(t *testing.T) {
	dir := t.TempDir()
	ctx, cancel := context.WithCancel(context.Background())
	defer cancel()

	// 1. Poll mode explicitly forced
	pollCh := make(chan Change, 4)
	go func() {
		_ = Watch(ctx, Options{
			Paths:    []string{dir},
			Interval: 40 * time.Millisecond,
			Debounce: 60 * time.Millisecond,
			Poll:     true,
		}, func(ch Change) {
			pollCh <- ch
		})
	}()

	time.Sleep(80 * time.Millisecond)
	sub := filepath.Join(dir, "nested")
	if err := os.MkdirAll(sub, 0o755); err != nil {
		t.Fatal(err)
	}
	nestedFile := filepath.Join(sub, "plugin.js")
	if err := os.WriteFile(nestedFile, []byte("export default 1;"), 0o644); err != nil {
		t.Fatal(err)
	}
	select {
	case ch := <-pollCh:
		if len(ch.Paths) != 1 || ch.Paths[0] != nestedFile {
			t.Fatalf("expected nested file change in poll mode, got %+v", ch)
		}
	case <-time.After(2 * time.Second):
		t.Fatal("timed out waiting for nested file change in poll mode")
	}
}
