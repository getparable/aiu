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
func agyProbeGroupAlive(cmd *exec.Cmd) bool {
	return cmd.Process != nil && syscall.Kill(-cmd.Process.Pid, 0) == nil
}
