//go:build !windows

package update

import (
	"errors"
	"os"

	"golang.org/x/sys/unix"
)

func lockFile(f *os.File, wait bool) error {
	mode := unix.LOCK_EX
	if !wait {
		mode |= unix.LOCK_NB
	}
	err := unix.Flock(int(f.Fd()), mode)
	for errors.Is(err, unix.EINTR) {
		err = unix.Flock(int(f.Fd()), mode)
	}
	if errors.Is(err, unix.EWOULDBLOCK) {
		return ErrRunning
	}
	return err
}
