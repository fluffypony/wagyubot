package bot

import (
	"context"
	"fmt"
	"maps"
	"slices"
	"strings"
	"time"

	"github.com/fluffypony/wagyubot/internal/engine"
	"github.com/fluffypony/wagyubot/internal/store"
)

// News can only make the bot careful. A study of 18 events that moved Monero showed
// no profit in trading on them, neither with the news nor against it, but the worst
// ones moved the price by ten percent within a minute.

// Weights of news.
const (
	Noise    = 0
	Worth    = 1 // worth knowing
	Serious  = 2
	Critical = 3
)

// Tiers of sources.
const (
	Official = 1
	Press    = 2
	Rumour   = 3
)

// reactions says what an item does from a setting on. A later row wins.
var reactions = []struct {
	from         string
	tier, weight int
	kind         string
	minutes      int64
}{
	{"guard", Official, Critical, KindPause, 60},
	{"guard", Press, Critical, KindNoBuying, 60},
	{"balanced", Official, Serious, KindNoBuying, 120},
	{"balanced", Press, Serious, KindCareful, 60},
	{"balanced", Rumour, Critical, KindCareful, 30},
	{"fast", Press, Critical, KindPause, 60},
	{"fast", Official, Worth, KindCareful, 30},
	{"fast", Press, Worth, KindCareful, 30},
	{"fast", Rumour, Serious, KindCareful, 30},
}

func reaction(setting string, tier, weight int) (kind string, minutes int64) {
	at := slices.Index(engine.NewsLevels, setting)
	for _, r := range reactions {
		if r.tier == tier && r.weight == weight && at >= slices.Index(engine.NewsLevels, r.from) {
			kind, minutes = r.kind, r.minutes
		}
	}
	return kind, minutes
}

const (
	// oldNews does nothing: whoever was going to act on it has done so.
	oldNews = 3 * hour
	// skew is how far ahead of the exchange's clock the time of an item may be.
	skew = 5 * minute
	// sameNews is how long a second report of the same kind of event does nothing, unless
	// it calls for more.
	sameNews = 6 * hour
)

// React stores news and acts on them.
func (b *Bot) React(ctx context.Context, items []store.News) error {
	return b.do(ctx, func() error {
		now := b.now()
		for _, n := range items {
			n.Title = Plain(n.Title, 200)
			n.Seen = now
			// A time that cannot be true counts as none.
			if n.Time > now+skew {
				n.Time, n.Undated = now, true
			}
			kind, minutes := reaction(b.mem.Controls.News, n.Tier, n.Weight)
			switch {
			case kind == "" || n.Undated || now-n.Time > oldNews || b.blocked[n.ID]:
			case n.Tier != Official && b.mem.NewsTime.used(now) >= maxHeld:
			case b.answered(now, n, kind):
				n.Did = "Nothing more: the bot reacted to this already."
			default:
				until := now + minutes*minute
				b.hold(engine.News, kind, until, subject(n), n.ID)
				b.e.Holds[len(b.e.Holds)-1].Firm = n.Tier == Official
				b.mem.Stories[n.Kind+" "+kind] = story{At: now, Tier: n.Tier, News: n.ID}
				n.Did = fmt.Sprintf("%s for %d minutes.", doing[kind], minutes)
				b.note(store.Notice, engine.News, "news", subject(n)+". "+n.Did)
			}
			b.store.AddNews(n)
			b.removes(now, n)
			if n.Weight >= Serious && !n.Undated && now-n.Time <= oldNews {
				b.wake("A news item needs your judgement.")
			}
		}
		return nil
	})
}

// Silent notes that a news source has not answered since a time or, with the zero time,
// that it answers again.
func (b *Bot) Silent(ctx context.Context, source string, since time.Time) error {
	return b.do(ctx, func() error {
		b.silent = slices.DeleteFunc(b.silent, func(s Silent) bool { return s.Source == source })
		if !since.IsZero() {
			b.silent = append(b.silent, Silent{Source: source, Since: since.UnixMilli()})
		}
		return nil
	})
}

// subject names an item in the bot's own lines. AI agents read these, and anybody can
// write a rumour, so its text stays in the list of news.
func subject(n store.News) string {
	if n.Tier >= Rumour {
		return "A rumour (" + n.Source + ")"
	}
	return n.Source + ": " + n.Title
}

// Since says what Monero did after a news item, or "" when the bot did not see that.
func Since(n store.News, now int64) string {
	var s []string
	for _, x := range []struct {
		move  *float64
		after int64
		name  string
	}{{n.Hour, hour, "in an hour"}, {n.Day, day, "in a day"}} {
		if x.move == nil {
			continue
		}
		if now-n.Time < x.after {
			x.name = "so far"
		}
		s = append(s, fmt.Sprintf("%+.1f%% %s", 100**x.move, x.name))
	}
	return strings.Join(s, ", ")
}

// story is an event that the bot reacted to.
type story struct {
	At   int64  `json:"at"`
	Tier int    `json:"tier"` // of the source that told us
	News string `json:"news"` // the item
}

// stronger lists the reactions, the weakest first.
var stronger = []string{KindCareful, KindNoBuying, KindPause}

// answered says whether the bot reacted to such an event a short while ago, at least
// as strongly as it would now, and because of a source that is as good as this one. A
// rumour must not cover the official report.
func (b *Bot) answered(now int64, n store.News, kind string) bool {
	if b.mem.Stories == nil {
		b.mem.Stories = map[string]story{}
	}
	maps.DeleteFunc(b.mem.Stories, func(_ string, s story) bool { return now-s.At > sameNews })
	return slices.ContainsFunc(stronger[slices.Index(stronger, kind):], func(k string) bool {
		s, ok := b.mem.Stories[n.Kind+" "+k]
		return ok && s.Tier <= n.Tier
	})
}

// dismiss makes an item count for nothing any more. The next report of such an event
// is news again: a second source may be right where the first was wrong.
func (b *Bot) dismiss(id string) {
	b.blocked[id] = true
	maps.DeleteFunc(b.mem.Stories, func(_ string, s story) bool { return s.News == id })
}

// inForce says what a hold does, and until when.
func inForce(h engine.Hold) string {
	what := map[string]string{KindCareful: "trades carefully", KindNoBuying: "buys no HXMR", KindPause: "places no orders"}[h.Kind]
	return what + " until " + stamp(h.Until)
}

// Verdicts on a news item.
const (
	Harmless = "harmless" // old, wrong, or without effect on HXMR and Monero
	Real     = "real"
	Unsure   = "unsure"
)

// Judge records what somebody thinks of a news item. "harmless" ends the holds that the
// item caused. "real" keeps the bot careful for four hours, which count as a hold of
// whoever judges. The item's own hold ends when it would have.
func (b *Bot) Judge(ctx context.Context, who, id, verdict, note string) (result string, err error) {
	err = b.change(ctx, func() error {
		item, err := b.store.NewsItem(ctx, id)
		if err != nil {
			return err
		}
		if verdict != Harmless && verdict != Real && verdict != Unsure {
			return fmt.Errorf("the verdict must be %s, %s or %s", Harmless, Real, Unsure)
		}
		now := b.now()
		var own engine.Hold // the item's own hold, when it stays
		n := len(b.e.Holds)
		b.e.Holds = slices.DeleteFunc(b.e.Holds, func(h engine.Hold) bool {
			switch {
			case h.News != id || verdict == Unsure:
				return false
			case h.From != engine.News: // from an earlier verdict
				return h.From == who || who == engine.You
			case verdict == Real || h.Firm && who != engine.You:
				own = h
				return false
			}
			return true
		})
		ended := n - len(b.e.Holds)
		switch verdict {
		case Harmless:
			b.dismiss(id)
			b.forget(id)
			switch {
			case own.ID != 0:
				result = "Noted. It comes from an official source, so only the user can end its hold early: the bot " + inForce(own) + ". Report it if the user should do that."
			case ended == 0:
				result = "Noted. This item does not hold the bot back."
			case len(b.e.Holds) > 0:
				result = "Noted. This item no longer holds the bot back, but something else still does."
			default:
				result = "Noted. The bot trades normally again."
			}
		case Real:
			length := int64(4 * hour)
			if who == engine.Agent {
				length = min(length, b.allowance(now))
			}
			if length < minute {
				result = "Noted. Your time for holding the bot back is used up for now, so nothing changes. Report it if the user should stop the bot."
			} else {
				result = "Noted. The bot " + inForce(b.hold(who, KindCareful, now+length, "Judged real: "+subject(item), id)) + "."
			}
			if own.ID != 0 {
				result += " The item's own hold goes on: the bot " + inForce(own) + "."
			}
		case Unsure:
			result = "Noted. Nothing changes."
		}
		note = Plain(note, 300)
		b.store.Judge(id, verdict, note)
		b.note(store.Info, who, "news", fmt.Sprintf("Judged as %s: %s. %s", verdict, subject(item), note))
		b.save()
		return nil
	})
	return result, err
}
