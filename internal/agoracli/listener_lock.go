//go:build darwin || dragonfly || freebsd || linux || netbsd || openbsd

package agoracli

import (
	"context"
	"errors"
	"os"
	"syscall"
	"time"
)

func lockListener(ctx context.Context, path string) (*os.File, error) {
	// Credential updates replace the file by rename. Lock a separate stable
	// inode so concurrent MCP launches agree on the owner even during enrollment.
	lock, err := os.OpenFile(path, os.O_CREATE|os.O_RDWR, 0600)
	if err != nil {
		return nil, err
	}
	for {
		err := syscall.Flock(int(lock.Fd()), syscall.LOCK_EX|syscall.LOCK_NB)
		if err == nil {
			return lock, nil
		}
		if !errors.Is(err, syscall.EWOULDBLOCK) {
			lock.Close()
			return nil, err
		}
		select {
		case <-ctx.Done():
			lock.Close()
			return nil, ctx.Err()
		case <-time.After(time.Second):
		}
	}
}
