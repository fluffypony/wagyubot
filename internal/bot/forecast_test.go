package bot

import (
	"math"
	"slices"
	"strings"
	"testing"
	"time"

	"github.com/fluffypony/wagyubot/internal/engine"
	"github.com/fluffypony/wagyubot/internal/hl"
	"github.com/fluffypony/wagyubot/internal/store"
)

// forecast looks at the forecasts or changes them.
func (r *rig) forecast(f func(now int64, x *forecasts)) {
	r.t.Helper()
	var now int64
	var x forecasts
	r.must(r.b.do(ctx, func() error {
		now, x = r.b.now(), r.b.mem.Forecasts
		x.Now = slices.Clone(x.Now)
		return nil
	}))
	f(now, &x) // not in the loop: a test that fails there would stop it
	r.must(r.b.do(ctx, func() error {
		r.b.mem.Forecasts = x
		return nil
	}))
}

// price tells the bot what Monero cost at a time, with an hour of funding before that.
func (r *rig) price(at int64, px, rate float64) *State {
	r.t.Helper()
	r.must(r.b.do(ctx, func() error {
		r.b.foresee(at, px, []hl.Funding{{Time: at - 1, Rate: hl.Num(rate)}})
		return nil
	}))
	return r.b.State()
}

func about(a, b float64) bool { return math.Abs(a-b) < 1e-9 }

func TestForecastOfTheAgent(t *testing.T) {
	r := run(t, exchange(t), t.TempDir())
	_, err := r.b.Forecast(ctx, engine.Agent, "fall", "Too early.", "")
	r.refused(err, "")
	r.until("orders", trading)
	for _, c := range []struct {
		who, expect, why, news, want string
	}{
		{engine.You, "fall", "x", "", "only the agent"},
		{engine.Agent, "down", "x", "", "rise or fall"},
		{engine.Agent, "fall", " \u200b", "", "say why"},
		{engine.Agent, "fall", "x", "nope", "no news item"},
	} {
		_, err := r.b.Forecast(ctx, c.who, c.expect, c.why, c.news)
		r.refused(err, c.want)
	}

	f, err := r.b.Forecast(ctx, engine.Agent, "fall", "HTX\u202e removes it.\n", "")
	if r.must(err); f.Side != -1 || f.From < 100 || f.Ends-f.Opens != day || f.Why != "HTX removes it." {
		t.Fatalf("%+v", f)
	}
	_, err = r.b.Forecast(ctx, engine.Agent, "rise", "x", "")
	r.refused(err, "still running")

	// A price from before it changes nothing. Then the price falls by a tenth, and a day
	// passes. Whoever expected that receives the funding.
	if s := r.price(f.Opens, 1, 0.5); s.Forecasts.Now[0] != f {
		t.Fatalf("%+v", s.Forecasts)
	}
	for at := f.Opens + hour; at < f.Ends; at += hour {
		s := r.price(at, f.From*0.9, 0.0001)
		if x := s.Forecasts; x.Agent.N != 0 || !about(x.Now[0].Gain, 0.1-costs+0.0001*float64((at-f.Opens)/hour)) || x.Now[0].To != f.From*0.9 {
			t.Fatalf("%+v", x)
		}
	}
	s := r.price(f.Ends+minute, f.From*0.95, 0.0001)
	if x := s.Forecasts; len(x.Now) != 0 || x.Agent.N != 1 || x.Agent.Right != 1 || !about(x.Agent.Mean, 0.05-costs+24*0.0001) || x.Agent.Skill || x.Last[0].Ends != f.Ends {
		t.Fatalf("%+v", x)
	}

	// One that is far too wrong ends at once.
	f, err = r.b.Forecast(ctx, engine.Agent, "rise", "The ban is off.", "")
	r.must(err)
	r.price(f.Opens+5*minute, f.From*0.93, 0)
	s = r.price(f.Opens+10*minute, f.From*0.92, 0)
	if x := s.Forecasts; len(x.Now) != 0 || x.Agent.N != 2 || x.Agent.Right != 1 || !about(x.Last[0].Gain, -0.08-costs) || x.Last[0].Ends != f.Opens+10*minute || len(x.Last) != 2 {
		t.Fatalf("%+v", x)
	}

	// Without prices for hours nobody knows what came of it.
	f, err = r.b.Forecast(ctx, engine.Agent, "rise", "x", "")
	r.must(err)
	r.price(f.Opens+blind, f.From*1.01, 0)
	if s = r.price(f.Opens+2*blind+1, f.From*2, 0); len(s.Forecasts.Now) != 0 || s.Forecasts.Agent.N != 2 {
		t.Fatalf("%+v", s.Forecasts)
	}
	l, err := r.b.Store().Journal(ctx, 0, store.Info, 1)
	if r.must(err); !strings.Contains(l[0].Text, "does not count: the prices after") {
		t.Fatal(l[0].Text)
	}
}

// The computer sleeps, or the bot does not run: the forecast ends when it should, at the
// price of that time.
func TestForecastWhileNobodyLooked(t *testing.T) {
	x := exchange(t)
	r := run(t, x, t.TempDir())
	r.until("orders", trading)
	f, err := r.b.Forecast(ctx, engine.Agent, "rise", "x", "")
	r.must(err)
	r.forecast(func(now int64, x *forecasts) {
		x.Now[0].From /= 1.05 // it has risen since
		x.Now[0].Ends = now + 3*hour
		f = x.Now[0]
	})
	r.stop()
	x.SetClock(4 * time.Hour)
	r = run(t, x, r.dir)
	s := r.until("the end", func(s *State) bool { return len(s.Forecasts.Last) == 1 })
	if y := s.Forecasts.Last[0]; len(s.Forecasts.Now) != 0 || s.Forecasts.Agent.Right != 1 || y.Ends != f.Ends || y.At < f.Ends || y.At > f.Ends+2*minute ||
		math.Abs(y.Paid+3*0.0000125) > 1e-9 || math.Abs(y.Gain-0.05) > 0.01 {
		t.Fatalf("%+v", s.Forecasts)
	}
}

func TestForecastOfTheRule(t *testing.T) {
	r := run(t, exchange(t), t.TempDir())
	r.until("orders", trading)
	notice := func(id string, age int64, removal bool) {
		r.t.Helper()
		r.must(r.b.React(ctx, []store.News{{ID: id, Time: r.b.now() - age, Tier: Official, Weight: Critical, Source: "HTX", Title: "HTX to Delist XMR", Removal: removal}}))
	}
	notice("press", minute, false)
	notice("late", 3*hour, true)
	if now := r.b.State().Forecasts.Now; len(now) != 0 {
		t.Errorf("a forecast without evidence: %+v", now)
	}

	notice("a", 5*minute, true)
	notice("b", minute, true) // the second exchange changes nothing
	var f Forecast
	r.forecast(func(now int64, x *forecasts) {
		if len(x.Now) != 1 {
			t.Fatalf("%+v", x.Now)
		}
		if f = x.Now[0]; f.Side != -1 || f.News != "a" || f.From != 0 || math.Abs(float64(f.Opens-now-25*minute)) > 5*second || f.Ends-f.Opens != day {
			t.Fatalf("%+v", f)
		}
	})
	if s := r.price(f.Opens-minute, 400, 0.5); s.Forecasts.Now[0] != f {
		t.Fatalf("too early: %+v", s.Forecasts)
	}
	// Its time has come, but the price is not there yet. Who judges now may know it already.
	r.forecast(func(now int64, x *forecasts) { x.Now[0].Opens = now - minute })
	_, err := r.b.Judge(ctx, engine.Agent, "a", Harmless, "It is about another coin.")
	r.must(err)
	r.forecast(func(now int64, x *forecasts) {
		if len(x.Now) != 1 {
			t.Fatalf("somebody chose what counts: %+v", x)
		}
		x.Now[0].Opens = f.Opens
	})
	s := r.price(f.Opens+minute, 390, 0.5) // funding from before the beginning
	if y := s.Forecasts.Now[0]; y.From != 390 || y.Paid != 0 || y.Gain != -costs {
		t.Fatalf("%+v", y)
	}
	// It counts now, so nobody can choose its end, whatever they say about the news.
	r.price(f.Opens+6*minute, 390*0.95, 0)
	for _, who := range []string{engine.Agent, engine.You} {
		_, err := r.b.Judge(ctx, who, "a", Harmless, "It is about another coin.")
		r.must(err)
	}
	if x := r.b.State().Forecasts; len(x.Now) != 1 || x.Rule.N != 0 || !about(x.Now[0].Gain, 0.05-costs) {
		t.Fatalf("%+v", x)
	}
	for at := f.Opens + hour; at <= f.Ends; at += hour {
		s = r.price(at, 390*1.0201, 0)
	}
	if x := s.Forecasts; len(x.Now) != 0 || x.Rule.N != 1 || x.Rule.Right != 0 || !about(x.Rule.Mean, -0.0201-costs) || x.Agent.N != 0 {
		t.Fatalf("%+v", x)
	}

	// Seen late, it waits ten minutes all the same. Judged before that, it never counts.
	notice("c", 100*minute, true)
	r.forecast(func(now int64, x *forecasts) {
		if len(x.Now) != 1 || math.Abs(float64(x.Now[0].Opens-now-10*minute)) > 5*second {
			t.Fatalf("%+v", x.Now)
		}
	})
	_, err = r.b.Judge(ctx, engine.Agent, "c", Harmless, "")
	r.must(err)
	if x := r.b.State().Forecasts; len(x.Now) != 0 || x.Rule.N != 1 {
		t.Fatalf("%+v", x)
	}
	l, err := r.b.Store().Journal(ctx, 0, store.Info, 30)
	r.must(err)
	var all []string
	for _, e := range l {
		all = append(all, e.Who+": "+e.Text)
	}
	for _, want := range []string{"news: Forecast: Monero falls after such a notice.", "news: The forecast that Monero falls counts from " + clock(f.Opens+minute) + " on, from $390.00.",
		"news: The forecast that Monero falls ended on " + stamp(f.Ends) + ". Its time was over. Monero had moved +2.0%, which makes -2.2% after costs.",
		"news: The forecast that Monero falls does not count: the news behind it was judged harmless."} {
		if !strings.Contains(strings.Join(all, "\n"), want) {
			t.Errorf("no %q in\n%s", want, strings.Join(all, "\n"))
		}
	}
}

func TestSkillIsMoreThanLuck(t *testing.T) {
	of := func(gains ...float64) Record {
		var x tally
		for i := range 40 {
			x.add(gains[i%len(gains)])
		}
		return x.record()
	}
	if r := (tally{}).record(); r != (Record{}) {
		t.Error(r)
	}
	if r := of(0.05, -0.04); r.Skill || r.N != 40 || r.Right != 20 || math.Abs(r.Mean-0.005) > 1e-9 { // 0.7 standard errors
		t.Errorf("%+v", r)
	}
	if r := of(0.05, 0.05, -0.05); r.Skill || r.Mean < 0.017 { // 2.3
		t.Errorf("%+v", r)
	}
	if r := of(0.05, 0.05, 0.05, -0.04); !r.Skill {
		t.Errorf("%+v", r)
	}
	var few tally
	for range enough - 1 {
		few.add(0.05)
	}
	if few.record().Skill {
		t.Error("too few")
	}
	if few.add(0.05); !few.record().Skill {
		t.Error("always right")
	}
	for want, r := range map[string]Record{
		"none is over yet.": {},
		"3 over, 1 of them right, -0.6% each after costs. That can still be luck.":   {N: 3, Right: 1, Mean: -0.006},
		"30 over, 21 of them right, +2.0% each after costs. That is more than luck.": {N: 30, Right: 21, Mean: 0.02, Skill: true},
	} {
		if s := r.String(); s != want {
			t.Errorf("%q, want %q", s, want)
		}
	}
}
