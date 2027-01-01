//go:build !linux

package watcher

import "context"

func watchNative(ctx context.Context, opts Options, onChange func(Change)) error {
	return watchPoll(ctx, opts, onChange)
}
