package wagyu_test

import (
	"context"
	"encoding/json"
	"errors"
	"net/http"
	"net/http/httptest"
	"strings"
	"testing"
	"time"

	"github.com/fluffypony/wagyubot/internal/fakewagyu"
	"github.com/fluffypony/wagyubot/internal/feed"
	"github.com/fluffypony/wagyubot/internal/wagyu"
)

var ctx = context.Background()

const account = "0x00000000000000000000000000000000000000a1"

func must(t *testing.T, err error) {
	t.Helper()
	if err != nil {
		t.Fatal(err)
	}
}

// Wagyu can split a swap, pay it out later, gamble it and take a fee for whoever built the
// program. None of that can be asked for: the body of an order is these six fields.
func TestTheBodyOfAnOrder(t *testing.T) {
	s := fakewagyu.New()
	defer s.Close()
	made, err := s.Client().Create(ctx, wagyu.Swap{FromChain: wagyu.Ethereum, ToChain: wagyu.Hyperliquid,
		FromToken: "0x6982508145454Ce325dDbE47a25d4ec3d2311933", ToToken: wagyu.USDC,
		Amount: "6000000000000000000000000000", To: account}) // more than 64 bits
	must(t, err)
	want := `{"fromChainId":1,"toChainId":1337,"fromToken":"0x6982508145454Ce325dDbE47a25d4ec3d2311933",` +
		`"toToken":"0x6d1e7cde53ba9467b783cb7c530ce05400000000","fromAmount":"6000000000000000000000000000",` +
		`"toAddress":"0x00000000000000000000000000000000000000a1"}`
	if b := s.Bodies(); len(b) != 1 || b[0] != want {
		t.Fatalf("%q", b)
	}
	if !made.Valid() || made.Ends().Before(time.Now().Add(59*time.Minute)) {
		t.Fatalf("%+v", made)
	}
	if a := s.Agents(); a[0] != feed.UserAgent {
		t.Fatal(a)
	}
}

func TestReading(t *testing.T) {
	s := fakewagyu.New()
	defer s.Close()
	c := s.Client()
	tokens, err := c.Tokens(ctx, wagyu.Solana, "DezXAZ8z7PnrnRJjz3wXBoRgixCa6xjnB7YaB1pPB263")
	must(t, err)
	if len(tokens) != 1 || tokens[0].Symbol != "Bonk" || tokens[0].Decimals != 5 {
		t.Fatalf("%+v", tokens)
	}
	q, err := c.Quote(ctx, wagyu.Swap{FromChain: wagyu.Solana, ToChain: wagyu.Hyperliquid, FromToken: "11111111111111111111111111111111", ToToken: wagyu.USDC, Amount: "1000000000"})
	must(t, err)
	if q.FromAmountUSD != "71.20" || q.ToAmount != "6876000000" || q.MinDepositUSD != "20" {
		t.Fatalf("%+v", q)
	}
	routes, err := c.Routes(ctx)
	must(t, err)
	if len(routes) != 1 || routes[0].Median != 94.7 {
		t.Fatalf("%+v", routes)
	}

	made, err := c.Create(ctx, wagyu.Swap{FromChain: wagyu.Ethereum, ToChain: wagyu.Hyperliquid, FromToken: "0x0000000000000000000000000000000000000000",
		ToToken: wagyu.USDC, Amount: "20000000000000000", To: account})
	must(t, err)
	o, err := c.Order(ctx, made.OrderID, made.Session)
	must(t, err)
	if o.State.Kind != "awaiting_deposit" || o.DepositAddress != made.DepositAddress || o.DepositAmount != "20000000000000000" || o.Decimals != 18 {
		t.Fatalf("%+v", o)
	}
	_, err = c.Order(ctx, made.OrderID, strings.Repeat("0", 32))
	var e *wagyu.Error
	if !errors.As(err, &e) || e.Status != 404 {
		t.Fatal("somebody else reads the order:", err)
	}
	s.See(func(o *wagyu.Order) { o.State = wagyu.State{Kind: "action_required", Action: "refund_address"} })
	must(t, c.Refund(ctx, made.OrderID, made.Session, account))
	if r := s.Returns(); len(r) != 1 || r[0] != account {
		t.Fatal(r)
	}
}

func TestWhatGoesWrong(t *testing.T) {
	s := fakewagyu.New()
	defer s.Close()
	c := s.Client()
	swap := wagyu.Swap{FromChain: wagyu.Solana, ToChain: wagyu.Hyperliquid, FromToken: "11111111111111111111111111111111", ToToken: wagyu.USDC, Amount: "1000000000", To: account}
	refused := func(err error) bool {
		var e *wagyu.Error
		return errors.As(err, &e) && e.Refused()
	}

	s.Fail(fakewagyu.Quote, fakewagyu.Fault{Status: 429, Code: "rate_limited", Message: "Too many requests.", Retry: 7})
	_, err := c.Quote(ctx, swap)
	var e *wagyu.Error
	if !errors.As(err, &e) || e.Status != 429 || e.Retry != 7*time.Second {
		t.Fatal(err)
	}
	// Only an answer in Wagyu's own form says that nothing was done.
	for _, f := range []struct {
		fault   fakewagyu.Fault
		refused bool
	}{
		{fakewagyu.Fault{Status: 400, Code: "amount_below_minimum"}, true},
		{fakewagyu.Fault{Status: 429, Code: "rate_limited"}, true},
		{fakewagyu.Fault{Status: 409, Code: "conflict"}, true},
		{fakewagyu.Fault{Status: 408}, false},
		{fakewagyu.Fault{Status: 409, Code: "request_failed"}, false},
		{fakewagyu.Fault{Status: 500, Code: "internal_error"}, false},
		{fakewagyu.Fault{Status: 503, Code: "unavailable"}, false},
		{fakewagyu.Fault{Drop: true}, false},
	} {
		s.Fail(fakewagyu.Create, f.fault)
		before := s.Count(fakewagyu.Create)
		if _, err := c.Create(ctx, swap); err == nil || refused(err) != f.refused {
			t.Errorf("%+v: %v", f.fault, err)
		}
		if n := s.Count(fakewagyu.Create) - before; n != 1 {
			t.Errorf("%+v: asked %d times", f.fault, n)
		}
	}
}

// A redirect of a new order would send it a second time, and elsewhere.
func TestNoRedirect(t *testing.T) {
	var asked int
	srv := httptest.NewServer(http.HandlerFunc(func(w http.ResponseWriter, r *http.Request) {
		asked++
		http.Redirect(w, r, "/elsewhere", http.StatusTemporaryRedirect)
	}))
	defer srv.Close()
	if _, err := wagyu.At(srv.URL, srv.Client()).Create(ctx, wagyu.Swap{}); err == nil || asked != 1 {
		t.Fatal(asked, err)
	}
}

// What an order says is shown to a person and worked out again with every state of the
// bot, so an amount that is no whole number, too many decimals or endless words are not
// taken at all.
func TestAnOrderThatCannotBeRead(t *testing.T) {
	s := fakewagyu.New()
	defer s.Close()
	c := s.Client()
	made, err := c.Create(ctx, wagyu.Swap{FromChain: wagyu.Ethereum, ToChain: wagyu.Hyperliquid, FromToken: "0x0000000000000000000000000000000000000000",
		ToToken: wagyu.USDC, Amount: "20000000000000000", To: account})
	must(t, err)
	right := *s.Newest()
	read := func(change string) error {
		t.Helper()
		s.See(func(o *wagyu.Order) {
			*o = right
			must(t, json.Unmarshal([]byte(change), o))
		})
		_, err := c.Order(ctx, made.OrderID, made.Session)
		return err
	}
	long := strings.Repeat("9", 79)
	for _, change := range []string{
		`{"fromAmount":"` + long + `"}`,
		`{"depositAmount":"-1"}`,
		`{"depositAmount":"1e9"}`,
		`{"observedDepositAmount":"` + strings.Repeat("9", 100_000) + `"}`,
		`{"observedDepositAmount":"-92000000000000000000000000"}`,
		`{"actualOutput":"12.5"}`,
		`{"customerState":{"kind":"paused","minimumDepositAmount":"+5"}}`,
		`{"customerState":{"kind":"awaiting_deposit","notice":{"kind":"below_minimum","minimumDepositAmount":"` + long + `"}}}`,
		`{"depositTokenDecimals":37}`,
		`{"toTokenDecimals":-1}`,
		`{"deliveredToken":{"symbol":"X","decimals":4611686018427387904}}`,
		`{"deliveredToken":{"symbol":"` + strings.Repeat("A", 129) + `","decimals":8}}`,
		`{"refund":{"toAddress":"` + strings.Repeat("a", 129) + `"}}`,
		`{"confirmations":` + strings.Repeat("3", 129) + `}`,
		`{"customerState":{"kind":"` + strings.Repeat("a", 129) + `"}}`,
	} {
		if err := read(change); err == nil || !strings.Contains(err.Error(), "cannot read") {
			t.Errorf("%.90s: %v", change, err)
		}
	}
	for _, change := range []string{
		`{}`,
		`{"depositAmount":"` + strings.Repeat("9", 78) + `","observedDepositAmount":"0"}`,
		`{"depositTokenDecimals":36,"deliveredToken":{"symbol":"USDT","decimals":0}}`,
	} {
		if err := read(change); err != nil {
			t.Errorf("%.90s: %v", change, err)
		}
	}
}

// An id or a session that is not in the form of one never goes into a request.
func TestOnlyOrdersOfWagyu(t *testing.T) {
	s := fakewagyu.New()
	defer s.Close()
	for _, id := range []string{"", "../v2/swaps", "a b", "a?b", strings.Repeat("a", 200)} {
		if _, err := s.Client().Order(ctx, id, strings.Repeat("0", 32)); err == nil {
			t.Error(id)
		}
	}
	if _, err := s.Client().Order(ctx, "ord_1", "a\r\nX-Other: 1"); err == nil || s.Count(fakewagyu.Read) != 0 {
		t.Error(err, s.Count(fakewagyu.Read))
	}
}

// Whatever Wagyu writes into an error, the session that owns the order does not come back.
func TestTheSessionStaysOut(t *testing.T) {
	owner := strings.Repeat("ab", 16)
	s := fakewagyu.New()
	defer s.Close()
	s.Fail(fakewagyu.Read, fakewagyu.Fault{Status: 409, Code: "paused", Message: "Order of " + owner + " is locked."})
	_, err := s.Client().Order(ctx, "ord_1", owner)
	if err == nil || strings.Contains(err.Error(), owner) || !strings.Contains(err.Error(), "is locked") {
		t.Fatal(err)
	}
}
