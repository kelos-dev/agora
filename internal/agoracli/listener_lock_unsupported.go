//go:build !(darwin || dragonfly || freebsd || linux || netbsd || openbsd)

package agoracli

import (
	"context"
	"errors"
	"os"
)

func lockListener(context.Context, string) (*os.File, error) {
	return nil, errors.New("registered mailbox delivery requires file locking support")
}
