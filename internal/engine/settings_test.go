package engine

import "testing"

func TestRiskierNamesAll(t *testing.T) {
	old := Controls{Budget: 1000, Risk: "calm", News: "fast"}
	for c, want := range map[Controls]string{
		old: "",
		{Budget: 900, Risk: "calm", News: "fast"}:   "",
		{Budget: 2000, Risk: "calm", News: "fast"}:  "a larger budget",
		{Budget: 2000, Risk: "bold", News: "fast"}:  "a larger budget and more risk",
		{Budget: 2000, Risk: "bold", News: "guard"}: "a larger budget, more risk and less attention to news",
		{Budget: 900, Risk: "steady", News: "off"}:  "more risk and less attention to news",
	} {
		if got := c.Riskier(old); got != want {
			t.Errorf("%+v: %q, want %q", c, got, want)
		}
	}
}
