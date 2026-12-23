package awake

import (
	"errors"
	"runtime"

	"golang.org/x/sys/windows"
)

var setState = windows.NewLazySystemDLL("kernel32.dll").NewProc("SetThreadExecutionState")

const (
	continuous     = 0x80000000
	systemRequired = 0x00000001
)

// hold asks Windows to stay awake. The request belongs to one thread, so a goroutine
// keeps that thread for as long as the hold lasts.
func hold() (func(), error) {
	started := make(chan error)
	end, ended := make(chan struct{}), make(chan struct{})
	go func() {
		runtime.LockOSThread()
		defer runtime.UnlockOSThread()
		defer close(ended)
		if r, _, _ := setState.Call(continuous | systemRequired); r == 0 {
			started <- errors.New("Windows refuses to stay awake")
			return
		}
		started <- nil
		<-end
		setState.Call(continuous)
	}()
	if err := <-started; err != nil {
		return nil, err
	}
	return func() { close(end); <-ended }, nil
}
