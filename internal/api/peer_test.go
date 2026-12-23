package api

import (
	"net/netip"
	"strings"
	"testing"
)

// The head and the listening sockets are lines that Linux wrote (from the fixtures of
// prometheus/procfs); the connections are in the same form.
const table4 = `  sl  local_address rem_address   st tx_queue rx_queue tr tm->when retrnsmt   uid  timeout inode
   0: 0500000A:0016 00000000:0000 0A 00000000:00000001 00:00000000 00000000     0        0 2740 1 ffff88003d3af3c0 100 0 0 10 0
   1: 0100007F:2BB9 00000000:0000 0A 00000000:00000000 00:00000000 00000000  1000        0 3121 1 0000000000000000 100 0 0 10 0
   2: 0100007F:2BB9 0100007F:C781 01 00000000:00000000 00:00000000 00000000  1000        0 3122 1 0000000000000000 20 4 30 10 -1
   3: 0100007F:C781 0100007F:2BB9 01 00000000:00000000 00:00000000 00000000  1001        0 3123 1 0000000000000000 20 4 30 10 -1
`

const table6 = `  sl  local_address                         remote_address                        st tx_queue rx_queue tr tm->when retrnsmt   uid  timeout inode ref pointer drops
 1315: 00000000000000000000000000000000:14EB 00000000000000000000000000000000:0000 07 00000000:00000000 00:00000000 00000000   981        0 21040 2 0000000013726323 0
 1316: 0000000000000000FFFF00000100007F:D431 0000000000000000FFFF00000100007F:2BB9 01 00000000:00000000 00:00000000 00000000   981        0 21041 1 0000000000000000 20 4 30 10 -1
`

func TestPeerUID(t *testing.T) {
	us := netip.MustParseAddrPort("127.0.0.1:11193")
	for name, x := range map[string]struct {
		table, peer string
		uid         int
		found       bool
	}{
		"another user":             {table4, "127.0.0.1:51073", 1001, true},
		"a mapped IPv4 address":    {table6, "127.0.0.1:54321", 981, true},
		"a port that is not there": {table4, "127.0.0.1:51074", 0, false},
		"an empty table":           {"", "127.0.0.1:51073", 0, false},
	} {
		uid, found := peerUID(strings.NewReader(x.table), netip.MustParseAddrPort(x.peer), us)
		if uid != x.uid || found != x.found {
			t.Errorf("%s: %d %v, want %d %v", name, uid, found, x.uid, x.found)
		}
	}
	// Our own end of the connection is not the peer's.
	if uid, _ := peerUID(strings.NewReader(table4), netip.MustParseAddrPort("127.0.0.1:51073"), netip.MustParseAddrPort("127.0.0.1:12000")); uid != 0 {
		t.Error("found a connection to another port")
	}
}
