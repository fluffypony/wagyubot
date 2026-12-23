//go:build !windows

package main

import "os"

// A terminal here understands colour codes.
func enableColor(*os.File) bool { return true }

// These are for Windows, which keeps a running program, and where the program has a
// folder of its own.
func deleteLater(string) error { return nil }
func forgetPath(string) error  { return nil }
