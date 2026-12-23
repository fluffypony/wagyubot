// Package awake keeps the computer from falling asleep while real money is in the
// market. The display may still turn off.
package awake

import "sync"

// Keep holds the computer awake until release is called. The hold also ends when
// this process does, however it ends.
func Keep() (release func(), err error) {
	stop, err := hold()
	if err != nil {
		return func() {}, err
	}
	return sync.OnceFunc(stop), nil
}
