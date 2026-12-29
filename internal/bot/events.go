package bot

import (
	"cmp"
	"context"
	"fmt"
	"log/slog"
	"slices"
	"strings"

	"github.com/fluffypony/wagyubot/internal/core"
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

// eventNames say what each kind of event is, for a notification: it has no headline,
// which is one publisher's own words.
var eventNames = map[string]string{
	Delisting:             "a delisting of Monero",
	WagyuTrouble:          "trouble at Wagyu",
	HXMRDoubt:             "trouble with HXMR",
	"hyperliquid_trouble": "trouble at Hyperliquid",
	"deposits_closed":     "closed Monero deposits or withdrawals",
	"chain_attack":        "an attack on Monero",
	"chain_bug":           "a fault in Monero",
	"usdc_depeg":          "trouble with USDC",
	"theft_flows":         "stolen money going into Monero",
	"regulation":          "a move against Monero or Hyperliquid",
	"release":             "a Monero release",
	"listing":             "a listing of Monero",
}

// EventName is what a kind of event is called, or "".
func EventName(kind string) string { return eventNames[kind] }

const (
	// together is how far apart the reports of two publishers may be.
	together = 6 * hour
	// oldNews does nothing: whoever was going to act on it has done so. The newer of the
	// two reports must be younger.
	oldNews = 3 * hour
	// sameExit is how long an exchange's delisting of Monero is one event: it leaves
	// once, and articles follow for weeks.
	sameExit = 14 * day
	// mostReports is how many reports of one kind of event one publisher is listened to on.
	// Its later ones are only listed, so that however much it writes, the bot is not held up.
	mostReports = 50
)

// What the user reads about an event.
const (
	waiting  = "Waits for a second publisher."
	apart    = "Reported more than six hours apart. Waits for another report."
	ignored  = "At your setting it changes nothing."
	lapsed   = "No second publisher within six hours."
	tooOld   = "Two publishers, but too old to act on."
	rumoured = "A rumour: it changes nothing."
	noTime   = "It gives no time, so it does not count."
	copied   = "One of these reports repeats another publisher's and does not count. Waits for a second."
)

// held says what a hold did, for an event that keeps the words after the hold.
var held = map[string]string{KindCareful: "Traded carefully", KindNoBuying: "Bought no HXMR", KindPause: "Took its orders down"}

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

// React stores news and does what their events call for.
func (b *Bot) React(ctx context.Context, items []store.News) error {
	return b.do(ctx, func() error {
		now := b.now()
		for _, n := range items {
			n.Title = core.Plain(n.Title, 200)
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
			// What has no time is kept without one, so that nothing shows a time that nobody
			// gave, or compares a price for it.
			kept := n
			if kept.Undated {
				kept.Time = 0
			}
			b.store.AddNews(kept)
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
// call for. It runs in the loop. It reads all before it writes: a read makes the store
// commit what it was handed, and an event must not be saved without its hold.
func (b *Bot) count(now int64, n *store.News) error {
	key := what(*n)
	memory := memoryOf(key)
	// The other report may be up to six hours older than one that is three hours old.
	past, err := b.store.Reports(b.ctx, key, now-max(memory, together+oldNews))
	if err != nil {
		return err
	}
	r := store.Report{ID: n.ID, Event: n.ID, What: key, Publisher: n.Publisher, Tier: n.Tier, Words: n.Words, Cites: n.Cites, Time: n.Time, Seen: now, Weight: n.Weight}
	if n.Undated {
		r.Time = 0
	}
	r.Witness = r.Tier != Rumour && r.Time != 0

	own, last := 0, ""
	for _, p := range past {
		if p.Publisher == r.Publisher {
			own, last = own+1, p.Event
		}
	}
	if own >= mostReports {
		r.Event, r.What = last, ""
		b.store.AddReport(r)
		return nil
	}

	// answered is the gravest grade that the bot has held back for and still knows of. The
	// reports of an event that it knows of no more are used up: they answer nothing again.
	usedUp := func(p store.Report) bool { return p.Held > 0 && now-p.HeldAt > memory }
	answered := 0
	for _, p := range past {
		if !usedUp(p) {
			answered = max(answered, p.Held)
		}
	}

	// r belongs to an event that is confirmed, when it says nothing graver than that or is
	// a rumour, or else to that of another report of its time which waits. At the first look
	// the news of weeks arrive together.
	near := func(at int64) bool { return max(at, written(r))-min(at, written(r)) <= memory }
	confirmed, open := "", ""
	for _, p := range past {
		switch grave := max(p.Grade, p.Held); {
		case usedUp(p) || !near(cmp.Or(p.HeldAt, written(p))):
		case grave == 0:
			open = p.Event
		case r.Tier == Rumour || r.Weight <= grave:
			confirmed = p.Event
		}
	}
	r.Event = cmp.Or(confirmed, open, r.ID)

	// Two reports of one author are one witness.
	all := append(slices.Clip(past), r)
	author := func(p store.Report) string { return authorOf(p, all) }

	// grade is how grave r and a report of another publisher make the event now, and ever
	// how grave they would make it if they were not too old.
	mine := author(r)
	grade, ever := 0, 0
	var partner store.Report
	for _, p := range past {
		if !r.Witness || !p.Witness || usedUp(p) || p.Publisher == r.Publisher || max(p.Time, r.Time)-min(p.Time, r.Time) > together || author(p) == mine {
			continue
		}
		g := min(p.Weight, r.Weight)
		ever = max(ever, g)
		if max(p.Time, r.Time) >= now-oldNews && g > grade {
			grade, partner = g, p
		}
	}

	// gravest is what the gravest report of an event says, with r among them.
	gravest := func(event string) int {
		w := 0
		if r.Witness {
			w = r.Weight
		}
		for _, p := range past {
			if p.Event == event && p.Witness {
				w = max(w, p.Weight)
			}
		}
		return w
	}
	// Two publishers confirm something when they make it graver than what the bot has
	// answered, and either the bot reacts or they say as much as any report of the event.
	// Otherwise the graver report goes on waiting.
	kind, _ := reaction(b.mem.Controls.News, grade)
	confirms := grade > answered && (kind != "" || grade >= gravest(partner.Event))
	if confirms {
		r.Event = partner.Event
	}
	event, err := b.store.Event(b.ctx, r.Event)
	if err != nil {
		return err
	}

	// told says that the user has heard from one publisher of something this grave.
	told := func(weight int, of func(store.Report) bool) bool {
		return slices.ContainsFunc(past, func(p store.Report) bool { return p.Told && p.Weight >= weight && of(p) })
	}
	// A grave report that no confirmation carries does nothing by itself, but a person
	// should look. Each publisher gets this once, so that whoever writes one cannot keep
	// the next one quiet. A paper that only repeats another is no second time, but the party
	// itself always is news.
	covered := max(answered, event.Grade)
	r.Told = r.Witness && r.Weight >= Serious && now-r.Time <= oldNews && r.Weight > covered && !(confirms && grade >= Serious) &&
		!told(r.Weight, func(p store.Report) bool {
			return now-p.Seen <= memory && (p.Publisher == r.Publisher || r.Tier != Official && author(p) == mine)
		})
	b.store.AddReport(r)

	switch {
	case confirms:
		heard := told(grade, func(p store.Report) bool { return p.Event == r.Event && now-p.Seen <= together })
		b.confirmed(now, n, &event, partner.Publisher, grade, heard)
	case event.Grade > 0 || grade > 0 && r.Weight <= answered:
		if grade > 0 && grade <= answered {
			n.Did = "Nothing more: the bot reacted to this event already."
		}
	case !r.Witness:
		// A rumour, or a report without a time, changes nothing of what an event waits for.
		if event.Status == "" || event.Status == rumoured && r.Tier != Rumour {
			event.Status = rumoured
			if r.Tier != Rumour {
				event.Status = noTime
			}
		}
	case ever > 0 && grade == 0:
		event.Status, event.Until = tooOld, 0
	default:
		newest, far, same := r.Time, false, false
		for _, p := range past {
			same = same || p.Publisher != r.Publisher && p.Tier != Rumour && author(p) == mine
			if p.Event == r.Event && p.Witness {
				newest = max(newest, p.Time)
				far = far || p.Publisher != r.Publisher && max(p.Time, r.Time)-min(p.Time, r.Time) > together && author(p) != mine
			}
		}
		event.Status, event.Until = waiting, newest+together
		switch kind, _ := reaction(b.mem.Controls.News, gravest(r.Event)); {
		case kind == "":
			event.Status, event.Until = ignored, 0
		case newest+together < now:
			event.Status, event.Until = lapsed, 0
		case same:
			event.Status = copied
		case far && grade == 0:
			event.Status = apart
		}
	}
	b.store.SetEvent(event)

	if r.Told {
		does := "acts"
		if covered > 0 || confirms {
			does = "does more"
		}
		text := fmt.Sprintf("%s reports %s, and the bot waits for a second publisher before it %s.", n.Publisher, cmp.Or(eventNames[n.Kind], "an event"), does)
		// Nobody is waited for when the setting never acts on anything this grave.
		if kind, _ := reaction(b.mem.Controls.News, gravest(r.Event)); kind == "" {
			text = fmt.Sprintf("%s reports %s. %s", n.Publisher, cmp.Or(eventNames[n.Kind], "an event"), ignored)
		}
		b.note(store.Urgent, engine.News, "news", text, subject(*n))
	}
	return nil
}

// written is when a report was, as far as anybody knows.
func written(r store.Report) int64 { return cmp.Or(r.Time, r.Seen) }

// authorOf is the publisher whose story a report tells. One that carries another's text
// has it from there: from the party itself, when that has it, and else from whoever wrote
// it first. One that names another publisher as its source has it from the last report of
// that one before its own, or else from the first one after, and so on. A rumour takes
// nothing from anybody.
func authorOf(r store.Report, all []store.Report) string {
	var way []store.Report
	for {
		f, found := r, false
		for _, q := range all {
			if q.Tier != Rumour && sameText(r.Words, q.Words) && (!found || q.Tier < f.Tier || q.Tier == f.Tier && written(q) < written(f)) {
				f, found = q, true
			}
		}
		// Reports that name each other in a circle are one story, whoever began.
		if i := slices.Index(way, f); i >= 0 {
			return slices.MinFunc(way[i:], func(a, b store.Report) int { return cmp.Compare(a.Publisher, b.Publisher) }).Publisher
		}
		if f.Cites == "" {
			return f.Publisher
		}
		way = append(way, f)
		var before, after *store.Report
		for i := range all {
			switch q := &all[i]; {
			case q.Publisher != f.Cites:
			case written(*q) > written(f):
				if after == nil || written(*q) < written(*after) {
					after = q
				}
			case before == nil || written(*q) >= written(*before):
				before = q
			}
		}
		switch {
		case before != nil:
			r = *before
		case after != nil:
			r = *after
		default:
			return f.Cites
		}
	}
}

// sameText says whether two reports carry one text: the whole sentences of the shorter one
// stand in the longer one, in a row. The Words of a report are its sentences, one a line.
// A headline that only begins like another one is a text of its own: "Binance will delist
// Monero on February 20" can confirm "Binance will delist Monero".
func sameText(a, b string) bool {
	if len(a) < len(b) {
		a, b = b, a
	}
	return b != "" && strings.Contains("\n"+a+"\n", "\n"+b+"\n")
}

// confirmed answers an event that two publishers report. heard says that the user was
// told of it already.
func (b *Bot) confirmed(now int64, n *store.News, event *store.Event, partner string, grade int, heard bool) {
	before := event.Grade
	event.Grade, event.Until = max(before, grade), 0
	kind, minutes := reaction(b.mem.Controls.News, grade)
	who := fmt.Sprintf("%s and %s report %s.", partner, n.Publisher, cmp.Or(eventNames[n.Kind], "an event"))
	level := store.Notice
	if grade >= Serious && !heard {
		level = store.Urgent
	}
	switch {
	case kind == "":
		if before == 0 {
			event.Status = "Confirmed. " + ignored
		}
		// A grave one is worth a person's look, and one publisher alone was told of already.
		if grade >= Serious && before < Serious {
			b.note(level, engine.News, "news", who+" "+ignored, subject(*n))
		}
	case b.mem.NewsTime.used(now) >= maxHeld:
		// The user heard at most that the bot waits, and it goes on trading: say so, once.
		if grade <= before {
			break
		}
		event.Status = fmt.Sprintf("Confirmed on %s. News had held the bot back for %d of the last 24 hours then, so it changed nothing.", stamp(now), maxHeld/60)
		if grade >= Serious {
			level = store.Urgent
		}
		b.note(level, engine.News, "news", fmt.Sprintf("%s News has held the bot back for %d of the last 24 hours, so it changes nothing more. Stop it yourself if you think that you should.",
			who, maxHeld/60), subject(*n))
	default:
		b.hold(engine.News, kind, now+minutes*minute, who+" "+subject(*n), n.ID)
		// The hold is saved with the report and the event: a crash keeps all or none of them.
		b.save()
		n.Did = fmt.Sprintf("%s for %d minutes.", doing[kind], minutes)
		event.Status = fmt.Sprintf("Confirmed on %s. %s for up to %d minutes.", stamp(now), held[kind], minutes)
		event.Held, event.At = grade, now
		b.note(level, engine.News, "news", who+" "+n.Did, subject(*n))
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
		slices.SortStableFunc(g, func(a, b store.News) int {
			return cmp.Or(cmp.Compare(a.Tier, b.Tier), cmp.Compare(cmp.Or(a.Time, a.Seen), cmp.Or(b.Time, b.Seen)))
		})
	}
	return out
}

// counted is the reports of a group of ByEvent that can confirm its event: a rumour
// counts for nothing, so it is all there is only when nobody else reports it.
func counted(g []store.News) []store.News {
	i := slices.IndexFunc(g, func(n store.News) bool { return n.Tier >= Rumour })
	if i <= 0 {
		return g
	}
	return g[:i]
}

// Publishers names who reports an event, in the order of the group. Somebody who reads it
// sees from this whether there are two.
func Publishers(g []store.News) string {
	var names []string
	for _, n := range counted(g) {
		if name := cmp.Or(n.Publisher, n.Source); !slices.Contains(names, name) {
			names = append(names, name)
		}
	}
	return strings.Join(names, ", ")
}

// Gravity is how grave a group of ByEvent is shown: as two publishers make it, and before
// that as the gravest of those who could.
func Gravity(g []store.News) int {
	if g[0].Grade > 0 {
		return g[0].Grade
	}
	return slices.MaxFunc(counted(g), func(a, b store.News) int { return cmp.Compare(a.Weight, b.Weight) }).Weight
}

// shownReports is how many reports of one event are told. A story that many carry must
// not push the other events out of what is read.
const shownReports = 5

// Shown is what to tell of a group of ByEvent: its first reports, and a sentence on the
// others, or "".
func Shown(g []store.News) ([]store.News, string) {
	if len(g) <= shownReports {
		return g, ""
	}
	left, rumours := len(g)-shownReports, 0
	for _, n := range g[shownReports:] {
		if n.Tier >= Rumour {
			rumours++
		}
	}
	more := fmt.Sprintf("And %d more reports", left)
	if left == 1 {
		more = "And 1 more report"
	}
	switch rumours {
	case 0:
	case left:
		more += ", from rumours"
	default:
		more += fmt.Sprintf(", %d of them rumours", rumours)
	}
	return g[:shownReports], more + "."
}
