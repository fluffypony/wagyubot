//go:build !windows

package main

import "os"

// A terminal here understands colour codes.
func enableColor(*os.File) bool { return true }

// deleteLater is for Windows, which keeps a running program.
func deleteLater(string) error { return nil }
