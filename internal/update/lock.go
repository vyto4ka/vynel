package update

import (
	"fmt"
	"os"
	"path/filepath"
)

func updateLock(wait bool) (*os.File, error) {
	if err := os.MkdirAll(filepath.Dir(EnvFile), 0o755); err != nil {
		return nil, err
	}
	// Keep the lock inode in place so install.sh and every CLI process see the same lock.
	f, err := os.OpenFile(EnvFile+".lock", os.O_CREATE|os.O_RDWR, 0o600)
	if err != nil {
		return nil, err
	}
	if err := lockFile(f, wait); err != nil {
		f.Close()
		return nil, fmt.Errorf("update lock: %w", err)
	}
	return f, nil
}
