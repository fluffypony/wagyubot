package drain

import (
	"strings"
	"testing"
	"time"

	"github.com/fluffypony/wagyubot/internal/hl"
)

func key(t *testing.T) *hl.Key {
	t.Helper()
	k, err := hl.NewKey()
	if err != nil {
		t.Fatal(err)
	}
	return k
}

// Whoever wants USDC to go to an account has to sign for that account, now, what this
// program asked.
func TestProofOfTheAccount(t *testing.T) {
	now := time.Date(2026, 12, 29, 10, 0, 0, 0, time.UTC)
	mine, other := key(t), key(t)
	var p prover
	ask := func() string {
		t.Helper()
		text, err := p.challenge("  "+strings.ToUpper(mine.Address()[:2])+strings.ToUpper(mine.Address()[2:]), now)
		if err != nil {
			t.Fatal(err)
		}
		return text
	}
	refused := func(err error, want string) {
		t.Helper()
		if err == nil || !strings.Contains(err.Error(), want) || p.account() != "" {
			t.Fatal(err, p.account())
		}
	}
	first := ask()
	for _, part := range []string{"moves no money", "Account: " + mine.Address() + "\n", "Number: ", "Time: 2026-12-29T10:00:00Z"} {
		if !strings.Contains(first, part) {
			t.Fatalf("%q lacks %q", first, part)
		}
	}
	refused(p.prove(other.SignPersonal(first), now), "another account signed this")
	// The text is used up, so its own wallet cannot use it any more.
	refused(p.prove(mine.SignPersonal(first), now), "ran out or was used")

	old := ask()
	if ask() == old {
		t.Fatal("the same text twice")
	}
	refused(p.prove(mine.SignPersonal(old), now), "another account signed this") // only the newest counts
	refused(p.prove(mine.SignPersonal(ask()), now.Add(signWithin+time.Second)), "ran out or was used")
	refused(p.prove("0x"+strings.Repeat("0", 200), now.Add(0)), "ran out or was used")
	ask()
	refused(p.prove("0x"+strings.Repeat("0", 200), now), "not a smart wallet")

	if err := p.prove(mine.SignPersonal(ask()), now); err != nil || p.account() != mine.Address() {
		t.Fatal(err, p.account())
	}
	p.choose(mine.Address())
	if p.account() != mine.Address() {
		t.Fatal("forgotten for the same account")
	}
	text := ask()
	p.choose(other.Address())
	if p.account() != "" {
		t.Fatal("kept for another account")
	}
	refused(p.prove(mine.SignPersonal(text), now), "ran out or was used")
	if _, err := p.challenge("0x12", now); err == nil {
		t.Fatal("no address")
	}
}
