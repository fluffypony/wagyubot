package engine

import "math"

// Score measures an account against the money that was put into it.
type Score struct {
	USD  float64 `json:"usd"`  // put in, minus taken out
	Peak float64 `json:"peak"` // best profit so far

	Hour int64       `json:"hour"`
	Best [24]float64 `json:"best"` // best profit in each of the last 24 hours

	Anew bool `json:"anew"` // losses count from the next Update
}

// Profit since the start.
func (s *Score) Profit(equity float64) float64 { return equity - s.USD }

// Update takes the profit of this moment and returns how far it is below the best of
// the last 24 hours, and below the best ever.
func (s *Score) Update(now int64, profit float64) (day, total float64) {
	hour := now / 3_600_000
	if s.Anew {
		s.Anew, s.Peak, s.Hour = false, profit, 0
	}
	if s.Hour == 0 || hour-s.Hour > 24 {
		s.Hour = hour - 24
	}
	for s.Hour < hour {
		s.Hour++
		s.Best[s.Hour%24] = profit
	}
	s.Best[hour%24] = math.Max(s.Best[hour%24], profit)
	s.Peak = math.Max(s.Peak, profit)
	return s.Losses(profit)
}

// Forgive counts the loss of the last 24 hours, the loss altogether, or both from this
// profit on.
func (s *Score) Forgive(profit float64, day, total bool) {
	if day {
		for i := range s.Best {
			s.Best[i] = profit
		}
	}
	if total {
		s.Peak = profit
	}
}

// Losses says how far a profit is below the best of the last 24 hours, and below the
// best ever.
func (s *Score) Losses(profit float64) (day, total float64) {
	if s.Anew {
		return 0, 0
	}
	for _, b := range s.Best {
		day = math.Max(day, b-profit)
	}
	return day, math.Max(0, s.Peak-profit)
}
