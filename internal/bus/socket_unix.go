//go:build !windows

package bus

import (
	"fmt"
	"net"
	"os"
	"path/filepath"
	"syscall"
	"time"
)

// listenUnix safely prepares the parent directory (0700, non-symlink, owned by current UID),
// checks for an already-live socket before cleaning a stale one, listens on the socket,
// and restricts socket permissions to 0600.
func listenUnix(sockPath string) (net.Listener, error) {
	dir := filepath.Dir(sockPath)
	if err := ensurePrivateDir(dir); err != nil {
		return nil, err
	}

	if fi, err := os.Lstat(sockPath); err == nil {
		if fi.Mode()&os.ModeSymlink != 0 {
			return nil, fmt.Errorf("refusing symlink at socket path %s", sockPath)
		}
		if fi.Mode()&os.ModeSocket == 0 {
			return nil, fmt.Errorf("path %s exists and is not a Unix socket", sockPath)
		}
		// Probe before removing: do not unlink a live listener.
		if conn, dialErr := net.DialTimeout("unix", sockPath, 200*time.Millisecond); dialErr == nil {
			_ = conn.Close()
			return nil, fmt.Errorf("socket %s is already in use by a live norestart instance", sockPath)
		}
		if err := os.Remove(sockPath); err != nil && !os.IsNotExist(err) {
			return nil, fmt.Errorf("remove stale socket %s: %w", sockPath, err)
		}
	} else if !os.IsNotExist(err) {
		return nil, fmt.Errorf("stat socket %s: %w", sockPath, err)
	}

	ln, err := net.Listen("unix", sockPath)
	if err != nil {
		return nil, fmt.Errorf("listen unix %s: %w", sockPath, err)
	}
	if err := os.Chmod(sockPath, 0o600); err != nil {
		_ = ln.Close()
		_ = os.Remove(sockPath)
		return nil, fmt.Errorf("chmod socket %s: %w", sockPath, err)
	}
	return ln, nil
}

func ensurePrivateDir(dir string) error {
	fi, err := os.Lstat(dir)
	if os.IsNotExist(err) {
		if err := os.MkdirAll(dir, 0o700); err != nil {
			return fmt.Errorf("create socket dir %s: %w", dir, err)
		}
		fi, err = os.Lstat(dir)
	}
	if err != nil {
		return fmt.Errorf("lstat socket dir %s: %w", dir, err)
	}
	if fi.Mode()&os.ModeSymlink != 0 {
		return fmt.Errorf("refusing symlink socket dir %s", dir)
	}
	if !fi.IsDir() {
		return fmt.Errorf("socket dir %s is not a directory", dir)
	}
	if st, ok := fi.Sys().(*syscall.Stat_t); ok {
		if int(st.Uid) != os.Getuid() {
			return fmt.Errorf("socket dir %s is owned by uid %d, expected %d", dir, st.Uid, os.Getuid())
		}
	}
	if err := os.Chmod(dir, 0o700); err != nil {
		return fmt.Errorf("chmod socket dir %s: %w", dir, err)
	}
	return nil
}
