//go:build linux

package setup

import (
	"strings"
	"testing"
)

func TestCheckDiskSpace(t *testing.T) {
	dir := t.TempDir()
	if msg := checkDiskSpace(dir, 1); msg != "" {
		t.Fatalf("expected enough space for 1 byte, got: %s", msg)
	}
	// Requesting an impossibly large threshold must report low disk space cleanly.
	if msg := checkDiskSpace(dir, ^uint64(0)); !strings.Contains(msg, "мало свободного места") {
		t.Fatalf("expected low disk space error, got: %q", msg)
	}
}
