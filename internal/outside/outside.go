// Package outside is this program's only way to the internet. Whoever wants to ask somebody
// names the hosts, so a search for outside.Client finds all of them.
package outside

import (
	"fmt"
	"net/http"
	"slices"
	"time"
)

// Client returns a client that asks only these hosts, by https, also when an answer sends it
// to another one. A timeout of 0 is none.
func Client(timeout time.Duration, hosts ...string) *http.Client {
	return &http.Client{Timeout: timeout, Transport: only{hosts, http.DefaultTransport}}
}

type only struct {
	hosts []string
	next  http.RoundTripper
}

// RoundTrip sees every request, also those that follow a redirect.
func (o only) RoundTrip(r *http.Request) (*http.Response, error) {
	if r.URL.Scheme != "https" || !slices.Contains(o.hosts, r.URL.Host) {
		if r.Body != nil {
			r.Body.Close()
		}
		return nil, fmt.Errorf("refused to ask %s://%s", r.URL.Scheme, r.URL.Host)
	}
	return o.next.RoundTrip(r)
}
