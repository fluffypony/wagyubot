package bot

import (
	"cmp"
	"context"
	"fmt"
	"log/slog"
	"maps"
	"slices"
	"strings"

	"github.com/fluffypony/wagyubot/internal/engine"
	"github.com/fluffypony/wagyubot/internal/store"
)

// One rogue article, one source that somebody took over or one paid text must not move
// the user's money. So the bot acts on news only when two publishers report the same
// kind of event within six hours, and the event is as grave as the second gravest of
// them says. All of it is decided here, from the reports that are stored, so that a
// restart changes nothing.

// The kinds of events that count for more than their names. The rules of the reader say
// which kind an item reports.
const (
	Delisting    = "delisting"
	WagyuTrouble = "wagyu_trouble"
	HXMRDoubt    = "hxmr_doubt"
)

const (
	// together is how far apart the reports of two publishers may be.
	together = 6 * hour
	// oldNews does nothing: whoever was going to act on it has done so. The newer of the
	// two reports must be younger.
	oldNews = 3 * hour
	// sameExit is how long an exchange's delisting of Monero is one event: it leaves
	// once, and articles follow for weeks.
	sameExit = 14 * day
)

// What the user reads about an event.
const (
	waiting  = "Waits for a second publisher."
	lapsed   = "No second publisher within six hours."
	tooOld   = "Two publishers, but too old to act on."
	rumoured = "A rumour: it changes nothing."
	noTime   = "It gives no time, so it does not count."
	copied   = "The same words as another publisher's, so one report. Waits for a second."
)

// reactions says what an event does from a setting on, by how grave two publishers make it.
var reactions = []struct {
	from    string
	weight  int
	kind    string
	minutes int64
}{
	{"guard", Critical, KindPause, 60},
	{"balanced", Serious, KindNoBuying, 60},
	{"fast", Worth, KindCareful, 30},
}

func reaction(setting string, weight int) (kind string, minutes int64) {
	at := slices.Index(engine.NewsLevels, setting)
	for _, r := range reactions {
		if r.weight == weight && at >= slices.Index(engine.NewsLevels, r.from) {
			kind, minutes = r.kind, r.minutes
		}
	}
	return kind, minutes
}

// what names the kind of event of an item, and for a delisting the exchange: one that no
// text names matches only another that is not named. Trouble at Wagyu and doubt about
// HXMR are one matter, the same wrapped Monero.
func what(n store.News) string {
	switch n.Kind {
	case Delisting:
		return n.Kind + " " + n.Venue
	case WagyuTrouble:
		return HXMRDoubt
	}
	return n.Kind
}

// memory is for how long the bot knows that it answered an event of this kind.
func memoryOf(what string) int64 {
	if venue, ok := strings.CutPrefix(what, Delisting+" "); ok && venue != "" {
		return sameExit
	}
	return together
}

// heard is an event that the bot answered or told the user of. It answers it once, and
// once more when two publishers make it graver.
type heard struct {
	Event string `json:"event"`
	At    int64  `json:"at"`
	Grade int    `json:"grade"` // what it answered, or 0
	Told  bool   `json:"told"`  // the user has heard of it
}

// React stores news and does what their events call for.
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
			if n.Publisher != "" && n.Kind != "" && n.Weight > Noise {
				if err := b.count(now, &n); err != nil {
					slog.Error("cannot read the reports", "err", err)
				}
			}
			b.store.AddNews(n)
			b.removes(now, n)
			// A rumour alone is no reason to start an agent.
			if n.Weight >= Serious && n.Tier != Rumour && !n.Undated && now-n.Time <= oldNews {
				b.wake("A news item needs your judgement.")
			}
		}
		b.save()
		return nil
	})
}

// count adds the report of an item to its event and does what two publishers together
// call for. It runs in the loop.
func (b *Bot) count(now int64, n *store.News) error {
	key := what(*n)
	if b.mem.Events == nil {
		b.mem.Events = map[string]heard{}
	}
	maps.DeleteFunc(b.mem.Events, func(k string, h heard) bool { return now-h.At > memoryOf(k) })
	// The other report may be up to six hours older than one that is three hours old.
	past, err := b.store.Reports(b.ctx, key, now-max(memoryOf(key), together+oldNews))
	if err != nil {
		return err
	}

	r := store.Report{ID: n.ID, Event: n.ID, What: key, Publisher: n.Publisher, Tier: n.Tier, Words: n.Words, Time: n.Time, Seen: now, Weight: n.Weight}
	if n.Undated {
		r.Time = 0
	}
	// Text that another publisher carries word for word is one witness. A rumour that
	// repeats a headline takes nothing from the publisher that wrote it.
	sameText := r.Words != "" && slices.ContainsFunc(past, func(p store.Report) bool {
		return p.Publisher != r.Publisher && p.Tier != Rumour && p.Words == r.Words
	})
	r.Witness = r.Tier != Rumour && r.Time != 0 && !sameText
	// A report belongs to the event that the bot answered, or else to that of another
	// report of its time. At the first look the news of weeks arrive together.
	h := b.mem.Events[key]
	written := func(at, seen int64) int64 {
		if at == 0 {
			return seen
		}
		return at
	}
	near := func(at int64) bool {
		mine := written(r.Time, r.Seen)
		return max(at, mine)-min(at, mine) <= memoryOf(key)
	}
	if h.Event != "" && near(h.At) {
		r.Event = h.Event
	} else {
		for _, p := range slices.Backward(past) {
			if near(written(p.Time, p.Seen)) {
				r.Event = p.Event
				break
			}
		}
	}
	b.store.AddReport(r)

	// grade is how grave this report and one of another publisher make the event now,
	// and ever how grave they would make it if it were not too old.
	grade, ever, partner := 0, 0, ""
	newest, witnessed, press := int64(0), r.Witness, r.Tier != Rumour
	if r.Witness {
		newest = r.Time
	}
	for _, p := range past {
		if p.Event == r.Event {
			press = press || p.Tier != Rumour
			if p.Witness {
				witnessed, newest = true, max(newest, p.Time)
			}
		}
		if !r.Witness || !p.Witness || p.Publisher == r.Publisher || max(p.Time, r.Time)-min(p.Time, r.Time) > together {
			continue
		}
		g := min(p.Weight, r.Weight)
		ever = max(ever, g)
		if max(p.Time, r.Time) >= now-oldNews && g > grade {
			grade, partner = g, p.Publisher
		}
	}

	event, err := b.store.Event(b.ctx, r.Event)
	if err != nil {
		return err
	}
	switch {
	case grade > 0:
		b.confirmed(now, n, &event, h, key, grade, partner)
	case event.Grade > 0:
		// It is confirmed already, and this report changes nothing.
	case ever > 0:
		event.Status, event.Until = tooOld, 0
	case witnessed:
		event.Status, event.Until = waiting, newest+together
		if sameText {
			event.Status = copied
		}
		if newest+together < now {
			event.Status, event.Until = lapsed, 0
		}
	case !press:
		event.Status, event.Until = rumoured, 0
	case n.Undated:
		event.Status, event.Until = noTime, 0
	case sameText:
		event.Status, event.Until = copied, 0
	}
	b.store.SetEvent(event)

	// A grave report from one publisher does nothing by itself, but a person should look.
	if grade == 0 && r.Witness && n.Weight >= Serious && now-r.Time <= oldNews && !h.Told {
		h.Event, h.At, h.Told = r.Event, now, true
		b.mem.Events[key] = h
		b.note(store.Urgent, engine.News, "news", "One publisher reports it, and the bot waits for a second one before it acts. "+subject(*n))
	}
	return nil
}

// confirmed answers an event that two publishers report.
func (b *Bot) confirmed(now int64, n *store.News, event *store.Event, h heard, key string, grade int, partner string) {
	event.Grade, event.Until = max(event.Grade, grade), 0
	kind, minutes := reaction(b.mem.Controls.News, grade)
	switch {
	case h.Grade >= grade:
		n.Did = "Nothing more: the bot reacted to this event already."
	case kind == "":
		if h.Grade == 0 {
			event.Status = "Confirmed. At your setting it changes nothing."
		}
	case b.mem.NewsTime.used(now) >= maxHeld:
		event.Status = fmt.Sprintf("Confirmed. News has held the bot back for %d of the last 24 hours, so it changes nothing more.", maxHeld/60)
	default:
		why := fmt.Sprintf("%s and %s report it. %s", partner, n.Publisher, subject(*n))
		b.hold(engine.News, kind, now+minutes*minute, why, n.ID)
		n.Did = fmt.Sprintf("%s for %d minutes.", doing[kind], minutes)
		event.Status = "Confirmed. " + n.Did
		level := store.Notice
		if !h.Told && grade >= Serious {
			level = store.Urgent
		}
		b.note(level, engine.News, "news", why+". "+n.Did)
		b.mem.Events[key] = heard{Event: event.ID, At: now, Grade: grade, Told: true}
	}
}

// holdsOf returns the holds that the news caused for an item or for its event. A hold of
// version 0.10.0 belongs to an item without an event.
func (b *Bot) holdsOf(id string) (out []engine.Hold, err error) {
	item, err := b.store.Report(b.ctx, id)
	if err != nil {
		return nil, err
	}
	for _, h := range b.e.Holds {
		if h.From != engine.News {
			continue
		}
		same := h.News == id
		if !same && item.Event != "" {
			r, err := b.store.Report(b.ctx, h.News)
			if err != nil {
				return nil, err
			}
			same = r.Event == item.Event
		}
		if same {
			out = append(out, h)
		}
	}
	return out, nil
}

// disown makes a report that the user judged harmless count for its publisher no more.
func (b *Bot) disown(id string) error {
	r, err := b.store.Report(b.ctx, id)
	if err != nil || r.ID == "" {
		return err
	}
	b.store.Disown(id)
	event, err := b.store.Event(b.ctx, r.Event)
	if err != nil {
		return err
	}
	event.Status, event.Until = "You judged it harmless.", 0
	b.store.SetEvent(event)
	return nil
}

// ByEvent puts the reports of one event together, at the place of the first of them in l.
// In each group the one that speaks for the event comes first: an official report before
// the press before a rumour, and of those the earliest. An item that reports no event is
// a group of its own.
func ByEvent(l []store.News) [][]store.News {
	var out [][]store.News
	at := map[string]int{}
	for _, n := range l {
		if i, ok := at[n.Event]; ok {
			out[i] = append(out[i], n)
			continue
		}
		if n.Event != "" {
			at[n.Event] = len(out)
		}
		out = append(out, []store.News{n})
	}
	for _, g := range out {
		slices.SortStableFunc(g, func(a, b store.News) int { return cmp.Or(cmp.Compare(a.Tier, b.Tier), cmp.Compare(a.Time, b.Time)) })
	}
	return out
}

// Publishers names who reports an event, in the order of the group.
func Publishers(g []store.News) string {
	var names []string
	for _, n := range g {
		if name := cmp.Or(n.Publisher, n.Source); !slices.Contains(names, name) {
			names = append(names, name)
		}
	}
	return strings.Join(names, ", ")
}
