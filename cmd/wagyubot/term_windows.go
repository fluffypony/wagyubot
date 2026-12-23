package main

import (
	"os"
	"os/exec"
	"syscall"

	"golang.org/x/sys/windows"
)

// enableColor asks the Windows console to read colour codes. An old one cannot.
func enableColor(f *os.File) bool {
	h, mode := windows.Handle(f.Fd()), uint32(0)
	if windows.GetConsoleMode(h, &mode) != nil {
		return false
	}
	return windows.SetConsoleMode(h, mode|windows.ENABLE_VIRTUAL_TERMINAL_PROCESSING) == nil
}

// deleteLater starts a command that deletes a file after this program has ended.
func deleteLater(path string) error {
	cmd := exec.Command("cmd")
	// cmd reads its line in its own way, so it gets it as it is.
	cmd.SysProcAttr = &syscall.SysProcAttr{CreationFlags: windows.CREATE_NO_WINDOW,
		CmdLine: `cmd /c ping -n 3 127.0.0.1 >nul & del /f /q "` + path + `"`}
	return cmd.Start()
}
