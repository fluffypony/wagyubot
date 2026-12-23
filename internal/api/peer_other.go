//go:build !linux

package api

import "net"

// sameUser does nothing here: on macOS and Windows another user cannot read the
// one-time code of a login from the arguments of the browser, as on Linux.
func sameUser(l net.Listener) net.Listener { return l }
