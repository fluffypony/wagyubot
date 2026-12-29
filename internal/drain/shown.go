package drain

import (
	"fmt"
	"strings"

	"github.com/fluffypony/wagyubot/internal/wagyu"
)

// Shown is an order as a person is shown it. It holds no session, and it holds an address
// only while something can be sent there.
type Shown struct {
	ID      int64  `json:"id"` // the bot's own number
	Kind    string `json:"kind,omitempty"`
	Made    int64  `json:"made"`
	State   string `json:"state"`
	OrderID string `json:"order,omitempty"` // Wagyu's number, for its support
	Account string `json:"account"`         // where the USDC goes
	Coin    Coin   `json:"coin"`
	Amount  string `json:"amount"` // of the coin, in whole coins
	// Expected and Arrived are USDC: what the quote said, and what came.
	Expected string   `json:"expected,omitempty"`
	Arrived  string   `json:"arrived,omitempty"`
	Title    string   `json:"title"`
	Text     []string `json:"text"`
	Deposit  *Deposit `json:"deposit,omitempty"`
	// Refund names the chain of an address that Wagyu asks for, to send the deposit back to.
	Refund  string `json:"refund,omitempty"`
	Support bool   `json:"support,omitempty"` // only Wagyu's support can help from here
	Open    bool   `json:"open,omitempty"`    // something can still happen

	// Of an order of the bridge.
	Monero string   `json:"monero,omitempty"` // as Wagyu's order has it: paid, or refunded to
	Sign   *Signing `json:"sign,omitempty"`
	// PaysTo is Monero again, once the HXMR has left and Wagyu is to pay there, or has.
	PaysTo string `json:"paysTo,omitempty"`
	TxID   string `json:"txid,omitempty"` // of the Monero that Wagyu paid
}

// Deposit is what to send, and where.
type Deposit struct {
	Address  string   `json:"address"`
	Amount   string   `json:"amount"`  // exactly, to be copied
	Grouped  string   `json:"grouped"` // the same, to be read
	Symbol   string   `json:"symbol"`
	Contract string   `json:"contract,omitempty"` // none for the coin that a chain runs on
	Chain    string   `json:"chain"`
	Ends     int64    `json:"ends"` // the deadline
	Left     int64    `json:"left"` // seconds until the address goes away, by the bot's clock
	Rules    []string `json:"rules"`
	// QR is the address as a QR code, an SVG path in a square of Size by Size.
	QR   string `json:"qr"`
	Size int    `json:"size"`
}

// called is how sentences name a coin. The words of a stranger stay out of them.
func called(c Coin) string {
	if c.Listed {
		return c.Symbol
	}
	return "coins"
}

// show says what a person is to see of an order of any kind. worth is the USD value of
// one HXMR, or 0.
func (r *record) show(now int64, live string, worth float64, trouble bool) Shown {
	if r.Dir != "" {
		return r.bridgeShown(now, live, worth, trouble)
	}
	return r.shown(now, live, trouble)
}

// short writes an address shortened, to tell two apart.
func short(address string) string {
	if len(address) < 12 {
		return address
	}
	return address[:6] + "…" + address[len(address)-4:]
}

// over says why nothing more is asked for, when Wagyu's minimum is above what was chosen.
func over(chosen string) string {
	return "That is more than the " + chosen + " that you chose to send, so send nothing more."
}

const (
	withNumber = "Write to Wagyu support with the order number."
	noAnswer   = "The bot could not read this order just now. It asks again."
)

// shown says what a person is to see of an order. live is the live account, or "".
func (r *record) shown(now int64, live string, trouble bool) Shown {
	s := Shown{ID: r.ID, Made: r.Made, State: r.State, OrderID: r.OrderID, Account: r.Swap.To, Coin: r.Coin,
		Amount: amount(r.Swap.Amount, r.Coin), Expected: usdc(r.Expected), Open: r.interval(now) == followEvery || r.State == asking}
	sym := called(r.Coin)
	say := func(title string, text ...string) { s.Title, s.Text = title, text }
	support := func(title string, text ...string) {
		say(title, text...)
		s.Support = true
	}
	of := func(atomic string) string { return amount(atomic, r.Coin) + " " + sym }
	var o wagyu.Order
	if r.Read != nil {
		o = *r.Read
	}
	owed := r.owed()
	if owed != "" && !r.late(now) {
		symbol, only := r.Coin.Symbol, "Send only "+sym+" on "+chainName(r.Swap.FromChain)
		if !r.Coin.Listed {
			symbol = "“" + symbol + "”" // a stranger's word, also where it says ETH or USDC
			only = "Send only the coin with the contract above, on " + chainName(r.Swap.FromChain)
		}
		s.Deposit = &Deposit{Address: r.Address, Amount: wholes(owed, r.Coin.Decimals), Grouped: amount(owed, r.Coin), Symbol: symbol,
			Chain: chainName(r.Swap.FromChain), Ends: r.Expires, Left: (r.Expires - hideBefore.Milliseconds() - now) / 1000,
			Rules: []string{
				only + ". Anything else can be lost.",
				"Send from a wallet of your own, not from an exchange: a refund goes back to the wallet that paid.",
				"Send it once.",
			}}
		if a := r.Swap.FromToken; a != native && a != nativeSOL {
			s.Deposit.Contract = a
		}
		s.Deposit.QR, s.Deposit.Size = code(r.Address)
	}

	switch r.State {
	case asking:
		say("Making the order", "The bot is asking Wagyu for a deposit address.")
	case refused:
		say("Wagyu did not make the order", r.Problem, "Nothing was sent.")
	case lost:
		title := "The bot got no answer that it can use"
		if r.Problem != "" {
			say(title, r.Problem, "No address was shown, so no money can have moved. You can start again.")
			break
		}
		say(title, "No address was shown, so no money can have moved. You can start again.")
	case checking:
		say("Checking the order", "The bot reads the order back from Wagyu. It shows the address only when both agree.")
	case wrong:
		support("Do not send anything", "Wagyu's order does not match what the bot asked for: "+r.Problem+".",
			"Send nothing to it. If you already sent coins, write to Wagyu support with the order number.")
	case locked:
		support("Only Wagyu support can help with this order", r.Problem, withNumber)
	case awaitingDeposit:
		switch kind := r.short(); {
		case r.fell():
			say("Wagyu sees your deposit", "Wait. Do not send again.")
		case kind != "":
			title, text := "Part of the deposit arrived", fmt.Sprintf("Wagyu has seen %s of %s.", of(r.arrived()), of(r.Swap.Amount))
			if kind == "below_minimum" {
				title, text = "The deposit is under Wagyu's minimum", fmt.Sprintf("Wagyu has seen %s, and needs at least %s.", of(r.arrived()), of(o.State.Notice.Minimum))
			}
			switch {
			case r.risen():
				support(title, text, over(of(r.Swap.Amount)), withNumber)
			case owed == "":
				support(title, text, "The bot keeps looking. Do not send again.")
			case s.Deposit != nil:
				say(title, text, "Send the rest, "+of(owed)+", to the same address before the deadline.")
			default:
				support(title, text, "It is too late to send the rest safely. Wagyu may still swap what arrived. If nothing happens, write to Wagyu support with the order number.")
			}
		case owed == "":
			say("Wagyu sees your deposit", "Wait. Do not send again.")
		case s.Deposit == nil:
			support("Too late to send to this address", "If you have not sent the coins, make a new order.",
				"If you sent them, do not send again: the bot keeps looking. A deposit that arrives after the deadline needs Wagyu support.")
		default:
			say("Send the coins", "Send exactly this amount to this address. The bot follows the order, also when this page is closed.")
		}
	case processing:
		title := "Wagyu has your deposit"
		var text []string
		switch o.State.Stage {
		case "confirming":
			line := "Wagyu waits for " + chainName(r.Swap.FromChain) + " to confirm the deposit."
			if o.Confirmations != "" && o.Required != "" {
				line = strings.TrimSuffix(line, ".") + ": " + o.Confirmations.String() + " of " + o.Required.String() + "."
			}
			text = []string{line}
		case "routing":
			text = []string{"Wagyu is finding a route for the swap."}
		case "trading":
			text = []string{"Wagyu is trading the coins for USDC."}
		case "sending":
			text = []string{"Wagyu is sending the USDC to your account."}
		case "refunding":
			title, text = "Wagyu is sending it back", []string{"Wagyu is sending the deposit back."}
		default:
			text = []string{"Wagyu is working on the swap."}
		}
		if o.State.Notice != nil && o.State.Notice.Kind == "checking" {
			text = append(text, "Wagyu is checking the deposit. You do not have to do anything.")
		}
		say(title, text...)
	case actionRequired:
		switch o.State.Action {
		case "refund_address":
			if r.refundChain() == 0 {
				support("Wagyu asks for something", "Wagyu asks for a refund address on a chain that this program does not know.", withNumber)
				break
			}
			s.Refund = chainName(r.refundChain())
			say("Wagyu needs an address for the refund", "The swap did not go through. Give an address of your own on "+s.Refund+
				", and Wagyu sends the deposit back there. Wagyu saves it only once.")
		case "payout_address":
			support("Wagyu cannot pay your account", "Wagyu could not send the USDC to "+short(r.Swap.To)+
				". The bot knows no other account of yours.", withNumber)
		default:
			support("Wagyu asks for something", "This program does not offer what Wagyu asks for.", withNumber)
		}
	case paused:
		switch {
		case o.State.Reason == "preparing_refund":
			say("Wagyu is preparing a refund", "You do not have to do anything. The bot keeps looking.")
		case o.State.Reason == "below_minimum" && r.fell():
			say("Wagyu sees your deposit", "Wait. Do not send again.")
		case r.risen():
			support("The deposit is under Wagyu's minimum", fmt.Sprintf("Wagyu has seen %s, and needs at least %s.", of(r.arrived()), of(o.State.Minimum)),
				over(of(r.Swap.Amount)), withNumber)
		case o.State.Reason == "below_minimum" && s.Deposit != nil:
			say("The deposit is under Wagyu's minimum", fmt.Sprintf("Wagyu has seen %s, and needs at least %s.", of(r.arrived()), of(o.State.Minimum)),
				"Send "+of(owed)+" more to the same address, and the order goes on.")
		case o.State.Reason == "below_minimum":
			support("The deposit is under Wagyu's minimum", "Wagyu holds it and waits.", withNumber)
		default:
			say("Wagyu paused the order", "Nothing has failed. The bot keeps looking.")
		}
	case completed:
		got, decimals, coin := o.Output, wagyu.USDCDecimals, "USDC"
		if d := o.Delivered; d != nil {
			decimals, coin = d.Decimals, d.Symbol
		}
		if decimals == wagyu.USDCDecimals && coin == "USDC" {
			s.Arrived = usdc(got)
		} else if got != "" {
			s.Arrived = grouped(wholes(got, decimals))
		}
		if o.CoinflipLost {
			support("Nothing arrived", "Wagyu says that a bonus flip lost this order.", withNumber)
			break
		}
		title := "Done"
		if s.Arrived != "" {
			title = "Done: " + s.Arrived + " " + coin + " arrived"
		}
		var text []string
		if s.Expected != "" {
			text = append(text, "About "+s.Expected+" USDC was expected.")
		}
		if coin != "USDC" {
			text = append(text, "Wagyu paid in "+coin+" instead of USDC.")
		}
		if live != "" && strings.EqualFold(live, r.Swap.To) {
			text = append(text, "The bot counts it as money that you put in, not as profit.",
				"The budget does not change by itself. Change it in the settings if the bot is to use more.")
		} else {
			text = append(text, "It is on your Hyperliquid account "+short(r.Swap.To)+".")
		}
		say(title, text...)
	case refunded:
		to := "It went back to the wallet that paid."
		if o.Refund != nil && o.Refund.ToAddress != "" {
			to = "It went to " + o.Refund.ToAddress + "."
		}
		say("Wagyu sent the deposit back", "Nothing arrived on your account.", to)
	case expired:
		support("The order ran out of time", "No deposit arrived in time.",
			"If you sent the coins after the deadline, write to Wagyu support with the order number.")
	case failed:
		support("The swap failed", withNumber, "Wagyu can still finish or refund it, and the bot keeps looking for 7 days.")
	default:
		support("Wagyu asks for something", "Wagyu says this order is in a state that this program does not know.", withNumber)
	}
	if trouble && r.interval(now) > 0 {
		s.Text = append(s.Text, noAnswer)
	}
	return s
}

// refundChain is the chain of the address that Wagyu asks for, or 0 when it is one that
// this program does not know.
func (r *record) refundChain() int64 {
	if r.Read == nil || r.Read.Recovery == nil || r.Read.Recovery.ChainID == 0 {
		return r.Swap.FromChain
	}
	if id := r.Read.Recovery.ChainID; chainName(id) != "" {
		return id
	}
	return 0
}

// news is what the journal is told about an order: a key that changes when there is
// something new, the line, and whether a person must act. It names no number and no address.
func (r *record) news(live string) (key, line string, urgent bool) {
	if r.Dir != "" {
		return r.bridgeNews(live)
	}
	what := "a swap"
	if r.Coin.Listed {
		what = "a swap of " + r.Coin.Symbol
	}
	needs := strings.ToUpper(what[:1]) + what[1:] + " needs you. Open it on the dashboard."
	switch r.State {
	case completed:
		s := r.shown(r.Since, live, false)
		line = "The money of " + what + " arrived: " + s.Arrived + " USDC on your account, about " + s.Expected + " expected."
		if d := r.Read.Delivered; d != nil {
			line = "The money of " + what + " arrived, paid in " + d.Symbol + " instead of USDC."
		}
		if s.Arrived == "" {
			line = "Wagyu says that " + what + " is done. Look at it on the dashboard."
		}
		if live != "" && strings.EqualFold(live, r.Swap.To) {
			line += " The budget did not change."
		}
		return completed, line, false
	case refunded:
		return refunded, "Wagyu sent the deposit of " + what + " back. Nothing arrived on your account.", false
	case awaitingDeposit:
		if r.beyond() {
			return "minimum", needs, true
		}
		// The minimum moves with the price of the coin. Somebody who was told that the order
		// needs them is not told each time that it does.
		if r.short() != "" && r.owed() != "" && r.Noted != "minimum" {
			return "short " + r.arrived(), "Wagyu has only part of the deposit of " + what + ". The dashboard says what to send.", false
		}
	case actionRequired:
		return "act " + r.Read.State.Action, needs, true
	case paused:
		if r.Read.State.Reason == "below_minimum" {
			return "minimum", needs, true
		}
	case locked:
		return locked, "Wagyu locked " + what + ". Only its support can help: see the dashboard.", true
	case failed:
		return failed, strings.ToUpper(what[:1]) + what[1:] + " failed. See the dashboard.", true
	case wrong:
		return wrong, "Send nothing for " + what + ": Wagyu's order is not what the bot asked for. See the dashboard.", true
	}
	return "", "", false
}

// needs says that a person has to do something now.
func (r *record) needs(now int64) bool {
	if r.needsReview() && r.unfinished(now) {
		return true
	}
	switch r.State {
	case signing:
		return true
	case actionRequired:
		return true
	case paused:
		return r.Read != nil && r.Read.State.Reason == "below_minimum"
	case wrong, locked, expired, failed:
		// Wagyu holds the coins, and only its support can say what becomes of them.
		return r.Paid && r.interval(now) > 0
	}
	return r.beyond() || r.short() != "" && r.owed() != "" && !r.late(now)
}
