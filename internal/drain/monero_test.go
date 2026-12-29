package drain

import (
	"errors"
	"math/big"
	"slices"
	"strings"
	"testing"

	"golang.org/x/crypto/sha3"
)

const (
	// The donation addresses of the Monero project: a standard one and a subaddress.
	standard = "44AFFq5kSiGBoZ4NMDwYtN18obc8AemS33DBLWs3H7otXft3XjrpDtQGv7SqSsaBYBb98uNbr2VBBEt7f2wfn3RVGQBEP3A"
	sub      = "888tNkZrPN6JsEgekjMnABU4TBzc2Dt29EPAvkRxbANsAnjyPbb3iQ1YBRk1UXcdRsiKc9dhwMVgN5S9cQUiyoogDavup3H"
)

// address writes an address with a network byte and so many bytes after it.
func address(kind byte, n int) string {
	raw := append([]byte{kind}, make([]byte, n)...)
	for i := range n {
		raw[1+i] = byte(i * 7)
	}
	h := sha3.NewLegacyKeccak256()
	h.Write(raw)
	raw = append(raw, h.Sum(nil)[:4]...)
	chars := map[int]int{1: 2, 2: 3, 3: 5, 4: 6, 5: 7, 6: 9, 7: 10, 8: 11}
	var out []byte
	for block := range slices.Chunk(raw, 8) {
		v, text := new(big.Int).SetBytes(block), make([]byte, chars[len(block)])
		for i := len(text) - 1; i >= 0; i-- {
			var m big.Int
			v.DivMod(v, big.NewInt(58), &m)
			text[i] = base58[m.Int64()]
		}
		out = append(out, text...)
	}
	return string(out)
}

func TestMoneroAddresses(t *testing.T) {
	for _, good := range []string{standard, sub, "  " + standard + "\n", address(18, 64), address(42, 64)} {
		if got, err := monero(good); err != nil || got != strings.TrimSpace(good) {
			t.Errorf("%q: %q %v", good, got, err)
		}
	}
	// One character changed, at the start, in the middle and in the checksum.
	for _, at := range []int{1, 40, 94} {
		b := []byte(standard)
		if b[at] = '2'; standard[at] == '2' {
			b[at] = '3'
		}
		if _, err := monero(string(b)); err == nil {
			t.Error("a wrong checksum passed, at", at)
		}
	}
	integrated := address(19, 72)
	if len(integrated) != 106 {
		t.Fatal(len(integrated))
	}
	if _, err := monero(integrated); !errors.Is(err, errIntegrated) {
		t.Error("an integrated address:", err)
	}
	if kind, err := moneroKind(integrated); err != nil || kind != integratedAddress {
		t.Error(kind, err)
	}
	for _, bad := range []string{"", standard[:94], standard + "1", "0" + standard[1:], address(53, 64) /* test network */, address(24, 64) /* stagenet */, "bc1qar0srrr7xfkvy5l643lydnw9re59gtzzwf5mdq"} {
		if _, err := monero(bad); err == nil {
			t.Errorf("%q passed", bad)
		}
	}
}
