//go:build !js

// Package hl is a small Hyperliquid client: signing, order wires, REST and WebSocket.
package hl

import (
	"bytes"
	"crypto/rand"
	"encoding/binary"
	"encoding/hex"
	"errors"
	"fmt"
	"strings"

	"github.com/decred/dcrd/dcrec/secp256k1/v4"
	"github.com/decred/dcrd/dcrec/secp256k1/v4/ecdsa"
	"github.com/vmihailenco/msgpack/v5"
	"golang.org/x/crypto/sha3"
)

// Key signs trading actions. WagyuBot only ever holds an API ("agent") wallet key:
// it can place and cancel orders, and it cannot withdraw or transfer.
type Key struct {
	priv *secp256k1.PrivateKey
	addr string
}

// Signature is the r/s/v form the exchange endpoint expects.
type Signature struct {
	R string `json:"r"`
	S string `json:"s"`
	V int    `json:"v"`
}

// NewKey creates a random key.
func NewKey() (*Key, error) {
	priv, err := secp256k1.GeneratePrivateKeyFromRand(rand.Reader)
	if err != nil {
		return nil, err
	}
	return newKey(priv), nil
}

// ParseKey reads a 32-byte hex private key, with or without 0x.
func ParseKey(s string) (*Key, error) {
	raw, err := hex.DecodeString(strings.TrimPrefix(strings.TrimSpace(s), "0x"))
	if err != nil || len(raw) != 32 {
		return nil, errors.New("private key must be 32 bytes of hex")
	}
	return newKey(secp256k1.PrivKeyFromBytes(raw)), nil
}

func newKey(priv *secp256k1.PrivateKey) *Key {
	return &Key{priv: priv, addr: addressOf(priv.PubKey())}
}

// Address is the lower-case 0x address of the key.
func (k *Key) Address() string { return k.addr }

// Hex returns the private key for storage. Never log it.
func (k *Key) Hex() string { return "0x" + hex.EncodeToString(k.priv.Serialize()) }

func addressOf(pub *secp256k1.PublicKey) string {
	sum := keccak(pub.SerializeUncompressed()[1:])
	return "0x" + hex.EncodeToString(sum[12:])
}

// Checksummed writes an address with the letters in the case that EIP-55 gives them, by
// which one can tell that it was copied whole.
func Checksummed(address string) string {
	a := strings.ToLower(strings.TrimPrefix(address, "0x"))
	sum := hex.EncodeToString(keccak([]byte(a)))
	out := []byte(a)
	for i := range out {
		if i < len(sum) && out[i] >= 'a' && sum[i] >= '8' {
			out[i] -= 'a' - 'A'
		}
	}
	return "0x" + string(out)
}

func keccak(parts ...[]byte) []byte {
	h := sha3.NewLegacyKeccak256()
	for _, p := range parts {
		h.Write(p)
	}
	return h.Sum(nil)
}

// actionHash is keccak(msgpack(action) || nonce || vault flag || [expiresAfter]).
func actionHash(action any, vault string, nonce, expiresAfter uint64) ([]byte, error) {
	var buf bytes.Buffer
	enc := msgpack.NewEncoder(&buf)
	enc.UseCompactInts(true)
	if err := enc.Encode(action); err != nil {
		return nil, err
	}
	buf.Write(binary.BigEndian.AppendUint64(nil, nonce))
	if vault == "" {
		buf.WriteByte(0)
	} else {
		addr, err := addressBytes(vault)
		if err != nil {
			return nil, err
		}
		buf.WriteByte(1)
		buf.Write(addr)
	}
	if expiresAfter != 0 {
		buf.WriteByte(0)
		buf.Write(binary.BigEndian.AppendUint64(nil, expiresAfter))
	}
	return keccak(buf.Bytes()), nil
}

func addressBytes(addr string) ([]byte, error) {
	raw, err := hex.DecodeString(strings.TrimPrefix(addr, "0x"))
	if err != nil || len(raw) != 20 {
		return nil, fmt.Errorf("bad address %q", addr)
	}
	return raw, nil
}

func word(n uint64) []byte {
	w := make([]byte, 32)
	binary.BigEndian.PutUint64(w[24:], n)
	return w
}

const domainType = "EIP712Domain(string name,string version,uint256 chainId,address verifyingContract)"

func typedDigest(domainName string, chainID uint64, structHash []byte) []byte {
	domain := keccak(keccak([]byte(domainType)), keccak([]byte(domainName)), keccak([]byte("1")), word(chainID), make([]byte, 32))
	return keccak([]byte{0x19, 0x01}, domain, structHash)
}

// SignL1 signs a trading action. nonce is in Unix milliseconds; expiresAfter 0 means no expiry.
func (k *Key) SignL1(action any, nonce, expiresAfter uint64, mainnet bool) (Signature, error) {
	return k.signL1(action, "", nonce, expiresAfter, mainnet)
}

func (k *Key) signL1(action any, vault string, nonce, expiresAfter uint64, mainnet bool) (Signature, error) {
	id, err := actionHash(action, vault, nonce, expiresAfter)
	if err != nil {
		return Signature{}, err
	}
	return k.sign(l1Digest(id, mainnet)), nil
}

func l1Digest(actionID []byte, mainnet bool) []byte {
	source := "b"
	if mainnet {
		source = "a"
	}
	agent := keccak(keccak([]byte("Agent(string source,bytes32 connectionId)")), keccak([]byte(source)), actionID)
	return typedDigest("Exchange", 1337, agent)
}

func (k *Key) sign(digest []byte) Signature {
	sig := ecdsa.SignCompact(k.priv, digest, false)
	return Signature{R: "0x" + hex.EncodeToString(sig[1:33]), S: "0x" + hex.EncodeToString(sig[33:]), V: int(sig[0])}
}

// ApproveAgent is the one action a person signs in their own wallet: it lets the bot's key trade.
type ApproveAgent struct {
	Type             string `json:"type"`
	SignatureChainID string `json:"signatureChainId"`
	HyperliquidChain string `json:"hyperliquidChain"`
	AgentAddress     string `json:"agentAddress"`
	AgentName        string `json:"agentName"`
	Nonce            uint64 `json:"nonce"`
}

func (a ApproveAgent) digest() ([]byte, error) {
	var chainID uint64
	if _, err := fmt.Sscanf(a.SignatureChainID, "0x%x", &chainID); err != nil {
		return nil, fmt.Errorf("bad signatureChainId %q", a.SignatureChainID)
	}
	agent, err := addressBytes(a.AgentAddress)
	if err != nil {
		return nil, err
	}
	const typ = "HyperliquidTransaction:ApproveAgent(string hyperliquidChain,address agentAddress,string agentName,uint64 nonce)"
	return typedDigest("HyperliquidSignTransaction", chainID, keccak(
		keccak([]byte(typ)), keccak([]byte(a.HyperliquidChain)),
		append(make([]byte, 12), agent...), keccak([]byte(a.AgentName)), word(a.Nonce))), nil
}

// Signer returns the address of the wallet that signed the approval.
func (a ApproveAgent) Signer(sig Signature) (string, error) {
	digest, err := a.digest()
	if err != nil {
		return "", err
	}
	return recoverAddress(digest, sig)
}

// PersonalSigner returns the address of the wallet that signed a text with personal_sign,
// which browser wallets have for proving an account. Such a signature is no transaction:
// it moves nothing.
func PersonalSigner(text, signature string) (string, error) {
	raw, err := hex.DecodeString(strings.TrimPrefix(signature, "0x"))
	if err != nil || len(raw) != 65 {
		return "", errors.New("bad signature")
	}
	return recoverAddress(personalDigest(text), Signature{R: hex.EncodeToString(raw[:32]), S: hex.EncodeToString(raw[32:64]), V: int(raw[64])})
}

// personalDigest is what a wallet signs for a text (EIP-191).
func personalDigest(text string) []byte {
	return keccak(fmt.Appendf(nil, "\x19Ethereum Signed Message:\n%d%s", len(text), text))
}

func recoverAddress(digest []byte, sig Signature) (string, error) {
	compact := make([]byte, 65)
	v := sig.V
	if v < 27 {
		v += 27
	}
	compact[0] = byte(v)
	for i, part := range []string{sig.R, sig.S} {
		raw, err := hex.DecodeString(fmt.Sprintf("%064s", strings.TrimPrefix(part, "0x")))
		if err != nil || len(raw) != 32 {
			return "", errors.New("bad signature")
		}
		copy(compact[1+32*i:], raw)
	}
	pub, _, err := ecdsa.RecoverCompact(compact, digest)
	if err != nil {
		return "", err
	}
	return addressOf(pub), nil
}
