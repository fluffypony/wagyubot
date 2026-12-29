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

// graphics is what a Mac lacks while it is awake in the dark: kIOPMSystemCapabilityGraphics
// from IOKit/pwr_mgt/IOPM.h. It has it also while only the display is off.
const graphics = 0x2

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

	domain   uint32  // what holds the state of the whole system
	able     uintptr // the name of its property
	property func(entry uint32, key, allocator uintptr, options uint32) uintptr
	typeOf   func(value uintptr) uint
	number   uint
	value    func(number uintptr, kind int, to *int64) bool
	release  func(value uintptr)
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

		cf, err := purego.Dlopen("/System/Library/Frameworks/CoreFoundation.framework/CoreFoundation", purego.RTLD_NOW|purego.RTLD_GLOBAL)
		if err != nil {
			iokit.err = err
			return
		}
		var match func(name string) uintptr
		var find func(port uint32, match uintptr) uint32
		var text func(allocator uintptr, s string, encoding uint32) uintptr
		var numbers func() uint
		purego.RegisterLibFunc(&match, lib, "IOServiceMatching")
		purego.RegisterLibFunc(&find, lib, "IOServiceGetMatchingService")
		purego.RegisterLibFunc(&iokit.property, lib, "IORegistryEntryCreateCFProperty")
		purego.RegisterLibFunc(&text, cf, "CFStringCreateWithCString")
		purego.RegisterLibFunc(&numbers, cf, "CFNumberGetTypeID")
		purego.RegisterLibFunc(&iokit.typeOf, cf, "CFGetTypeID")
		purego.RegisterLibFunc(&iokit.value, cf, "CFNumberGetValue")
		purego.RegisterLibFunc(&iokit.release, cf, "CFRelease")
		const utf8 = 0x08000100 // kCFStringEncodingUTF8
		iokit.domain, iokit.able, iokit.number = find(0, match("IOPMrootDomain")), text(0, "System Capabilities", utf8), numbers()
	})
	return iokit.err
}

// capabilities is what the system can do now, or false when macOS does not say.
func capabilities() (bits int64, ok bool) {
	if load() != nil || iokit.domain == 0 {
		return 0, false
	}
	v := iokit.property(iokit.domain, iokit.able, 0, 0)
	if v == 0 {
		return 0, false
	}
	defer iokit.release(v)
	const int64s = 4 // kCFNumberSInt64Type
	ok = iokit.typeOf(v) == iokit.number && iokit.value(v, int64s, &bits)
	return bits, ok
}

func full() bool {
	bits, ok := capabilities()
	return !ok || bits&graphics != 0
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

func watch(before func(context.Context), after func(), _ func(bool)) (func(), error) {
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
