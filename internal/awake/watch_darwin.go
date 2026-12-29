package awake

import (
	"context"
	"errors"
	"sync"
	"time"

	"github.com/ebitengine/purego"
)

// macOS waits 30 seconds for an answer, and then sleeps all the same.
const sleepIn = 20 * time.Second

// What the system says, from IOKit/IOMessage.h.
const (
	canSleep  = 0xe0000270 // kIOMessageCanSystemSleep: may it, when idle?
	willSleep = 0xe0000280 // kIOMessageSystemWillSleep: it will
	poweredOn = 0xe0000300 // kIOMessageSystemHasPoweredOn
)

var iokit struct {
	once       sync.Once
	err        error
	register   func(refcon uintptr, port *uintptr, callback uintptr, notifier *uint32) uint32
	setQueue   func(port, queue uintptr)
	allow      func(root uint32, id uintptr) int32
	deregister func(notifier *uint32) int32
	destroy    func(port uintptr)
	close      func(connection uint32) int32
	queue      func(label string, attr uintptr) uintptr
}

func load() error {
	iokit.once.Do(func() {
		lib, err := purego.Dlopen("/System/Library/Frameworks/IOKit.framework/IOKit", purego.RTLD_NOW|purego.RTLD_GLOBAL)
		if err != nil {
			iokit.err = err
			return
		}
		purego.RegisterLibFunc(&iokit.register, lib, "IORegisterForSystemPower")
		purego.RegisterLibFunc(&iokit.setQueue, lib, "IONotificationPortSetDispatchQueue")
		purego.RegisterLibFunc(&iokit.allow, lib, "IOAllowPowerChange")
		purego.RegisterLibFunc(&iokit.deregister, lib, "IODeregisterForSystemPower")
		purego.RegisterLibFunc(&iokit.destroy, lib, "IONotificationPortDestroy")
		purego.RegisterLibFunc(&iokit.close, lib, "IOServiceClose")
		purego.RegisterLibFunc(&iokit.queue, purego.RTLD_DEFAULT, "dispatch_queue_create")
	})
	return iokit.err
}

// heard answers one message. The system waits for the two that are about sleep until
// allow is called.
func heard(msg uint32, before func(context.Context), after, allow func()) {
	switch msg {
	case canSleep:
		allow()
	case willSleep:
		ctx, stop := context.WithTimeout(context.Background(), sleepIn)
		defer stop()
		before(ctx)
		allow()
	case poweredOn:
		after()
	}
}

func watch(before func(context.Context), after func()) (func(), error) {
	if err := load(); err != nil {
		return nil, err
	}
	var root, notifier uint32
	// The messages come one after another on a queue of their own.
	callback := purego.NewCallback(func(_ uintptr, _, msg uint32, id uintptr) uintptr {
		heard(msg, before, after, func() { iokit.allow(root, id) })
		return 0
	})
	var port uintptr
	if root = iokit.register(0, &port, callback, &notifier); root == 0 {
		return nil, errors.New("macOS does not tell this program when the computer sleeps")
	}
	iokit.setQueue(port, iokit.queue("wagyubot.power", 0))
	return func() {
		iokit.deregister(&notifier)
		iokit.close(root)
		iokit.destroy(port)
	}, nil
}
