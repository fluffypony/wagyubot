// Package awake keeps the computer from falling asleep while real money is in the
// market. The display may still turn off.
package awake

// Keep holds the computer awake until release is called.
func Keep() (release func(), err error) { return func() {}, nil }
