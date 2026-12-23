package api

import (
	"net/http"
	"net/http/httptest"
	"strconv"
	"strings"
	"testing"
	"testing/fstest"
	"time"
)

// Neither a session nor a one-time code lasts for ever.
func TestWhatIsOverOpensNothing(t *testing.T) {
	s, err := New(nil, t.TempDir(), Port, fstest.MapFS{})
	if err != nil {
		t.Fatal(err)
	}
	over := time.Now().Add(-time.Second)
	s.sessions["old"], s.codes["late"] = over, over
	for _, r := range []*http.Request{
		httptest.NewRequest("POST", "/api/login", strings.NewReader("{}")),
		httptest.NewRequest("POST", "/api/session", strings.NewReader(`{"code":"late"}`)),
	} {
		r.Host = "127.0.0.1:" + strconv.Itoa(s.port)
		r.Header.Set("Authorization", "Bearer old")
		r.Header.Set("Content-Type", "application/json")
		w := httptest.NewRecorder()
		s.ServeHTTP(w, r)
		if w.Code != http.StatusUnauthorized {
			t.Errorf("%s: HTTP %d %s", r.URL, w.Code, w.Body)
		}
	}
}
