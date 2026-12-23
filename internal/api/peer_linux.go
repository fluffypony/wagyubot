//go:build linux

package api

import (
	"log/slog"
	"net"
	"net/netip"
	"os"
)

// sameUser lets in only connections of the user who runs the bot, and of root. On
// Linux the one-time code of a login is in the arguments of the browser, where other
// users can read it, so the port must not serve them.
func sameUser(l net.Listener) net.Listener { return ownListener{l} }

type ownListener struct{ net.Listener }

func (l ownListener) Accept() (net.Conn, error) {
	for {
		c, err := l.Listener.Accept()
		if err != nil || ours(c) {
			return c, err
		}
		_ = c.Close()
	}
}

func ours(c net.Conn) bool {
	peer, err := netip.ParseAddrPort(c.RemoteAddr().String())
	us, err2 := netip.ParseAddrPort(c.LocalAddr().String())
	if err != nil || err2 != nil {
		slog.Debug("cannot tell who connects", "from", c.RemoteAddr())
		return true
	}
	for _, path := range []string{"/proc/net/tcp", "/proc/net/tcp6"} {
		f, err := os.Open(path)
		if err != nil {
			continue
		}
		uid, found := peerUID(f, peer, us)
		_ = f.Close()
		if found {
			if uid == 0 || uid == os.Geteuid() {
				return true
			}
			slog.Warn("refused a connection from another user of this computer", "uid", uid)
			return false
		}
	}
	// As in a network of its own that hides the table, or a socket gone already.
	slog.Debug("cannot tell who connects", "from", c.RemoteAddr())
	return true
}
