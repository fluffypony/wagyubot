//go:build !js

package hl

import (
	"encoding/json"
	"io"
	"net/http"
	"net/http/httptest"
	"sync"
	"testing"
	"time"
)

// The exchange takes each nonce once per key. Two Exchanges that sign with one key at the
// same moment must not use one twice.
func TestTwoExchangesShareTheNonces(t *testing.T) {
	key := mustKey(t)
	var mu sync.Mutex
	seen := map[uint64]bool{}
	s := httptest.NewServer(http.HandlerFunc(func(w http.ResponseWriter, r *http.Request) {
		var a struct{ Nonce uint64 }
		err := json.NewDecoder(r.Body).Decode(&a)
		mu.Lock()
		defer mu.Unlock()
		if err != nil || seen[a.Nonce] {
			t.Errorf("nonce %d twice, %v", a.Nonce, err)
		}
		seen[a.Nonce] = true
		_, _ = io.WriteString(w, `{"status":"ok","response":{"type":"default"}}`)
	}))
	defer s.Close()
	c := NewClient(s.URL)
	var all sync.WaitGroup
	for _, x := range []*Exchange{NewExchange(c, key), NewExchange(c, key)} {
		for range 5 {
			all.Go(func() {
				for range 10 {
					if err := x.ScheduleCancel(t.Context(), time.Now().Add(time.Minute)); err != nil {
						t.Error(err)
					}
				}
			})
		}
	}
	all.Wait()
	if len(seen) != 100 {
		t.Fatalf("%d actions of 100", len(seen))
	}
}
