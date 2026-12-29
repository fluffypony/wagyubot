package awake

import (
	"context"
	"fmt"
	"os"
	"os/exec"
	"slices"
	"strings"
	"testing"
	"time"

	"github.com/ebitengine/purego"
)

// The number must be the one that macOS shows, or the bot would never trade.
func TestFull(t *testing.T) {
	bits, ok := capabilities()
	out, err := exec.Command("ioreg", "-r", "-d1", "-c", "IOPMrootDomain").Output()
	if err != nil {
		t.Fatal(err)
	}
	if !ok || !strings.Contains(string(out), fmt.Sprintf("\"System Capabilities\" = %d\n", bits)) {
		t.Fatal(bits, ok)
	}
	if Full() != (bits&graphics != 0) {
		t.Fatal(bits)
	}
}

// A test cannot put the computer to sleep. It hands the callback that macOS has been
// given the messages that macOS would send, from a thread of the kind that does so.
func TestWatch(t *testing.T) {
	if err := load(); err != nil {
		t.Fatal(err)
	}
	var callback uintptr
	var said []string
	register, allow := iokit.register, iokit.allow
	t.Cleanup(func() { iokit.register, iokit.allow = register, allow })
	iokit.register = func(refcon uintptr, port *uintptr, cb uintptr, notifier *uint32) uint32 {
		callback = cb
		return register(refcon, port, cb, notifier)
	}
	iokit.allow = func(root uint32, id uintptr) int32 {
		said = append(said, fmt.Sprint("allow ", id))
		return 0
	}
	stop, err := Watch(func(ctx context.Context) {
		end, ok := ctx.Deadline()
		if long := time.Until(end); !ok || long < sleepIn-time.Second || long > sleepIn {
			t.Error("the time to get ready:", long)
		}
		said = append(said, "before")
	}, func() { said = append(said, "after") }, nil)
	if err != nil {
		t.Fatal(err)
	}
	defer stop()

	// macOS lists who wants to hear of sleep.
	listed := func() bool {
		out, err := exec.Command("ioreg", "-l", "-w0", "-r", "-c", "IOPMrootDomain").Output()
		if err != nil {
			t.Fatal(err)
		}
		return strings.Contains(string(out), fmt.Sprintf(`"IOUserClientCreator" = "pid %d,`, os.Getpid()))
	}
	if !listed() {
		t.Error("macOS does not know that we listen")
	}

	var queue uintptr = iokit.queue("wagyubot.test", 0)
	var later func(queue, context, work uintptr)
	purego.RegisterLibFunc(&later, purego.RTLD_DEFAULT, "dispatch_async_f")
	done := make(chan struct{})
	later(queue, 0, purego.NewCallback(func(uintptr) uintptr {
		defer close(done)
		for id, msg := range []uintptr{canSleep, willSleep, poweredOn, 0xe0000290} {
			purego.SyscallN(callback, 0, 0, msg, uintptr(id+1))
		}
		return 0
	}))
	select {
	case <-done:
	case <-time.After(10 * time.Second):
		t.Fatal("no answer")
	}
	if want := []string{"allow 1", "before", "allow 2", "after"}; !slices.Equal(said, want) {
		t.Fatal(said)
	}

	stop()
	stop() // twice does no harm
	if listed() {
		t.Error("macOS still thinks that we listen")
	}
}
