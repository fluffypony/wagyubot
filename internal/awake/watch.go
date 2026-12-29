package awake

import (
	"context"
	"sync"
)

// Watch calls before when the system says that the computer is about to sleep, and
// after when it is awake again, one at a time. The system waits for before to return,
// but not for longer than the context that before gets. deaf is told when the system
// stops saying so, and when it does again.
func Watch(before func(context.Context), after func(), deaf func(bool)) (stop func(), err error) {
	end, err := watch(before, after, deaf)
	if err != nil {
		return func() {}, err
	}
	return sync.OnceFunc(end), nil
}

// Full reports whether the computer is fully awake, as far as the system tells. A Mac
// also wakes in the dark, for seconds or for hours. It says neither that it does nor
// that it sleeps again.
func Full() bool { return full() }
