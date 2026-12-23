package store

import (
	"context"
	"os"
	"path/filepath"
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
	if e := s.Log(Entry{}); e.ID != 6 {
		t.Fatalf("numbers must go on after a restart, got %d", e.ID)
	}
	n, err := s.News(ctx, 0, 1, 10)
	if err != nil || len(n) != 1 || n[0].Title != "one" || n[0].Verdict != "harmless" {
		t.Fatalf("%+v %v", n, err)
	}
	if !s.Known("n1") || s.Known("n2") {
		t.Fatal("known items")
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
	s.AddPoint(Point{Time: now, Mode: "live", Profit: -1})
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
	if v, _, ok := s.ProfitAt("paper", 1003*minute); !ok || v != 1000 {
		t.Fatal(v, ok)
	}
	if _, _, ok := s.ProfitAt("live", 5); ok {
		t.Fatal("there was no live account then")
	}
	s.Thin(now)
	s.Flush()
	p, _ = s.Points(ctx, "paper", 0, now, 1<<30)
	if want := 14*288 + 6*24; len(p) != want {
		t.Fatalf("%d points left, want %d", len(p), want)
	}
}
