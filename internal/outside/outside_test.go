package outside

import (
	"io"
	"net/http"
	"strings"
	"testing"
	"time"
)

// answers stands for the internet. It sends /away/HOST to that host.
type answers struct{ asked []string }

func (a *answers) RoundTrip(r *http.Request) (*http.Response, error) {
	a.asked = append(a.asked, r.URL.String())
	res := &http.Response{StatusCode: 200, Header: http.Header{}, Body: io.NopCloser(strings.NewReader("hello")), Request: r}
	if to, ok := strings.CutPrefix(r.URL.Path, "/away/"); ok {
		res.StatusCode = 302
		res.Header.Set("Location", to)
	}
	return res, nil
}

func TestOnlyTheNamedHosts(t *testing.T) {
	for url, good := range map[string]bool{
		"https://a.example/x":                          true,
		"https://b.example/x":                          true,
		"https://a.example/away//y":                    true,
		"https://a.example/away/https://b.example/":    true,
		"http://a.example/x":                           false,
		"https://a.example:8443/x":                     false,
		"https://evil.example/x":                       false,
		"https://x.a.example/x":                        false,
		"https://127.0.0.1/x":                          false,
		"https://a.example@evil.example/x":             false,
		"https://a.example/away/https://evil.example/": false,
		"https://a.example/away/http://a.example/":     false,
	} {
		web := &answers{}
		c := Client(time.Second, "a.example", "b.example")
		c.Transport = only{c.Transport.(only).hosts, web}
		res, err := c.Get(url)
		if (err == nil) != good {
			t.Errorf("%s: %v", url, err)
		}
		if err == nil {
			res.Body.Close()
		}
		for _, asked := range web.asked {
			if !strings.HasPrefix(asked, "https://a.example/") && !strings.HasPrefix(asked, "https://b.example/") {
				t.Errorf("%s: it asked %s", url, asked)
			}
		}
	}
}
