package drain

import (
	"context"
	"errors"
	"fmt"
	"math/big"
	"regexp"
	"slices"
	"strings"

	"github.com/fluffypony/wagyubot/internal/core"
	"github.com/fluffypony/wagyubot/internal/hl"
	"github.com/fluffypony/wagyubot/internal/wagyu"
)

// Coin is a coin that can be flushed.
type Coin struct {
	Chain    int64  `json:"chain"`
	Address  string `json:"address"`
	Symbol   string `json:"symbol"`
	Name     string `json:"name"`
	Decimals int    `json:"decimals"`
	// Listed says that the coin is on the list of this program. The name and symbol of any
	// other coin are whatever its maker chose.
	Listed bool `json:"listed,omitempty"`
}

// Chain is a chain that coins can come from.
type Chain struct {
	ID   int64  `json:"id"`
	Name string `json:"name"`
}

// Not here: Tron, where a deposit must be worth 1,500 dollars; Bitcoin, whose blocks can
// take longer than an order lasts; and Monero.
var chains = []Chain{
	{wagyu.Ethereum, "Ethereum"}, {wagyu.Solana, "Solana"}, {wagyu.Base, "Base"}, {wagyu.BNB, "BNB Chain"},
	{wagyu.Arbitrum, "Arbitrum"}, {wagyu.HyperEVM, "HyperEVM"}, {wagyu.Robinhood, "Robinhood Chain"}, {wagyu.Arc, "Arc"},
}

func chainName(id int64) string {
	if i := slices.IndexFunc(chains, func(c Chain) bool { return c.ID == id }); i >= 0 {
		return chains[i].Name
	}
	return ""
}

// The coins that a chain runs on have no contract. These stand for them at Wagyu.
const (
	native    = "0x0000000000000000000000000000000000000000"
	nativeSOL = "11111111111111111111111111111111"
)

// listed are the coins that nobody has to paste an address for. A symbol proves nothing
// (there are many coins called PEPE), so each entry is a chain and a contract. Each
// address and number of decimals was the same in Wagyu's catalogue and in CoinGecko's
// token list of the chain (tokens.coingecko.com) on 29 December 2026. On that day Wagyu
// had no route from BNB Chain to Hyperliquid.
var listed = []Coin{
	{wagyu.Ethereum, "0x6982508145454Ce325dDbE47a25d4ec3d2311933", "PEPE", "Pepe", 18, true},
	{wagyu.Ethereum, "0x95aD61b0a150d79219dCF64E1E6Cc01f0B64C4cE", "SHIB", "Shiba Inu", 18, true},
	{wagyu.Ethereum, "0xcf0C122c6b73ff809C693DB761e7BaeBe62b6a2E", "FLOKI", "Floki", 9, true},
	{wagyu.Ethereum, "0xE0f63A424a4439cBE457D80E4f4b51aD25b2c56C", "SPX", "SPX6900", 8, true},
	{wagyu.Ethereum, "0x812Ba41e071C7b7fA4EBcFB62dF5F45f6fA853Ee", "NEIRO", "Neiro", 9, true},
	{wagyu.Solana, "DezXAZ8z7PnrnRJjz3wXBoRgixCa6xjnB7YaB1pPB263", "BONK", "Bonk", 5, true},
	{wagyu.Solana, "EKpQGSJtjMFqKZ9KQanSqYXRcF8fBopzLHYxdM65zcjm", "WIF", "dogwifhat", 6, true},
	{wagyu.Solana, "9BB6NFEcjBCtnNLFko2FqVQBq8HHM13kCyYcdQbgpump", "FARTCOIN", "Fartcoin", 6, true},
	{wagyu.Solana, "7GCihgDB8fe6KNjn2MYtkzZcRjQy3t9GHdC8uHYmW2hr", "POPCAT", "Popcat", 9, true},
	{wagyu.Solana, "2zMMhcVQEXDtdE6vsFS7S7D5oUodfJHE8vd1gnBouauv", "PENGU", "Pudgy Penguins", 6, true},
	{wagyu.Solana, "6p6xgHyF7AeE6TZkSmFsko444wqoP15icUSqi2jfGiPN", "TRUMP", "Official Trump", 6, true},
	{wagyu.Solana, "MEW1gQWJ3nEXg2qgERiKu7FAFj79PHvQVREQUzScPP5", "MEW", "cat in a dogs world", 5, true},
	{wagyu.Solana, "ED5nyyWEzpPPiWimP8vYm7sD7TD3LAt3Q3gRTWHzPJBY", "MOODENG", "Moo Deng", 6, true},
	{wagyu.Solana, "63LfDmNb3MQ8mw9MtZ2To9bEA2M71kZUUGq5tiJxcqj9", "GIGA", "Gigachad", 5, true},
	{wagyu.Solana, "ukHH6c7mMyiWCf1b9pnWe25TSpkDDt3H5pQZgZ74J82", "BOME", "Book of Meme", 6, true},
	{wagyu.Solana, "CzLSujWBLFsSjncfkh59rUFqvafWcY5tzedWJSuypump", "GOAT", "Goatseus Maximus", 6, true},
	{wagyu.Base, "0x532f27101965dd16442E59d40670FaF5eBB142E4", "BRETT", "Brett", 18, true},
	{wagyu.Base, "0x4ed4E862860beD51a9570b96d89aF5E1B0Efefed", "DEGEN", "Degen", 18, true},
	{wagyu.Base, "0xAC1Bd2486aAf3B5C0fc3Fd868558b082a531B2B4", "TOSHI", "Toshi", 18, true},
	{wagyu.Base, "0x9a26F5433671751C3276a065f57e5a02D2817973", "KEYCAT", "Keyboard Cat", 18, true},

	{wagyu.Ethereum, native, "ETH", "Ether", 18, true},
	{wagyu.Base, native, "ETH", "Ether", 18, true},
	{wagyu.Solana, nativeSOL, "SOL", "Solana", 9, true},
	{wagyu.BNB, native, "BNB", "BNB", 18, true},
	{wagyu.Ethereum, "0xA0b86991c6218b36c1d19D4a2e9Eb0cE3606eB48", "USDC", "USD Coin", 6, true},
	{wagyu.Solana, "EPjFWdd5AufqSSqeM2qN1xzybapC8G4wEGGkZwyTDt1v", "USDC", "USD Coin", 6, true},
	{wagyu.Base, "0x833589fCD6eDb6E08f4c7C32D4f71b54bdA02913", "USDC", "USD Coin", 6, true},
	{wagyu.BNB, "0x8AC76a51cc950d9822D68b83fE1Ad97B32Cd580d", "USDC", "USD Coin", 18, true},
	{wagyu.Ethereum, "0xdAC17F958D2ee523a2206206994597C13D831ec7", "USDT", "Tether", 6, true},
	{wagyu.Solana, "Es9vMFrzaCERmJfrF4H2FYD4KCoNkY11McCe8BenwNYB", "USDT", "Tether", 6, true},
	{wagyu.BNB, "0x55d398326f99059fF775485246999027B3197955", "USDT", "Tether", 18, true},
}

// Forms of an address of a coin.
var (
	evmForm    = regexp.MustCompile(`^0x[0-9a-fA-F]{40}$`)
	solanaForm = regexp.MustCompile(`^[1-9A-HJ-NP-Za-km-z]{32,44}$`)
)

// formed says whether something has the form of an address on a chain.
func formed(chain int64, address string) bool {
	if chain == wagyu.Solana {
		return solanaForm.MatchString(address)
	}
	return evmForm.MatchString(address)
}

// The programs of Solana that hold coins or accounts and are nobody's wallet.
var solanaPrograms = []string{nativeSOL, // also the system program
	"TokenkegQfeZyiNwAJbNbGKPFXCWuBvf9Ss623VQ5DA", "TokenzQdBNbLqP5VEhdkAS6EPFLC1PHnBqCXEpPxuEb",
	"ATokenGPvbdGVxr1b2hvZbsiqW5xWH25efTNsLJA8knL"}

// owned says whether a wallet can own an address on a chain, of an order of the coin at
// coin. Money that is sent to any other, or back to it, is gone.
func owned(chain int64, address, coin string) bool {
	if !formed(chain, address) || sameAddress(chain, address, coin) {
		return false
	}
	if chain == wagyu.Solana {
		return bytes32(address) && !slices.Contains(solanaPrograms, address)
	}
	// Zero and the first addresses above it are the chain's own, among them 0x…dEaD. The
	// one of e's stands for the coin that the chain runs on.
	n, _ := new(big.Int).SetString(address[2:], 16)
	return n.BitLen() > 16 && !strings.EqualFold(address[2:], strings.Repeat("e", 40))
}

// mistyped says what is wrong with an address that a person typed for the coin at coin to
// go to, or "". Wagyu saves a refund address once, so the form alone is not enough: a
// Solana address is 32 bytes, and on chains like Ethereum the case of the letters checks
// the rest, where both are used.
func mistyped(chain int64, address, coin string) string {
	if !formed(chain, address) || chain == wagyu.Solana && !bytes32(address) {
		return "that is not an address on " + chainName(chain)
	}
	if hex := address[2:]; chain != wagyu.Solana && hex != strings.ToLower(hex) && hex != strings.ToUpper(hex) && address != hl.Checksummed(address) {
		return "that address has a mistake in it; copy it again from your wallet"
	}
	if !owned(chain, address, coin) {
		return "no wallet can have that address; copy one from your own wallet"
	}
	return ""
}

// bytes32 says that a word of base58 stands for 32 bytes.
func bytes32(word string) bool {
	const letters = "123456789ABCDEFGHJKLMNPQRSTUVWXYZabcdefghijkmnopqrstuvwxyz"
	n := new(big.Int)
	for _, c := range word {
		n.Add(n.Mul(n, big.NewInt(58)), big.NewInt(int64(strings.IndexRune(letters, c))))
	}
	zeros := len(word) - len(strings.TrimLeft(word, "1"))
	return zeros+len(n.Bytes()) == 32
}

// sameAddress compares two addresses of a chain. Letters of either case mean the same on
// the chains that are like Ethereum, and different things on Solana.
func sameAddress(chain int64, a, b string) bool {
	if chain == wagyu.Solana {
		return a == b
	}
	return strings.EqualFold(a, b)
}

// Lengths of the words of a stranger that are shown.
const (
	symbolLen = 16
	nameLen   = 48
)

// Coin finds the coin at an address on a chain: on the list, or else the one coin of Wagyu's
// catalogue that has this very address. A symbol finds nothing.
func (s *Service) Coin(ctx context.Context, chain int64, address string) (Coin, error) {
	address = strings.TrimSpace(address)
	on := chainName(chain)
	if on == "" {
		return Coin{}, errors.New("the drain takes no coins from that chain")
	}
	if !formed(chain, address) {
		return Coin{}, fmt.Errorf("that is not the address of a coin on %s", on)
	}
	for _, c := range listed {
		if c.Chain == chain && sameAddress(chain, c.Address, address) {
			return c, nil
		}
	}
	tokens, err := s.o.Wagyu.Tokens(ctx, chain, address)
	if err != nil {
		return Coin{}, plainly(err)
	}
	var found []wagyu.Token
	for _, t := range tokens {
		if t.ChainID == chain && sameAddress(chain, t.Address, address) {
			found = append(found, t)
		}
	}
	if len(found) != 1 || found[0].Decimals < 0 || found[0].Decimals > 36 {
		return Coin{}, fmt.Errorf("Wagyu does not know one coin at this address on %s", on)
	}
	t := found[0]
	c := Coin{Chain: chain, Address: t.Address, Symbol: core.Plain(t.Symbol, symbolLen), Name: core.Plain(t.Name, nameLen), Decimals: t.Decimals}
	if c.Symbol == "" {
		c.Symbol = "?"
	}
	return c, nil
}
