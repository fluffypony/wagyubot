//go:build !js

package hl

import (
	"encoding/hex"
	"fmt"
	"strings"
	"testing"
)

// Vectors from the official Python SDK, tests/signing_test.py.
const testKey = "0x0123456789012345678901234567890123456789012345678901234567890123"

func mustKey(t *testing.T) *Key {
	t.Helper()
	k, err := ParseKey(testKey)
	if err != nil {
		t.Fatal(err)
	}
	return k
}

func pad(s string) string { return "0x" + fmt.Sprintf("%064s", strings.TrimPrefix(s, "0x")) }

type dummyAction struct {
	Type string `msgpack:"type"`
	Num  int64  `msgpack:"num"`
}

func gtc(cloid string) orderAction {
	return orderAction{Type: "order", Grouping: "na", Orders: []orderWire{{
		Asset: 1, Buy: true, Px: "100", Sz: "100", Type: orderTypeWire{limitWire{Gtc}}, Cloid: cloid}}}
}

func TestSignL1MatchesSDK(t *testing.T) {
	const vault = "0x1719884eb866cb12b2287399b15f7db5e7d775ea"
	dummy := dummyAction{"dummy", 100000000000}
	for _, c := range []struct {
		name    string
		action  any
		vault   string
		mainnet bool
		r, s    string
		v       int
	}{
		{"dummy", dummy, "", true, "0x53749d5b30552aeb2fca34b530185976545bb22d0b3ce6f62e31be961a59298", "0x755c40ba9bf05223521753995abb2f73ab3229be8ec921f350cb447e384d8ed8", 27},
		{"dummy testnet", dummy, "", false, "0x542af61ef1f429707e3c76c5293c80d01f74ef853e34b76efffcb57e574f9510", "0x17b8b32f086e8cdede991f1e2c529f5dd5297cbe8128500e00cbaf766204a613", 28},
		{"order", gtc(""), "", true, "0xd65369825a9df5d80099e513cce430311d7d26ddf477f5b3a33d2806b100d78e", "0x2b54116ff64054968aa237c20ca9ff68000f977c93289157748a3162b6ea940e", 28},
		{"order testnet", gtc(""), "", false, "0x82b2ba28e76b3d761093aaded1b1cdad4960b3af30212b343fb2e6cdfa4e3d54", "0x6b53878fc99d26047f4d7e8c90eb98955a109f44209163f52d8dc4278cbbd9f5", 27},
		{"order cloid", gtc("0x00000000000000000000000000000001"), "", true, "0x41ae18e8239a56cacbc5dad94d45d0b747e5da11ad564077fcac71277a946e3", "0x3c61f667e747404fe7eea8f90ab0e76cc12ce60270438b2058324681a00116da", 27},
		{"order cloid testnet", gtc("0x00000000000000000000000000000001"), "", false, "0xeba0664bed2676fc4e5a743bf89e5c7501aa6d870bdb9446e122c9466c5cd16d", "0x7f3e74825c9114bc59086f1eebea2928c190fdfbfde144827cb02b85bbe90988", 28},
		{"vault", dummy, vault, true, "0x3c548db75e479f8012acf3000ca3a6b05606bc2ec0c29c50c515066a326239", "0x4d402be7396ce74fbba3795769cda45aec00dc3125a984f2a9f23177b190da2c", 28},
		{"vault testnet", dummy, vault, false, "0xe281d2fb5c6e25ca01601f878e4d69c965bb598b88fac58e475dd1f5e56c362b", "0x7ddad27e9a238d045c035bc606349d075d5c5cd00a6cd1da23ab5c39d4ef0f60", 27},
		{"unset schedule", scheduleCancelAction{Type: "scheduleCancel"}, "", true, "0x6cdfb286702f5917e76cd9b3b8bf678fcc49aec194c02a73e6d4f16891195df9", "0x6557ac307fa05d25b8d61f21fb8a938e703b3d9bf575f6717ba21ec61261b2a0", 27},
		{"schedule", scheduleCancelAction{Type: "scheduleCancel", Time: 123456789}, "", true, "0x609cb20c737945d070716dcc696ba030e9976fcf5edad87afa7d877493109d55", "0x16c685d63b5c7a04512d73f183b3d7a00da5406ff1f8aad33f8ae2163bab758b", 28},
	} {
		t.Run(c.name, func(t *testing.T) {
			got, err := mustKey(t).signL1(c.action, c.vault, 0, 0, c.mainnet)
			if err != nil {
				t.Fatal(err)
			}
			if want := (Signature{pad(c.r), pad(c.s), c.v}); got != want {
				t.Fatalf("got %+v\nwant %+v", got, want)
			}
		})
	}
}

func TestActionHashMatchesProduction(t *testing.T) {
	order := orderAction{Type: "order", Grouping: "na", Orders: []orderWire{{
		Asset: 4, Buy: true, Px: "1670.1", Sz: "0.0147", Type: orderTypeWire{limitWire{Ioc}}}}}
	got, err := actionHash(order, "", 1677777606040, 0)
	if err != nil {
		t.Fatal(err)
	}
	if h := hex.EncodeToString(got); h != "0fcbeda5ae3c4950a548021552a4fea2226858c4453571bf3f24ba017eac2908" {
		t.Fatalf("hash %s", h)
	}
}

func TestApproveAgentSignerRoundTrip(t *testing.T) {
	k := mustKey(t)
	a := ApproveAgent{Type: "approveAgent", SignatureChainID: "0xa4b1", HyperliquidChain: "Mainnet",
		AgentAddress: "0x5e9ee1089755c3435139848e47e6635505d5a13a", AgentName: "WagyuBot", Nonce: 1687816341423}
	digest, err := a.digest()
	if err != nil {
		t.Fatal(err)
	}
	got, err := a.Signer(k.sign(digest))
	if err != nil || got != k.Address() {
		t.Fatalf("signer %s, %v; want %s", got, err, k.Address())
	}
	a.AgentName = "Other"
	if other, _ := a.Signer(k.sign(digest)); other == k.Address() {
		t.Fatal("a changed approval must not recover to the same signer")
	}
}

// Vectors generated with the Python SDK for the actions this bot sends.
func TestOwnActionsMatchSDK(t *testing.T) {
	const cloid = "0x0000000000000000000000000000abcd"
	const nonce = 1798000000000
	alo := orderWire{Asset: 11193, Buy: true, Px: "353.85", Sz: "0.5", Type: orderTypeWire{limitWire{Alo}}, Cloid: cloid}
	hedge := orderWire{Asset: 224, Px: "353.6", Sz: "0.5", Type: orderTypeWire{limitWire{Ioc}}}
	for _, c := range []struct {
		name    string
		action  any
		expires uint64
		r, s    string
		v       int
	}{
		{"post only", orderAction{Type: "order", Grouping: "na", Orders: []orderWire{alo}}, 0, "0xec6276f20796c2c7835d1360140c83f15358ba62524d1c151a2accae34c4b3c3", "0x3f72c7e28a97c25f1d44f485a88c077888fae431254ef9fdf47b5f4e0d0d301b", 27},
		{"hedge that expires", orderAction{Type: "order", Grouping: "na", Orders: []orderWire{hedge}}, 1798000005000, "0xd9684fe097ad184c8eaed20f0eebf1af59a6fd41a7c25843c1698ca7cd563ec8", "0x3109461aa72a6210e0850a8e06d4013a6a7cad2bfad8d4e857c35380f42065fc", 28},
		{"cancel by cloid", cancelAction{Type: "cancelByCloid", Fast: true, Cancels: []cancelWire{{11193, cloid}}}, 0, "0x28f577b2a11a89048a69ee7b4011c7f23cddea6f21d0ba1a7881a0e685b5c4ea", "0x34358a345438ea50029fec97aac3355c9a3e0eed18493abe039fee2e6b03e88", 27},
		{"leverage", updateLeverageAction{Type: "updateLeverage", Asset: 224, Cross: true, Leverage: 2}, 0, "0x4fa63a466d3b29caa45dbbf466dda5f16c028337e78cd22adbcf5605a15cb47c", "0x2cbb86f3cb205df737e9fedc2349a5417111c55d5d95fa4f3e9cab385e7e4049", 27},
	} {
		t.Run(c.name, func(t *testing.T) {
			got, err := mustKey(t).SignL1(c.action, nonce, c.expires, true)
			if err != nil {
				t.Fatal(err)
			}
			if want := (Signature{pad(c.r), pad(c.s), c.v}); got != want {
				t.Fatalf("got %+v\nwant %+v", got, want)
			}
		})
	}
}

func TestApproveAgentMatchesSDK(t *testing.T) {
	a := ApproveAgent{Type: "approveAgent", SignatureChainID: "0x66eee", HyperliquidChain: "Mainnet",
		AgentAddress: "0x5e9ee1089755c3435139848e47e6635505d5a13a", AgentName: "wagyubot valid_until 1810000000000", Nonce: 1798000000000}
	got, err := a.Signer(Signature{"0x57035b1678653a409a4c1b2d98687be0ed9368ad8735c6031a38b85d532630f4", "0x1be614d554b706c65e981ae004176217b8677655f071ea668264160ed2683ae2", 27})
	if want := mustKey(t).Address(); err != nil || got != want {
		t.Fatalf("signer %s, %v; want %s", got, err, want)
	}
}

// The example of web3.js for accounts.sign, so that a wallet and the bot mean the same thing.
func TestPersonalSign(t *testing.T) {
	const text, address = "Some data", "0x2c7536e3605d9c16a7a3d7b1898e529396a65c23"
	const signature = "0xb91467e570a6466aa9e9876cbcd013baba02900b8979d43fe208a4a4f339f5fd" +
		"6007e74cd82e037b800186422fc2da167c747ef045e5d18a5f5d4300f8e1a0291c"
	if got, err := PersonalSigner(text, signature); err != nil || got != address {
		t.Fatal(got, err)
	}
	if got, err := PersonalSigner(text+".", signature); err == nil && got == address {
		t.Fatal("another text has the same signer")
	}
	k, err := ParseKey("0x4c0883a69102937d6231471b5dbb6204fe5129617082792ae468d01a3f362318")
	if err != nil || k.Address() != address {
		t.Fatal(k.Address(), err)
	}
	if got := k.SignPersonal(text); got != signature {
		t.Fatal(got)
	}
	for _, bad := range []string{"", "0x", "0x1234", signature + "00", "0x" + strings.Repeat("z", 130)} {
		if _, err := PersonalSigner(text, bad); err == nil {
			t.Error("accepted", bad)
		}
	}
}

// The examples of EIP-55.
func TestChecksummed(t *testing.T) {
	for _, a := range []string{
		"0x5aAeb6053F3E94C9b9A09f33669435E7Ef1BeAed", "0xfB6916095ca1df60bB79Ce92cE3Ea74c37c5d359",
		"0xdbF03B407c01E7cD3CBea99509d93f8DDDC8C6FB", "0xD1220A0cf47c7B9Be7A2E6BA89F429762e7b9aDb",
		"0x52908400098527886E0F7030069857D2E4169EE7", "0xde709f2102306220921060314715629080e2fb77",
	} {
		if got := Checksummed(strings.ToLower(a)); got != a {
			t.Error(got, a)
		}
	}
}
