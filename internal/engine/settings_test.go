package engine

import (
	"fmt"
	"os"
	"strings"
	"testing"

	"github.com/fluffypony/wagyubot/internal/core"
	"github.com/fluffypony/wagyubot/internal/market"
	"github.com/fluffypony/wagyubot/internal/strategy"
)

// The home page shows where the bot would stand now, with its own copy of these numbers.
func TestTheHomePageKnowsTheSettings(t *testing.T) {
	js, err := os.ReadFile("../../site/src/market.js")
	if err != nil {
		t.Fatal(err)
	}
	for _, want := range []string{
		fmt.Sprintf("CLIP = %g;", Steady.Budget*Steady.Clip), fmt.Sprintf("EDGE = %g;", Steady.Edge), fmt.Sprintf("STEP = %g;", Steady.Step), fmt.Sprintf("GIVE = %g;", Steady.Give),
		fmt.Sprintf("MAKER = %g;", core.Bps(core.BaseFees.SpotMaker)), fmt.Sprintf("HEDGE = %g + 1;", core.Bps(core.BaseFees.PerpTaker)),
		fmt.Sprintf("Math.sqrt(variance), %g)", strategy.Swing(market.New())),
	} {
		if !strings.Contains(string(js), want) {
			t.Errorf("site/src/market.js does not have %q", want)
		}
	}
}

func TestRiskierNamesAll(t *testing.T) {
	old := Controls{Budget: 1000, Risk: "calm", News: "fast"}
	for c, want := range map[Controls]string{
		old: "",
		{Budget: 900, Risk: "calm", News: "fast"}:   "",
		{Budget: 2000, Risk: "calm", News: "fast"}:  "a larger budget",
		{Budget: 2000, Risk: "bold", News: "fast"}:  "a larger budget and more risk",
		{Budget: 2000, Risk: "bold", News: "guard"}: "a larger budget, more risk and a weaker reaction to news",
		{Budget: 900, Risk: "steady", News: "off"}:  "more risk and a weaker reaction to news",
	} {
		if got := c.Riskier(old); got != want {
			t.Errorf("%+v: %q, want %q", c, got, want)
		}
	}
}
