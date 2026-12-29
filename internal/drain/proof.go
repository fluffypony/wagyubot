// Package drain turns a coin that a person has into USDC on their Hyperliquid account,
// with a swap at Wagyu. It lists the coins, makes the order that the person asks for and
// follows it to its end.
//
// Money goes where the order says, so the destination is never typed: it is the live
// account, or the account of a browser wallet that showed it is the person's. The engine
// does not know this package.
package drain

import (
	"crypto/rand"
	"encoding/hex"
	"errors"
	"regexp"
	"strings"
	"sync"
	"time"

	"github.com/fluffypony/wagyubot/internal/hl"
)

// prover keeps the account of a browser wallet that signed a text of this program. It
// forgets it when the program ends or another account is chosen.
type prover struct {
	mu      sync.Mutex
	address string // of the open challenge
	text    string
	ends    time.Time
	proven  string
}

// signWithin is how long a text can be signed.
const signWithin = 10 * time.Minute

var accountForm = regexp.MustCompile(`^0x[0-9a-f]{40}$`)

// account reads an address of an account.
func account(s string) (string, error) {
	a := strings.ToLower(strings.TrimSpace(s))
	if !accountForm.MatchString(a) {
		return "", errors.New("that is not the address of an account: 0x and 40 characters")
	}
	return a, nil
}

// challenge makes the text that the wallet of an account has to sign. Only the newest
// text counts, and only once.
func (p *prover) challenge(address string, now time.Time) (string, error) {
	address, err := account(address)
	if err != nil {
		return "", err
	}
	number := make([]byte, 16)
	if _, err := rand.Read(number); err != nil {
		return "", err
	}
	p.mu.Lock()
	defer p.mu.Unlock()
	p.address, p.ends = address, now.Add(signWithin)
	p.text = "WagyuBot: prove that this account is yours.\n\n" +
		"Signing costs nothing and moves no money. The USDC from your swaps goes to this account.\n\n" +
		"Account: " + address + "\n" +
		"Number: " + hex.EncodeToString(number) + "\n" +
		"Time: " + now.UTC().Format("2006-01-02T15:04:05Z")
	return p.text, nil
}

// prove takes the signature of the open text.
func (p *prover) prove(signature string, now time.Time) error {
	p.mu.Lock()
	defer p.mu.Unlock()
	address, text, ends := p.address, p.text, p.ends
	p.address, p.text = "", ""
	if address == "" || now.After(ends) {
		return errors.New("that text ran out or was used; ask for a new one and sign it")
	}
	signer, err := hl.PersonalSigner(text, signature)
	if err != nil {
		return errors.New("the bot cannot check this wallet's signature; use an ordinary account of a wallet, not a smart wallet")
	}
	if signer != address {
		return errors.New("another account signed this; choose " + address[:6] + "…" + address[38:] + " in your wallet and sign again")
	}
	p.proven = address
	return nil
}

func (p *prover) account() string {
	p.mu.Lock()
	defer p.mu.Unlock()
	return p.proven
}

// choose forgets the proof and the open text when they are about another account.
func (p *prover) choose(address string) {
	p.mu.Lock()
	defer p.mu.Unlock()
	if p.proven != address {
		p.proven = ""
	}
	if p.address != address {
		p.address, p.text = "", ""
	}
}
