//go:build !windows

package harness

import (
	"os/exec"
	"syscall"
)

// ownGroup makes a time limit end the harness with everything that it started.
func ownGroup(cmd *exec.Cmd) {
	cmd.SysProcAttr = &syscall.SysProcAttr{Setpgid: true}
	cmd.Cancel = func() error { return syscall.Kill(-cmd.Process.Pid, syscall.SIGKILL) }
}
