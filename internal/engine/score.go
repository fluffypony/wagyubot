package engine

import "math"

// Score measures an account against the money that was put into it.
type Score struct {
	USD  float64 `json:"usd"`  // put in, minus taken out
	Peak float64 `json:"peak"` // best profit so far

	Hour int64       `json:"hour"`
	Best [24]float64 `json:"best"` // best profit in each of the last 24 hours
}

// Profit since the start.
func (s *Score) Profit(equity float64) float64 { return equity - s.USD }

// Update takes the profit of this moment and returns how far it is below the best of
// the last 24 hours, and below the best ever.
func (s *Score) Update(now int64, profit float64) (day, total float64) {
	hour := now / 3_600_000
	if s.Hour == 0 || hour-s.Hour > 24 {
		s.Hour = hour - 24
	}
	for s.Hour < hour {
		s.Hour++
		s.Best[s.Hour%24] = profit
	}
	s.Best[hour%24] = math.Max(s.Best[hour%24], profit)
	s.Peak = math.Max(s.Peak, profit)
	for _, b := range s.Best {
		day = math.Max(day, b-profit)
	}
	return day, s.Peak - profit
}

// Restart makes the loss limits count from this moment.
func (s *Score) Restart(now int64, profit float64) {
	s.Peak, s.Hour = profit, now/3_600_000
	for i := range s.Best {
		s.Best[i] = profit
	}
}
