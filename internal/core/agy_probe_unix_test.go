//go:build !windows

package core

import (
	"os"
	"path/filepath"
	"strconv"
	"strings"
	"syscall"
	"testing"
	"time"
)

func TestSetupAgyStatusLineKillsBackgroundChildrenAfterShellExits(t *testing.T) {
	agyProbeSandbox(t, true)
	agyProbeTimeout = 300 * time.Millisecond
	c := newAgyTestConfig(t, time.Date(2026, 11, 22, 14, 0, 0, 0, time.UTC))
	pidFile := filepath.Join(t.TempDir(), "bg.pid")
	cmd := `cat >/dev/null; sleep 30 </dev/null >/dev/null 2>&1 & echo $! > "` + pidFile + `"`
	writeAgyStatusLine(t, c, cmd, nil)

	st, err := c.SetupAgyStatusLine("~/.local/bin/aiu")
	if err != nil || st.Configured || !st.CustomExisting {
		t.Fatalf("unexpected setup result: st=%+v err=%v", st, err)
	}

	raw, err := os.ReadFile(pidFile)
	if err != nil {
		t.Fatalf("read background pid file: %v", err)
	}
	bgPID, err := strconv.Atoi(strings.TrimSpace(string(raw)))
	if err != nil || bgPID <= 0 {
		t.Fatalf("invalid background pid %q: %v", string(raw), err)
	}
	if err := syscall.Kill(bgPID, 0); err == nil {
		_ = syscall.Kill(bgPID, syscall.SIGKILL)
		t.Fatalf("background child pid %d survived probe exit", bgPID)
	}
	assertNoProbeLeftovers(t, c)
}
