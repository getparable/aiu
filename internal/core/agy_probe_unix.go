//go:build !windows

package core

import (
	"os/exec"
	"syscall"
	"time"
)

// Background children stay in the probe's process group, which
// agyProbeGroupAlive tracks, so little grace is needed after it empties.
var agyProbeGrace = 250 * time.Millisecond

// agyShell is bash when available (pipelines such as `tee >(aiu hook agy)` use
// bash process substitution), else POSIX sh.
func agyShell() (string, []string) {
	if p, err := exec.LookPath("bash"); err == nil {
		return p, []string{"-c"}
	}
	return "/bin/sh", []string{"-c"}
}

// isolateAgyProbe runs the probe in its own process group so a timeout kills
// the renderer and anything it backgrounded, not just the shell.
func isolateAgyProbe(cmd *exec.Cmd) {
	cmd.SysProcAttr = &syscall.SysProcAttr{Setpgid: true}
	cmd.Cancel = func() error {
		if cmd.Process == nil {
			return nil
		}
		return syscall.Kill(-cmd.Process.Pid, syscall.SIGKILL)
	}
}

// agyProbeGroupAlive reports whether any process in the probe's group (the
// shell's backgrounded children included) is still running.
func agyProbeGroupAlive(pid int) bool {
	return pid > 0 && syscall.Kill(-pid, 0) == nil
}

// killAgyProbeGroup terminates any backgrounded children still running in the
// probe's process group after the shell itself has exited.
func killAgyProbeGroup(pid int) {
	if !agyProbeGroupAlive(pid) {
		return
	}
	_ = syscall.Kill(-pid, syscall.SIGKILL)
	deadline := time.Now().Add(200 * time.Millisecond)
	for agyProbeGroupAlive(pid) && time.Now().Before(deadline) {
		time.Sleep(5 * time.Millisecond)
	}
}
