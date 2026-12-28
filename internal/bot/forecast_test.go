package bot

import (
	"math"
	"strings"
	"testing"

	"github.com/fluffypony/wagyubot/internal/engine"
	"github.com/fluffypony/wagyubot/internal/store"
)

// change does something to the forecasts, as if time had passed or the price had moved.
func (r *rig) forecast(f func(now int64, x *forecasts)) {
	r.t.Helper()
	r.must(r.b.do(ctx, func() error {
		f(r.b.now(), &r.b.mem.Forecasts)
		return nil
	}))
}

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

	// The price falls by a tenth, and a day passes.
	r.forecast(func(now int64, x *forecasts) { x.Now[0].From /= 0.9 })
	s := r.until("the gain", func(s *State) bool { return len(s.Forecasts.Now) == 1 && s.Forecasts.Now[0].Gain > 0.09 })
	if s.Forecasts.Agent.N != 0 {
		t.Fatalf("it is not over: %+v", s.Forecasts)
	}
	r.forecast(func(now int64, x *forecasts) { x.Now[0].Ends = now })
	s = r.until("the end", func(s *State) bool { return len(s.Forecasts.Last) == 1 })
	if a := s.Forecasts.Agent; a.N != 1 || a.Right != 1 || math.Abs(a.Mean-0.0985) > 0.01 || a.Skill || len(s.Forecasts.Now) != 0 {
		t.Fatalf("%+v", s.Forecasts)
	}

	// One that is far too wrong ends at once.
	_, err = r.b.Forecast(ctx, engine.Agent, "rise", "The ban is off.", "")
	r.must(err)
	r.forecast(func(now int64, x *forecasts) { x.Now[0].From /= 0.9 })
	s = r.until("the end", func(s *State) bool { return len(s.Forecasts.Last) == 2 })
	if a := s.Forecasts.Agent; a.N != 2 || a.Right != 1 || s.Forecasts.Last[0].Gain > -0.09 || s.Forecasts.Last[0].Side != 1 {
		t.Fatalf("%+v", s.Forecasts)
	}
	_, err = r.b.Forecast(ctx, engine.Agent, "rise", "x", "")
	r.must(err)

	// A restart forgets nothing.
	r.stop()
	r = run(t, r.x, r.dir)
	s = r.until("the market", func(s *State) bool { return s.Market.Ready })
	if f := s.Forecasts; f.Agent.N != 2 || len(f.Now) != 1 || len(f.Last) != 2 {
		t.Fatalf("%+v", f)
	}
	r.forecast(func(now int64, x *forecasts) { x.Now[0].Ends = now })
	r.until("the end", func(s *State) bool { return s.Forecasts.Agent.N == 3 })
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
	r.forecast(func(_ int64, x *forecasts) {
		if len(x.Now) != 0 {
			t.Errorf("a forecast without evidence: %+v", x.Now)
		}
	})

	notice("a", 5*minute, true)
	notice("b", minute, true) // the second exchange changes nothing
	r.forecast(func(now int64, x *forecasts) {
		if len(x.Now) != 1 || x.Now[0].Side != -1 || x.Now[0].News != "a" || x.Now[0].From != 0 ||
			math.Abs(float64(x.Now[0].Opens-now-25*minute)) > 5*second || x.Now[0].Ends-x.Now[0].Opens != day {
			t.Fatalf("%+v", x.Now)
		}
		x.Now[0].Opens = now
	})
	r.until("the beginning", func(s *State) bool { return len(s.Forecasts.Now) == 1 && s.Forecasts.Now[0].From > 0 })
	r.forecast(func(now int64, x *forecasts) { x.Now[0].From /= 0.95 })
	r.until("the gain", func(s *State) bool { return s.Forecasts.Now[0].Gain > 0.04 })
	// Whoever finds that the notice says nothing of the kind ends the forecast.
	_, err := r.b.Judge(ctx, engine.Agent, "a", Harmless, "It is about another coin.")
	r.must(err)
	s := r.until("the end", func(s *State) bool { return len(s.Forecasts.Now) == 0 })
	if f := s.Forecasts; f.Rule.N != 1 || f.Rule.Right != 1 || f.Agent.N != 0 {
		t.Fatalf("%+v", f)
	}

	// Seen late, it waits ten minutes all the same. Judged before that, it never counts.
	notice("c", 100*minute, true)
	r.forecast(func(now int64, x *forecasts) {
		if len(x.Now) != 1 || math.Abs(float64(x.Now[0].Opens-now-10*minute)) > 5*second {
			t.Fatalf("%+v", x.Now)
		}
	})
	_, err = r.b.Judge(ctx, engine.You, "c", Harmless, "")
	r.must(err)
	notice("d", minute, true)
	r.forecast(func(now int64, x *forecasts) { // the computer slept
		if len(x.Now) != 1 || x.Now[0].News != "d" {
			t.Fatalf("%+v", x.Now)
		}
		x.Now[0].Opens = now - 2*hour
	})
	s = r.until("the end", func(s *State) bool { return len(s.Forecasts.Now) == 0 })
	if s.Forecasts.Rule.N != 1 {
		t.Fatalf("%+v", s.Forecasts)
	}
	l, err := r.b.Store().Journal(ctx, 0, store.Info, 30)
	r.must(err)
	var all []string
	for _, e := range l {
		all = append(all, e.Who+": "+e.Text)
	}
	for _, want := range []string{"news: Forecast: Monero falls after such a notice.", "news: The forecast that Monero falls counts from now on",
		"judged harmless. Monero moved -", "did not see the price in time"} {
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
