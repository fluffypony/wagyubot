package hl

import (
	"encoding/hex"
	"encoding/json"
	"fmt"
	"strings"
	"testing"
)

// The signature that Hyperliquid's own SDK makes for a transfer of HXMR with a test key.
// The same action gives the same signature only when the hash is the same.
func TestSpotSend(t *testing.T) {
	k, err := ParseKey("0x0123456789012345678901234567890123456789012345678901234567890123")
	if err != nil {
		t.Fatal(err)
	}
	a := SpotSend{Type: "spotSend", SignatureChainID: "0x66eee", HyperliquidChain: "Mainnet", Destination: "0x5e9ee1089755c3435139848e47e6635505d5a13a",
		Token: "HXMR:0x700beac50c950503f401d218e52014e7", Amount: "0.5", Time: 1798000000000}
	sig, err := a.Sign(k)
	if err != nil {
		t.Fatal(err)
	}
	want := Signature{R: "0x68643886ea06d4bf750e70108b7343c2f7eff253baf3c6cbbc295198e8b7da38", S: "0x1baf23700954cee60f81e1c5f0a35154228cfbcf1f0a29cec05aec3cfb2814f6", V: 27}
	pad := func(s string) string { return fmt.Sprintf("%064s", strings.TrimPrefix(s, "0x")) }
	if pad(sig.R) != pad(want.R) || pad(sig.S) != pad(want.S) || sig.V != want.V {
		t.Fatalf("%+v", sig)
	}
	if who, err := a.Signer(want); err != nil || who != k.Address() {
		t.Fatal(who, err)
	}
	// Anything else than what was signed is somebody else's signature.
	for _, change := range []func(*SpotSend){
		func(a *SpotSend) { a.Amount = "0.6" }, func(a *SpotSend) { a.Destination = "0x" + strings.Repeat("12", 20) },
		func(a *SpotSend) { a.Token = "PURR:0x700beac50c950503f401d218e52014e7" }, func(a *SpotSend) { a.Time++ },
		func(a *SpotSend) { a.HyperliquidChain = "Testnet" }, func(a *SpotSend) { a.SignatureChainID = "0xa4b1" },
	} {
		b := a
		change(&b)
		if who, _ := b.Signer(want); who == k.Address() {
			t.Errorf("%+v", b)
		}
	}
	// As a browser wallet hands it over.
	raw := hex.EncodeToString(append(append(mustHex(pad(want.R)), mustHex(pad(want.S))...), byte(want.V)))
	if got, err := WalletSignature("0x" + raw); err != nil || got.V != 27 {
		t.Fatal(got, err)
	}
	if _, err := json.Marshal(a.TypedData(421614)); err != nil {
		t.Fatal(err)
	}
}

func mustHex(s string) []byte {
	b, err := hex.DecodeString(s)
	if err != nil {
		panic(err)
	}
	return b
}
