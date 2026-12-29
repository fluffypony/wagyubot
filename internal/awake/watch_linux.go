package awake

import (
	"context"
	"fmt"
	"log/slog"
	"os"
	"sync/atomic"
	"time"

	"github.com/godbus/dbus/v5"
)

const login = "org.freedesktop.login1"

// sleepIn is the most that we keep the computer waiting. NetworkManager takes the
// network down while we wait, so more time would seldom bring an answer.
const sleepIn = 5 * time.Second

// watch listens to logind. A delay lock makes it wait for us before the computer
// sleeps, for as long as the computer is set up to, and that is 5 seconds as a rule.
func watch(before func(context.Context), after func(), deaf func(bool)) (func(), error) {
	conn, err := dbus.ConnectSystemBus()
	if err != nil {
		return nil, err
	}
	manager := conn.Object(login, "/org/freedesktop/login1")
	lock := func() (*os.File, error) {
		var fd dbus.UnixFD
		if err := manager.Call(login+".Manager.Inhibit", 0, "sleep", "WagyuBot", "Taking its orders down", "delay").Store(&fd); err != nil {
			return nil, fmt.Errorf("logind does not let the bot delay sleep: %w", err)
		}
		return os.NewFile(uintptr(fd), "sleep lock"), nil
	}
	held, err := lock()
	if err == nil {
		err = conn.AddMatchSignal(dbus.WithMatchSender(login), dbus.WithMatchInterface(login+".Manager"), dbus.WithMatchMember("PrepareForSleep"))
	}
	if err != nil {
		_ = held.Close()
		_ = conn.Close()
		return nil, err
	}
	in := sleepIn
	if v, err := manager.GetProperty(login + ".Manager.InhibitDelayMaxUSec"); err == nil {
		if us, ok := v.Value().(uint64); ok && us > 0 {
			in = min(sleepIn, time.Duration(min(us, 30e6))*time.Microsecond)
		}
	}
	signals := make(chan *dbus.Signal, 8)
	conn.Signal(signals)
	var stopped atomic.Bool
	go func() {
		defer func() { _ = held.Close() }()
		for s := range signals { // closed with the connection
			sleeping, ok := false, false
			if s.Name == login+".Manager.PrepareForSleep" && len(s.Body) == 1 {
				sleeping, ok = s.Body[0].(bool)
			}
			switch {
			case !ok:
			case sleeping:
				ctx, stop := context.WithTimeout(context.Background(), in*9/10)
				before(ctx)
				stop()
				_ = held.Close() // now it may sleep
			default:
				_ = held.Close() // still held if we never heard that it would sleep
				if held, err = lock(); err != nil {
					slog.Warn("the next sleep will not wait for the bot", "err", err)
				}
				deaf(err != nil)
				after()
			}
		}
		if !stopped.Load() {
			slog.Warn("the connection to the system is gone, so the bot no longer hears when the computer will sleep")
			deaf(true)
		}
	}()
	return func() { stopped.Store(true); _ = conn.Close() }, nil
}

func full() bool { return true }
