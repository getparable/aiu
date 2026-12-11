//go:build windows

package core

import (
	"os/exec"
	"strconv"
	"syscall"
	"time"
)

// Windows has no cheap process-group liveness check here, so a backgrounded
// hook gets a fixed grace after the shell exits.
var agyProbeGrace = 2 * time.Second

func agyShell() (string, []string) {
	return "powershell.exe", []string{"-NoProfile", "-NonInteractive", "-Command"}
}

func isolateAgyProbe(cmd *exec.Cmd) {
	cmd.SysProcAttr = &syscall.SysProcAttr{
		HideWindow:    true,
		CreationFlags: 0x08000000 | syscall.CREATE_NEW_PROCESS_GROUP,
	}
	cmd.Cancel = func() error {
		if cmd.Process == nil {
			return nil
		}
		_ = exec.Command("taskkill", "/T", "/F", "/PID", strconv.Itoa(cmd.Process.Pid)).Run()
		return cmd.Process.Kill()
	}
}

func agyProbeGroupAlive(int) bool { return false }

func killAgyProbeGroup(int) {}
