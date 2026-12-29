package awake

import (
	"context"
	"runtime"
	"time"
	"unsafe"

	"golang.org/x/sys/windows"
)

var (
	powrprof   = windows.NewLazySystemDLL("powrprof.dll")
	register   = powrprof.NewProc("PowerRegisterSuspendResumeNotification")
	unregister = powrprof.NewProc("PowerUnregisterSuspendResumeNotification")
)

// Windows waits about 2 seconds, and then sleeps all the same.
const sleepIn = 1800 * time.Millisecond

// From winuser.h and powrprof.h.
const (
	notifyCallback  = 2    // DEVICE_NOTIFY_CALLBACK
	suspend         = 0x04 // PBT_APMSUSPEND
	resumeSuspend   = 0x07 // PBT_APMRESUMESUSPEND, when a person is there
	resumeAutomatic = 0x12 // PBT_APMRESUMEAUTOMATIC, always
)

type subscription struct {
	callback, context uintptr
}

// A program that runs on Windows is awake. What Windows said last must not say
// otherwise, or the bot would stand still for ever when the word of the wake gets lost.
func full() bool { return true }

// heard answers one notice. Windows waits for before to return.
func heard(kind uintptr, before func(context.Context), after func()) {
	switch kind {
	case suspend:
		ctx, stop := context.WithTimeout(context.Background(), sleepIn)
		defer stop()
		before(ctx)
	case resumeAutomatic, resumeSuspend:
		after()
	}
}

// watch needs no window: Windows calls us on a thread of its own.
func watch(before func(context.Context), after func(), _ func(bool)) (func(), error) {
	to := &subscription{callback: windows.NewCallback(func(_, kind, _ uintptr) uintptr {
		heard(kind, before, after)
		return 0
	})}
	if err := register.Find(); err != nil {
		return nil, err
	}
	var handle uintptr
	if r, _, _ := register.Call(notifyCallback, uintptr(unsafe.Pointer(to)), uintptr(unsafe.Pointer(&handle))); r != 0 {
		return nil, windows.Errno(r)
	}
	return func() {
		_, _, _ = unregister.Call(handle)
		runtime.KeepAlive(to)
	}, nil
}
