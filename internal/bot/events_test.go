package bot

import (
	"slices"
	"strings"
	"sync"
	"testing"

	"github.com/fluffypony/wagyubot/internal/engine"
	"github.com/fluffypony/wagyubot/internal/store"
)

// report is an item that reports an event, as the reader hands it over.
func report(id, publisher string, tier, weight int, kind string, at int64, title string) store.News {
	return store.News{ID: id, Time: at, Tier: tier, Weight: weight, Kind: kind, Source: publisher, Publisher: publisher, Title: title, Words: title}
}

// desk tells the bot news and reads back what it made of them.
type desk struct {
	*rig
	mu     sync.Mutex
	alerts []string
}

func newsDesk(t *testing.T, setting string) *desk {
	d := &desk{}
	d.rig = run(t, exchange(t), t.TempDir(), func(o *Options) {
		o.Alert = func(s string) {
			d.mu.Lock()
			defer d.mu.Unlock()
			d.alerts = append(d.alerts, s)
		}
	})
	d.until("orders", trading)
	c := d.b.State().Controls
	c.News = setting
	d.must(d.b.Set(ctx, c, false))
	return d
}

// tell reports events, a minute ago unless a report says another time.
func (d *desk) tell(items ...store.News) {
	d.t.Helper()
	for i := range items {
		if items[i].Time == 0 {
			items[i].Time = d.b.now() - minute
		}
	}
	d.must(d.b.React(ctx, items))
}

func (d *desk) item(id string) store.News {
	d.t.Helper()
	n, err := d.b.Store().NewsItem(ctx, id)
	d.must(err)
	return n
}

// held returns the holds that the news caused since the last time, and ends them.
func (d *desk) held() string {
	d.t.Helper()
	k := d.kinds()
	d.must(d.b.do(ctx, func() error { d.b.lift(engine.News); return nil }))
	return k
}

// told returns the urgent news that the user heard of since the last time.
func (d *desk) told() []string {
	d.b.alerts.Wait()
	d.mu.Lock()
	defer d.mu.Unlock()
	out := d.alerts
	d.alerts = nil
	return out
}

func TestOnePublisherIsNotEnough(t *testing.T) {
	d := newsDesk(t, "fast")
	// Ten reports of one publisher, in ten forms of words.
	for i := range 10 {
		d.tell(report(strings.Repeat("a", i+1), "Rogue", Press, Critical, "chain_attack", 0, strings.Repeat("Attack! ", i+1)))
	}
	if k := d.held(); k != "" {
		t.Fatal(k)
	}
	if n := d.item("aaa"); n.Status != waiting || n.Publisher != "Rogue" || n.Event != "a" || n.Grade != 0 || n.Did != "" {
		t.Fatalf("%+v", n)
	}
	// The person hears of it once, and what to expect.
	if a := d.told(); len(a) != 1 || !strings.Contains(a[0], "waits for a second one") || !strings.Contains(a[0], "Rogue: Attack!") {
		t.Fatalf("%q", a)
	}

	// Rumours are never witnesses: one and a report of the press are one report, and two
	// grave ones with a minor report are none that counts.
	d.tell(report("r1", "Forum", Rumour, Critical, "chain_bug", 0, "Rumoured"), report("p1", "One", Press, Critical, "chain_bug", 0, "Bug"))
	d.tell(report("r2", "Forum", Rumour, Critical, "usdc_depeg", 0, "Depeg"), report("r3", "Another forum", Rumour, Critical, "usdc_depeg", 0, "Depegs"),
		report("p2", "One", Press, Worth, "usdc_depeg", 0, "Slips"))
	if k := d.held(); k != "" {
		t.Fatal(k)
	}
	if a := d.told(); len(a) != 1 || !strings.Contains(a[0], "One: Bug") {
		t.Fatalf("a rumour alone wakes nobody: %q", a)
	}
	d.tell(report("r4", "Forum", Rumour, Critical, "theft_flows", 0, "Theft"))
	if n := d.item("r4"); n.Status != rumoured {
		t.Fatalf("%+v", n)
	}

	// Text that two publishers carry word for word is one report.
	d.tell(report("c1", "One", Press, Critical, "listing", 0, "Same words"), report("c2", "Two", Press, Critical, "listing", 0, "Same words"))
	if k := d.held(); k != "" {
		t.Fatal(k)
	}
	// A rumour that repeats a headline takes nothing from who wrote it.
	d.tell(report("c3", "Forum", Rumour, Critical, "release", 0, "Headline"), report("c4", "One", Press, Critical, "release", 0, "Headline"),
		report("c5", "Two", Press, Critical, "release", 0, "Another headline"))
	if k := d.held(); k != "news:pause" {
		t.Fatal(k)
	}
}

func TestTwoPublishers(t *testing.T) {
	d := newsDesk(t, "balanced")
	d.tell(report("a", "KuCoin", Official, Serious, "hack", 0, "A"))
	d.told()
	d.tell(report("b", "Paper", Press, Critical, "hack", 0, "B"))
	// As grave as the second gravest of them says.
	if k := d.held(); k != "news:no_buying" {
		t.Fatal(k)
	}
	a, b := d.item("a"), d.item("b")
	if a.Event != "a" || b.Event != "a" || b.Grade != Serious || b.Did != "Buys no HXMR for 60 minutes." || b.Status != "Confirmed. Buys no HXMR for 60 minutes." || a.Status != b.Status {
		t.Fatalf("%+v %+v", a, b)
	}
	if got := d.told(); len(got) != 0 {
		t.Fatalf("the user heard of this event: %q", got)
	}
	// An event is answered once, and once more when two publishers make it graver.
	d.tell(report("c", "Third", Press, Serious, "hack", 0, "C"))
	if n := d.item("c"); !strings.HasPrefix(n.Did, "Nothing more") || d.held() != "" {
		t.Fatalf("%+v", n)
	}
	d.tell(report("d", "Fourth", Press, Critical, "hack", 0, "D"))
	if k := d.held(); k != "news:pause" {
		t.Fatal(k)
	}
	d.tell(report("e", "Fifth", Official, Critical, "hack", 0, "E"))
	if k := d.held(); k != "" {
		t.Fatal(k)
	}

	// Six hours apart is near enough, more is not.
	now := d.b.now()
	d.tell(report("f", "One", Press, Critical, "bridge", now-5*hour-50*minute, "F"), report("g", "Two", Press, Critical, "bridge", now, "G"))
	if k := d.held(); k != "news:pause" {
		t.Fatal(k)
	}
	d.told()
	d.tell(report("h", "One", Press, Critical, "outage", now-6*hour-10*minute, "H"), report("i", "Two", Press, Critical, "outage", now, "I"))
	if k := d.held(); k != "" {
		t.Fatal(k)
	}
	// Reports that arrive old, as after a computer slept, do nothing.
	d.tell(report("j", "One", Press, Critical, "freeze", now-4*hour, "J"), report("k", "Two", Press, Critical, "freeze", now-3*hour-minute, "K"))
	if n := d.item("k"); n.Status != tooOld || d.held() != "" {
		t.Fatalf("%+v", n)
	}

	// An exchange's delisting is confirmed only by reports that name the same one.
	delisted := func(id, publisher, venue string) store.News {
		n := report(id, publisher, Press, Critical, Delisting, 0, id)
		n.Venue = venue
		return n
	}
	d.tell(delisted("l1", "One", "binance"), delisted("l2", "Two", "kucoin"), delisted("l3", "Three", ""))
	if k := d.held(); k != "" {
		t.Fatal(k)
	}
	d.tell(delisted("l4", "Four", ""))
	if k := d.held(); k != "news:pause" {
		t.Fatal("two that name no exchange:", k)
	}
	d.tell(delisted("l5", "Two", "binance"))
	if k := d.held(); k != "news:pause" {
		t.Fatal("two that name Binance:", k)
	}

	// Trouble at Wagyu and doubt about HXMR are one matter, and Monero deposits that two
	// exchanges close mean trouble with the chain.
	d.tell(report("w1", "One", Press, Serious, WagyuTrouble, 0, "W"), report("w2", "Two", Press, Serious, HXMRDoubt, 0, "X"))
	if k := d.held(); k != "news:no_buying" {
		t.Fatal(k)
	}
	d.tell(report("m1", "HTX", Official, Serious, "deposits_closed", 0, "HTX has closed Monero deposits."),
		report("m2", "Kraken", Official, Serious, "deposits_closed", 0, "Kraken has closed Monero deposits."))
	if k := d.held(); k != "news:no_buying" {
		t.Fatal(k)
	}
}

// News may hold the bot back for eight hours in a day, however good the publishers are.
func TestNewsHaveEightHours(t *testing.T) {
	d := newsDesk(t, "balanced")
	spent := func(minutes int64) {
		d.must(d.b.do(ctx, func() error {
			m := d.b.now() / minute
			d.b.mem.NewsTime.Spans = [][2]int64{{m - 700, m - 700 + minutes - 1}}
			return nil
		}))
	}
	spent(480)
	d.tell(report("a", "Binance", Official, Critical, "outage", 0, "A"), report("b", "KuCoin", Official, Critical, "outage", 0, "B"))
	if n := d.item("b"); !strings.Contains(n.Status, "8 of the last 24 hours") || n.Did != "" || d.held() != "" {
		t.Fatalf("%+v", n)
	}
	// What is left runs out while a hold of official publishers is on.
	spent(478)
	d.tell(report("c", "Binance", Official, Critical, "hack", 0, "C"), report("d", "KuCoin", Official, Critical, "hack", 0, "D"))
	d.must(d.b.do(ctx, func() error {
		now := d.b.now()
		for i := range int64(3) {
			d.b.spells(now + (i+1)*minute)
		}
		return nil
	}))
	if k := d.kinds(); k != "" {
		t.Fatal("the time of the news is used up:", k)
	}
	if !slices.ContainsFunc(d.told(), func(a string) bool { return strings.HasPrefix(a, "News have held") }) {
		t.Fatal("the user must hear of it")
	}
}

// What the bot answered and what waits for a second publisher survive a restart.
func TestEventsSurviveARestart(t *testing.T) {
	x := exchange(t)
	dir := t.TempDir()
	var r *rig
	start := func() {
		if r != nil {
			r.stop()
		}
		r = run(t, x, dir)
		r.until("orders or a hold", func(s *State) bool { return trading(s) || len(s.Limits) > 0 })
	}
	tell := func(id, publisher string) store.News {
		t.Helper()
		r.must(r.b.React(ctx, []store.News{report(id, publisher, Press, Critical, "outage", r.b.now()-minute, id)}))
		n, err := r.b.Store().NewsItem(ctx, id)
		r.must(err)
		return n
	}
	start()
	tell("a", "One")
	start()
	if n := tell("b", "Two"); !strings.HasPrefix(n.Did, doing[KindPause]) || n.Event != "a" {
		t.Fatalf("%+v", n)
	}
	until := r.b.State().Limits[0].Until
	start()
	if n := tell("c", "Three"); !strings.HasPrefix(n.Did, "Nothing more") || r.kinds() != "news:pause" || r.b.State().Limits[0].Until != until {
		t.Fatalf("%+v %s", n, r.kinds())
	}
}

// Whoever writes an article must not be able to talk an agent out of the hold that it
// causes. Only a person ends one early.
func TestAVerdict(t *testing.T) {
	d := newsDesk(t, "balanced")
	judge := func(who, id, verdict, want string) {
		t.Helper()
		res, err := d.b.Judge(ctx, who, id, verdict, "Looked at it.")
		if d.must(err); !strings.Contains(res, want) {
			t.Fatalf("%s %s %s: %q, want %q", who, id, verdict, res, want)
		}
	}
	// Judged before the second publisher reports it, the event still counts.
	d.tell(report("a", "One", Press, Critical, "outage", 0, "A"))
	judge(engine.Agent, "a", Harmless, "a second publisher can still confirm it")
	d.tell(report("b", "Two", Press, Critical, "outage", 0, "B"))
	if k := d.kinds(); k != "news:pause" {
		t.Fatal(k)
	}
	until := d.b.State().Limits[0].Until
	// Judged after, on every report of it, the hold stays and ends when it would have.
	for _, id := range []string{"a", "b"} {
		judge(engine.Agent, id, Harmless, "Only the user can end this hold early: the bot places no orders until")
	}
	d.tell(report("c", "Three", Press, Critical, "outage", 0, "C"))
	judge(engine.Agent, "c", Harmless, "Only the user")
	if k := d.kinds(); k != "news:pause" || d.b.State().Limits[0].Until != until || d.item("a").Verdict != Harmless {
		t.Fatal(k, d.item("a"))
	}
	judge(engine.Agent, "a", Real, "The hold for this event goes on: the bot places no orders until")
	judge(engine.Agent, "a", Harmless, "Only the user can end this hold early")
	if k := d.kinds(); k != "news:pause" {
		t.Fatal("the agent takes back only its own", k)
	}
	// A person ends it, through any report of the event, and it does not come again.
	judge(engine.You, "a", Harmless, "trades normally again")
	d.tell(report("d", "Four", Press, Critical, "outage", 0, "D"))
	if k := d.kinds(); k != "" {
		t.Fatal(k)
	}

	// A report that a person judged harmless counts no more.
	d.tell(report("e", "One", Press, Critical, "hack", 0, "E"))
	judge(engine.You, "e", Harmless, "does not hold the bot back")
	if n := d.item("e"); n.Status != "You judged it harmless." {
		t.Fatalf("%+v", n)
	}
	d.tell(report("f", "Two", Press, Critical, "hack", 0, "F"))
	if n := d.item("f"); n.Status != waiting || d.kinds() != "" {
		t.Fatalf("%+v", n)
	}

	// Releasing the hold on the dashboard is as good: the event stays answered.
	d.tell(report("g", "One", Press, Critical, "bridge", 0, "G"), report("h", "Two", Press, Critical, "bridge", 0, "H"))
	d.must(d.b.Release(ctx, engine.You, d.b.State().Limits[0].ID))
	d.tell(report("i", "Three", Press, Critical, "bridge", 0, "I"))
	if k := d.kinds(); k != "" {
		t.Fatal(k)
	}
}

func TestByEvent(t *testing.T) {
	n := func(id, event, publisher string, tier int, at int64) store.News {
		return store.News{ID: id, Event: event, Publisher: publisher, Source: publisher + " source", Tier: tier, Time: at}
	}
	got := ByEvent([]store.News{n("late", "e", "Paper", Press, 5), n("noise", "", "", Press, 4), n("forum", "e", "Forum", Rumour, 1),
		n("old noise", "", "", Press, 3), n("exchange", "e", "Exchange", Official, 9), n("early", "e", "Paper", Press, 2)})
	var ids []string
	for _, g := range got {
		s := Publishers(g)
		for _, x := range g {
			s += " " + x.ID
		}
		ids = append(ids, s)
	}
	want := []string{"Exchange, Paper, Forum exchange early late forum", " source noise", " source old noise"}
	if !slices.Equal(ids, want) {
		t.Fatalf("%q", ids)
	}
}
