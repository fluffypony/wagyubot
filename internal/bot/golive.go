package bot

import (
	"context"
	"crypto/rand"
	"encoding/hex"
	"encoding/json"
	"errors"
	"fmt"
	"math"
	"os"
	"path/filepath"
	"regexp"
	"strings"
	"time"

	"github.com/fluffypony/wagyubot/internal/core"
	"github.com/fluffypony/wagyubot/internal/engine"
	"github.com/fluffypony/wagyubot/internal/feed"
	"github.com/fluffypony/wagyubot/internal/hl"
	"github.com/fluffypony/wagyubot/internal/live"
	"github.com/fluffypony/wagyubot/internal/paper"
	"github.com/fluffypony/wagyubot/internal/store"
	"github.com/fluffypony/wagyubot/internal/strategy"
)

// Going live takes three steps, each of them a person's: look at the account, give
// the bot a key that can trade but never withdraw, and start.

// Check is what an account looks like before the bot may trade on it.
type Check struct {
	Address string  `json:"address"`
	USDC    float64 `json:"usdc"`
	HXMR    float64 `json:"hxmr"`
	HXMRUSD float64 `json:"hxmrUsd"`
	Mode    string  `json:"mode"`
	// Blocks must be solved first; Notes are what the user should know.
	Blocks []string `json:"blocks"`
	Notes  []string `json:"notes"`
	// Key is the name of the key that the bot already has for this account, or "".
	Key string `json:"key"`
	// Short says that the account has too little USDC, or was never used: the drain can
	// put some there.
	Short bool `json:"short,omitempty"`
}

// keyFile is the bot's own key, in a file that only the user can read.
type keyFile struct {
	Account string `json:"account"`
	Key     string `json:"key"`
	Name    string `json:"name"`
	Ends    int64  `json:"ends"` // 0 if Hyperliquid did not say
}

func (b *Bot) keyPath() string { return filepath.Join(b.opt.Dir, "key.json") }

func (b *Bot) readKey() (k keyFile, err error) {
	raw, err := os.ReadFile(b.keyPath())
	if err == nil {
		err = json.Unmarshal(raw, &k)
	}
	return k, err
}

func (b *Bot) writeKey(k keyFile) error {
	raw, _ := json.Marshal(k)
	tmp := b.keyPath() + ".new"
	if err := os.WriteFile(tmp, raw, 0o600); err != nil {
		return err
	}
	return os.Rename(tmp, b.keyPath())
}

var addressForm = regexp.MustCompile(`^0x[0-9a-f]{40}$`)

func address(s string) (string, error) {
	s = strings.ToLower(strings.TrimSpace(s))
	if !addressForm.MatchString(s) {
		return "", errors.New("this is not an address: it must be 0x and 40 characters from 0 to 9 and a to f")
	}
	return s, nil
}

// CheckAccount looks at an account and says whether the bot may trade there. The bot
// wants an account of its own: it hedges everything it finds, and its loss limits
// would be wrong if somebody else traded beside it.
func (b *Bot) CheckAccount(ctx context.Context, addr string) (*Check, error) {
	addr, err := address(addr)
	if err != nil {
		return nil, err
	}
	if err := b.started(ctx); err != nil {
		return nil, err
	}
	b.drain.Choose(addr) // a proof of another account ends here
	c := &Check{Address: addr, Blocks: []string{}, Notes: []string{}}
	block := func(s string, v ...any) { c.Blocks = append(c.Blocks, fmt.Sprintf(s, v...)) }
	role, _, err := b.client.Role(ctx, addr)
	if err != nil {
		return nil, err
	}
	switch role {
	case "missing":
		c.Short = true
		b.drain.Holds(addr, 0)
		block("Hyperliquid has never seen this address. Deposit USDC to it first.")
		return c, nil
	case "agent":
		block("This is an API wallet, not an account. Enter the address of the account that it belongs to.")
		return c, nil
	case "user":
	default:
		block("This is a %s. The bot needs an ordinary account.", role)
		return c, nil
	}
	spot, err := b.client.SpotBalances(ctx, addr)
	if err != nil {
		return nil, err
	}
	perp, err := b.client.PerpState(ctx, addr)
	if err != nil {
		return nil, err
	}
	orders, err := b.client.OpenOrders(ctx, addr)
	if err != nil {
		return nil, err
	}
	if c.Mode, err = b.client.AccountMode(ctx, addr); err != nil {
		return nil, err
	}
	bal := live.Balance(spot, perp, b.mem.Spot.Token)
	if c.Mode != unified {
		bal.USDC += perp.AccountValue // it is in the perp wallet there
	}
	price := b.State().Market.Fair
	c.USDC, c.HXMR, c.HXMRUSD = round2(bal.USDC), bal.HXMR, round2(bal.HXMR*price)

	if n := len(orders); n > 0 {
		block("The account has %d open orders. Cancel them, or use an account that is only for the bot.", n)
	}
	for _, p := range perp.Positions {
		block("The account has an open %s position. Close it, or use an account that is only for the bot.", p.Coin)
	}
	for _, t := range spot {
		if t.Token != 0 && t.Token != b.mem.Spot.Token && t.EntryNtl.F() > 10 {
			block("The account holds %s. Move it, or use an account that is only for the bot.", t.Coin)
		}
	}
	if bal.HXMR > 0 && price == 0 {
		block("The bot has no price yet for the HXMR that the account holds. Try again in a moment.")
	}
	// The hedge is a short perp, and only USDC counts as its margin. With less than half
	// of what the HXMR is worth, the bot could not hedge it, or would have to sell at once.
	if need := c.HXMRUSD / 2; c.HXMRUSD > core.MinOrderUSD && bal.USDC < need {
		c.Short = true
		block("The account holds %.2f HXMR but only %.0f USDC, too little to hedge it. Add USDC until there are at least %.0f, or move some of the HXMR.", c.HXMR, math.Max(bal.USDC, 0), math.Ceil(need))
	}
	total := bal.USDC + c.HXMRUSD
	b.drain.Holds(addr, total)
	if total < engine.MinBudget {
		c.Short = true
		block("The account holds %.2f dollars. The bot needs at least %d, because an order at Hyperliquid must be worth 10.", total, engine.MinBudget)
	}
	if c.Mode == "portfolioMargin" {
		block("The account uses portfolio margin, which the bot does not know. Switch it to unified mode at Hyperliquid.")
	} else if c.Mode != unified {
		c.Notes = append(c.Notes, "The bot switches the account to unified mode, in which the HXMR orders and the hedge share one USDC balance.")
	}
	if c.HXMRUSD > core.MinOrderUSD {
		c.Notes = append(c.Notes, fmt.Sprintf("The account already holds %.2f HXMR. The bot treats it as its own: it hedges it and sells it in the course of trading.", c.HXMR))
	}
	if k, err := b.readKey(); err == nil && k.Account == addr {
		c.Key = k.Name
	}
	return c, nil
}

const unified = "unifiedAccount"

// approval is a new key that waits for the user's signature.
type approval struct {
	account string
	key     *hl.Key
	action  hl.ApproveAgent
	name    string
	ends    int64
}

// keyLife is how long a new key works. Hyperliquid allows 180 days.
const keyLife = 180*day - hour

// Approval makes a new key and returns the message that the user's wallet must sign
// to let it trade, as eth_signTypedData_v4 wants it.
func (b *Bot) Approval(ctx context.Context, addr string, chainID uint64) (json.RawMessage, error) {
	addr, err := address(addr)
	if err != nil {
		return nil, err
	}
	key, err := hl.NewKey()
	if err != nil {
		return nil, err
	}
	var tail [2]byte
	_, _ = rand.Read(tail[:])
	at := b.now()
	p := &approval{account: addr, key: key, ends: at + keyLife}
	// Everybody can read this name, so it does not say what runs here.
	p.name = "desk-" + hex.EncodeToString(tail[:])
	chain := "Mainnet"
	if !b.client.Mainnet() {
		chain = "Testnet"
	}
	p.action = hl.ApproveAgent{Type: "approveAgent", SignatureChainID: fmt.Sprintf("0x%x", chainID), HyperliquidChain: chain,
		AgentAddress: key.Address(), AgentName: fmt.Sprintf("%s valid_until %d", p.name, p.ends), Nonce: uint64(at)}
	field := func(name, typ string) map[string]string { return map[string]string{"name": name, "type": typ} }
	msg, err := json.Marshal(map[string]any{
		"domain":      map[string]any{"name": "HyperliquidSignTransaction", "version": "1", "chainId": chainID, "verifyingContract": "0x0000000000000000000000000000000000000000"},
		"primaryType": "HyperliquidTransaction:ApproveAgent",
		"types": map[string]any{
			"EIP712Domain":                        []any{field("name", "string"), field("version", "string"), field("chainId", "uint256"), field("verifyingContract", "address")},
			"HyperliquidTransaction:ApproveAgent": []any{field("hyperliquidChain", "string"), field("agentAddress", "address"), field("agentName", "string"), field("nonce", "uint64")},
		},
		"message": map[string]any{"hyperliquidChain": chain, "agentAddress": key.Address(), "agentName": p.action.AgentName, "nonce": at},
	})
	if err != nil {
		return nil, err
	}
	return msg, b.do(ctx, func() error { b.pending = p; return nil })
}

// Approve hands the user's signature to Hyperliquid and keeps the key.
func (b *Bot) Approve(ctx context.Context, signature string) error {
	var p *approval
	if err := b.do(ctx, func() error { p = b.pending; return nil }); err != nil {
		return err
	}
	if p == nil {
		return errors.New("there is no key that waits for a signature; begin again")
	}
	sig, err := hl.WalletSignature(signature)
	if err != nil {
		return errors.New("this wallet signs in a way that Hyperliquid cannot check; use an ordinary wallet, or paste an API key")
	}
	if who, err := p.action.Signer(sig); err != nil || who != p.account {
		return errors.New("the signature is from another account than the one you chose; select the right account in your wallet")
	}
	if err := b.client.Approve(ctx, p.action, sig); err != nil {
		return err
	}
	if err := b.owned(ctx, p.key.Address(), p.account); err != nil {
		return err
	}
	if err := b.writeKey(keyFile{Account: p.account, Key: p.key.Hex(), Name: p.name, Ends: p.ends}); err != nil {
		return err
	}
	return b.change(ctx, func() error {
		b.pending = nil
		b.renewed(p.account, p.ends)
		b.note(store.Info, engine.You, "mode", "Approved a key for "+short(p.account)+". It can trade, but it cannot withdraw anything.")
		return nil
	})
}

// owned waits until Hyperliquid knows a key as an API wallet of an account.
func (b *Bot) owned(ctx context.Context, key, account string) error {
	for i := 0; ; i++ {
		role, owner, err := b.client.Role(ctx, key)
		switch {
		case err != nil:
			return err
		case role == "agent" && owner == account:
			return nil
		case role == "agent":
			return fmt.Errorf("this key belongs to another account, %s", short(owner))
		case role != "missing" || key == account:
			return errors.New("this is the key of an account itself. Never give that to anybody, and move the money if you pasted it anywhere else. The bot needs an API wallet key")
		case i == 4:
			return errors.New("Hyperliquid does not know this key. Approve it for the account first")
		}
		select {
		case <-ctx.Done():
			return ctx.Err()
		case <-time.After(time.Second):
		}
	}
}

// UseKey takes an API wallet key that the user made at Hyperliquid.
func (b *Bot) UseKey(ctx context.Context, addr, secret string) error {
	addr, err := address(addr)
	if err != nil {
		return err
	}
	key, err := hl.ParseKey(strings.TrimSpace(secret))
	if err != nil {
		return errors.New("this is not a private key: it must be 64 characters from 0 to 9 and a to f")
	}
	if err := b.owned(ctx, key.Address(), addr); err != nil {
		return err
	}
	k := keyFile{Account: addr, Key: key.Hex(), Name: "your API wallet"}
	agents, err := b.client.Agents(ctx, addr)
	if err != nil {
		return err
	}
	for _, a := range agents {
		if strings.EqualFold(a.Address, key.Address()) {
			k.Name, k.Ends = a.Name, a.ValidUntil
		}
	}
	if err := b.writeKey(k); err != nil {
		return err
	}
	return b.change(ctx, func() error {
		b.renewed(addr, k.Ends)
		b.note(store.Info, engine.You, "mode", "Took a key for "+short(addr)+".")
		return nil
	})
}

// renewed connects again when a bot that is live got a new key.
func (b *Bot) renewed(account string, ends int64) {
	b.mem.KeyEnds, b.mem.KeyTold = ends, 0
	if b.mem.Mode != Live || account != b.mem.Account {
		return
	}
	b.save()
	_ = b.pull() // the new connection takes down what is left
	b.plug()
}

const leverage = 5

// GoLive starts to trade with real money.
func (b *Bot) GoLive(ctx context.Context, budget float64) error {
	k, err := b.readKey()
	if err != nil {
		return errors.New("the bot has no key yet; approve one first")
	}
	if b.State().Mode == Live {
		return errors.New("the bot is live already")
	}
	if c := (engine.Controls{Budget: budget, Risk: b.State().Controls.Risk, News: b.State().Controls.News}); c.Check() != nil {
		return c.Check()
	}
	c, err := b.CheckAccount(ctx, k.Account)
	if err != nil {
		return err
	}
	if len(c.Blocks) > 0 {
		return errors.New(c.Blocks[0])
	}
	if have := c.USDC + c.HXMRUSD; budget > have*1.01 {
		return fmt.Errorf("the account holds %.2f dollars, less than the budget", have)
	}
	key, err := hl.ParseKey(k.Key)
	if err != nil {
		return err
	}
	if err := b.store.Flush(); err != nil {
		return fmt.Errorf("the bot cannot write to its disk (%w), so a restart would forget what it bought. Solve that first", err)
	}
	x := hl.NewExchange(b.client, key)
	if c.Mode != unified {
		if err := x.UseUnifiedAccount(ctx); err != nil {
			return fmt.Errorf("cannot switch the account to unified mode: %w. Do it at Hyperliquid, then try again", err)
		}
	}
	if err := x.SetLeverage(ctx, b.mem.Perp, leverage); err != nil {
		return fmt.Errorf("cannot set the leverage: %w", err)
	}
	return b.change(ctx, func() error {
		if b.mem.Mode == Live { // somebody was faster
			return errors.New("the bot is live already")
		}
		now := b.now()
		m := &b.mem
		m.Mode, m.Account, m.Since, m.LiveAt, m.KeyEnds, m.KeyTold = Live, k.Account, now, now, k.Ends, 0
		m.LiveBooks, m.LiveUpTo, m.Real = engine.Saved{}, live.Memory{Since: now, Paid: now}, paper.Tally{}
		ctl := m.Controls
		ctl.Budget = budget
		b.apply(ctl)
		b.e.Purse = b.e.Purse.Next()
		b.compare(now)
		b.note(store.Notice, engine.You, "mode", fmt.Sprintf("Live with %.0f dollars on %s. On the first day the bot uses %.0f of that.", budget, short(k.Account), first(budget)))
		b.plug()
		b.save()
		return nil
	})
}

// GoPaper ends live trading. What the bot can sell it must sell first, because nobody
// looks after the account then. What it cannot sell, because its key is dead or because
// it is too little, the person may leave there if they say that they mean it.
func (b *Bot) GoPaper(ctx context.Context, sure bool) error {
	var account, text string
	var works, blind bool
	coming := func() error {
		if b.drain.Coming() {
			return errors.New("a Monero deposit is still open, and on paper money the bot would not hedge the HXMR that it brings. Wait until that order has ended. If you sent no Monero, that takes 75 minutes at most")
		}
		return nil
	}
	check := func() error {
		if b.mem.Mode != Live {
			return errors.New("the bot trades on paper already")
		}
		if b.e.Sending {
			return errors.New("HXMR is on its way out of the account. Cancel that on the dashboard, or wait until it is done")
		}
		if err := coming(); err != nil {
			return err
		}
		account, works = b.mem.Account, b.trouble == ""
		blind = works && !b.seen()
		switch {
		case !works:
			text = "The account still has %s. The bot has no working key, so it cannot close anything, and on paper money it does not look after the account. Close it yourself at Hyperliquid, or give the bot a new key"
		case blind:
		case b.canSell():
			bal, m := b.acc.Balance(), b.e.Market
			return fmt.Errorf("the account still holds HXMR and its hedge, worth %.0f dollars. Stop the bot and let it sell first, or close that yourself at Hyperliquid", math.Max(bal.HXMR*m.Worth(), math.Abs(bal.Perp)*m.Price()))
		default:
			text = "The account still has %s. That is too little for the bot to sell, and on paper money it does not look after the account. You can close it yourself at Hyperliquid"
		}
		return nil
	}
	if err := b.do(ctx, check); err != nil {
		return err
	}
	worked := works
	// Orders of its own do not count while the bot can still take them down.
	left, err := b.left(ctx, account, !works)
	switch {
	case err != nil && works:
		return fmt.Errorf("the bot cannot see the account (%w), so it stays with real money. Try again in a minute", err)
	case err != nil:
		left = "what the bot cannot see right now (" + err.Error() + ")"
	}
	if left != "" && blind {
		return fmt.Errorf("the account still has %s, and the bot cannot trade right now. Try again in a minute, or close it yourself at Hyperliquid first", left)
	}
	if left != "" && !sure {
		return &Confirm{What: "leaving the account as it is", Text: fmt.Sprintf(text, left)}
	}
	return b.change(ctx, func() error {
		if err := check(); err != nil { // it went on trading while we asked
			return err
		}
		if works != worked {
			return errors.New("the bot's key has just changed. Try again")
		}
		b.save()
		err := b.pull()
		if err == nil && works {
			// An order may have been filled while they came down.
			look, stop := context.WithTimeout(ctx, 10*time.Second)
			now, unread := b.left(look, account, false)
			stop()
			if unread != nil {
				err = unread
			} else if now != left {
				err = fmt.Errorf("one of its orders was filled at the last moment, so the account has %s", now)
			}
		} else if err != nil {
			err = fmt.Errorf("the bot could not take its orders down (%w)", err)
		}
		if err != nil && works {
			// Without the key nobody could look after that any more.
			b.plug()
			return fmt.Errorf("%w, so it stays with real money. Try again in a minute", err)
		}
		// Once more, directly before the switch: a deposit may have been asked for while the
		// orders came down.
		if err := coming(); err != nil {
			b.plug()
			return err
		}
		_ = os.Remove(b.keyPath())
		m := &b.mem
		m.Mode, m.Account, m.KeyEnds, m.LiveAt, m.Since, m.Outflow, m.NeverSleeps = Paper, "", 0, 0, m.Born, nil, false
		b.trouble = ""
		b.e.Main, b.e.Live = b.paper, false
		b.e.Purse = b.e.Purse.Next()
		b.compare(b.now())
		b.lift(engine.You)
		b.follow("")
		b.note(store.Notice, engine.You, "mode", "Back to paper money. The bot has deleted its key.")
		b.save()
		return nil
	})
}

// canSell says whether the bot would still send an order to sell HXMR or to close the
// hedge if it were told to sell everything.
func (b *Bot) canSell() bool {
	m, bal := b.e.Market, b.acc.Balance()
	return strategy.Sell(m, bal, b.grids(), strategy.Orderly, 0) != nil ||
		strategy.Hedge(m, bal, b.grids(), b.e.Main.Params, strategy.Limits{Exit: strategy.Orderly}) != nil
}

// left says what is on an account that somebody has to look after, or "".
func (b *Bot) left(ctx context.Context, account string, orders bool) (string, error) {
	spot, err := b.client.SpotBalances(ctx, account)
	if err != nil {
		return "", err
	}
	perp, err := b.client.PerpState(ctx, account)
	if err != nil {
		return "", err
	}
	var open []hl.OpenOrder
	if orders {
		if open, err = b.client.OpenOrders(ctx, account); err != nil {
			return "", err
		}
	}
	const dust = 0.03 // XMR, about as much as the smallest order
	var parts []string
	bal := live.Balance(spot, perp, b.mem.Spot.Token)
	if bal.HXMR > dust {
		parts = append(parts, fmt.Sprintf("%.2f HXMR", bal.HXMR))
	}
	if math.Abs(bal.Perp) > dust {
		parts = append(parts, fmt.Sprintf("a perp position of %+.2f XMR", bal.Perp))
	}
	if n := len(open); n > 0 {
		parts = append(parts, fmt.Sprintf("open orders (%d)", n))
	}
	return strings.Join(parts, ", "), nil
}

// plug connects the live account. Without a key it takes one that nobody approved: then
// the bot sees the account but can do nothing there. It runs in the loop.
func (b *Bot) plug() {
	k, err := b.readKey()
	var key *hl.Key
	b.trouble = ""
	if err != nil || k.Account != b.mem.Account {
		b.trouble = "The key for the account is missing. Approve a new one on the dashboard."
	} else if key, err = hl.ParseKey(k.Key); err != nil {
		b.trouble = "The key file is damaged. Approve a new key on the dashboard."
	}
	if b.trouble != "" {
		b.note(store.Urgent, "bot", "trouble", b.trouble)
		key, _ = hl.NewKey()
	}
	// Not the context of the loop: when that ends, the last orders must still go.
	ctx, stop := context.WithCancel(context.Background())
	mark := engine.LiveMark(b.mem.Secret)
	b.unplug = stop
	b.wires++
	n := b.wires
	b.wire = live.NewWire(ctx, b.client, key, b.mem.Account, b.grids(), mark, func(r feed.Raw) { r.Wire = n; b.Put(r) })
	b.acc = live.New(b.wire, b.mem.LiveUpTo)
	b.shadow = paper.NewShadow(b.mem.Real)
	b.shadow.Delays(b.delays())
	p := b.mem.Controls.Params()
	p.Edge, p.Budget = b.e.Ladder.Edge(), b.uses(p.Budget, b.now())
	t := engine.NewTrader(Live, idLive, p, engine.Compared{Venue: b.acc, Shadow: b.shadow}, b.grids())
	if b.mem.LiveBooks.Score.USD != 0 {
		t.Load(b.mem.LiveBooks)
	}
	t.Mark = mark
	t.StartAt(uint64(b.now()))
	t.Bound, t.Supervised, t.Follows = true, true, true
	b.e.Main, b.e.Live = t, true
	b.e.Traders = append([]*engine.Trader{t}, b.papers()...)
	b.follow(b.mem.Account)
}

func (b *Bot) papers() []*engine.Trader {
	return append([]*engine.Trader{b.paper, b.alone, b.called}, b.e.Ladder.Traders...)
}

// downIn is how long we try to take the orders down. Together with the wait for what
// is under way it must stay below the 40 seconds that the service gives us to end.
var downIn = 20 * time.Second

// pull takes all orders down and disconnects the live account. It runs in the loop,
// or after it. An error means that orders may still rest at the exchange.
func (b *Bot) pull() error {
	// The loop is held here for as long as the exchange takes. That is no sleep, so mind
	// must not measure it.
	defer func() { b.wall = time.Now().Round(0) }()
	wire, quiet := b.wire, make(chan struct{})
	go func() { wire.Wait(); close(quiet) }()
	select {
	case <-quiet:
	case <-time.After(10 * time.Second):
	}
	ctx, stop := context.WithTimeout(context.Background(), downIn)
	defer stop()
	err := wire.Clear(ctx)
	b.unplug()
	b.acc, b.shadow, b.wire, b.unplug = nil, nil, nil, nil
	b.e.Traders = b.papers()
	return err
}

// follow starts the data feeds, with those of an account if there is one.
func (b *Bot) follow(account string) {
	if b.unfeed != nil {
		b.unfeed()
	}
	ctx, stop := context.WithCancel(b.ctx)
	b.unfeed = stop
	b.opt.Feeds(ctx, b, account)
}

func short(addr string) string {
	if len(addr) < 12 {
		return addr
	}
	return addr[:6] + "…" + addr[len(addr)-4:]
}
