package service

import (
	"context"
	"errors"
	"fmt"
	"io"
	"os"
	"os/exec"
	"path/filepath"
	"strconv"
	"strings"
	"time"
)

// Files in the bot's directory.
const (
	lockFile = "bot.lock"
	keepFile = "keeper.lock"
	// ErrFile catches what a background bot says before its log is open.
	ErrFile = "service.err"
)

// ErrLocked means that another process is the bot of this directory.
var ErrLocked = errors.New("WagyuBot runs already")

// Lock makes this process the one bot of dir until unlock is called or the process
// ends. A port alone does not do that: two ports would give two bots on one set of
// books.
func Lock(dir string) (unlock func(), err error) { return lock(dir, lockFile) }

func lock(dir, name string) (func(), error) {
	f, err := os.OpenFile(filepath.Join(dir, name), os.O_CREATE|os.O_RDWR, 0o600)
	if err != nil {
		return nil, err
	}
	// Somebody who only looks whether the bot runs holds the lock for a moment.
	for i := 0; ; i++ {
		if err = tryLock(f); err == nil {
			break
		}
		if i == 10 {
			f.Close()
			return nil, ErrLocked
		}
		time.Sleep(30 * time.Millisecond)
	}
	if err := f.Truncate(0); err == nil {
		_, err = f.WriteAt([]byte(strconv.Itoa(os.Getpid())), 0)
		if err != nil {
			f.Close()
			return nil, err
		}
	}
	return func() { f.Close() }, nil
}

func held(dir, name string) (pid int, ok bool) {
	f, err := os.OpenFile(filepath.Join(dir, name), os.O_RDWR, 0o600)
	if err != nil {
		return 0, false
	}
	defer f.Close()
	if tryLock(f) == nil {
		return 0, false // closing the file gives the lock back
	}
	b, _ := io.ReadAll(io.LimitReader(f, 20))
	pid, _ = strconv.Atoi(strings.TrimSpace(string(b)))
	return pid, true
}

// Running says whether a bot process of dir is alive, and which.
func Running(dir string) (pid int, ok bool) { return held(dir, lockFile) }

// Halt asks the bot of dir to end in good order, and returns when it has: its live
// orders are then down. It is not for a bot under launchd or systemd, which would
// start it again; use Stop for that.
func Halt(dir string) error {
	end := time.Now().Add(stopTime + 5*time.Second)
	for asked := 0; ; {
		pid, running := held(dir, lockFile)
		keeper, kept := held(dir, keepFile)
		if !running && !kept {
			return nil
		}
		if !running {
			pid = keeper
		}
		// A process that has just taken the lock may not have written its number yet.
		if pid > 0 && pid != asked {
			heard, err := askStop(dir, pid)
			if err != nil {
				return fmt.Errorf("cannot ask WagyuBot (process %d) to stop: %w", pid, err)
			}
			if heard {
				asked = pid
			}
		}
		if time.Now().After(end) {
			return fmt.Errorf("WagyuBot (process %d) did not stop within %s", pid, stopTime)
		}
		time.Sleep(100 * time.Millisecond)
	}
}

// Stops returns a channel that closes when Halt asks this process to end. It is nil
// where Halt sends a signal, which the process hears anyway.
func Stops(ctx context.Context, dir string) <-chan struct{} { return stops(ctx, dir) }

// Detach starts "bin run" as a process of its own that lives on when the caller ends.
func Detach(bin, dir string) error { return detach(bin, dir, "run") }

func child(bin, dir string, args ...string) (*exec.Cmd, *os.File, error) {
	errs := filepath.Join(dir, ErrFile)
	flags := os.O_CREATE | os.O_WRONLY | os.O_APPEND
	// A bot that crashes again and again must not fill the disk.
	if st, err := os.Stat(errs); err == nil && st.Size() > 1<<20 {
		flags |= os.O_TRUNC
	}
	f, err := os.OpenFile(errs, flags, 0o600)
	if err != nil {
		return nil, nil, err
	}
	cmd := exec.Command(bin, args...)
	cmd.Dir, cmd.Stdout, cmd.Stderr = dir, f, f
	cmd.Env = os.Environ()
	for _, v := range environment(dir) {
		cmd.Env = append(cmd.Env, v[0]+"="+v[1])
	}
	return cmd, f, nil
}

func detach(bin, dir string, args ...string) error {
	if err := os.MkdirAll(dir, 0o700); err != nil {
		return err
	}
	cmd, f, err := child(bin, dir, args...)
	if err != nil {
		return err
	}
	defer f.Close()
	if err := startApart(cmd); err != nil {
		return err
	}
	// Collect it if it ends while we live, so that it does not stay as a zombie.
	go func() { _ = cmd.Wait() }()
	return nil
}

// Keep runs "bin run" and starts it again when it fails, until Halt asks it to stop.
// It is what Windows lacks: launchd and systemd do this elsewhere.
func Keep(ctx context.Context, bin, dir string) error {
	unlock, err := lock(dir, keepFile)
	if errors.Is(err, ErrLocked) {
		return nil // one is enough
	}
	if err != nil {
		return err
	}
	defer unlock()
	ctx, done := context.WithCancel(ctx)
	defer done()
	if stop := Stops(ctx, dir); stop != nil {
		go func() {
			select {
			case <-stop:
				done()
			case <-ctx.Done():
			}
		}()
	}
	for wait := firstWait; ctx.Err() == nil; wait = min(2*wait, time.Minute) {
		cmd, f, err := child(bin, dir, "run")
		if err != nil {
			return err
		}
		began := time.Now()
		if err = startHidden(cmd); err == nil {
			// The bot hears the request to stop by itself, and takes its orders down.
			err = cmd.Wait()
		}
		f.Close()
		if err == nil {
			return nil // it ended because it was asked to
		}
		if time.Since(began) > 10*time.Minute {
			wait = firstWait
		}
		select {
		case <-ctx.Done():
		case <-time.After(wait):
		}
	}
	return nil
}

// firstWait is how long Keep waits before it starts a bot that failed. Tests change it.
var firstWait = 5 * time.Second

// DetachKeep starts "bin keep", which runs Keep, as a process of its own.
func DetachKeep(bin, dir string) error { return detach(bin, dir, "keep", "--dir", dir) }
