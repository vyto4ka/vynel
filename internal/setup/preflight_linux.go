//go:build linux

package setup

import (
	"fmt"
	"os"
	"syscall"
)

const minDiskBytes uint64 = 250 << 20 // 250 MiB for vynel, Xray (+ geo assets), nginx and apt cache

// checkSystem verifies host prerequisites that do not depend on chosen answers:
// systemd as PID 1 and enough free disk space in /var/lib (or /).
func checkSystem() []string {
	var problems []string
	if _, err := os.Stat("/run/systemd/system"); err != nil {
		problems = append(problems, "systemd не запущен (/run/systemd/system отсутствует) — для установки нужен Linux с systemd")
	}
	if msg := checkDiskSpace(diskCheckPath(), minDiskBytes); msg != "" {
		problems = append(problems, msg)
	}
	return problems
}

func diskCheckPath() string {
	if fi, err := os.Stat("/var/lib"); err == nil && fi.IsDir() {
		return "/var/lib"
	}
	return "/"
}

func checkDiskSpace(path string, minBytes uint64) string {
	var st syscall.Statfs_t
	if err := syscall.Statfs(path, &st); err != nil || st.Bsize <= 0 {
		return ""
	}
	avail := st.Bavail * uint64(st.Bsize)
	if avail >= minBytes {
		return ""
	}
	return fmt.Sprintf("мало свободного места на диске (%s): доступно %d МБ, для установки нужно минимум %d МБ",
		path, avail>>20, minBytes>>20)
}
