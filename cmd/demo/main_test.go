package main

import (
	"encoding/json"
	"fmt"
	"net/http"
	"net/http/cookiejar"
	"net/http/httptest"
	"os"
	"regexp"
	"slices"
	"strconv"
	"strings"
	"testing"
	"time"

	"github.com/fluffypony/wagyubot/internal/bot"
	"github.com/fluffypony/wagyubot/internal/engine"
)

const site = "../../internal/web/site"

// The dashboard says what the settings mean in dollars, so it has its own copy of the
// numbers. This is what keeps the copy true.
func TestDashboardRulesMatchTheEngine(t *testing.T) {
	raw, err := os.ReadFile(site + "/rules.js")
	if err != nil {
		t.Fatal(err)
	}
	js := string(raw)
	for name, want := range map[string]float64{"MIN_BUDGET": engine.MinBudget, "MAX_BUDGET": engine.MaxBudget} {
		m := regexp.MustCompile(name + ` = (\d+);`).FindStringSubmatch(js)
		if m == nil || m[1] != strconv.Itoa(int(want)) {
			t.Errorf("%s is %v in rules.js, the engine says %v", name, m, want)
		}
	}
	for _, risk := range engine.RiskLevels {
		c := engine.Controls{Budget: 1000, Risk: risk, News: "off"}
		want := fmt.Sprintf("%s: { cap: %v, day: %v, total: %v }", risk, c.Params().Cap, c.Losses().Day, c.Losses().Total)
		if !strings.Contains(js, want) {
			t.Errorf("rules.js must hold %q", want)
		}
	}
	for _, news := range engine.NewsLevels {
		if !strings.Contains(js, "  "+news+": [") {
			t.Errorf("rules.js says nothing about news %q", news)
		}
	}
}

// Every scene must answer all that the page asks for, with the real types.
func TestScenes(t *testing.T) {
	d := &demo{def: "good", every: time.Hour, scenes: map[string]*world{}}
	s := httptest.NewServer(d.handler(site))
	defer s.Close()
	for _, scene := range scenes {
		t.Run(scene.name, func(t *testing.T) {
			jar, _ := cookiejar.New(nil)
			c := &http.Client{Jar: jar, Timeout: 5 * time.Second}
			page, err := c.Get(s.URL + "/?scene=" + scene.name)
			if err != nil || page.StatusCode != 200 || page.Header.Get("Content-Security-Policy") == "" {
				t.Fatal("no page", err)
			}
			page.Body.Close()
			for _, path := range []string{"/api/state", "/api/fills", "/api/journal", "/api/news", "/api/history?range=all"} {
				r, err := c.Get(s.URL + path)
				if err != nil {
					t.Fatal(path, err)
				}
				defer r.Body.Close()
				if scene.name == "locked" {
					if r.StatusCode != http.StatusUnauthorized {
						t.Fatal(path, "let in")
					}
					continue
				}
				dec := json.NewDecoder(r.Body)
				if path == "/api/state" {
					dec.DisallowUnknownFields()
					var st bot.State
					if err := dec.Decode(&st); err != nil {
						t.Fatal(err)
					}
					if st.Phase == "" || st.Headline == "" || st.Orders == nil || st.Limits == nil || st.Needs == nil || st.Agent.Can == nil || len(st.Ladder.Rungs) != len(engine.Rungs) {
						t.Fatalf("a part is missing: %+v", st)
					}
					continue
				}
				var list []any
				if err := dec.Decode(&list); err != nil || list == nil {
					t.Fatal(path, "is not a list", err)
				}
			}
		})
	}
}

// The refusals that the page must handle.
func TestCommands(t *testing.T) {
	w := newWorld("live", time.Now(), time.Hour)
	c := w.controls
	c.Risk = "bold"
	if _, ok := w.set(c, false).(*bot.Confirm); !ok {
		t.Fatal("more risk with real money needs a yes")
	}
	if err := w.set(c, true); err != nil || w.controls.Risk != "bold" {
		t.Fatal(err)
	}
	if w.goPaper(true) == nil {
		t.Fatal("left real money while it holds HXMR")
	}
	w.stop(true)
	if err := w.goPaper(false); err != nil {
		t.Fatal(err)
	}
	if st := w.state(time.Now()); st.Mode != bot.Paper || slices.ContainsFunc(st.Limits, func(l bot.Limit) bool { return l.From == engine.You }) {
		t.Fatalf("%+v", st.Limits)
	}

	// A bot without a working key cannot empty the account, so the person decides.
	w = newWorld("deadkey", time.Now(), time.Hour)
	if st := w.state(time.Now()); st.Phase != bot.Blind || len(st.Orders) > 0 {
		t.Fatalf("%+v", st)
	}
	if _, ok := w.goPaper(false).(*bot.Confirm); !ok {
		t.Fatal("left the account as it is without a yes")
	}
	if err := w.goPaper(true); err != nil || w.state(time.Now()).Mode != bot.Paper {
		t.Fatal(err)
	}
}
