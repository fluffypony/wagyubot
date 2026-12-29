//go:build !js

package hl

import (
	"context"
	"encoding/hex"
	"fmt"
	"strings"
)

// SpotSend sends a token from the spot wallet to another account. The bot's key cannot do
// that: a person signs it with the wallet of the account.
type SpotSend struct {
	Type             string `json:"type"`
	SignatureChainID string `json:"signatureChainId"`
	HyperliquidChain string `json:"hyperliquidChain"`
	Destination      string `json:"destination"`
	Token            string `json:"token"`
	Amount           string `json:"amount"`
	Time             uint64 `json:"time"`
}

const spotSendType = "HyperliquidTransaction:SpotSend"

func (a SpotSend) digest() ([]byte, error) {
	var chainID uint64
	if _, err := fmt.Sscanf(a.SignatureChainID, "0x%x", &chainID); err != nil {
		return nil, fmt.Errorf("bad signatureChainId %q", a.SignatureChainID)
	}
	const typ = spotSendType + "(string hyperliquidChain,string destination,string token,string amount,uint64 time)"
	return typedDigest("HyperliquidSignTransaction", chainID, keccak(
		keccak([]byte(typ)), keccak([]byte(a.HyperliquidChain)), keccak([]byte(a.Destination)),
		keccak([]byte(a.Token)), keccak([]byte(a.Amount)), word(a.Time))), nil
}

// Signer returns the address of the wallet that signed the transfer.
func (a SpotSend) Signer(sig Signature) (string, error) {
	digest, err := a.digest()
	if err != nil {
		return "", err
	}
	return recoverAddress(digest, sig)
}

// TypedData is the message that the wallet signs, as eth_signTypedData_v4 wants it.
func (a SpotSend) TypedData(chainID uint64) any {
	field := func(name, typ string) map[string]string { return map[string]string{"name": name, "type": typ} }
	return map[string]any{
		"domain":      map[string]any{"name": "HyperliquidSignTransaction", "version": "1", "chainId": chainID, "verifyingContract": "0x0000000000000000000000000000000000000000"},
		"primaryType": spotSendType,
		"types": map[string]any{
			"EIP712Domain": []any{field("name", "string"), field("version", "string"), field("chainId", "uint256"), field("verifyingContract", "address")},
			spotSendType:   []any{field("hyperliquidChain", "string"), field("destination", "string"), field("token", "string"), field("amount", "string"), field("time", "uint64")},
		},
		"message": map[string]any{"hyperliquidChain": a.HyperliquidChain, "destination": a.Destination, "token": a.Token, "amount": a.Amount, "time": a.Time},
	}
}

// WalletSignature reads the signature of a browser wallet.
func WalletSignature(signature string) (Signature, error) {
	raw, err := hex.DecodeString(strings.TrimPrefix(strings.TrimSpace(signature), "0x"))
	if err != nil || len(raw) != 65 {
		return Signature{}, fmt.Errorf("this wallet signs in a way that Hyperliquid cannot check; use an ordinary wallet")
	}
	sig := Signature{R: "0x" + hex.EncodeToString(raw[:32]), S: "0x" + hex.EncodeToString(raw[32:64]), V: int(raw[64])}
	if sig.V < 27 {
		sig.V += 27
	}
	return sig, nil
}

// SignedSpotSend is a transfer with its signature, ready to send. Sending the very same
// one again does no harm, because the exchange takes each time once.
type SignedSpotSend struct {
	Action    SpotSend  `json:"action"`
	Nonce     uint64    `json:"nonce"`
	Signature Signature `json:"signature"`
}

// SendSpot submits a signed transfer. An error of the type Refused means that nothing was
// sent; after any other error nobody knows.
func (c *Client) SendSpot(ctx context.Context, s SignedSpotSend) error {
	_, err := c.Send(ctx, s)
	return err
}

// Transfer is a token that left an account for another.
type Transfer struct {
	Time               int64
	Destination, Token string
	Amount             Num
}

// Transfers lists what an account has sent since a time.
func (c *Client) Transfers(ctx context.Context, user string, since int64) ([]Transfer, error) {
	var rows []struct {
		Time  int64
		Delta struct {
			Type, Destination, Token string
			Amount                   Num
		}
	}
	err := c.info(ctx, &rows, "userNonFundingLedgerUpdates", "user", user, "startTime", since)
	var out []Transfer
	for _, r := range rows {
		// Hyperliquid has two names for a transfer of a spot token.
		if d := r.Delta; d.Type == "spotTransfer" || d.Type == "send" {
			out = append(out, Transfer{Time: r.Time, Destination: strings.ToLower(d.Destination), Token: d.Token, Amount: d.Amount})
		}
	}
	return out, err
}

// NewSpotSend is a transfer on Hyperliquid's main chain, signed on a chain of the wallet.
func NewSpotSend(chainID uint64, destination, token, amount string, at uint64) SpotSend {
	return SpotSend{Type: "spotSend", SignatureChainID: fmt.Sprintf("0x%x", chainID), HyperliquidChain: "Mainnet",
		Destination: destination, Token: token, Amount: amount, Time: at}
}
