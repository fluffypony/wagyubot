package api

import (
	"net/http"

	"github.com/fluffypony/wagyubot/internal/drain"
)

// The drain swaps a coin that a person has into USDC. Only a person may use it, or even
// look at it: it shows where to send money. Nothing here takes the address that the USDC
// goes to: that is the live account, or one whose wallet signed for it.
type (
	challengeRequest struct {
		Address string `json:"address"`
	}
	coinRequest struct {
		Chain   int64  `json:"chain"`
		Address string `json:"address"`
	}
	refundRequest struct {
		ID      int64  `json:"id"`
		Address string `json:"address"` // where Wagyu is to send a deposit back
	}
)

func (s *Server) drainRoutes() {
	d := s.bot.Drain // looked up per request, as everything about the bot is
	s.handle("GET /api/drain", true, func(string, *http.Request) (any, error) { return d().View(), nil })
	s.handle("POST /api/drain/challenge", true, func(_ string, r *http.Request) (any, error) {
		q, err := read[challengeRequest](r)
		if err != nil {
			return nil, err
		}
		text, err := d().Challenge(q.Address)
		return map[string]string{"text": text}, err
	})
	s.handle("POST /api/drain/prove", true, func(_ string, r *http.Request) (any, error) {
		q, err := read[signatureRequest](r)
		if err != nil {
			return nil, err
		}
		if err := d().Prove(q.Signature); err != nil {
			return nil, err
		}
		return d().View(), nil
	})
	s.handle("POST /api/drain/coin", true, func(_ string, r *http.Request) (any, error) {
		q, err := read[coinRequest](r)
		if err != nil {
			return nil, err
		}
		return d().Coin(r.Context(), q.Chain, q.Address)
	})
	s.handle("POST /api/drain/quote", true, func(_ string, r *http.Request) (any, error) {
		q, err := read[drain.Request](r)
		if err != nil {
			return nil, err
		}
		return d().Quote(r.Context(), q)
	})
	s.handle("POST /api/drain/order", true, func(_ string, r *http.Request) (any, error) {
		q, err := read[drain.Request](r)
		if err != nil {
			return nil, err
		}
		return d().Order(r.Context(), q)
	})
	s.handle("POST /api/drain/refund", true, func(_ string, r *http.Request) (any, error) {
		q, err := read[refundRequest](r)
		if err != nil {
			return nil, err
		}
		return d().Refund(r.Context(), q.ID, q.Address)
	})
}
