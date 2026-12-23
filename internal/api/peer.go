package api

import (
	"bufio"
	"encoding/binary"
	"encoding/hex"
	"io"
	"net/netip"
	"strconv"
	"strings"
)

// peerUID looks in a table of Linux, /proc/net/tcp or tcp6, for the socket at the
// other end of a connection from peer to us, and says which user it belongs to.
func peerUID(table io.Reader, peer, us netip.AddrPort) (uid int, found bool) {
	for lines := bufio.NewScanner(table); lines.Scan(); {
		// sl, local, remote, state, queues, timer, retransmits, uid, ...
		f := strings.Fields(lines.Text())
		if len(f) < 8 || tableAddr(f[1]) != peer || tableAddr(f[2]) != us {
			continue
		}
		if n, err := strconv.Atoi(f[7]); err == nil {
			return n, true
		}
	}
	return 0, false
}

// tableAddr reads an address of those tables, such as 0100007F:2BB9. The address is
// written in words of four bytes, each as this computer holds it; an IPv4 address
// in the table of IPv6 counts as IPv4.
func tableAddr(s string) netip.AddrPort {
	host, port, _ := strings.Cut(s, ":")
	raw, err := hex.DecodeString(host)
	n, err2 := strconv.ParseUint(port, 16, 16)
	if err != nil || err2 != nil || len(raw)%4 != 0 {
		return netip.AddrPort{}
	}
	for i := 0; i < len(raw); i += 4 {
		binary.NativeEndian.PutUint32(raw[i:], binary.BigEndian.Uint32(raw[i:]))
	}
	addr, ok := netip.AddrFromSlice(raw)
	if !ok {
		return netip.AddrPort{}
	}
	return netip.AddrPortFrom(addr.Unmap(), uint16(n))
}
