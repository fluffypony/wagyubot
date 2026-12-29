//go:build !js

package hl

import (
	"encoding/hex"
	"encoding/json"
	"fmt"

	"github.com/decred/dcrd/dcrec/secp256k1/v4/ecdsa"
)

// SignerL1 returns the address that signed a trading action, the way the exchange
// works it out. Only the simulated exchange in the tests needs this.
func SignerL1(action json.RawMessage, nonce, expires uint64, sig Signature, mainnet bool) (string, error) {
	var kind struct{ Type string }
	if err := json.Unmarshal(action, &kind); err != nil {
		return "", err
	}
	var a any
	switch kind.Type {
	case "order":
		a = &orderAction{}
	case "batchModify":
		a = &modifyAction{}
	case "cancelByCloid":
		a = &cancelAction{}
	case "scheduleCancel":
		a = &scheduleCancelAction{}
	case "updateLeverage":
		a = &updateLeverageAction{}
	case "agentSetAbstraction":
		a = &abstractionAction{}
	default:
		return "", fmt.Errorf("unknown action %q", kind.Type)
	}
	if err := json.Unmarshal(action, a); err != nil {
		return "", err
	}
	id, err := actionHash(a, "", nonce, expires)
	if err != nil {
		return "", err
	}
	return recoverAddress(l1Digest(id, mainnet), sig)
}

// Sign signs an approval as a wallet does. Only tests need it: the bot must never
// hold the key of a wallet.
func (a ApproveAgent) Sign(k *Key) (Signature, error) {
	digest, err := a.digest()
	if err != nil {
		return Signature{}, err
	}
	return k.sign(digest), nil
}

// Sign signs a transfer as a wallet does. Only the tests and the demo need it.
func (a SpotSend) Sign(k *Key) (Signature, error) {
	digest, err := a.digest()
	if err != nil {
		return Signature{}, err
	}
	return k.sign(digest), nil
}

// SignPersonal signs a text as a wallet does with personal_sign. Only the tests and the
// demo need it.
func (k *Key) SignPersonal(text string) string {
	sig := ecdsa.SignCompact(k.priv, personalDigest(text), false)
	return "0x" + hex.EncodeToString(append(sig[1:], sig[0]))
}
