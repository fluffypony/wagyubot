// Package outside is this program's only way to the internet. Whoever wants to ask somebody
// names the hosts, so a search for this package finds all of them.
package outside

import (
	"fmt"
	"net/http"
	"net/url"
	"slices"
	"strings"
	"time"
)

// Client returns a client that asks only these hosts, by https, also when an answer sends it
// to another one. A timeout of 0 is none.
func Client(timeout time.Duration, hosts ...string) *http.Client {
	return &http.Client{Timeout: timeout, Transport: only{hosts, http.DefaultTransport}}
}

// To returns a client that asks only the host of this address.
func To(address string, timeout time.Duration) *http.Client {
	u, err := url.Parse(address)
	if err != nil {
		return Client(timeout) // it refuses everything
	}
	return Client(timeout, u.Host)
}

type only struct {
	hosts []string
	next  http.RoundTripper
}

// scheme is https. Only a port on this computer, where the tests have a false exchange, is
// asked in the open.
func scheme(host string) string {
	if strings.HasPrefix(host, "127.0.0.1:") {
		return "http"
	}
	return "https"
}

// RoundTrip sees every request, also those that follow a redirect.
func (o only) RoundTrip(r *http.Request) (*http.Response, error) {
	if r.URL.Scheme != scheme(r.URL.Host) || !slices.Contains(o.hosts, r.URL.Host) {
		if r.Body != nil {
			r.Body.Close()
		}
		return nil, fmt.Errorf("refused to ask %s://%s", r.URL.Scheme, r.URL.Host)
	}
	return o.next.RoundTrip(r)
}
