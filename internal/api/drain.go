package api

import (
	"net/http"

	"github.com/fluffypony/wagyubot/internal/drain"
)

// The drain swaps a coin that a person has into USDC, and takes Monero out and in through
// Wagyu's bridge. Only a person may use it, or even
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
	messageRequest struct {
		ID      int64  `json:"id"`
		ChainID uint64 `json:"chainId"` // the chain that the wallet is on
	}
	signedRequest struct {
		ID        int64  `json:"id"`
		Signature string `json:"signature"`
	}
	cancelRequest struct {
		ID int64 `json:"id"`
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

	// Monero out, and Monero in for a call. The HXMR leaves only with a signature of the
	// account's own wallet.
	s.handle("POST /api/drain/out/quote", true, func(_ string, r *http.Request) (any, error) {
		q, err := read[drain.OutRequest](r)
		if err != nil {
			return nil, err
		}
		return d().QuoteOut(r.Context(), q)
	})
	s.handle("POST /api/drain/out", true, func(_ string, r *http.Request) (any, error) {
		q, err := read[drain.OutRequest](r)
		if err != nil {
			return nil, err
		}
		return d().Out(r.Context(), q)
	})
	s.handle("POST /api/drain/out/message", true, func(_ string, r *http.Request) (any, error) {
		q, err := read[messageRequest](r)
		if err != nil {
			return nil, err
		}
		return d().Message(q.ID, q.ChainID)
	})
	s.handle("POST /api/drain/out/sign", true, func(_ string, r *http.Request) (any, error) {
		q, err := read[signedRequest](r)
		if err != nil {
			return nil, err
		}
		return d().Sign(q.ID, q.Signature)
	})
	s.handle("POST /api/drain/out/cancel", true, func(_ string, r *http.Request) (any, error) {
		q, err := read[cancelRequest](r)
		if err != nil {
			return nil, err
		}
		return d().Cancel(q.ID)
	})
	s.handle("POST /api/drain/in", true, func(_ string, r *http.Request) (any, error) {
		q, err := read[drain.InRequest](r)
		if err != nil {
			return nil, err
		}
		return d().In(r.Context(), q)
	})
}
