package harness

import (
	"os/exec"
	"strconv"
	"syscall"
)

// ownGroup makes a time limit end the harness with everything that it started, and
// keeps a console window from opening.
func ownGroup(cmd *exec.Cmd) {
	cmd.SysProcAttr = &syscall.SysProcAttr{HideWindow: true, CreationFlags: 0x08000000} // CREATE_NO_WINDOW
	cmd.Cancel = func() error {
		kill := exec.Command("taskkill", "/T", "/F", "/PID", strconv.Itoa(cmd.Process.Pid))
		kill.SysProcAttr = &syscall.SysProcAttr{HideWindow: true}
		if kill.Run() != nil {
			return cmd.Process.Kill()
		}
		return nil
	}
}
