package bot

import (
	"context"
	"fmt"
	"slices"
	"strings"
	"time"

	"github.com/fluffypony/wagyubot/internal/core"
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

// skew is how far ahead of the exchange's clock the time of an item may be.
const skew = 5 * minute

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

// subject names an item in the bot's own lines. AI agents read these, so a headline stands
// in quotation marks, which it cannot leave: what is in them is somebody else's words. And
// anybody can write a rumour, so its text stays in the list of news.
func subject(n store.News) string {
	if n.Tier >= Rumour {
		return "A rumour (" + n.Source + ")"
	}
	return n.Source + `: "` + quoted.Replace(n.Title) + `"`
}

// quoted keeps a headline from ending its own quotation.
var quoted = strings.NewReplacer(`"`, "'", "“", "'", "”", "'")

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

// Judge records what somebody thinks of a news item. Only a person ends the hold that the
// news caused: whoever writes an article must not be able to talk an agent out of it. So an
// agent's "harmless" is noted for the user and takes nothing back. "real" keeps the bot
// careful for four hours, which count as a hold of whoever judges.
func (b *Bot) Judge(ctx context.Context, who, id, verdict, note string) (result string, err error) {
	err = b.change(ctx, func() error {
		item, err := b.store.NewsItem(ctx, id)
		if err != nil {
			return err
		}
		if verdict != Harmless && verdict != Real && verdict != Unsure {
			return fmt.Errorf("the verdict must be %s, %s or %s", Harmless, Real, Unsure)
		}
		news, err := b.holdsOf(id)
		if err != nil {
			return err
		}
		now := b.now()
		// What somebody said before about this item, the new verdict replaces.
		before := len(b.e.Holds)
		if verdict != Unsure {
			b.e.Holds = slices.DeleteFunc(b.e.Holds, func(h engine.Hold) bool {
				return h.News == id && h.From != engine.News && (h.From == who || who == engine.You)
			})
		}
		switch verdict {
		case Harmless:
			// Only a person ends what the news caused.
			if who == engine.You {
				b.e.Holds = slices.DeleteFunc(b.e.Holds, func(h engine.Hold) bool {
					return slices.ContainsFunc(news, func(x engine.Hold) bool { return x.ID == h.ID })
				})
			}
			ended := before - len(b.e.Holds)
			b.forget(id)
			if who == engine.You {
				news = nil
			}
			r, err := b.store.Report(b.ctx, id)
			if err != nil {
				return err
			}
			switch {
			case len(news) > 0:
				result = "Noted, and the user sees it. It ends no hold and the report still counts. Only the user can end this hold early: the bot " + inForce(news[0]) + ". Report it if the user should do that."
			case ended > 0 && len(b.e.Holds) > 0:
				result = "Noted. That hold has ended, but something else still holds the bot back."
			case ended > 0:
				result = "Noted. The bot trades normally again."
			case r.Witness:
				result = "Noted. The report still counts: a second publisher can still confirm it."
			default:
				result = "Noted. This item does not hold the bot back."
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
			if len(news) > 0 {
				result += " The hold for this event goes on: the bot " + inForce(news[0]) + "."
			}
		case Unsure:
			result = "Noted. Nothing changes."
		}
		note = core.Plain(note, 300)
		b.store.Judge(id, verdict, note)
		b.note(store.Info, who, "news", fmt.Sprintf("Judged as %s: %s. %s", verdict, subject(item), note))
		b.save()
		return nil
	})
	return result, err
}
