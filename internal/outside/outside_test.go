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
		"http://127.0.0.1:81/x":                        true,
		"http://127.0.0.1:82/x":                        false,
		"https://127.0.0.1:81/x":                       false,
		"http://127.0.0.1:81@evil.example/x":           false,
		"http://127.0.0.1:81.evil.example/x":           false,
		"https://a.example@evil.example/x":             false,
		"https://a.example/away/https://evil.example/": false,
		"https://a.example/away/http://a.example/":     false,
	} {
		web := &answers{}
		c := Client(time.Second, "a.example", "b.example", "127.0.0.1:81")
		c.Transport = only{c.Transport.(only).hosts, web}
		res, err := c.Get(url)
		if (err == nil) != good {
			t.Errorf("%s: %v", url, err)
		}
		if err == nil {
			res.Body.Close()
		}
		for _, asked := range web.asked {
			if !strings.HasPrefix(asked, "https://a.example/") && !strings.HasPrefix(asked, "https://b.example/") && !strings.HasPrefix(asked, "http://127.0.0.1:81/") {
				t.Errorf("%s: it asked %s", url, asked)
			}
		}
	}
}

func TestToOneAddress(t *testing.T) {
	for address, asks := range map[string]string{
		"https://a.example/x?y":     "https://a.example/z",
		"wss://a.example/x":         "https://a.example/z",
		"http://127.0.0.1:81":       "http://127.0.0.1:81/z",
		"":                          "",
		"https://a.example:port/":   "",
		"https://a.example@b.test/": "https://b.test/z",
	} {
		hosts := To(address, 0).Transport.(only).hosts
		for _, url := range []string{"https://a.example/z", "https://b.test/z", "http://127.0.0.1:81/z"} {
			web := &answers{}
			c := Client(0)
			c.Transport = only{hosts, web}
			if res, err := c.Get(url); err == nil {
				res.Body.Close()
			}
			if got := strings.Join(web.asked, " "); (got != "") != (url == asks) {
				t.Errorf("%q: asked %q for %s", address, got, url)
			}
		}
	}
}
