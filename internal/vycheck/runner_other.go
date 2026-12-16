//go:build windows

package vycheck

import (
	"os/exec"
	"time"
)

func configureCmd(cmd *exec.Cmd) {
	cmd.WaitDelay = 5 * time.Second
}

func isNoExecDir(_ string) bool {
	return false
}
