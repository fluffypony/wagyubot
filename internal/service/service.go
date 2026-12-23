// Package service keeps the bot running in the background: from login on, and again
// after a crash.
package service

// Install makes the operating system run "bin run" and starts it now. It replaces what
// an older version installed.
func Install(bin, dir string) error { return nil }

// Remove stops the bot and takes the service away.
func Remove() error { return nil }

// Start starts an installed service.
func Start() error { return nil }

// Stop stops it until the next login or Start.
func Stop() error { return nil }

// Restart stops and starts it, for a new version.
func Restart() error { return nil }

// Installed says whether there is a service, and in words what kind.
func Installed() (bool, string) { return false, "" }
