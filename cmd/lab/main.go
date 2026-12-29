// Command lab replays recorded market data through the real engine, with one paper
// account per setting, and prints what each would have earned.
package main

import (
	"flag"
	"fmt"
	"log"
	"os"
	"slices"
	"strconv"
	"strings"
	"time"

	"github.com/fluffypony/wagyubot/internal/core"
	"github.com/fluffypony/wagyubot/internal/engine"
	"github.com/fluffypony/wagyubot/internal/feed"
	"github.com/fluffypony/wagyubot/internal/paper"
	"github.com/fluffypony/wagyubot/internal/strategy"
	"github.com/fluffypony/wagyubot/internal/tape"
)

func main() {
	budget := flag.Float64("budget", 1000, "USD per account")
	level := flag.String("risk", "steady", "calm, steady or bold: the settings, and the loss limits of the account that follows the ladder")
	latency := flag.Int64("latency", 450, "ms to the exchange")
	ahead := flag.Float64("ahead", tape.Ahead, "USD of other orders before each of ours on a tape")
	set := flag.String("set", "", "overrides, for example cap=0.3,give=0")
	sweep := flag.String("sweep", "edge=3:4:5:6:7:8:10:13", "one parameter and its values")
	dir := flag.String("tape", "", "folder with perp.csv, trades.csv and funding.csv")
	from := flag.String("from", "2026-12-19", "first day of the tape")
	to := flag.String("to", "2027-01-01", "day after the last")
	guard := flag.Bool("guard", true, "apply the safety rules")
	adapt := flag.Bool("adapt", false, "add an account that follows the edge ladder")
	short := flag.Bool("short", false, "print only the result of each account")
	used := flag.Int64("used", 0, "actions that each account has used before the start")
	each := flag.Duration("each", 0, "print the result of every such period, for example 24h")
	calls := flag.Bool("calls", false, "with -adapt: add the paper twin of the calls for Monero")
	premium := flag.Float64("premium", engine.Calling.Premium, "bps over Monero that raise a call")
	cool := flag.Duration("cool", time.Duration(engine.Calling.Cool)*time.Millisecond, "from one call to the next")
	delay := flag.Duration("delay", time.Duration(engine.Calling.Delay)*time.Millisecond, "that the person takes to send")
	way := flag.Duration("way", time.Duration(engine.Calling.Way)*time.Millisecond, "that the Monero is then on its way")
	cost := flag.Float64("cost", 0, "bps over the perp that the person's Monero costs, taken off the net earnings")
	golive := flag.String("golive", "", "with -calls: add a user who gets calls from this day on, once the twin has proven them")
	funding := flag.Bool("funding", false, "only fetch funding.csv of -tape, from -from to before -to")
	flag.Parse()
	if *funding {
		a, err := time.Parse(time.DateOnly, *from)
		if err != nil {
			log.Fatal(err)
		}
		b, err := time.Parse(time.DateOnly, *to)
		if err != nil {
			log.Fatal(err)
		}
		if err := fetchFunding(*dir, a, b); err != nil {
			log.Fatal(err)
		}
		return
	}
	controls := engine.Controls{Budget: *budget, Risk: *level, News: "off"}
	base := controls.Params()
	for kv := range strings.SplitSeq(*set, ",") {
		apply(&base, kv)
	}
	name, list, _ := strings.Cut(*sweep, "=")
	e := engine.New()
	account := func(usd float64) *paper.Account {
		a := paper.New(usd, core.BaseFees, *latency)
		a.Load(paper.Saved{Balance: a.Bal, Used: *used})
		a.Drawn, a.Ahead = *dir != "", *ahead
		return a
	}
	e.Unguarded = !*guard
	e.Rule = engine.CallRule{Premium: *premium, Cool: cool.Milliseconds(), Delay: delay.Milliseconds(), Way: way.Milliseconds()}
	for i, v := range strings.Split(list, ":") {
		p := base
		apply(&p, name+"="+v)
		e.Traders = append(e.Traders, engine.NewTrader(name+" "+v, byte(i), p, account(*budget), tape.Grids))
	}
	if *adapt {
		open := func(name string, p strategy.Params) *engine.Trader {
			t := engine.NewTrader(name, byte(100+len(e.Traders)), p, account(p.Budget), tape.Grids)
			e.Traders = append(e.Traders, t)
			return t
		}
		// The user's account: the only one with loss limits.
		e.Main = open("ladder", base)
		e.Main.Follows, e.Main.Bound = true, true
		if *guard {
			e.Losses = controls.Losses()
		}
		e.Ladder = engine.NewLadder(base, func(i int, p strategy.Params) *engine.Trader { return open("rung", p) })
		if *dir != "" {
			tape.Level(e.Ladder)
		}
	}
	var user *engine.CallTwin // the user of -golive
	var since int64
	if *calls {
		if !*adapt {
			log.Fatal("-calls needs -adapt")
		}
		// A twin of the ladder's account, as the bot has one.
		follower := func(name string) *engine.CallTwin {
			t := engine.NewTrader(name, byte(100+len(e.Traders)), base, account(*budget), tape.Grids)
			t.Follows, t.Bound = true, true
			e.Traders = append(e.Traders, t)
			return &engine.CallTwin{Trader: t, Alone: e.Main}
		}
		e.CallTwin = follower("twin")
		if *golive != "" {
			d, err := time.Parse(time.DateOnly, *golive)
			if err != nil {
				log.Fatal(err)
			}
			user, since = follower("user"), d.UnixMilli()
		}
	}
	// What the person does with their account is like the twin, but only while it has
	// proven the calls.
	var proven, open, asked int64
	peaks, falls := make([]float64, len(e.Traders)), make([]fall, len(e.Traders))
	alarms := map[string]bool{}
	watch := func(now int64) {
		if e.Market.Price() == 0 {
			return
		}
		if user != nil && now >= since {
			ok := e.CallTwin.Proven(e.Market)
			if ok && proven == 0 {
				proven = now
			}
			if ok {
				open++
			}
			asked++
			user.Step(now, e.Market, e.Rule, ok)
		}
		for i, t := range e.Traders {
			eq := t.Score.Profit(t.Equity(e.Market)) // Monero that arrives is no gain
			if peaks[i] = max(peaks[i], eq); peaks[i]-eq > falls[i].usd {
				falls[i] = fall{peaks[i] - eq, now}
			}
		}
		active := map[string]bool{}
		for _, a := range append(e.Guard.Alarms(), e.Purse.Alarms()...) {
			if active[a.Key] = true; !alarms[a.Key] && !*short {
				fmt.Printf("%s  alarm %s: %s\n", at(now), a.Key, a.Text)
			}
		}
		for k := range alarms {
			if !active[k] && !*short {
				fmt.Printf("%s  over: %s\n", at(now), k)
			}
		}
		alarms = active
	}
	var before []float64
	report := func(now int64) {
		if *each > 0 && before != nil {
			fmt.Print(time.UnixMilli(now - 1).UTC().Format("01-02 15:04"))
		}
		for i, t := range e.Traders {
			eq := *budget + t.Score.Profit(t.Equity(e.Market))
			if e.Market.Price() == 0 {
				eq = *budget
			}
			if len(before) <= i {
				before = append(before, eq)
				continue
			}
			if *each > 0 {
				fmt.Printf(" %8.1f", (eq-before[i]) / *budget * 1e4)
			}
			before[i] = eq
		}
		if *each > 0 {
			fmt.Printf("  | vol %5.1f swing %5.1f usual %6.1f now %6.1f\n", e.Market.Vol(), e.Market.Swing(), e.Market.Slow, e.Market.Fast)
		}
	}
	var first, last, next int64
	start := time.Now()
	for _, f := range flag.Args() {
		if err := feed.ReadFile(f, func(r feed.Raw) error {
			if first == 0 {
				first, last = r.T, r.T
			}
			// A recording has no ticks. The running bot gets one every second.
			for ; last+1000 <= r.T; last += 1000 {
				e.Apply(last+1000, []core.Event{core.TickEvent{}})
				watch(last + 1000)
			}
			if err := e.Step(r); err != nil {
				fmt.Fprintln(os.Stderr, r.Src, err)
			}
			watch(r.T)
			if *each > 0 && r.T >= next {
				report(r.T)
				next = r.T - r.T%each.Milliseconds() + each.Milliseconds()
			}
			return nil
		}); err != nil {
			log.Fatal(err)
		}
	}
	if *dir != "" {
		a, _ := time.Parse(time.DateOnly, *from)
		b, _ := time.Parse(time.DateOnly, *to)
		first, last = play(*dir, a.Unix(), b.Unix(), e, watch, max(each.Milliseconds()/1000, 3600), report)
	}
	days := float64(last-first) / 86_400_000
	if *short {
		for _, t := range e.Traders {
			fmt.Printf(" %7.1f", t.Score.Profit(t.Equity(e.Market)) / *budget * 1e4 / days)
		}
		fmt.Println()
		return
	}
	fmt.Printf("%.2f hours in %.1f s; premium fast %.1f slow %.1f bps\n", days*24, time.Since(start).Seconds(), e.Market.Fast, e.Market.Slow)
	fmt.Printf("%-12s %9s %8s %6s %6s | %8s %8s %8s %8s %8s %8s | %7s %6s %5s | %s\n", "", "bps/day", "turnover", "fills", "hedges", "capture", "premium", "price", "hedge", "fees", "funding", "actions", "HXMR$", "tol", "largest fall in USD")
	for i, t := range e.Traders {
		l := t.Ledger
		profit := t.Score.Profit(t.Equity(e.Market))
		if d := profit - l.Total(); d > 0.01 || d < -0.01 {
			log.Fatalf("%s: the ledger is off by %.4f", t.Name, d)
		}
		k := 1e4 / *budget / days
		b := t.Venue.Balance()
		fmt.Printf("%-12s %9.1f %8.1f %6d %6d | %8.2f %8.2f %8.2f %8.2f %8.2f %8.2f | %7.0f %6.0f %5.2f | %.2f %s\n", t.Name, profit*k, l.Volume / *budget / days, l.Fills, l.Hedges,
			l.Capture, l.Premium, l.Price, l.Hedge, l.Fees, l.Funding, float64(10000+int64(l.Volume)-t.Venue.Quota())/days, b.HXMR*e.Market.Worth(), t.Tolerance(), falls[i].usd, at(falls[i].at))
	}
	if w := e.CallTwin; w != nil {
		report := func(name string, w *engine.CallTwin) {
			i := slices.Index(e.Traders, w.Trader)
			alone := e.Main.Score.Profit(e.Main.Equity(e.Market))
			earned := w.Earned(e.Market)
			// Less what the Monero cost the person beyond the perp, at today's price.
			net := earned - *cost/1e4*w.XMR*e.Market.Price()
			books := w.Trader.Score.Profit(w.Trader.Equity(e.Market))
			fmt.Printf("%s alone %.1f with %.1f bps/day (books %.1f); calls %d followed %d XMR %.2f; earned %.2f net %.2f (on arrival %.2f) USD; largest fall %.0f alone %.0f\n", name,
				alone / *budget * 1e4 / days, (books+w.Premium-*cost/1e4*w.XMR*e.Market.Price()) / *budget * 1e4 / days, books / *budget * 1e4 / days,
				w.Call.Made, w.Followed, w.XMR, earned, net, w.Premium, falls[i].usd, falls[slices.Index(e.Traders, e.Main)].usd)
		}
		report("CALLS", w)
		if user != nil {
			report("USER", user)
			if proven == 0 {
				fmt.Println("USER never proven")
			} else {
				fmt.Printf("USER proven first %s, proven %.0f%% of the time since going live\n", at(proven), 100*float64(open)/float64(asked))
			}
		}
	}
}

// fall is how far an account was below its best moment, and when.
type fall struct {
	usd float64
	at  int64
}

func at(ms int64) string { return time.UnixMilli(ms).UTC().Format("01-02 15:04:05") }

func apply(p *strategy.Params, kv string) {
	k, v, ok := strings.Cut(kv, "=")
	if !ok {
		return
	}
	x, err := strconv.ParseFloat(v, 64)
	if err != nil {
		log.Fatal(err)
	}
	switch k {
	case "cap":
		p.Cap = x
	case "clip":
		p.Clip = x
	case "levels":
		p.Levels = int(x)
	case "step":
		p.Step = x
	case "edge":
		p.Edge = x
	case "skew":
		p.Skew = x
	case "give":
		p.Give = x
	case "band":
		p.Band = x
	case "tolin":
		p.TolIn = x
	case "tolout":
		p.TolOut = x
	default:
		log.Fatalf("unknown parameter %q", k)
	}
}
