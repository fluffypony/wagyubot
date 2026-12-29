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
	"github.com/fluffypony/wagyubot/internal/drain"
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
	d := &demo{def: "good", every: time.Hour, dir: t.TempDir(), scenes: map[string]*world{}}
	s := httptest.NewServer(d.handler(site))
	defer s.Close()
	defer func() {
		for _, w := range d.scenes {
			w.swaps.close()
		}
	}()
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
					if st.Phase == "" || st.Headline == "" || st.Orders == nil || st.Limits == nil || st.Needs == nil || st.Agent.Can == nil || st.Calls.Missing == nil || len(st.Ladder.Rungs) != len(engine.Rungs) {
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

// Every scene of the drain must come up with its orders, and the drain must take a person
// from a coin to an address without a wallet.
func TestDrainScenes(t *testing.T) {
	d := &demo{def: "good", every: time.Hour, dir: t.TempDir(), scenes: map[string]*world{}}
	s := httptest.NewServer(d.handler(site))
	defer s.Close()
	defer func() {
		for _, w := range d.scenes {
			w.swaps.close()
		}
	}()
	jar, _ := cookiejar.New(nil)
	c := &http.Client{Jar: jar, Timeout: 5 * time.Second}
	open := func(scene string) {
		r, err := c.Get(s.URL + "/?scene=" + scene)
		if err != nil {
			t.Fatal(err)
		}
		r.Body.Close()
	}
	call := func(path, body string, into any) {
		var r *http.Response
		var err error
		if body == "" {
			r, err = c.Get(s.URL + path)
		} else {
			r, err = c.Post(s.URL+path, "application/json", strings.NewReader(body))
		}
		if err != nil {
			t.Fatal(path, err)
		}
		defer r.Body.Close()
		dec := json.NewDecoder(r.Body)
		if r.StatusCode != 200 {
			var no map[string]string
			_ = dec.Decode(&no)
			t.Fatal(path, r.StatusCode, no["error"])
		}
		if err := dec.Decode(into); err != nil {
			t.Fatal(path, err)
		}
	}

	for scene, want := range map[string][]string{"drain": {}, "swap": {"awaiting_deposit", "refunded", "completed"},
		"swapping": {"processing"}, "swapneeds": {"action_required"}, "swapdone": {"completed"}} {
		open(scene)
		var v drain.View
		call("/api/drain", "", &v)
		var states []string
		for _, o := range v.Orders {
			states = append(states, o.State)
		}
		if !slices.Equal(states, want) && len(states)+len(want) > 0 {
			t.Errorf("%s: %v, want %v", scene, states, want)
		}
		if v.Account == "" {
			t.Errorf("%s: no account", scene)
		}
	}

	open("good") // no account has been shown here
	var text map[string]string
	call("/api/drain/challenge", `{"address":"0x0000000000000000000000000000000000000001"}`, &text)
	var v drain.View
	call("/api/drain/prove", `{"signature":"0x`+strings.Repeat("ab", 65)+`"}`, &v)
	for _, coin := range v.Coins {
		var e drain.Estimate
		call("/api/drain/quote", fmt.Sprintf(`{"chain":%d,"address":%q,"amount":"2000000"}`, coin.Chain, coin.Address), &e)
	}
	var e drain.Estimate
	call("/api/drain/quote", `{"chain":1,"address":"0x6982508145454Ce325dDbE47a25d4ec3d2311933","amount":"8000000"}`, &e)
	call("/api/drain/order", fmt.Sprintf(`{"chain":1,"address":"0x6982508145454Ce325dDbE47a25d4ec3d2311933","amount":"8000000","seenAccount":%q,"seenOut":%q}`, e.Account, e.Out), &v)
	if len(v.Orders) != 1 || v.Orders[0].Deposit == nil || v.Orders[0].Deposit.Address == "" {
		t.Fatalf("%+v", v.Orders)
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

// The page behind the dialog agrees with it: no orders while Monero is taken out, and no
// card of a call while a deposit is open.
func TestSceneOfMoneroAgreesWithItsDialog(t *testing.T) {
	d := &demo{def: "good", every: time.Hour, dir: t.TempDir(), scenes: map[string]*world{}}
	s := httptest.NewServer(d.handler(site))
	defer s.Close()
	defer func() {
		for _, w := range d.scenes {
			w.swaps.close()
		}
	}()
	// open chooses a scene, as a browser does, and returns what reads its state.
	open := func(scene string) (*http.Client, func() bot.State) {
		jar, _ := cookiejar.New(nil)
		c := &http.Client{Jar: jar, Timeout: 20 * time.Second}
		get := func(path string, into any) {
			r, err := c.Get(s.URL + path)
			if err != nil {
				t.Fatal(err)
			}
			defer r.Body.Close()
			if into != nil {
				if err := json.NewDecoder(r.Body).Decode(into); err != nil {
					t.Fatal(err)
				}
			}
		}
		get("/?scene="+scene, nil)
		get("/api/drain", nil)
		return c, func() (out bot.State) {
			get("/api/state", &out)
			return out
		}
	}
	_, state := open("outsign")
	if s := state(); s.Phase != bot.Paused || len(s.Orders) != 0 || !strings.Contains(s.Headline, "take out Monero") {
		t.Fatal(s.Phase, s.Headline, s.Orders)
	}
	c, state := open("call")
	if state().Calls.Now == nil {
		t.Fatal("no call to answer")
	}
	r, err := c.Post(s.URL+"/api/drain/in", "application/json", strings.NewReader(`{"amount":"1","address":"`+demoMonero+`"}`))
	if err != nil || r.StatusCode != http.StatusOK {
		t.Fatal(r.Status, err)
	}
	r.Body.Close()
	if now := state().Calls.Now; now != nil {
		t.Fatalf("%+v", now)
	}
}
