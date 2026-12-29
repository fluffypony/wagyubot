package store

import (
	"context"
	"database/sql"
	"fmt"
	"math"
	"os"
	"path/filepath"
	"slices"
	"testing"

	"github.com/fluffypony/wagyubot/internal/core"
)

func open(t *testing.T, path string) *Store {
	t.Helper()
	s, err := Open(path)
	if err != nil {
		t.Fatal(err)
	}
	return s
}

func TestOnlyTheOwnerReads(t *testing.T) {
	dir := filepath.Join(t.TempDir(), "50% #1?")
	if err := os.Mkdir(dir, 0o755); err != nil {
		t.Skip("this system does not allow such a name:", err)
	}
	s := open(t, filepath.Join(dir, "a.db"))
	defer s.Close()
	s.Put("x", 1)
	s.Flush()
	files, err := os.ReadDir(dir)
	if err != nil || len(files) != 3 {
		t.Fatalf("%d files instead of the database and its two helpers: %v", len(files), err)
	}
	for _, f := range files {
		if i, err := f.Info(); err != nil || i.Mode().Perm() != 0o600 {
			t.Errorf("%s has mode %v, error %v", f.Name(), i.Mode(), err)
		}
	}
}

// A full disk, or another program that holds the file: nothing may get lost, and
// whoever asks must hear of it.
func TestWhatTheFileRefusesComesLater(t *testing.T) {
	ctx, path := context.Background(), filepath.Join(t.TempDir(), "a.db")
	s := open(t, path)
	other, err := sql.Open("sqlite", path)
	if err != nil {
		t.Fatal(err)
	}
	defer other.Close()
	other.SetMaxOpenConns(1)
	if _, err := other.Exec("BEGIN IMMEDIATE"); err != nil {
		t.Fatal(err)
	}
	s.Put("x", 1)
	s.Put("y", 1)
	s.Put("x", 2)
	s.Log(Entry{Text: "one"})
	if s.Flush() == nil || s.Err() == nil {
		t.Fatal("nobody hears that the file does not take anything")
	}
	if l, err := s.Journal(ctx, 0, Info, 5); err != nil || len(l) != 0 {
		t.Fatal("what is in the file must stay readable", l, err)
	}
	s.Put("x", 3)
	s.Log(Entry{Text: "two"})
	if _, err := other.Exec("ROLLBACK"); err != nil {
		t.Fatal(err)
	}
	if err := s.Flush(); err != nil || s.Err() != nil {
		t.Fatal(err, s.Err())
	}
	if err := s.Close(); err != nil {
		t.Fatal(err)
	}

	s = open(t, path)
	defer s.Close()
	var x, y int
	_, _ = s.Get("x", &x)
	_, _ = s.Get("y", &y)
	l, err := s.After(ctx, 0, Info, 5)
	if x != 3 || y != 1 || err != nil || len(l) != 2 || l[0].Text != "one" || l[1].Text != "two" {
		t.Fatal(x, y, l, err)
	}
}

// A change that can never be stored must not hold up the others.
func TestOneBadChange(t *testing.T) {
	s := open(t, filepath.Join(t.TempDir(), "a.db"))
	defer s.Close()
	s.Log(Entry{Text: "one"})
	s.do(`INSERT INTO journal VALUES (1, 0, 0, '', '', 'the same number again')`)
	s.do(`INSERT INTO nowhere VALUES (1)`)
	s.Put("x", 5)
	if err := s.Flush(); err != nil {
		t.Fatal(err)
	}
	var x int
	if _, err := s.Get("x", &x); err != nil || x != 5 {
		t.Fatal(x, err)
	}
	if s.Put("x", math.NaN()) == nil {
		t.Fatal("nobody hears that this cannot be stored")
	}
}

func TestStoreRemembers(t *testing.T) {
	ctx, path := context.Background(), filepath.Join(t.TempDir(), "a.db")
	s := open(t, path)
	s.Put("x", map[string]int{"a": 1})
	s.Put("x", map[string]int{"a": 2})
	s.AddFill(Fill{Mode: "paper", Fill: core.Fill{Time: 5, Coin: core.HXMR, Side: core.Sell, Px: 350, Sz: 0.5, Maker: true, FeeUSD: 0.07}, Gain: 0.4})
	for i := range 5 {
		s.Log(Entry{Time: int64(i), Level: Level(i % 3), Who: "bot", Kind: "start", Text: "hello"})
	}
	s.AddNews(News{ID: "n1", Seen: 10, Title: "one", Weight: 2})
	s.AddNews(News{ID: "n1", Seen: 99, Title: "changed"})
	s.Judge("n1", "harmless", "an old story")
	if err := s.Close(); err != nil {
		t.Fatal(err)
	}

	s = open(t, path)
	defer s.Close()
	var v map[string]int
	if ok, err := s.Get("x", &v); !ok || err != nil || v["a"] != 2 {
		t.Fatal(ok, err, v)
	}
	if ok, err := s.Get("nothing", &v); ok || err != nil {
		t.Fatal(ok, err)
	}
	f, err := s.Fills(ctx, 10)
	if err != nil || len(f) != 1 || f[0].Side != core.Sell || !f[0].Maker || f[0].Gain != 0.4 || f[0].Px != 350 {
		t.Fatalf("%+v %v", f, err)
	}
	j, err := s.Journal(ctx, 2, Notice, 10)
	if err != nil || len(j) != 2 || j[0].ID != 5 || j[1].ID != 3 {
		t.Fatalf("%+v %v", j, err)
	}
	if j, err = s.After(ctx, 1, Notice, 2); err != nil || len(j) != 2 || j[0].ID != 2 || j[1].ID != 3 {
		t.Fatalf("%+v %v", j, err)
	}
	if e := s.Log(Entry{}); e.ID != 6 {
		t.Fatalf("numbers must go on after a restart, got %d", e.ID)
	}
	n, err := s.News(ctx, 0, 100, 0, 1, 10)
	if err != nil || len(n) != 1 || n[0].Title != "one" || n[0].Verdict != "harmless" {
		t.Fatalf("%+v %v", n, err)
	}
	if !s.Known("n1") || s.Known("n2") {
		t.Fatal("known items")
	}
}

// Version 0.10.0 left files without a count of steps, and it names no columns. It must be able
// to use a file again after this version, because a person can go back to it. This can go when
// nobody uses 0.10.0 any more.
func TestAFileOfVersion0100(t *testing.T) {
	ctx, path := context.Background(), filepath.Join(t.TempDir(), "a.db")
	old, err := sql.Open("sqlite", path)
	if err != nil {
		t.Fatal(err)
	}
	defer old.Close()
	if _, err := old.Exec(steps[0]); err != nil {
		t.Fatal(err)
	}
	write := func(n int) {
		t.Helper()
		for _, q := range []string{
			`INSERT INTO kv VALUES ('k%d', '1')`,
			`INSERT INTO journal VALUES (%d, 10, 1, 'bot', 'start', 'hello')`,
			`INSERT INTO points VALUES (%d, 'paper', 1.5, 1, 350, -7, 90)`,
			`INSERT INTO prices VALUES (%d, 350)`,
			`INSERT INTO news VALUES ('n%d', 9, 10, 'Kraken', 1, 'one', 'https://x', 'delisting', 3, 'paused', '', '')`,
		} {
			if _, err := old.Exec(fmt.Sprintf(q, n)); err != nil {
				t.Fatalf("%s: %v", q, err)
			}
		}
	}
	write(1)

	s := open(t, path)
	n, err := s.News(ctx, 0, 100, 0, 3, 10)
	if err != nil || len(n) != 1 || n[0] != (News{ID: "n1", Time: 9, Seen: 10, Source: "Kraken", Tier: 1, Title: "one", URL: "https://x", Kind: "delisting", Weight: 3, Did: "paused"}) {
		t.Fatalf("%+v %v", n, err)
	}
	p, err := s.Points(ctx, "paper", 0, 100, 10)
	if err != nil || len(p) != 1 || p[0] != (Point{Time: 1, Mode: "paper", Profit: 1.5, Alone: 1, XMR: 350, Premium: -7, Held: 90}) {
		t.Fatalf("%+v %v", p, err)
	}
	if e := s.Log(Entry{Time: 11, Who: "bot"}); e.ID != 2 {
		t.Fatalf("the journal goes on at %d", e.ID)
	}
	if err := s.Close(); err != nil {
		t.Fatal(err)
	}
	var count int
	if err := old.QueryRow(`PRAGMA user_version`).Scan(&count); err != nil || count != len(steps) {
		t.Fatalf("the file counts %d of %d steps: %v", count, len(steps), err)
	}

	write(3)
	for table, columns := range map[string]int{"kv": 2, "fills": 11, "journal": 6, "points": 7, "news": 12, "prices": 2} {
		rows, err := old.Query(`SELECT * FROM ` + table)
		if err != nil {
			t.Fatal(err)
		}
		if c, err := rows.Columns(); err != nil || len(c) != columns {
			t.Errorf("0.10.0 reads %d columns from %s, and there are %d: %v", columns, table, len(c), err)
		}
		rows.Close()
	}
}

// The record of an order is in the file when the call returns, and a file that takes nothing
// is said at once: nobody may be shown where to send money without it.
func TestRecordsOfOrders(t *testing.T) {
	ctx, path := context.Background(), filepath.Join(t.TempDir(), "a.db")
	s := open(t, path)
	other, err := sql.Open("sqlite", path)
	if err != nil {
		t.Fatal(err)
	}
	defer other.Close()
	other.SetMaxOpenConns(1)
	read := func() (l []string) {
		rows, err := other.Query(`SELECT id || ' ' || data FROM orders ORDER BY id`)
		if err != nil {
			t.Fatal(err)
		}
		defer rows.Close()
		for rows.Next() {
			var v string
			if err := rows.Scan(&v); err != nil {
				t.Fatal(err)
			}
			l = append(l, v)
		}
		return l
	}
	one, err := s.SaveOrder(ctx, 0, map[string]string{"state": "asking"})
	if err != nil || one != 1 {
		t.Fatal(one, err)
	}
	if two, err := s.SaveOrder(ctx, 0, "second"); err != nil || two != 2 {
		t.Fatal(two, err)
	}
	if _, err := s.SaveOrder(ctx, one, map[string]string{"state": "open"}); err != nil {
		t.Fatal(err)
	}
	// Read by another connection at once, without Flush.
	if l := read(); !slices.Equal(l, []string{`1 {"state":"open"}`, `2 "second"`}) {
		t.Fatal(l)
	}
	if _, err := s.SaveOrder(ctx, 7, "none"); err == nil {
		t.Fatal("a record that is not there was changed")
	}

	if _, err := other.Exec("BEGIN IMMEDIATE"); err != nil {
		t.Fatal(err)
	}
	if _, err := s.SaveOrder(ctx, 0, "third"); err == nil {
		t.Fatal("nobody hears that the file does not take it")
	}
	if _, err := s.SaveOrder(ctx, one, "changed"); err == nil {
		t.Fatal("nobody hears that the file does not take it")
	}
	if _, err := other.Exec("ROLLBACK"); err != nil {
		t.Fatal(err)
	}
	// What failed is not tried again behind the caller's back.
	s.Put("x", 1)
	if err := s.Flush(); err != nil {
		t.Fatal(err)
	}
	if err := s.Close(); err != nil {
		t.Fatal(err)
	}
	s = open(t, path)
	defer s.Close()
	l, err := s.Orders(ctx)
	if err != nil || len(l) != 2 || l[0].ID != 1 || string(l[0].Data) != `{"state":"open"}` || l[1].ID != 2 {
		t.Fatalf("%+v %v", l, err)
	}
}

// A step that fails leaves the file as it was.
func TestAStepIsWholeOrNot(t *testing.T) {
	path := filepath.Join(t.TempDir(), "a.db")
	open(t, path).Close()
	good := steps
	defer func() { steps = good }()
	steps = append(slices.Clone(good), `CREATE TABLE extra (x); CREATE TABLE extra (x)`)
	if s, err := Open(path); err == nil {
		s.Close()
		t.Fatal("a step that fails must not pass")
	}
	steps[len(good)] = `CREATE TABLE extra (x)`
	s := open(t, path)
	defer s.Close()
	if _, err := s.db.Exec(`INSERT INTO extra VALUES (1)`); err != nil {
		t.Fatal(err)
	}
}

// At its first look the bot finds the news of months in one moment.
func TestNewsSeenTogetherComeByTheirTime(t *testing.T) {
	s := open(t, filepath.Join(t.TempDir(), "x.db"))
	defer s.Close()
	for i, at := range []int64{30, 10, 20} {
		s.AddNews(News{ID: fmt.Sprint(i), Time: at, Seen: 100, Weight: 1})
	}
	s.AddNews(News{ID: "late", Time: 5, Seen: 200, Weight: 1})
	l, err := s.News(context.Background(), 0, 300, 0, 1, 10)
	var times []int64
	for _, n := range l {
		times = append(times, n.Time)
	}
	if err != nil || !slices.Equal(times, []int64{5, 30, 20, 10}) {
		t.Fatal(times, err)
	}
}

// After a crash the exchange tells the bot again about its last trades.
func TestALiveTradeIsStoredOnce(t *testing.T) {
	s := open(t, filepath.Join(t.TempDir(), "x.db"))
	defer s.Close()
	f := Fill{Mode: "live", Fill: core.Fill{Time: 5, Coin: core.HXMR, Side: core.Buy, Px: 350, Sz: 0.5, ID: 77}, Gain: 0.4}
	s.AddFill(f)
	s.AddFill(f)
	f.Fill.ID = 78 // the next part of the same order, in the same millisecond
	s.AddFill(f)
	f.Mode = "paper" // these count from 1 again after each reset
	s.AddFill(f)
	s.AddFill(f)
	if err := s.Flush(); err != nil {
		t.Fatal(err)
	}
	if got, err := s.Fills(context.Background(), 10); err != nil || len(got) != 4 {
		t.Fatalf("%+v %v", got, err)
	}
}

func TestPointsAreThinned(t *testing.T) {
	const minute = 60_000
	ctx, now := context.Background(), int64(20*86_400_000)
	s := open(t, filepath.Join(t.TempDir(), "a.db"))
	defer s.Close()
	for i := int64(0); i < 20*1440; i += 5 {
		s.AddPoint(Point{Time: i * minute, Mode: "paper", Profit: float64(i)})
	}
	s.AddPoint(Point{Time: (20*1440 - 5) * minute, Mode: "live", Profit: -1}) // the same minute as the last one
	s.Flush()
	p, err := s.Points(ctx, "paper", now-86_400_000, now, 100)
	if err != nil || len(p) < 90 || len(p) > 110 {
		t.Fatalf("%d points, %v", len(p), err)
	}
	for i := 1; i < len(p); i++ {
		if p[i].Time <= p[i-1].Time {
			t.Fatal("not in order")
		}
	}
	for _, c := range []struct {
		mode             string
		began, at, wants int64
	}{{"paper", 0, 1003, 1000}, {"paper", 1002, 1003, 0}, {"live", 0, 5, 0}, {"live", 0, 20 * 1440, -1}} {
		if v := s.ProfitAt(c.mode, c.began*minute, c.at*minute); v != float64(c.wants) {
			t.Fatalf("%+v: %v", c, v)
		}
	}
	s.Thin(now)
	s.Flush()
	p, _ = s.Points(ctx, "paper", 0, now, 1<<30)
	if want := 14*288 + 6*144; len(p) != want {
		t.Fatalf("%d points left, want %d", len(p), want)
	}
	s.Thin(now + 80*86_400_000)
	s.Flush()
	p, _ = s.Points(ctx, "paper", 0, now, 1<<30)
	if want := 10*144 + 10*24; len(p) != want {
		t.Fatalf("%d points left after three months, want %d", len(p), want)
	}
}

// Each news item says what Monero did after it, as far as the price is known.
func TestWhatMoneroDidAfterNews(t *testing.T) {
	const minute, hour = int64(60_000), int64(3_600_000)
	s := open(t, filepath.Join(t.TempDir(), "a.db"))
	defer s.Close()
	at := 100 * hour
	for m := int64(-30); m <= 26*60; m++ { // the price falls by one dollar an hour from 400
		if m > 5*60 && m < 10*60 {
			continue // the exchange has nothing about these hours
		}
		s.AddPrice(at+m*minute, 400-float64(max(m, 0))/60)
	}
	for id, t := range map[string]int64{"old": at - 20*hour, "one": at + 30_000, "asleep": at + 4*hour + 30*minute, "new": at + 25*hour + 30*minute} {
		s.AddNews(News{ID: id, Time: t, Seen: t})
	}
	if last := s.LastPrice(); last != at+26*hour {
		t.Error("the newest price is from", last)
	}
	p, err := s.Prices(context.Background(), at, at+26*hour, 26)
	if err != nil || len(p) < 21 || len(p) > 23 || p[0][1] > 400 || p[len(p)-1] != [2]float64{float64(at + 26*hour), 374} {
		t.Error(p, err)
	}
	l, err := s.News(context.Background(), 0, at+26*hour, 370, 0, 10)
	if err != nil || len(l) != 4 {
		t.Fatal(l, err)
	}
	near := func(have *float64, want float64) bool {
		if have == nil || want == 0 {
			return have == nil && want == 0
		}
		return math.Abs(*have-want) < 1e-9
	}
	for _, n := range l {
		want := map[string][2]float64{
			"old":    {0, 0},                         // from before the first price
			"one":    {399.0/400 - 1, 376.0/400 - 1}, //
			"asleep": {0, 370/395.5 - 1},             // no price an hour later; the day is not over
			"new":    {370/(400-25.5) - 1, 0},        // the hour is not over
		}[n.ID]
		if !near(n.Hour, want[0]) || !near(n.Day, want[1]) {
			t.Errorf("%s: %v %v, want %v", n.ID, n.Hour, n.Day, want)
		}
	}
}

// An item that reports an event comes with its publisher and with what came of the event.
func TestReportsAndEvents(t *testing.T) {
	ctx := context.Background()
	s := open(t, filepath.Join(t.TempDir(), "x.db"))
	defer s.Close()
	day := int64(86_400_000)
	s.AddNews(News{ID: "a", Time: 1, Seen: day, Weight: 3, Publisher: "not kept here"})
	s.AddNews(News{ID: "b", Time: 2, Seen: 2 * day, Weight: 3})
	s.AddReport(Report{ID: "a", Event: "a", What: "outage", Publisher: "One", Tier: 2, Words: "w", Cites: "Two", Time: 1, Seen: day, Weight: 3, Witness: true})
	s.AddReport(Report{ID: "a", Event: "other", What: "outage", Publisher: "Two"})
	s.SetEvent(Event{ID: "a", Grade: 0, Status: "waits", Until: 100})
	n, err := s.NewsItem(ctx, "a")
	if err != nil || n.Publisher != "One" || n.Event != "a" || n.Status != "waits" || n.Grade != 0 {
		t.Fatalf("%+v %v", n, err)
	}
	if n, err = s.NewsItem(ctx, "b"); err != nil || n.Publisher != "" || n.Event != "" {
		t.Fatalf("%+v %v", n, err)
	}
	s.Lapse(100, "over")
	if e, err := s.Event(ctx, "a"); err != nil || e.Status != "waits" {
		t.Fatalf("%+v %v", e, err)
	}
	s.Lapse(101, "over")
	if e, err := s.Event(ctx, "a"); err != nil || e != (Event{ID: "a", Status: "over"}) {
		t.Fatalf("%+v %v", e, err)
	}
	for _, c := range []struct {
		what  string
		since int64
		n     int
	}{{"outage", 0, 1}, {"outage", day, 1}, {"outage", day + 1, 0}, {"hack", 0, 0}} {
		if l, err := s.Reports(ctx, c.what, c.since); err != nil || len(l) != c.n {
			t.Errorf("%s since %d: %+v %v", c.what, c.since, l, err)
		}
	}
	// A report comes with what became of its event.
	s.SetEvent(Event{ID: "a", Grade: 3, Held: 2, At: 7, Status: "held"})
	want := Report{ID: "a", Event: "a", What: "outage", Publisher: "One", Tier: 2, Words: "w", Cites: "Two", Time: 1, Seen: day, Weight: 3, Witness: true, Grade: 3, Held: 2, HeldAt: 7}
	if r, err := s.Report(ctx, "a"); err != nil || r != want {
		t.Fatalf("%+v %v", r, err)
	}
	if r, err := s.Report(ctx, "b"); err != nil || r != (Report{}) {
		t.Fatalf("%+v %v", r, err)
	}
	// What the news forget after three months, the reports and events forget too, and only that.
	s.AddReport(Report{ID: "b", Event: "b", What: "outage", Publisher: "Two", Seen: 2 * day})
	s.SetEvent(Event{ID: "b", Status: "waits"})
	s.Thin(day + day/2 + 90*day)
	if r, _ := s.Report(ctx, "a"); r != (Report{}) {
		t.Fatalf("%+v", r)
	}
	if e, _ := s.Event(ctx, "a"); e != (Event{ID: "a"}) {
		t.Fatalf("%+v", e)
	}
	if e, _ := s.Event(ctx, "b"); e.Status != "waits" {
		t.Fatalf("the event of a kept item is gone: %+v", e)
	}
}
