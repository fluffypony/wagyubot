package bot

import (
	"context"
	"errors"
	"fmt"
	"slices"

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
			kind, minutes := reaction(b.mem.Controls.News, n.Tier, n.Weight)
			switch {
			case kind == "" || now-n.Time > oldNews || n.Time > now+hour || b.blocked[n.ID]:
			case n.Tier != Official && b.mem.NewsTime.used(now) >= maxHeld:
			case b.answered(now, n.Kind, kind):
				n.Did = "Nothing more: the bot reacted to this already."
			default:
				until := now + minutes*minute
				b.hold(engine.News, kind, until, subject(n), n.ID)
				b.e.Holds[len(b.e.Holds)-1].Firm = n.Tier == Official
				b.mem.Stories[n.Kind+" "+kind] = now
				n.Did = fmt.Sprintf("%s for %d minutes.", doing[kind], minutes)
				b.note(store.Notice, engine.News, "news", subject(n)+". "+n.Did)
			}
			b.store.AddNews(n)
			if n.Weight >= Serious && now-n.Time <= oldNews {
				b.wake("A news item needs your judgement.")
			}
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

// stronger lists the reactions, the weakest first.
var stronger = []string{KindCareful, KindNoBuying, KindPause}

// answered says whether the bot reacted to such an event a short while ago, and at
// least as strongly as it would now. A rumour must not cover the official report.
func (b *Bot) answered(now int64, event, kind string) bool {
	if b.mem.Stories == nil {
		b.mem.Stories = map[string]int64{}
	}
	for k, t := range b.mem.Stories {
		if now-t > sameNews {
			delete(b.mem.Stories, k)
		}
	}
	for _, k := range stronger[slices.Index(stronger, kind):] {
		if b.mem.Stories[event+" "+k] != 0 {
			return true
		}
	}
	return false
}

// Verdicts on a news item.
const (
	Harmless = "harmless" // old, wrong, or without effect on HXMR and Monero
	Real     = "real"
	Unsure   = "unsure"
)

// Judge records what somebody thinks of a news item. "harmless" ends the hold that
// the item caused; "real" makes it last for four hours from now.
func (b *Bot) Judge(ctx context.Context, who, id, verdict, note string) (result string, err error) {
	err = b.change(ctx, func() error {
		n, err := b.store.NewsItem(ctx, id)
		if err != nil {
			return err
		}
		now := b.now()
		i := slices.IndexFunc(b.e.Holds, func(h engine.Hold) bool { return h.News == id })
		switch verdict {
		case Harmless:
			switch {
			case i < 0:
				result = "Noted. This item does not hold the bot back."
			case b.e.Holds[i].Firm && who != engine.You:
				return errors.New("this comes from an official source; only a person can end its hold early")
			default:
				b.e.Holds = slices.Delete(b.e.Holds, i, i+1)
				result = "Noted. The bot trades normally again."
			}
			b.blocked[id] = true
		case Real:
			result = "Noted."
			if i >= 0 {
				h := &b.e.Holds[i]
				h.Until = max(h.Until, now+4*hour)
				result = "Noted. The bot stays careful for four more hours."
			}
		case Unsure:
			result = "Noted. Nothing changes."
		default:
			return fmt.Errorf("the verdict must be %s, %s or %s", Harmless, Real, Unsure)
		}
		note = Plain(note, 300)
		b.store.Judge(id, verdict, note)
		b.note(store.Info, who, "news", fmt.Sprintf("Judged as %s: %s. %s", verdict, subject(n), note))
		b.save()
		return nil
	})
	return result, err
}
