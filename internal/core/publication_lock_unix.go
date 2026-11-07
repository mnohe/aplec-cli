//go:build !windows

package core

import (
	"errors"
	"syscall"
)

func publicationLockBusy(err error) bool {
	return errors.Is(err, syscall.EWOULDBLOCK) || errors.Is(err, syscall.EAGAIN)
}
