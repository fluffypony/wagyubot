//go:build unix

package service

import (
	"context"
	"errors"
	"os"
	"os/exec"
	"syscall"
)

// MakeDir makes a directory that only this user can look into.
func MakeDir(dir string) error { return os.MkdirAll(dir, 0o700) }

func tryLock(f *os.File) error { return syscall.Flock(int(f.Fd()), syscall.LOCK_EX|syscall.LOCK_NB) }

// askStop asks a bot to end, and says whether it could be told.
func askStop(_ string, pid int) (bool, error) {
	if err := syscall.Kill(pid, syscall.SIGTERM); err != nil && !errors.Is(err, syscall.ESRCH) {
		return false, err
	}
	return true, nil
}

func stops(context.Context, string) <-chan struct{} { return nil }

// startApart starts a process in a session of its own, so that closing the terminal
// or ending the caller does not reach it.
func startApart(cmd *exec.Cmd) error {
	cmd.SysProcAttr = &syscall.SysProcAttr{Setsid: true}
	return cmd.Start()
}

func startHidden(cmd *exec.Cmd) error { return cmd.Start() }

// There is no Run key here. These are never called outside tests.
var errNoRunKey = errors.New("there is no Run key on this system")

var (
	runValue       = func(string) (string, bool) { return "", false }
	setRunValue    = func(string, string) error { return errNoRunKey }
	deleteRunValue = func(string) error { return errNoRunKey }
)
