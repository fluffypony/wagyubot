package drain

import (
	"bytes"
	"errors"
	"math/big"
	"slices"
	"strings"

	"golang.org/x/crypto/sha3"
)

// A Monero address is typed or pasted by a person, and Monero that goes to a wrong one
// is gone. So it is checked in full, with its checksum.

const base58 = "123456789ABCDEFGHJKLMNPQRSTUVWXYZabcdefghijkmnopqrstuvwxyz"

// The network bytes of Monero's main network.
const (
	standardAddress   = 18
	integratedAddress = 19
	subAddress        = 42
)

var (
	errMonero     = errors.New("that is not a Monero address: copy it again from your wallet and compare it")
	errIntegrated = errors.New("that is an integrated address, which carries a payment ID that Wagyu does not say it pays. Use a standard address or a subaddress")
)

// moneroKind reads an address of Monero's main network and returns its network byte.
func moneroKind(address string) (byte, error) {
	// Monero writes 8 bytes as 11 characters; a shorter last block has fewer of both.
	size := map[int]int{2: 1, 3: 2, 5: 3, 6: 4, 7: 5, 9: 6, 10: 7, 11: 8}
	if len(address) != 95 && len(address) != 106 {
		return 0, errMonero
	}
	var raw []byte
	for block := range slices.Chunk([]byte(address), 11) {
		n := new(big.Int)
		for _, c := range block {
			i := strings.IndexByte(base58, c)
			if i < 0 {
				return 0, errMonero
			}
			n.Add(n.Mul(n, big.NewInt(58)), big.NewInt(int64(i)))
		}
		if n.BitLen() > 8*size[len(block)] {
			return 0, errMonero
		}
		raw = append(raw, n.FillBytes(make([]byte, size[len(block)]))...)
	}
	body, sum := raw[:len(raw)-4], raw[len(raw)-4:]
	h := sha3.NewLegacyKeccak256()
	h.Write(body)
	if !bytes.Equal(h.Sum(nil)[:4], sum) {
		return 0, errMonero
	}
	switch kind := body[0]; {
	case (kind == standardAddress || kind == subAddress) && len(body) == 65:
		return kind, nil
	case kind == integratedAddress && len(body) == 73:
		return kind, nil
	}
	return 0, errMonero
}

// monero checks an address that a person gives for Monero to go to.
func monero(address string) (string, error) {
	address = strings.TrimSpace(address)
	kind, err := moneroKind(address)
	if err == nil && kind == integratedAddress {
		err = errIntegrated
	}
	return address, err
}
