package service

import (
	"context"
	"crypto/sha256"
	"encoding/hex"
	"errors"
	"os"
	"os/exec"
	"path/filepath"
	"strings"
	"syscall"

	"golang.org/x/sys/windows"
	"golang.org/x/sys/windows/registry"
)

// MakeDir makes a directory that only this user, the administrators and Windows can
// look into. os.Mkdir ignores its mode on Windows, and outside the user's own folder
// everybody could read the bot's key.
func MakeDir(dir string) error {
	if err := os.MkdirAll(dir, 0o700); err != nil {
		return err
	}
	if names, err := os.ReadDir(dir); err != nil || len(names) > 0 {
		return err // it is in use, with the rights that somebody chose
	}
	me, err := windows.GetCurrentProcessToken().GetTokenUser()
	if err != nil {
		return err
	}
	rights, err := windows.SecurityDescriptorFromString("D:P(A;OICI;FA;;;SY)(A;OICI;FA;;;BA)(A;OICI;FA;;;" + me.User.Sid.String() + ")")
	if err != nil {
		return err
	}
	list, _, err := rights.DACL()
	if err != nil {
		return err
	}
	// Some drives know no rights, and an empty folder may belong to an administrator.
	// The bot works there all the same.
	_ = windows.SetNamedSecurityInfo(dir, windows.SE_FILE_OBJECT,
		windows.DACL_SECURITY_INFORMATION|windows.PROTECTED_DACL_SECURITY_INFORMATION, nil, nil, list, nil)
	return nil
}

// tryLock locks one byte far behind the content, so that others can still read the
// process number: a lock on Windows keeps others from reading what it covers.
func tryLock(f *os.File) error {
	return windows.LockFileEx(windows.Handle(f.Fd()), windows.LOCKFILE_EXCLUSIVE_LOCK|windows.LOCKFILE_FAIL_IMMEDIATELY,
		0, 1, 0, &windows.Overlapped{Offset: 1 << 30})
}

// Windows cannot send a signal to a process without a window, so a named event asks
// the bot of a directory to stop. It lasts as long as somebody has it open.
func eventName(dir string) *uint16 {
	if abs, err := filepath.Abs(dir); err == nil {
		dir = abs
	}
	sum := sha256.Sum256([]byte(strings.ToLower(filepath.Clean(dir))))
	name, _ := windows.UTF16PtrFromString(`Local\wagyubot-stop-` + hex.EncodeToString(sum[:8]))
	return name
}

func askStop(dir string, _ int) (heard bool, err error) {
	h, err := windows.OpenEvent(windows.EVENT_MODIFY_STATE, false, eventName(dir))
	if errors.Is(err, windows.ERROR_FILE_NOT_FOUND) {
		return false, nil // nobody listens yet; Halt asks again
	}
	if err != nil {
		return false, err
	}
	defer windows.CloseHandle(h)
	return true, windows.SetEvent(h)
}

func stops(ctx context.Context, dir string) <-chan struct{} {
	// Manual reset: the keeper and the bot must both see it.
	// The handle is good when the event was there already, which comes with an error.
	h, _ := windows.CreateEvent(nil, 1, 0, eventName(dir))
	if h == 0 {
		return nil
	}
	c := make(chan struct{})
	go func() {
		defer windows.CloseHandle(h)
		for ctx.Err() == nil {
			if s, err := windows.WaitForSingleObject(h, 200); err != nil || s == windows.WAIT_OBJECT_0 {
				if err == nil {
					close(c)
				}
				return
			}
		}
	}()
	return c
}

// A hidden console of their own: the programs that they start, such as PowerShell
// for a message, then open no windows.
const apart = windows.CREATE_NO_WINDOW | windows.CREATE_NEW_PROCESS_GROUP

func startApart(cmd *exec.Cmd) error {
	// A harness may keep its children in a job that ends them with it. Leave it where
	// that is allowed.
	cmd.SysProcAttr = &syscall.SysProcAttr{CreationFlags: apart | windows.CREATE_BREAKAWAY_FROM_JOB}
	if err := cmd.Start(); err == nil {
		return nil
	}
	again := exec.Command(cmd.Path, cmd.Args[1:]...)
	again.Dir, again.Env, again.Stdout, again.Stderr = cmd.Dir, cmd.Env, cmd.Stdout, cmd.Stderr
	again.SysProcAttr = &syscall.SysProcAttr{CreationFlags: apart}
	*cmd = *again
	return cmd.Start()
}

func startHidden(cmd *exec.Cmd) error {
	cmd.SysProcAttr = &syscall.SysProcAttr{CreationFlags: apart}
	return cmd.Start()
}

const runPath = `Software\Microsoft\Windows\CurrentVersion\Run`

var (
	runValue = func(name string) (string, bool) {
		k, err := registry.OpenKey(registry.CURRENT_USER, runPath, registry.QUERY_VALUE)
		if err != nil {
			return "", false
		}
		defer k.Close()
		v, _, err := k.GetStringValue(name)
		return v, err == nil
	}
	setRunValue = func(name, value string) error {
		k, _, err := registry.CreateKey(registry.CURRENT_USER, runPath, registry.SET_VALUE)
		if err != nil {
			return err
		}
		defer k.Close()
		return k.SetStringValue(name, value)
	}
	deleteRunValue = func(name string) error {
		k, err := registry.OpenKey(registry.CURRENT_USER, runPath, registry.SET_VALUE)
		if err != nil {
			return err
		}
		defer k.Close()
		if err := k.DeleteValue(name); err != nil && !errors.Is(err, registry.ErrNotExist) {
			return err
		}
		return nil
	}
)
