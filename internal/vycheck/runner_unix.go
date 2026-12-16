//go:build !windows

package vycheck

import (
	"os/exec"
	"syscall"
	"time"

	"golang.org/x/sys/unix"
)

func configureCmd(cmd *exec.Cmd) {
	cmd.SysProcAttr = &syscall.SysProcAttr{Setpgid: true}
	cmd.WaitDelay = 5 * time.Second
	cmd.Cancel = func() error {
		if cmd.Process == nil {
			return nil
		}
		// Kill the entire process group so vycheck and any helper processes exit immediately.
		return syscall.Kill(-cmd.Process.Pid, syscall.SIGKILL)
	}
}

func isNoExecDir(dir string) bool {
	var st unix.Statfs_t
	if err := unix.Statfs(dir, &st); err != nil {
		return false
	}
	return st.Flags&unix.ST_NOEXEC != 0
}
