// Package store keeps what the bot must not forget in one SQLite file. Writing never
// holds up the caller: a goroutine collects the changes and commits them together.
// When the file does not take them, it keeps them and tries again.
package store

import (
	"context"
	"database/sql"
	"encoding/json"
	"errors"
	"fmt"
	"io/fs"
	"log/slog"
	"os"
	"strings"
	"sync"
	"time"

	"modernc.org/sqlite" // the driver, in pure Go
	sqlite3 "modernc.org/sqlite/lib"

	"github.com/fluffypony/wagyubot/internal/core"
)

// steps build the file. Each runs once and in order, and the file counts them in its
// user_version. A step only adds, with defaults for new columns, because a person can go
// back to an older version, which must then be able to use the file.
var steps = []string{
	// Files of 0.10.0 and before have all of this, and no count.
	`
CREATE TABLE IF NOT EXISTS kv (key TEXT PRIMARY KEY, value TEXT NOT NULL) WITHOUT ROWID;
CREATE TABLE IF NOT EXISTS fills (
	id INTEGER PRIMARY KEY, time INTEGER NOT NULL, mode TEXT NOT NULL, coin TEXT NOT NULL, side INTEGER NOT NULL,
	px REAL NOT NULL, sz REAL NOT NULL, maker INTEGER NOT NULL, fee REAL NOT NULL, gain REAL NOT NULL, tid INTEGER NOT NULL);
CREATE INDEX IF NOT EXISTS fills_time ON fills (time);
CREATE UNIQUE INDEX IF NOT EXISTS fills_once ON fills (time, tid) WHERE mode = 'live';
CREATE TABLE IF NOT EXISTS journal (
	id INTEGER PRIMARY KEY, time INTEGER NOT NULL, level INTEGER NOT NULL, who TEXT NOT NULL, kind TEXT NOT NULL, text TEXT NOT NULL);
CREATE TABLE IF NOT EXISTS points (
	time INTEGER NOT NULL, mode TEXT NOT NULL, profit REAL NOT NULL, alone REAL NOT NULL, xmr REAL NOT NULL, premium REAL NOT NULL, held REAL NOT NULL,
	PRIMARY KEY (mode, time)) WITHOUT ROWID;
CREATE TABLE IF NOT EXISTS news (
	id TEXT PRIMARY KEY, time INTEGER NOT NULL, seen INTEGER NOT NULL, source TEXT NOT NULL, tier INTEGER NOT NULL, title TEXT NOT NULL,
	url TEXT NOT NULL, kind TEXT NOT NULL, weight INTEGER NOT NULL, did TEXT NOT NULL, verdict TEXT NOT NULL, note TEXT NOT NULL) WITHOUT ROWID;
CREATE INDEX IF NOT EXISTS news_seen ON news (seen);
CREATE TABLE IF NOT EXISTS prices (time INTEGER PRIMARY KEY, xmr REAL NOT NULL);
`,
	// The records of orders at Wagyu.
	`CREATE TABLE IF NOT EXISTS orders (id INTEGER PRIMARY KEY, data TEXT NOT NULL)`,
	// Which publisher told of which event, and what came of it. Older news have no row
	// here, so no old item counts as a report.
	`
CREATE TABLE reports (
	id TEXT PRIMARY KEY, event TEXT NOT NULL, what TEXT NOT NULL, publisher TEXT NOT NULL, tier INTEGER NOT NULL, words TEXT NOT NULL, cites TEXT NOT NULL,
	time INTEGER NOT NULL, seen INTEGER NOT NULL, weight INTEGER NOT NULL, witness INTEGER NOT NULL, told INTEGER NOT NULL) WITHOUT ROWID;
CREATE INDEX reports_what ON reports (what, seen);
CREATE TABLE events (
	id TEXT PRIMARY KEY, grade INTEGER NOT NULL, held INTEGER NOT NULL, at INTEGER NOT NULL, status TEXT NOT NULL, until INTEGER NOT NULL) WITHOUT ROWID;
`,
}

// Fill is one execution of the user's account.
type Fill struct {
	ID   int64  `json:"id"`
	Mode string `json:"mode"` // paper or live
	core.Fill
	// Gain is what the fill was worth at that moment, in USD: its price against the
	// market's, before fees.
	Gain float64 `json:"gain"`
}

// Level says how much an entry matters.
type Level int

const (
	Info   Level = iota // for the record
	Notice              // something changed that a supervisor should know
	Urgent              // a person or the agent should look now
)

// Entry is one line of the journal.
type Entry struct {
	ID    int64  `json:"id"`
	Time  int64  `json:"time"`
	Level Level  `json:"level"`
	Who   string `json:"who"`  // bot, you, agent or news
	Kind  string `json:"kind"` // start, mode, setting, hold, alarm, ladder, news, trouble, note
	Text  string `json:"text"`
}

// Point is the state of the account at one minute.
type Point struct {
	Time    int64   `json:"time"`
	Mode    string  `json:"mode"`
	Profit  float64 `json:"profit"` // USD since the start of this mode
	Alone   float64 `json:"alone"`  // the same for the twin that no agent and no news steer
	XMR     float64 `json:"xmr"`    // price
	Premium float64 `json:"premium"`
	Held    float64 `json:"held"` // USD of HXMR
}

// News is one item with what the bot and the agent made of it.
type News struct {
	ID      string `json:"id"`
	Time    int64  `json:"time"` // when the source says it was published
	Seen    int64  `json:"seen"` // when we first saw it; only this counts
	Source  string `json:"source"`
	Tier    int    `json:"tier"` // 1 official, 2 press, 3 rumour
	Title   string `json:"title"`
	URL     string `json:"url"`
	Kind    string `json:"kind"`   // what the fixed rules take it for, or ""
	Weight  int    `json:"weight"` // 0 none, 1 worth knowing, 2 serious, 3 critical
	Did     string `json:"did"`    // what the bot did because of it, or ""
	Verdict string `json:"verdict"`
	Note    string `json:"note"` // why the agent judged so
	// Removal says that an exchange itself ends its market in Monero. It matters only when
	// the item arrives and is not kept.
	Removal bool `json:"-"`
	// Undated says that the source gives no time, or one that cannot be true. Such an item
	// is shown and counts for no publisher. It is kept with the time 0: only Seen says when it came.
	Undated bool `json:"-"`
	// Venue is the exchange that an item names, Words are the words of its title in their
	// order, and Cites is the publisher whose story it says that it tells, or "". The bot
	// needs them to count publishers, and keeps them with the report.
	Venue string `json:"-"`
	Words string `json:"-"`
	Cites string `json:"-"`
	// Publisher owns the source. An item that reports an event belongs to one, with its
	// number, how grave two publishers make it, and what the bot did or waits for.
	Publisher string `json:"publisher,omitempty"`
	Event     string `json:"event,omitempty"`
	Grade     int    `json:"grade,omitempty"`
	Status    string `json:"status,omitempty"`
	// Hour and Day are how far Monero had moved an hour and a day after the item was
	// published, or has so far, as fractions. They are nil when the price is not known.
	Hour *float64 `json:"hour,omitempty"`
	Day  *float64 `json:"day,omitempty"`
}

// Store is safe for concurrent use.
type Store struct {
	db   *sql.DB
	ops  chan op
	done chan struct{}
	once sync.Once

	mu   sync.Mutex
	last int64 // highest journal ID handed out
	err  error // why the file does not have the newest changes yet
}

// op is one change, or the question whether everything before it is in the file.
type op struct {
	query string
	args  []any
	key   string // of a value: only the newest one counts
	flush chan error
}

// Open opens or creates the file. Only its owner may read it.
func Open(path string) (*Store, error) {
	// SQLite would let everybody read a new file. It gives the files beside it the same
	// mode as this one.
	f, err := os.OpenFile(path, os.O_CREATE|os.O_EXCL|os.O_WRONLY, 0o600)
	if err == nil {
		err = f.Close()
	}
	if err != nil && !errors.Is(err, fs.ErrExist) {
		return nil, fmt.Errorf("cannot create the database: %w", err)
	}
	name := strings.NewReplacer("%", "%25", "?", "%3f", "#", "%23").Replace(path)
	db, err := sql.Open("sqlite", "file:"+name+"?_pragma=journal_mode(WAL)&_pragma=synchronous(NORMAL)&_pragma=busy_timeout(2000)")
	if err != nil {
		return nil, err
	}
	if err := build(db); err != nil {
		db.Close()
		return nil, fmt.Errorf("cannot open %s: %w", path, err)
	}
	s := &Store{db: db, ops: make(chan op, 4096), done: make(chan struct{})}
	if err := db.QueryRow(`SELECT coalesce(max(id), 0) FROM journal`).Scan(&s.last); err != nil {
		db.Close()
		return nil, err
	}
	go s.write()
	return s, nil
}

// build brings a file to the newest state.
func build(db *sql.DB) error {
	var done int
	if err := db.QueryRow(`PRAGMA user_version`).Scan(&done); err != nil {
		return err
	}
	for ; done < len(steps); done++ {
		// After an error the file is closed, which takes back a step that is half done.
		if _, err := db.Exec(fmt.Sprintf("BEGIN; %s; PRAGMA user_version = %d; COMMIT", steps[done], done+1)); err != nil {
			return fmt.Errorf("step %d: %w", done+1, err)
		}
	}
	return nil
}

const (
	collectFor = 500 * time.Millisecond
	retryAfter = time.Second
)

func (s *Store) write() {
	defer close(s.done)
	var unsaved []op
	for open := true; open; {
		var asked chan error
		unsaved, asked, open = s.collect(unsaved)
		err := s.commit(unsaved)
		if err == nil {
			unsaved = nil
		} else {
			unsaved = newest(unsaved)
		}
		s.mu.Lock()
		if (err == nil) != (s.err == nil) {
			slog.Warn("writing to the store", "err", err)
		}
		s.err = err
		s.mu.Unlock()
		if asked != nil {
			asked <- err
		}
	}
}

// collect waits for a change and adds what comes right after it, up to a question
// whether everything is saved.
func (s *Store) collect(unsaved []op) (_ []op, asked chan error, open bool) {
	var end <-chan time.Time
	if len(unsaved) > 0 {
		end = time.After(retryAfter)
	}
	for range 500 {
		select {
		case o, ok := <-s.ops:
			if !ok || o.flush != nil {
				return unsaved, o.flush, ok
			}
			unsaved = append(unsaved, o)
			if end == nil {
				end = time.After(collectFor)
			}
		case <-end:
			return unsaved, nil, true
		}
	}
	return unsaved, nil, true
}

// newest drops the values that a later one replaces, so that the list stays short
// however long the file takes nothing.
func newest(ops []op) []op {
	last := map[string]int{}
	for i, o := range ops {
		last[o.key] = i
	}
	var out []op
	for i, o := range ops {
		if o.key == "" || last[o.key] == i {
			out = append(out, o)
		}
	}
	return out
}

func (s *Store) commit(ops []op) error {
	if len(ops) == 0 {
		return nil
	}
	tx, err := s.db.Begin()
	if err != nil {
		return err
	}
	defer tx.Rollback()
	for _, o := range ops {
		if _, err := tx.Exec(o.query, o.args...); hopeless(err) {
			slog.Error("the store never takes this", "query", o.query, "err", err)
		} else if err != nil {
			return err
		}
	}
	return tx.Commit()
}

// hopeless says that it is the change that is wrong and not the file. It must not
// hold up the others.
func hopeless(err error) bool {
	var e *sqlite.Error
	if !errors.As(err, &e) {
		return false
	}
	switch e.Code() & 0xff {
	case sqlite3.SQLITE_ERROR, sqlite3.SQLITE_CONSTRAINT, sqlite3.SQLITE_MISMATCH, sqlite3.SQLITE_TOOBIG:
		return true
	}
	return false
}

func (s *Store) do(query string, args ...any) { s.ops <- op{query: query, args: args} }

// Flush waits until everything handed over so far is in the file. An error says why
// some of it is not; the store keeps that and tries again by itself.
func (s *Store) Flush() error {
	asked := make(chan error, 1)
	s.ops <- op{flush: asked}
	return <-asked
}

// Err says why the file does not have the newest changes yet, or nil.
func (s *Store) Err() error {
	s.mu.Lock()
	defer s.mu.Unlock()
	return s.err
}

// Close writes what is left and closes the file. No method may be called after it.
func (s *Store) Close() error {
	s.once.Do(func() { close(s.ops) })
	<-s.done
	return errors.Join(s.Err(), s.db.Close())
}

// Put remembers a value under a key. An error means that the value cannot be stored
// at all.
func (s *Store) Put(key string, v any) error {
	b, err := json.Marshal(v)
	if err != nil {
		return err
	}
	s.ops <- op{query: `INSERT INTO kv (key, value) VALUES (?, ?) ON CONFLICT (key) DO UPDATE SET value = excluded.value`, args: []any{key, string(b)}, key: key}
	return nil
}

// Get reads a value and reports whether there was one.
func (s *Store) Get(key string, v any) (bool, error) {
	var b string
	err := s.db.QueryRow(`SELECT value FROM kv WHERE key = ?`, key).Scan(&b)
	if errors.Is(err, sql.ErrNoRows) {
		return false, nil
	}
	if err != nil {
		return false, err
	}
	return true, json.Unmarshal([]byte(b), v)
}

// AddFill records an execution. After a crash the exchange tells the bot again about
// the last ones; those that are here already change nothing.
func (s *Store) AddFill(f Fill) {
	s.do(`INSERT OR IGNORE INTO fills (time, mode, coin, side, px, sz, maker, fee, gain, tid) VALUES (?, ?, ?, ?, ?, ?, ?, ?, ?, ?)`,
		f.Time, f.Mode, f.Coin, int(f.Side), f.Px, f.Sz, f.Maker, f.FeeUSD, f.Gain, f.Fill.ID)
}

// Fills returns the newest executions, newest first.
func (s *Store) Fills(ctx context.Context, n int) ([]Fill, error) {
	return query(ctx, s, func(r *sql.Rows) (f Fill, err error) {
		err = r.Scan(&f.ID, &f.Time, &f.Mode, &f.Coin, &f.Side, &f.Px, &f.Sz, &f.Maker, &f.FeeUSD, &f.Gain)
		f.Fill.ID = 0
		return
	}, `SELECT id, time, mode, coin, side, px, sz, maker, fee, gain FROM fills ORDER BY id DESC LIMIT ?`, n)
}

// Log writes a line in the journal and returns it with its number.
func (s *Store) Log(e Entry) Entry {
	s.mu.Lock()
	s.last++
	e.ID = s.last
	s.mu.Unlock()
	s.do(`INSERT INTO journal (`+entryCols+`) VALUES (?, ?, ?, ?, ?, ?)`, e.ID, e.Time, int(e.Level), e.Who, e.Kind, e.Text)
	return e
}

// Journal returns the newest entries after an ID that are at least of a level,
// newest first.
func (s *Store) Journal(ctx context.Context, after int64, least Level, n int) ([]Entry, error) {
	return query(ctx, s, scanEntry, `SELECT `+entryCols+` FROM journal WHERE id > ? AND level >= ? ORDER BY id DESC LIMIT ?`, after, int(least), n)
}

// After returns the oldest entries after an ID that are at least of a level, oldest
// first. Who asks again after the last of them misses nothing.
func (s *Store) After(ctx context.Context, id int64, least Level, n int) ([]Entry, error) {
	return query(ctx, s, scanEntry, `SELECT `+entryCols+` FROM journal WHERE id > ? AND level >= ? ORDER BY id LIMIT ?`, id, int(least), n)
}

const entryCols = `id, time, level, who, kind, text`

func scanEntry(r *sql.Rows) (e Entry, err error) {
	err = r.Scan(&e.ID, &e.Time, &e.Level, &e.Who, &e.Kind, &e.Text)
	return
}

const pointCols = `time, mode, profit, alone, xmr, premium, held`

// AddPoint records the state of a minute.
func (s *Store) AddPoint(p Point) {
	s.do(`INSERT OR REPLACE INTO points (`+pointCols+`) VALUES (?, ?, ?, ?, ?, ?, ?)`, p.Time, p.Mode, p.Profit, p.Alone, p.XMR, p.Premium, p.Held)
}

// Points returns the history of a mode since a time, oldest first, thinned to about
// n points.
func (s *Store) Points(ctx context.Context, mode string, since, now int64, n int) ([]Point, error) {
	step := max((now-since)/int64(max(n, 1)), 60_000)
	return query(ctx, s, func(r *sql.Rows) (p Point, err error) {
		err = r.Scan(&p.Time, &p.Mode, &p.Profit, &p.Alone, &p.XMR, &p.Premium, &p.Held)
		return
	}, `SELECT `+pointCols+` FROM points WHERE mode = ?1 AND time IN (SELECT max(time) FROM points WHERE mode = ?1 AND time >= ?2 GROUP BY time / ?3) ORDER BY time`, mode, since, step)
}

// ProfitAt is the profit of a mode at a time, from the last minute before it. It is 0
// when there is none since the books began.
func (s *Store) ProfitAt(mode string, began, at int64) (profit float64) {
	_ = s.db.QueryRow(`SELECT profit FROM points WHERE mode = ? AND time BETWEEN ? AND ? ORDER BY time DESC LIMIT 1`, mode, began, at).Scan(&profit)
	return profit
}

// Thin keeps one point in ten minutes of what is older than two weeks. After three
// months it forgets the news, and then one point an hour is enough.
func (s *Store) Thin(now int64) {
	for age, step := range map[int64]int64{14: 600_000, 90: 3_600_000} {
		s.do(`DELETE FROM points WHERE time < ? AND time NOT IN (SELECT max(time) FROM points GROUP BY mode, time / ?)`, now-age*86_400_000, step)
	}
	s.do(`DELETE FROM news WHERE seen < ?`, now-90*86_400_000)
	s.do(`DELETE FROM reports WHERE id NOT IN (SELECT id FROM news)`)
	s.do(`DELETE FROM events WHERE id NOT IN (SELECT event FROM reports)`)
	s.do(`DELETE FROM prices WHERE time < ?`, now-91*86_400_000)
}

// AddPrice records what Monero cost at a time.
func (s *Store) AddPrice(at int64, xmr float64) {
	s.do(`INSERT OR REPLACE INTO prices (time, xmr) VALUES (?, ?)`, at, xmr)
}

// LastPrice is the time of the newest price, or 0.
func (s *Store) LastPrice() (at int64) {
	_ = s.Flush()
	_ = s.db.QueryRow(`SELECT coalesce(max(time), 0) FROM prices`).Scan(&at)
	return at
}

// Prices returns what Monero cost since a time, oldest first, as pairs of a time and a
// price, and at most about n of them.
func (s *Store) Prices(ctx context.Context, since, now int64, n int) ([][2]float64, error) {
	scan := func(r *sql.Rows) (p [2]float64, err error) {
		err = r.Scan(&p[0], &p[1])
		return
	}
	return query(ctx, s, scan, `SELECT max(time), xmr FROM prices WHERE time >= ? GROUP BY time / ? ORDER BY time`, since, max((now-since)/int64(n), 1))
}

// AddNews records an item. A known ID changes nothing.
func (s *Store) AddNews(n News) {
	s.do(`INSERT OR IGNORE INTO news (`+newsCols+`) VALUES (?, ?, ?, ?, ?, ?, ?, ?, ?, ?, ?, ?)`,
		n.ID, n.Time, n.Seen, n.Source, n.Tier, n.Title, n.URL, n.Kind, n.Weight, n.Did, n.Verdict, n.Note)
}

// Judge records what the agent made of an item.
func (s *Store) Judge(id, verdict, note string) {
	s.do(`UPDATE news SET verdict = ?, note = ? WHERE id = ?`, verdict, note, id)
}

// News returns items seen since a time with at least a weight, the last seen first, and what
// Monero did after each of them. Now it costs xmr, or 0 when nobody knows.
func (s *Store) News(ctx context.Context, since, now int64, xmr float64, weight, n int) ([]News, error) {
	l, err := query(ctx, s, scanNews, newsWithEvent+` WHERE n.seen >= ? AND n.weight >= ? ORDER BY n.seen DESC, n.time DESC, n.id LIMIT ?`, since, weight, n)
	for i := range l {
		before := s.price(l[i].Time)
		move := func(after int64) *float64 {
			px := xmr
			if at := l[i].Time + after; at <= now {
				px = s.price(at)
			}
			if before == 0 || px == 0 {
				return nil
			}
			px = px/before - 1
			return &px
		}
		l[i].Hour = move(3_600_000)
		if now-l[i].Time > 3_600_000 {
			l[i].Day = move(86_400_000)
		}
	}
	return l, err
}

// price is what Monero cost at a time, by the last price from the quarter of an hour
// before it, or 0.
func (s *Store) price(at int64) (px float64) {
	_ = s.db.QueryRow(`SELECT xmr FROM prices WHERE time BETWEEN ? AND ? ORDER BY time DESC LIMIT 1`, at-900_000, at).Scan(&px)
	return px
}

// NewsItem returns one item.
func (s *Store) NewsItem(ctx context.Context, id string) (News, error) {
	l, err := query(ctx, s, scanNews, newsWithEvent+` WHERE n.id = ?`, id)
	if err == nil && len(l) == 0 {
		err = fmt.Errorf("no news item %q", id)
	}
	if err != nil {
		return News{}, err
	}
	return l[0], nil
}

// Known reports whether an item was seen before.
func (s *Store) Known(id string) bool {
	var one int
	return s.db.QueryRow(`SELECT 1 FROM news WHERE id = ?`, id).Scan(&one) == nil
}

const newsCols = `id, time, seen, source, tier, title, url, kind, weight, did, verdict, note`

const newsWithEvent = `SELECT n.id, n.time, n.seen, n.source, n.tier, n.title, n.url, n.kind, n.weight, n.did, n.verdict, n.note,
	coalesce(r.publisher, ''), coalesce(r.event, ''), coalesce(e.grade, 0), coalesce(e.status, '')
	FROM news n LEFT JOIN reports r ON r.id = n.id LEFT JOIN events e ON e.id = r.event`

func scanNews(r *sql.Rows) (n News, err error) {
	err = r.Scan(&n.ID, &n.Time, &n.Seen, &n.Source, &n.Tier, &n.Title, &n.URL, &n.Kind, &n.Weight, &n.Did, &n.Verdict, &n.Note,
		&n.Publisher, &n.Event, &n.Grade, &n.Status)
	return
}

// Record is one order as whoever made it wrote it down.
type Record struct {
	ID   int64
	Data []byte
}

// SaveOrder writes the record of an order and waits until the disk has it. Money follows
// what such a record says, so unlike the rest it is written at once, it is not tried again,
// and the caller hears of a failure. The number 0 makes a new record; the answer is the
// record's number.
//
// A record can hold the secret that owns an order. It is in this file only, which only its
// owner reads.
func (s *Store) SaveOrder(ctx context.Context, id int64, v any) (int64, error) {
	b, err := json.Marshal(v)
	if err != nil {
		return id, err
	}
	c, err := s.db.Conn(ctx)
	if err != nil {
		return id, err
	}
	defer c.Close()
	// The file is opened so that a power cut can lose the last moments. Not these.
	if _, err := c.ExecContext(ctx, `PRAGMA synchronous = FULL`); err != nil {
		return id, err
	}
	defer func() { _, _ = c.ExecContext(context.Background(), `PRAGMA synchronous = NORMAL`) }()
	if id == 0 {
		r, err := c.ExecContext(ctx, `INSERT INTO orders (data) VALUES (?)`, string(b))
		if err != nil {
			return 0, err
		}
		return r.LastInsertId()
	}
	r, err := c.ExecContext(ctx, `UPDATE orders SET data = ? WHERE id = ?`, string(b), id)
	if err != nil {
		return id, err
	}
	if n, err := r.RowsAffected(); err != nil || n != 1 {
		return id, errors.Join(err, fmt.Errorf("there is no record %d", id))
	}
	return id, nil
}

// Orders returns the records of all orders, the first made first.
func (s *Store) Orders(ctx context.Context) ([]Record, error) {
	return query(ctx, s, func(r *sql.Rows) (o Record, err error) {
		err = r.Scan(&o.ID, &o.Data)
		return
	}, `SELECT id, data FROM orders ORDER BY id`)
}

// Report is an item that reports an event, as the bot counts publishers by it.
type Report struct {
	ID        string // the news item
	Event     string // the ID of the first report of the event
	What      string // the kind of event, with the exchange for a delisting
	Publisher string
	Tier      int
	Words     string
	Cites     string // the publisher whose story it tells, or ""
	Time      int64  // 0 when it gives none that can be true
	Seen      int64
	Weight    int
	// Witness says that it counts for its publisher: it is no rumour and has a time.
	Witness bool
	// Told says that the user was told of it, as one publisher's word.
	Told bool
	// Grade, Held and HeldAt are what Event has of its event. AddReport ignores them.
	Grade  int
	Held   int
	HeldAt int64
}

const reportCols = `id, event, what, publisher, tier, words, cites, time, seen, weight, witness, told`

const reportsWithEvent = `SELECT r.id, r.event, r.what, r.publisher, r.tier, r.words, r.cites, r.time, r.seen, r.weight, r.witness, r.told,
	coalesce(e.grade, 0), coalesce(e.held, 0), coalesce(e.at, 0) FROM reports r LEFT JOIN events e ON e.id = r.event`

func scanReport(r *sql.Rows) (v Report, err error) {
	err = r.Scan(&v.ID, &v.Event, &v.What, &v.Publisher, &v.Tier, &v.Words, &v.Cites, &v.Time, &v.Seen, &v.Weight, &v.Witness, &v.Told,
		&v.Grade, &v.Held, &v.HeldAt)
	return
}

// AddReport records a report. A known ID changes nothing.
func (s *Store) AddReport(r Report) {
	s.do(`INSERT OR IGNORE INTO reports (`+reportCols+`) VALUES (?, ?, ?, ?, ?, ?, ?, ?, ?, ?, ?, ?)`,
		r.ID, r.Event, r.What, r.Publisher, r.Tier, r.Words, r.Cites, r.Time, r.Seen, r.Weight, r.Witness, r.Told)
}

// Reports returns those of one kind of event that were written or seen since a time,
// oldest first.
func (s *Store) Reports(ctx context.Context, what string, since int64) ([]Report, error) {
	return query(ctx, s, scanReport, reportsWithEvent+` WHERE r.what = ?1 AND (r.seen >= ?2 OR r.time >= ?2) ORDER BY r.seen, r.time, r.id`, what, since)
}

// Report returns the report that an item made. It is empty when the item made none.
func (s *Store) Report(ctx context.Context, id string) (Report, error) {
	l, err := query(ctx, s, scanReport, reportsWithEvent+` WHERE r.id = ?`, id)
	if err != nil || len(l) == 0 {
		return Report{}, err
	}
	return l[0], nil
}

// Event is what came of the reports of one event.
type Event struct {
	ID     string
	Grade  int    // how grave two publishers make it, or 0
	Held   int    // the grade that the bot held back for, or 0
	At     int64  // when it did
	Status string // for the user
	Until  int64  // when Status stops being true, or 0
}

// SetEvent records an event anew.
func (s *Store) SetEvent(e Event) {
	s.do(`INSERT OR REPLACE INTO events (id, grade, held, at, status, until) VALUES (?, ?, ?, ?, ?, ?)`, e.ID, e.Grade, e.Held, e.At, e.Status, e.Until)
}

// Event returns an event, with nothing but its ID when it is new.
func (s *Store) Event(ctx context.Context, id string) (Event, error) {
	l, err := query(ctx, s, func(r *sql.Rows) (e Event, err error) {
		err = r.Scan(&e.ID, &e.Grade, &e.Held, &e.At, &e.Status, &e.Until)
		return
	}, `SELECT id, grade, held, at, status, until FROM events WHERE id = ?`, id)
	if err != nil || len(l) == 0 {
		return Event{ID: id}, err
	}
	return l[0], nil
}

// Lapse gives the events whose status has stopped being true a new one.
func (s *Store) Lapse(now int64, status string) {
	s.do(`UPDATE events SET status = ?, until = 0 WHERE until > 0 AND until < ?`, status, now)
}

// query reads rows, including those that were handed over a moment ago.
func query[T any](ctx context.Context, s *Store, scan func(*sql.Rows) (T, error), q string, args ...any) ([]T, error) {
	_ = s.Flush() // what is in the file can be read all the same
	rows, err := s.db.QueryContext(ctx, q, args...)
	if err != nil {
		return nil, err
	}
	defer rows.Close()
	out := []T{}
	for rows.Next() {
		v, err := scan(rows)
		if err != nil {
			return nil, err
		}
		out = append(out, v)
	}
	return out, rows.Err()
}
