package awake

import (
	"context"
	"sync"
)

// Watch calls before when the system says that the computer is about to sleep, and
// after when it is awake again, one at a time. The system waits for before to return,
// but not for longer than the context that before gets.
func Watch(before func(context.Context), after func()) (stop func(), err error) {
	end, err := watch(before, after)
	if err != nil {
		return func() {}, err
	}
	return sync.OnceFunc(end), nil
}
