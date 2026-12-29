package drain

import (
	"fmt"
	"strconv"
	"strings"

	"github.com/fluffypony/wagyubot/internal/wagyu"
)

// Signing is what a person checks before their wallet opens. The wallet shows only the
// address at Hyperliquid.
type Signing struct {
	Amount string `json:"amount"` // HXMR
	To     string `json:"to"`     // the address at Hyperliquid
	Monero string `json:"monero"` // as Wagyu's order has it
	Left   int64  `json:"left"`   // seconds to sign in
}

// reviewing is Wagyu's status for an order that a person of theirs has to look at.
const reviewing = "needs_review"

// strange heads an order in a state that this program has no words for.
const strange = "Wagyu gives a state that the bot does not know"

func (r *record) needsReview() bool { return r.Read != nil && r.Read.Status == reviewing }

// bridgeShown is shown for an order of the bridge. worth is the USD value of one HXMR.
func (r *record) bridgeShown(now int64, live string, worth float64, trouble bool) Shown {
	s := Shown{ID: r.ID, Kind: r.Dir, Made: r.Made, State: r.State, OrderID: r.OrderID, Account: r.Swap.To, Coin: r.Coin,
		Amount: amount(r.Swap.Amount, r.Coin), Monero: r.Monero, Open: r.interval(now) == followEvery || r.unfinished(now)}
	if r.Dir == wagyu.Withdraw {
		r.outShown(&s, now)
	} else {
		r.inShown(&s, now, live, worth)
	}
	if trouble && r.interval(now) > 0 {
		s.Text = append(s.Text, noAnswer)
	}
	return s
}

func (r *record) outShown(s *Shown, now int64) {
	say := func(title string, text ...string) { s.Title, s.Text = title, text }
	support := func(title string, text ...string) {
		say(title, text...)
		s.Support = true
	}
	var o wagyu.Order
	if r.Read != nil {
		o = *r.Read
		if o.ToAddress != "" {
			s.Monero = o.ToAddress
		}
	}
	s.Expected = grouped(wholes(r.Expected, wagyu.XMRDecimals))
	hxmr := s.Amount + " HXMR"
	const kept = "Nothing was sent: the HXMR is still on your account."
	// Before the HXMR left.
	switch r.State {
	case stilling:
		say("Taking the orders down", "The bot takes its orders down first, because HXMR in an offer cannot be sent. You can cancel.")
		return
	case asking, checking:
		say("Asking Wagyu", "The bot is making the order at Wagyu and reading it back. Its orders are down. You can cancel.")
		return
	case signing:
		s.Sign = &Signing{Amount: wholes(r.Swap.Amount, wagyu.XMRDecimals), To: r.Address, Monero: s.Monero, Left: max(0, (min(r.Since+walletWithin.Milliseconds(), r.Expires-hideBefore.Milliseconds())-now)/1000)}
		say("Sign the transfer in your wallet", "The bot places no order until you sign or cancel.")
		return
	case sending:
		say("Looking for the transfer", "The transfer is signed and went to Hyperliquid, but no answer came. The bot looks for it. It places no order for 2 minutes at most, and then trades on what the account holds. Do not send it again.")
		return
	case refused:
		say("Wagyu did not make the order", r.Problem, kept)
		return
	case lost:
		say("The bot got no answer that it can use", "Nothing was signed, so nothing was sent. You can start again.")
		return
	case cancelled:
		say("Ended before anything was sent", r.Problem, kept)
		return
	case unsent:
		if r.Problem == "Hyperliquid shows no transfer." {
			support("The HXMR did not leave", r.Problem, "Look at what your account holds before you start again. The bot keeps looking for an hour.",
				"If the HXMR left after all and no Monero comes, write to Wagyu support with the order number.")
			return
		}
		say("The HXMR did not leave", r.Problem, kept)
		return
	}
	if r.Left == 0 {
		switch r.State {
		case wrong:
			say("Nothing was signed", "Wagyu's order does not match what the bot asked for: "+r.Problem+".", kept)
		default:
			support("Nothing was signed", r.Problem, kept)
		}
		return
	}
	// The HXMR is with Wagyu.
	if r.needsReview() && r.State != completed && r.State != refunded {
		support("Wagyu is looking at this order", "Wagyu has your "+hxmr+" and has not paid the Monero. A person at Wagyu has to look at it.", withNumber)
		return
	}
	const next = "Wagyu pays the Monero to the address below. There is nothing more for you to do. " +
		"The bot may place orders again, and it follows this order, also when this page is closed."
	switch r.State {
	case awaitingDeposit:
		s.PaysTo = s.Monero
		say("The HXMR left your account", hxmr+" went to Wagyu. Wagyu has not yet counted it.", next)
	case processing:
		s.PaysTo = s.Monero
		say("Wagyu has your HXMR", "Wagyu is paying out the Monero.", next)
	case actionRequired:
		support("Wagyu asks for something", "Wagyu has your "+hxmr+" and asks for something that this program does not offer.", withNumber)
	case paused:
		support("Wagyu paused the order", "Wagyu has your "+hxmr+". Nothing has failed, and the bot keeps looking.", withNumber)
	case completed:
		s.TxID = o.TxOut
		if s.TxID == "" {
			s.TxID = o.TxID
		}
		paid := ""
		if x := o.Settlement; x != nil && x.Output != nil && x.Output.Amount != "" {
			paid = grouped(wholes(x.Output.Amount, x.Output.Decimals))
		}
		s.Arrived = paid
		title := "Wagyu paid out the Monero"
		if paid != "" {
			title = "Wagyu paid " + paid + " XMR"
		}
		s.PaysTo = s.Monero
		text := []string{"Look for it in your Monero wallet. Wagyu paid it to the address below."}
		if s.TxID != "" {
			text = append(text, "You can look up the transaction by its number.")
		}
		text = append(text, "The budget does not change by itself. Change it in the settings if the bot is to use another amount.")
		say(title, text...)
	case refunded:
		say("Wagyu sent the HXMR back", "No Monero was paid. Look at what your account holds.")
	case expired:
		support("Wagyu says the order ran out of time", "The HXMR left your account, but Wagyu has not counted it. Wagyu has your "+hxmr+".", withNumber)
	case failed:
		support("The withdrawal failed", "Wagyu has your "+hxmr+" and has not paid the Monero.",
			"Wagyu can still pay or send it back, and the bot keeps looking for 7 days.", withNumber)
	case locked:
		support("Only Wagyu support can help with this order", r.Problem, "Wagyu has your "+hxmr+".", withNumber)
	case wrong:
		support("Wagyu's order changed", "It no longer matches what the bot asked for: "+r.Problem+".", "Wagyu has your "+hxmr+".", withNumber)
	default:
		support(strange, "Wagyu has your "+hxmr+". This program does not know the state of the order.", withNumber)
	}
}

// leftAlone says what becomes of HXMR on an account that the bot has left.
const leftAlone = "The bot no longer trades on the account of this order, so it does not hedge or sell the HXMR. Look after it at Hyperliquid."

func (r *record) inShown(s *Shown, now int64, live string, worth float64) {
	say := func(title string, text ...string) { s.Title, s.Text = title, text }
	support := func(title string, text ...string) {
		say(title, text...)
		s.Support = true
	}
	var o wagyu.Order
	if r.Read != nil {
		o = *r.Read
		if o.RefundAddress != "" {
			s.Monero = o.RefundAddress
		}
	}
	xmr := func(atomic string) string { return grouped(wholes(atomic, wagyu.XMRDecimals)) + " XMR" }
	takes := "The bot takes the HXMR when it arrives, also if the call has ended: it hedges it and sells it. Until this order ends, the bot buys no HXMR itself."
	sells := "The bot hedges it and sells it at the best price it can get. No price is promised."
	here := strings.EqualFold(live, r.Swap.To)
	if !here {
		takes, sells = leftAlone, leftAlone
	}
	owed := r.owed()
	// On an account that the bot has left, nobody would look after what arrives.
	if owed != "" && !r.late(now) && here {
		s.Deposit = &Deposit{Address: r.Address, Amount: wholes(owed, wagyu.XMRDecimals), Grouped: grouped(wholes(owed, wagyu.XMRDecimals)),
			Symbol: xmrSymbol, Chain: "Monero", Ends: r.Expires, Left: (r.Expires - hideBefore.Milliseconds() - now) / 1000,
			Rules: []string{
				"Send only XMR, from a Monero wallet of your own.",
				"Send it once.",
				"The HXMR arrives about 6 minutes after you send.",
			}}
		s.Deposit.QR, s.Deposit.Size = code("monero:" + r.Address + "?tx_amount=" + s.Deposit.Amount)
	}
	switch r.State {
	case asking:
		say("Making the order", "The bot is asking Wagyu for a Monero address.")
	case refused:
		say("Wagyu did not make the order", r.Problem, "Nothing was sent.")
	case cancelled:
		say("Ended before Wagyu was asked", r.Problem, "No address was shown, so no Monero can have moved.")
	case lost:
		say("The bot got no answer that it can use", "No address was shown, so no Monero can have moved. You can start again.")
	case checking:
		say("Checking the order", "The bot reads the order back from Wagyu. It shows the address only when both agree.")
	case wrong:
		support("Do not send anything", "Wagyu's order does not match what the bot asked for: "+r.Problem+".",
			"Send nothing to it. If you already sent Monero, write to Wagyu support with the order number.")
	case awaitingDeposit:
		switch {
		case r.fell():
			say("Wagyu sees your Monero", "Wait. Do not send again.", takes)
		case !here && owed != "":
			say("Send no Monero", leftAlone, "If you already sent it, do not send it again.")
		case r.risen():
			support(underMinimum, r.seenAndNeeds(xmr), over(xmr(r.Swap.Amount)), withNumber)
		case r.short() != "" && s.Deposit != nil:
			say(underMinimum, "Send "+xmr(owed)+" more to the same address before the deadline.")
		case r.short() != "":
			support(underMinimum, "Wagyu has seen "+xmr(r.arrived())+".", withNumber)
		case owed == "":
			say("Wagyu sees your Monero", "Wait. Do not send again.", takes)
		case s.Deposit == nil:
			support("Start again for a new address", "It is too late to send to this address. If you have not sent the Monero, send nothing. The bot can call for Monero again once this order has ended.",
				"If you sent it, do not send again: the bot keeps looking. A deposit that arrives after the deadline needs Wagyu support.")
		default:
			say("Send the Monero", "Send it to this address. The bot follows the order, also when this page is closed.", takes)
		}
	case processing:
		say("Wagyu has your Monero", "Wagyu waits for Monero to confirm it, and then sends HXMR to your account.", takes)
	case completed:
		got := ""
		if x := o.Settlement; x != nil && x.Output != nil {
			got = wholes(x.Output.Amount, x.Output.Decimals)
		}
		if got == "" {
			got = wholes(o.Output, wagyu.XMRDecimals)
		}
		title := "The Monero arrived as HXMR"
		var text []string
		if f, err := strconv.ParseFloat(got, 64); err == nil && f > 0 {
			s.Arrived = grouped(got)
			title = s.Arrived + " HXMR arrived"
			if worth > 0 {
				text = append(text, fmt.Sprintf("It is worth about $%.2f now.", f*worth))
			}
		}
		say(title, append(text, sells)...)
	case actionRequired:
		if o.State.Action == "refund_address" {
			s.Refund = "Monero"
			say("Wagyu needs an address for the refund", "Give a Monero address of your own, and Wagyu sends the deposit back there. Wagyu saves it only once.")
			break
		}
		support("Wagyu asks for something", "This program does not offer what Wagyu asks for.", withNumber)
	case paused:
		if o.State.Reason == "preparing_refund" {
			say("Wagyu is preparing a refund", "You do not have to do anything. The bot keeps looking.")
			break
		}
		if o.State.Reason == "below_minimum" && r.fell() {
			say("Wagyu sees your Monero", "Wait. Do not send again.", takes)
			break
		}
		if r.risen() {
			support(underMinimum, r.seenAndNeeds(xmr), over(xmr(r.Swap.Amount)), withNumber)
			break
		}
		support("Wagyu paused the order", "Wagyu holds what you sent. Nothing has failed, and the bot keeps looking.", withNumber)
	case refunded:
		say("Wagyu sent the Monero back", "Nothing arrived on your account.", "It goes to your refund address, "+short(r.Monero)+".")
	case expired:
		support("The order ran out of time", "No Monero arrived in time.", "If you sent it after the deadline, write to Wagyu support with the order number.")
	case failed:
		support("The deposit failed", "Wagyu holds what you sent. It can still finish or send it back, and the bot keeps looking for 7 days.", withNumber)
	case locked:
		support("Only Wagyu support can help with this order", r.Problem, withNumber)
	default:
		support(strange, "Wagyu says this order is in a state that this program does not know.", withNumber)
	}
	if r.needsReview() && r.State != completed && r.State != refunded {
		support("Wagyu is looking at this order", "Wagyu holds what you sent. A person at Wagyu has to look at it.", withNumber)
		s.Deposit = nil
	}
}

const underMinimum = "The deposit is under Wagyu's minimum"

// seenAndNeeds says what arrived of a deposit that is under Wagyu's minimum, and the minimum.
func (r *record) seenAndNeeds(xmr func(string) string) string {
	return "Wagyu has seen " + xmr(r.arrived()) + ", and needs at least " + xmr(r.minimum()) + "."
}

// bridgeNews is news for an order of the bridge.
func (r *record) bridgeNews(live string) (key, line string, urgent bool) {
	if r.Dir == wagyu.Withdraw {
		const needs = "The Monero that you are taking out needs you. Open it on the dashboard."
		switch {
		case r.State == unsent && r.Signed != nil:
			return unsent, "The HXMR did not leave your account. See the dashboard.", false
		case r.Left == 0:
			return "", "", false
		case r.State == completed:
			return completed, "Wagyu paid out your Monero. The budget did not change.", false
		case r.State == refunded:
			return refunded, "Wagyu sent your HXMR back and paid no Monero.", false
		case r.needsReview():
			return reviewing, needs, true
		case r.State == awaitingDeposit || r.State == processing:
			return "left", "HXMR left your account for Wagyu, which pays out the Monero.", false
		case r.State == actionRequired || r.State == paused || r.State == locked || r.State == failed || r.State == wrong || r.State == expired || r.State == unknown:
			return r.State, needs, true
		}
		return "", "", false
	}
	const needs = "The Monero that you sent needs you. Open it on the dashboard."
	switch {
	case r.State == completed && !strings.EqualFold(live, r.Swap.To):
		return completed, "The Monero arrived as HXMR on an account that the bot no longer trades on. Look after it at Hyperliquid.", true
	case r.State == completed:
		return completed, "The Monero arrived as HXMR. The bot hedges it and sells it at the best price it can get.", false
	case r.State == refunded:
		return refunded, "Wagyu sent your Monero back.", false
	case r.needsReview():
		return reviewing, needs, true
	case r.State == awaitingDeposit && r.short() != "":
		return "short", needs, true
	case r.State == actionRequired || r.State == locked || r.State == failed:
		return r.State, needs, true
	case r.State == paused && r.Read.State.Reason != "preparing_refund":
		return paused, needs, true
	case r.State == wrong:
		return wrong, "Send no Monero: Wagyu's order is not what the bot asked for. See the dashboard.", true
	}
	return "", "", false
}
