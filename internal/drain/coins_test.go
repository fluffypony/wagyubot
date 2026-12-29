package drain

import (
	"context"
	"strings"
	"testing"

	"github.com/fluffypony/wagyubot/internal/fakewagyu"
	"github.com/fluffypony/wagyubot/internal/wagyu"
)

var ctx = context.Background()

func TestTheList(t *testing.T) {
	seen := map[string]bool{}
	for _, c := range listed {
		key := chainName(c.Chain) + " " + strings.ToLower(c.Address)
		if chainName(c.Chain) == "" || !formed(c.Chain, c.Address) || seen[key] || c.Symbol == "" || c.Name == "" || !c.Listed || c.Decimals < 5 || c.Decimals > 18 {
			t.Errorf("%+v", c)
		}
		seen[key] = true
	}
}

// Seventeen coins call themselves PEPE. Only the address finds one, and only that address.
func TestACoinByItsAddress(t *testing.T) {
	const (
		stranger = "0x1111111111111111111111111111111111111111"
		twice    = "0x2222222222222222222222222222222222222222"
		missing  = "0x3333333333333333333333333333333333333333"
		solana   = "So11111111111111111111111111111111111111112"
	)
	long := "<img src=x onerror=alert(1)>\u202egnp.exe\n\n" + strings.Repeat("a", 500)
	s := fakewagyu.New(
		fakewagyu.Coin{Token: wagyu.Token{ChainID: wagyu.Ethereum, Address: stranger, Symbol: "PEPE\u200f\x00", Name: long, Decimals: 24}},
		fakewagyu.Coin{Token: wagyu.Token{ChainID: wagyu.Ethereum, Address: twice, Symbol: "A", Name: "one", Decimals: 18}},
		fakewagyu.Coin{Token: wagyu.Token{ChainID: wagyu.Ethereum, Address: twice, Symbol: "B", Name: "two", Decimals: 18}},
		// The search of Wagyu looks in names too, so it can answer with another address.
		fakewagyu.Coin{Token: wagyu.Token{ChainID: wagyu.Ethereum, Address: "0x4444444444444444444444444444444444444444", Symbol: "C", Name: "not " + missing, Decimals: 18}},
		fakewagyu.Coin{Token: wagyu.Token{ChainID: wagyu.Solana, Address: solana, Symbol: "W", Name: "Wrapped", Decimals: 0}},
	)
	defer s.Close()
	d := &Service{o: Options{Wagyu: s.Client(), Plain: plain}}

	c, err := d.Coin(ctx, wagyu.Ethereum, " 0x6982508145454CE325DDBE47A25D4EC3D2311933 ")
	if err != nil || c.Symbol != "PEPE" || !c.Listed || c.Address != "0x6982508145454Ce325dDbE47a25d4ec3d2311933" || s.Count(fakewagyu.Tokens) != 0 {
		t.Fatal(c, err)
	}
	c, err = d.Coin(ctx, wagyu.Ethereum, stranger)
	if err != nil || c.Listed || c.Decimals != 24 || c.Symbol != "PEPE" {
		t.Fatalf("%+v %v", c, err)
	}
	if !strings.HasPrefix(c.Name, "<img src=x onerror=alert(1)>gnp.exe aaa") || len([]rune(c.Name)) != nameLen || strings.ContainsAny(c.Name, "\u202e\n\x00") {
		t.Fatalf("%q", c.Name)
	}
	if c, err = d.Coin(ctx, wagyu.Solana, solana); err != nil || c.Decimals != 0 {
		t.Fatal(c, err)
	}
	for _, x := range []struct {
		chain   int64
		address string
		want    string
	}{
		{wagyu.Ethereum, twice, "does not know one coin"},
		{wagyu.Ethereum, missing, "does not know one coin"},
		{wagyu.Base, stranger, "does not know one coin"},
		{wagyu.Solana, strings.ToLower(solana), "does not know one coin"}, // the case matters there
		{wagyu.Solana, "dezxaz8z7pnrnrjjz3wxborgixca6xjnb7yab1ppb263", "does not know one coin"},
		{wagyu.Ethereum, "PEPE", "not the address"},
		{wagyu.Ethereum, solana, "not the address"},
		{wagyu.Solana, stranger, "not the address"},
		{728126428, stranger, "no coins from that chain"}, // Tron
		{wagyu.Hyperliquid, stranger, "no coins from that chain"},
	} {
		if c, err := d.Coin(ctx, x.chain, x.address); err == nil || !strings.Contains(err.Error(), x.want) {
			t.Errorf("%+v: %+v %v", x, c, err)
		}
	}
	s.Fail(fakewagyu.Tokens, fakewagyu.Fault{Status: 503, Code: "unavailable", Message: "Down."})
	if _, err := d.Coin(ctx, wagyu.Ethereum, stranger); err == nil || !strings.Contains(err.Error(), "does not answer") {
		t.Fatal(err)
	}
}

// plain stands for the cleaner of the bot, which this package is given.
func plain(s string, n int) string {
	s = strings.Join(strings.Fields(strings.Map(func(r rune) rune {
		if r == 0 || r == 0x200f || r == 0x202e {
			return -1
		}
		return r
	}, s)), " ")
	if r := []rune(s); len(r) > n {
		return string(r[:n-1]) + "…"
	}
	return s
}
