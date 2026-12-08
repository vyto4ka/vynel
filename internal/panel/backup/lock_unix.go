//go:build !windows

package backup

import (
	"errors"
	"os"

	"golang.org/x/sys/unix"
)

// The directory inode survives the rename of the database and CA. Closing the
// descriptor releases the lock, including when a restore process exits early.
func lockRestoreDir(dir string) (*os.File, error) {
	f, err := os.Open(dir)
	if err != nil {
		return nil, err
	}
	if err := unix.Flock(int(f.Fd()), unix.LOCK_EX|unix.LOCK_NB); err != nil {
		f.Close()
		if errors.Is(err, unix.EWOULDBLOCK) {
			return nil, errRestoreBusy
		}
		return nil, err
	}
	return f, nil
}
