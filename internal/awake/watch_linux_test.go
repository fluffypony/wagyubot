package awake

import (
	"bufio"
	"context"
	"io"
	"log/slog"
	"os"
	"os/exec"
	"strings"
	"syscall"
	"testing"
	"time"

	"github.com/godbus/dbus/v5"
	"github.com/godbus/dbus/v5/prop"
)

// logind stands in for the real one on a bus of the test's own.
type logind struct{ locks chan *os.File }

// Inhibit hands out one end of a pipe. The other reads its end when the lock is let go.
func (l logind) Inhibit(what, who, why, mode string) (dbus.UnixFD, *dbus.Error) {
	r, w, err := os.Pipe()
	if err != nil || what != "sleep" || mode != "delay" {
		return 0, dbus.MakeFailedError(os.ErrInvalid)
	}
	fd, err := syscall.Dup(int(w.Fd()))
	_ = w.Close()
	if err != nil {
		return 0, dbus.MakeFailedError(err)
	}
	// The bus library sends a copy, so ours goes once that is on its way.
	time.AfterFunc(200*time.Millisecond, func() { _ = syscall.Close(fd) })
	l.locks <- r
	return dbus.UnixFD(fd), nil
}

func released(lock *os.File, within time.Duration) bool {
	_ = lock.SetReadDeadline(time.Now().Add(within))
	_, err := lock.Read(make([]byte, 1))
	return err == io.EOF
}

// bus starts a bus of the test's own and returns what ends it.
func bus(t *testing.T) (end func()) {
	daemon := exec.Command("dbus-daemon", "--session", "--nofork", "--print-address")
	out, err := daemon.StdoutPipe()
	if err != nil {
		t.Fatal(err)
	}
	if err := daemon.Start(); err != nil {
		t.Skip("there is no dbus-daemon:", err)
	}
	end = func() { _ = daemon.Process.Kill(); _ = daemon.Wait() }
	t.Cleanup(end)
	address, err := bufio.NewReader(out).ReadString('\n')
	if err != nil {
		t.Fatal(err)
	}
	t.Setenv("DBUS_SYSTEM_BUS_ADDRESS", strings.TrimSpace(address))
	return end
}

func TestWatch(t *testing.T) {
	end := bus(t)
	said := make(chan string, 10)
	if _, err := Watch(func(context.Context) {}, func() {}, nil); err == nil {
		t.Fatal("there is no logind, but no error")
	}

	server, err := dbus.ConnectSystemBus()
	if err != nil {
		t.Fatal(err)
	}
	defer server.Close()
	fake := logind{make(chan *os.File, 10)}
	const path, manager = "/org/freedesktop/login1", login + ".Manager"
	if err := server.Export(fake, path, manager); err != nil {
		t.Fatal(err)
	}
	if _, err := prop.Export(server, path, prop.Map{manager: {"InhibitDelayMaxUSec": {Value: uint64(3_000_000)}}}); err != nil {
		t.Fatal(err)
	}
	if _, err := server.RequestName(login, 0); err != nil {
		t.Fatal(err)
	}

	finish := make(chan struct{})
	stop, err := Watch(func(ctx context.Context) {
		end, _ := ctx.Deadline()
		if long := time.Until(end); long > 2700*time.Millisecond || long < 2*time.Second {
			t.Error("the time to get ready:", long)
		}
		said <- "before"
		<-finish
	}, func() { said <- "after" }, func(yes bool) {
		if yes {
			t.Error("deaf while the bus is there")
		}
	})
	if err != nil {
		t.Fatal(err)
	}
	next := func(want string) {
		t.Helper()
		select {
		case got := <-said:
			if got != want {
				t.Fatal(got, "instead of", want)
			}
		case <-time.After(5 * time.Second):
			t.Fatal("waited in vain for", want)
		}
	}
	sleeping := func(yes bool) {
		t.Helper()
		if err := server.Emit(path, manager+".PrepareForSleep", yes); err != nil {
			t.Fatal(err)
		}
	}
	lock := <-fake.locks
	for range 3 { // one sleep after another
		if released(lock, 300*time.Millisecond) {
			t.Fatal("nothing delays sleep")
		}
		sleeping(true)
		next("before")
		if released(lock, 300*time.Millisecond) {
			t.Fatal("it may sleep before the orders are down")
		}
		finish <- struct{}{}
		if !released(lock, 2*time.Second) {
			t.Fatal("the computer still waits for us")
		}
		sleeping(false)
		next("after")
		select {
		case lock = <-fake.locks:
		default:
			t.Fatal("no new lock after waking")
		}
	}
	log := make(lines, 10)
	defer slog.SetDefault(slog.Default())
	slog.SetDefault(slog.New(slog.NewTextHandler(log, nil)))
	stop()
	if !released(lock, 2*time.Second) {
		t.Fatal("the lock stays after the end")
	}

	// When the bus is gone nobody tells the bot anything any more. The log says so, but
	// not when the bot has ended it.
	deaf := make(chan bool, 1)
	if _, err := Watch(func(context.Context) {}, func() {}, func(yes bool) { deaf <- yes }); err != nil {
		t.Fatal(err)
	}
	if len(log) != 0 {
		t.Fatal("a warning about its own end:", <-log)
	}
	end()
	select {
	case l := <-log:
		if !strings.Contains(l, "no longer hears") {
			t.Fatal(l)
		}
	case <-time.After(5 * time.Second):
		t.Fatal("no word about the lost bus")
	}
	select {
	case yes := <-deaf:
		if !yes {
			t.Fatal("it says that it hears")
		}
	case <-time.After(5 * time.Second):
		t.Fatal("the bot was not told")
	}
}

// lines is a log that a test can wait for.
type lines chan string

func (l lines) Write(p []byte) (int, error) { l <- string(p); return len(p), nil }
