package main

import (
	"errors"
	"os"
	"os/exec"
	"path/filepath"
	"slices"
	"strings"
	"syscall"

	"golang.org/x/sys/windows"
	"golang.org/x/sys/windows/registry"
)

// enableColor asks the Windows console to read colour codes. An old one cannot.
func enableColor(f *os.File) bool {
	h, mode := windows.Handle(f.Fd()), uint32(0)
	if windows.GetConsoleMode(h, &mode) != nil {
		return false
	}
	return windows.SetConsoleMode(h, mode|windows.ENABLE_VIRTUAL_TERMINAL_PROCESSING) == nil
}

// The PATH of a user can lack the folders of Windows itself. The programs that we
// start, and those that they start, need them.
func init() {
	if dir, err := windows.GetSystemDirectory(); err == nil {
		_ = os.Setenv("PATH", os.Getenv("PATH")+";"+dir+";"+filepath.Join(dir, "WindowsPowerShell", "v1.0"))
	}
}

// deleteLater starts a command that deletes a file after this program has ended, and
// the file's folder if nothing else is in it.
func deleteLater(path string) error {
	cmd := exec.Command("cmd")
	// cmd reads its line in its own way, so it gets it as it is.
	cmd.SysProcAttr = &syscall.SysProcAttr{CreationFlags: windows.CREATE_NO_WINDOW,
		CmdLine: `cmd /c ping -n 3 127.0.0.1 >nul & del /f /q "` + path + `" & rmdir "` + filepath.Dir(path) + `"`}
	cmd.Dir = os.TempDir() // a folder that somebody stands in stays
	return cmd.Start()
}

// forgetPath takes the installer's folder out of the user's PATH. Any other folder was
// put there by somebody else, and may hold more programs.
func forgetPath(dir string) error {
	if !strings.EqualFold(dir, filepath.Join(os.Getenv("LOCALAPPDATA"), "Programs", "wagyubot")) {
		return nil
	}
	k, err := registry.OpenKey(registry.CURRENT_USER, "Environment", registry.QUERY_VALUE|registry.SET_VALUE)
	if err != nil {
		return err
	}
	defer k.Close()
	old, kind, err := k.GetStringValue("Path")
	if errors.Is(err, registry.ErrNotExist) {
		return nil
	}
	if err != nil {
		return err
	}
	now := strings.Join(slices.DeleteFunc(strings.Split(old, ";"), func(s string) bool { return strings.EqualFold(s, dir) }), ";")
	switch {
	case now == old:
		return nil
	case kind == registry.EXPAND_SZ:
		return k.SetExpandStringValue("Path", now)
	}
	return k.SetStringValue("Path", now)
}
