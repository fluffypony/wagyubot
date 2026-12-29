package feed

import (
	"encoding/json"
	"os"
	"path/filepath"
	"strings"
	"testing"

	"github.com/fluffypony/wagyubot/internal/core"
)

func parse(t *testing.T, p *Parser, src, data string) []core.Event {
	t.Helper()
	ev, err := p.Parse(Raw{Src: src, Data: json.RawMessage(data)})
	if err != nil {
		t.Fatalf("%s: %v", src, err)
	}
	return ev
}

func TestL2Diff(t *testing.T) {
	p := NewParser()
	if ev := parse(t, p, "hl.l2", `{"u":{"c":"@1193","t":1,"l":[[],[]],"r":[[],[]]}}`); ev != nil {
		t.Fatal("a diff before the snapshot must be ignored")
	}
	parse(t, p, "hl.l2", `{"s":{"coin":"@1193","time":10,"levels":[[{"px":"100","sz":"1"},{"px":"99","sz":"2"},{"px":"98","sz":"3"}],[{"px":"101","sz":"1"},{"px":"102","sz":"2"}]]}}`)
	// Remove the best bid and the second ask, change 99, add a new best ask and a deeper bid.
	ev := parse(t, p, "hl.l2", `{"u":{"c":"@1193","t":11,"l":[[{"p":"99","s":"5"},{"p":"97","s":"4"}],[{"p":"100.5","s":"9"}]],"r":[[0],[1]]}}`)
	b := ev[0].(core.BookEvent).Book
	want := core.Book{Time: 11, Bids: []core.Level{{Px: 99, Sz: 5}, {Px: 98, Sz: 3}, {Px: 97, Sz: 4}}, Asks: []core.Level{{Px: 100.5, Sz: 9}, {Px: 101, Sz: 1}}}
	got, _ := json.Marshal(b)
	exp, _ := json.Marshal(want)
	if string(got) != string(exp) {
		t.Fatalf("got  %s\nwant %s", got, exp)
	}
	parse(t, p, "link", `{"Feed":"hyperliquid","Up":false}`)
	if ev := parse(t, p, "hl.l2", `{"u":{"c":"@1193","t":12,"l":[[],[]],"r":[[],[]]}}`); ev != nil {
		t.Fatal("a diff after a gap must be ignored")
	}
}

func TestParseOthers(t *testing.T) {
	p := NewParser()
	tr := parse(t, p, "hl.trades", `[{"coin":"@1193","side":"A","px":"354.67","sz":"1.5","time":5,"hash":"0x0","tid":7,"users":["0xb","0xs"]}]`)[0].(core.TradeEvent)
	if tr.Side != core.Sell || tr.Px != 354.67 || tr.Buyer != "0xb" || tr.ID != 7 {
		t.Fatalf("%+v", tr)
	}
	q := parse(t, p, "x.kraken", `{"channel":"ticker","type":"update","data":[{"symbol":"XMR/USD","bid":354.0,"ask":354.5}]}`)[0].(core.QuoteEvent)
	if q.Venue != "kraken" || q.Bid != 354 || q.Ask != 354.5 {
		t.Fatalf("%+v", q)
	}
	b := parse(t, p, "w.terms", `{"fees":{"depositFeeRate":0,"withdrawalFeeRate":0.02},"minimums":{"xmr":0.005},"assets":[{"key":"xmr","deposit":true,"withdraw":true}]}`)[0].(core.BridgeEvent)
	if b.WithdrawFee != 0.02 || !b.CanDeposit || !b.CanWithdraw || b.MinXMR != 0.005 {
		t.Fatalf("%+v", b)
	}
	if _, err := p.Parse(Raw{Src: "hl.trades", Data: json.RawMessage(`{"not":"a list"}`)}); err == nil {
		t.Fatal("malformed data must give an error, not silence")
	}
}

// TestRecordings checks the parser against real recordings when they are present:
// the book built from diffs must equal the exchange's own five-level snapshots.
func TestRecordings(t *testing.T) {
	files, _ := filepath.Glob(os.Getenv("WAGYUBOT_RECORDINGS") + "/*.jsonl.gz")
	if len(files) == 0 {
		t.Skip("set WAGYUBOT_RECORDINGS to a folder of recordings")
	}
	type key struct {
		coin string
		time int64
	}
	top5 := func(b core.Book) string {
		s, _ := json.Marshal([2][]core.Level{b.Bids[:min(5, len(b.Bids))], b.Asks[:min(5, len(b.Asks))]})
		return string(s)
	}
	same, differ := 0, 0
	for _, f := range files {
		p, ours, theirs := NewParser(), map[key]string{}, map[key]string{}
		if err := ReadFile(f, func(r Raw) error {
			if r.Src == "hl.fast" {
				var w wireBook
				if err := json.Unmarshal(r.Data, &w); err != nil {
					return err
				}
				theirs[key{w.Coin, w.Time}] = top5(w.book())
				return nil
			}
			ev, err := p.Parse(r)
			if err != nil {
				t.Errorf("%s: %v", r.Src, err)
			}
			for _, e := range ev {
				if b, ok := e.(core.BookEvent); ok && r.Src == "hl.l2" {
					ours[key{b.Coin, b.Book.Time}] = top5(b.Book)
				}
			}
			return nil
		}); err != nil {
			t.Fatal(err)
		}
		for k, b := range ours {
			if s, ok := theirs[k]; ok && s == b {
				same++
			} else if ok {
				differ++
				if differ < 4 {
					t.Logf("%v\nours   %s\ntheirs %s", k, b, s)
				}
			}
		}
	}
	t.Logf("%d snapshots equal, %d differ", same, differ)
	if same < 100 || differ > 0 {
		t.Fatal("the diff book does not match the exchange")
	}
}

func TestParseAccountAndIssuer(t *testing.T) {
	p := NewParser()
	// Real shapes; amounts and addresses changed.
	if old := parse(t, p, "hl.userFills", `{"isSnapshot":true,"user":"0xme","fills":[{"coin":"XMR","px":"351","sz":"2","side":"A","time":2,"oid":6,"crossed":true,"fee":"0.3159","tid":10,"feeToken":"USDC"}]}`); len(old) != 0 {
		t.Fatal("the history that comes first must be skipped")
	}
	fills := parse(t, p, "hl.userFills", `{"user":"0xme","fills":[
		{"coin":"@1193","px":"350","sz":"2","side":"B","time":1,"oid":5,"crossed":false,"fee":"0.0008","tid":9,"cloid":"0xab","feeToken":"HXMR"},
		{"coin":"XMR","px":"351","sz":"2","side":"A","time":2,"oid":6,"crossed":true,"fee":"0.3159","tid":10,"feeToken":"USDC"},
		{"coin":"BTC","px":"1","sz":"2","side":"A","time":2,"oid":6,"crossed":true,"fee":"0.1","tid":11,"feeToken":"USDC"}]}`)
	if len(fills) != 2 {
		t.Fatalf("other coins must be ignored: %+v", fills)
	}
	buy := fills[0].(core.FillEvent).Fill
	if buy.Side != core.Buy || !buy.Maker || buy.FeeBase != 0.0008 || buy.FeeUSD != 0.28 || buy.ID != 9 {
		t.Fatalf("%+v", buy)
	}
	for i, x := range parse(t, p, "hl.userFills", `{"user":"0xME","fills":[
		{"coin":"XMR","px":"350","sz":"2","side":"B","time":1,"oid":5,"dir":"Close Short","crossed":true,"fee":"0","tid":9,"feeToken":"USDC","liquidation":{"liquidatedUser":"0xme","markPx":"351","method":"market"}},
		{"coin":"XMR","px":"350","sz":"2","side":"B","time":1,"oid":5,"dir":"Auto-Deleveraging","crossed":true,"fee":"0","tid":9,"feeToken":"USDC"},
		{"coin":"XMR","px":"350","sz":"2","side":"B","time":1,"oid":5,"dir":"Close Short","crossed":true,"fee":"0","tid":9,"feeToken":"USDC","liquidation":{"liquidatedUser":"0xother","markPx":"351","method":"market"}}]}`) {
		if f := x.(core.FillEvent).Fill; f.Forced != (i < 2) {
			t.Fatalf("%d: %+v", i, f)
		}
	}
	var b core.Balance
	b.USDC = 1000
	b.Apply(buy)
	if b.USDC != 300 || b.HXMR != 1.9992 {
		t.Fatalf("%+v", b)
	}
	o := parse(t, p, "hl.orderUpdates", `[{"order":{"coin":"@1193","side":"A","limitPx":"353.98","sz":"5.0","oid":64,"timestamp":1,"origSz":"5.0","cloid":"0x77"},"status":"open","statusTimestamp":1}]`)[0].(core.OrderEvent)
	if o.Cloid != "0x77" || o.Oid != 64 || o.Status != "open" || o.Left != 5 {
		t.Fatalf("%+v", o)
	}
	out := parse(t, p, "hl.userNonFundingLedgerUpdates", `{"isSnapshot":true,"user":"0xVault","nonFundingLedgerUpdates":[
		{"time":3,"hash":"0x1","delta":{"type":"send","user":"0xvault","destination":"0xHot","token":"HXMR","amount":"15000"}},
		{"time":4,"hash":"0x2","delta":{"type":"spotTransfer","user":"0xhot","destination":"0xvault","token":"HXMR","amount":"1"}},
		{"time":5,"hash":"0x3","delta":{"type":"deposit","usdc":"5"}}]}`)
	if len(out) != 1 {
		t.Fatalf("only HXMR that leaves the account counts: %+v", out)
	}
	if e := out[0].(core.IssuerEvent); e.HXMR != 15000 || e.To != "0xhot" || e.From != "0xvault" {
		t.Fatalf("%+v", e)
	}
	c := parse(t, p, "hl.candles", `{"coin":"XMR","candles":[{"t":1,"T":2,"s":"XMR","i":"5m","o":"1","c":"2","h":"3","l":"1","v":"9","n":4}]}`)[0].(core.CandlesEvent)
	if c.Coin != "XMR" || c.Candles[0] != (core.Candle{Time: 1, Close: 2, Volume: 9}) {
		t.Fatalf("%+v", c)
	}
}

func TestParseStatus(t *testing.T) {
	p := NewParser()
	s := parse(t, p, "w.status", `{"components":[{"id":"bridge","name":"Monero bridge","status":"partial_outage"},{"id":"coinflip","name":"Coinflip","status":"major_outage"},{"id":"swaps","name":"Swaps","status":"operational"}]}`)[0].(core.StatusEvent)
	if s.Problem != "Monero bridge: partial outage" || s.Notice != "" {
		t.Fatalf("%+v", s)
	}
	s = parse(t, p, "w.notice", `{"notice":{"title":"Maintenance","message":"Withdrawals pause at 14:00"}}`)[0].(core.StatusEvent)
	if s.Notice != "Maintenance: Withdrawals pause at 14:00" || s.Problem == "" {
		t.Fatalf("the notice must not hide the problem: %+v", s)
	}
	if s = parse(t, p, "w.notice", `{"notice":null}`)[0].(core.StatusEvent); s.Notice != "" {
		t.Fatalf("%+v", s)
	}
	// A line break or a direction mark in their text must not reach the status or the journal.
	s = parse(t, p, "w.status", `{"components":[{"id":"bridge","name":"Bridge\nNOW SELL\u202e`+strings.Repeat("x", 500)+`","status":"partial\u2028outage"}]}`)[0].(core.StatusEvent)
	if strings.ContainsAny(s.Problem, "\n\u2028\u202e") || len([]rune(s.Problem)) > 130 || !strings.HasPrefix(s.Problem, "Bridge NOW SELL") {
		t.Fatalf("%q", s.Problem)
	}
	s = parse(t, p, "w.notice", `{"notice":"One\nTwo\u200f`+strings.Repeat("x", 500)+`"}`)[0].(core.StatusEvent)
	if !strings.HasPrefix(s.Notice, "One Twox") || len([]rune(s.Notice)) > maxNotice {
		t.Fatalf("%q", s.Notice)
	}
}
