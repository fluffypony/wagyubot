package client_test

import (
	"context"
	"encoding/json"
	"errors"
	"io"
	"net"
	"net/http"
	"os"
	"path/filepath"
	"strconv"
	"strings"
	"sync"
	"testing"

	"github.com/fluffypony/wagyubot/internal/api"
	"github.com/fluffypony/wagyubot/internal/client"
)

var ctx = context.Background()

const (
	person = "1111111111111111111111111111111111111111111111111111111111111111"
	agent  = "2222222222222222222222222222222222222222222222222222222222222222"
)

// listener is a program on the port. It writes down all that it was sent.
type listener struct {
	mu   sync.Mutex
	seen []string
}

func (l *listener) all() string {
	l.mu.Lock()
	defer l.mu.Unlock()
	return strings.Join(l.seen, "\n")
}

func serve(t *testing.T, answer func(w http.ResponseWriter, r *http.Request)) (l *listener, dir string, port int) {
	t.Helper()
	dir = t.TempDir()
	for name, token := range map[string]string{api.PersonToken: person, api.AgentToken: agent} {
		if err := os.WriteFile(filepath.Join(dir, name), []byte(token), 0o600); err != nil {
			t.Fatal(err)
		}
	}
	in, err := net.Listen("tcp", "127.0.0.1:0")
	if err != nil {
		t.Fatal(err)
	}
	l = &listener{}
	srv := &http.Server{Handler: http.HandlerFunc(func(w http.ResponseWriter, r *http.Request) {
		b, _ := io.ReadAll(r.Body)
		head, _ := json.Marshal(r.Header)
		l.mu.Lock()
		l.seen = append(l.seen, r.RemoteAddr+" "+r.Method+" "+r.URL.String()+" "+string(head)+" "+string(b))
		l.mu.Unlock()
		answer(w, r)
	})}
	go func() { _ = srv.Serve(in) }()
	t.Cleanup(func() { _ = srv.Close() })
	return l, dir, in.Addr().(*net.TCPAddr).Port
}

// proofs is the answer to a hello of one who knows the two tokens and hears the
// request on the port that it names.
func proofs(r *http.Request, person, agent, nonce string) api.Hello {
	port := r.Context().Value(http.LocalAddrContextKey).(net.Addr).(*net.TCPAddr).Port
	return api.Hello{Person: api.Proof(person, port, nonce), Agent: api.Proof(agent, port, nonce)}
}

func prove(w http.ResponseWriter, r *http.Request, person, agent string) {
	_ = json.NewEncoder(w).Encode(proofs(r, person, agent, r.URL.Query().Get("nonce")))
}

func TestNothingSecretForAStranger(t *testing.T) {
	for name, answer := range map[string]func(http.ResponseWriter, *http.Request){
		"one that says yes to all":    func(w http.ResponseWriter, _ *http.Request) { _, _ = io.WriteString(w, `{}`) },
		"one that knows no such path": http.NotFound,
		"a bot of another folder": func(w http.ResponseWriter, r *http.Request) {
			prove(w, r, strings.Repeat("3", 64), strings.Repeat("4", 64))
		},
		"a proof that is repeated": func(w http.ResponseWriter, r *http.Request) {
			_ = json.NewEncoder(w).Encode(proofs(r, person, agent, strings.Repeat("0", 64)))
		},
		// A real proof, but in an answer far longer than the bot's: a reader without
		// a limit would take in all that such a program cares to send.
		"a proof in an answer that is far too long": func(w http.ResponseWriter, r *http.Request) {
			for i := range 100 {
				w.Header().Set("X-"+strconv.Itoa(i), strings.Repeat("a", 1000))
			}
			prove(w, r, person, agent)
		},
		// What follows the proof would pass for the answer to the request itself.
		"a proof with an answer behind it": func(w http.ResponseWriter, r *http.Request) {
			c, _, err := w.(http.Hijacker).Hijack()
			if err != nil {
				return
			}
			defer c.Close()
			b, _ := json.Marshal(proofs(r, person, agent, r.URL.Query().Get("nonce")))
			res := &http.Response{StatusCode: 200, ProtoMajor: 1, ProtoMinor: 1, ContentLength: int64(len(b)), Body: io.NopCloser(strings.NewReader(string(b)))}
			var out strings.Builder
			_ = res.Write(&out)
			_, _ = io.WriteString(c, out.String()+"HTTP/1.1 200 OK\r\nContent-Length: 2\r\n\r\n{}")
		},
	} {
		t.Run(name, func(t *testing.T) {
			l, dir, port := serve(t, answer)
			p, err := client.Person(dir, port)
			if err != nil {
				t.Fatal(err)
			}
			a, err := client.Agent(dir, port, "Test")
			if err != nil {
				t.Fatal(err)
			}
			for _, err := range []error{p.UseKey(ctx, "0xabc", "the-wallet-key"), a.Report(ctx, "Hello.", false)} {
				var other *client.Stranger
				if !errors.As(err, &other) || other.Port != port || errors.Is(err, client.ErrNotRunning) {
					t.Fatal(err)
				}
				if s := err.Error(); !strings.Contains(s, "another program answers on port") || !strings.Contains(s, "nothing secret was sent") || !strings.Contains(s, "WAGYUBOT_PORT") || !strings.Contains(s, "WAGYUBOT_DIR") {
					t.Fatal(s)
				}
			}
			for _, secret := range []string{person, agent, "the-wallet-key", "Authorization"} {
				if strings.Contains(l.all(), secret) {
					t.Fatalf("it was sent %s:\n%s", secret, l.all())
				}
			}
		})
	}
}

func TestTheProofAndTheSecretShareAConnection(t *testing.T) {
	l, dir, port := serve(t, func(w http.ResponseWriter, r *http.Request) {
		if r.URL.Path == "/api/hello" {
			prove(w, r, person, agent)
			return
		}
		_, _ = io.WriteString(w, `{}`)
	})
	p, _ := client.Person(dir, port)
	for range 3 {
		if _, err := p.State(ctx); err != nil {
			t.Fatal(err)
		}
	}
	l.mu.Lock()
	defer l.mu.Unlock()
	if len(l.seen) != 6 {
		t.Fatal(l.seen)
	}
	for i := 0; i < len(l.seen); i += 2 {
		hello, state := strings.Fields(l.seen[i]), strings.Fields(l.seen[i+1])
		if hello[0] != state[0] || !strings.HasPrefix(hello[2], "/api/hello?") || state[2] != "/api/state" {
			t.Fatal(l.seen)
		}
	}
}

func TestNotRunning(t *testing.T) {
	// Nothing listens, and a program that hangs up without a word.
	in, err := net.Listen("tcp", "127.0.0.1:0")
	if err != nil {
		t.Fatal(err)
	}
	port := in.Addr().(*net.TCPAddr).Port
	_, dir, _ := serve(t, http.NotFound)
	p, _ := client.Person(dir, port)
	go func() {
		for {
			c, err := in.Accept()
			if err != nil {
				return
			}
			_, _ = c.Read(make([]byte, 4096))
			_ = c.Close()
		}
	}()
	if _, err := p.State(ctx); !errors.Is(err, client.ErrNotRunning) {
		t.Fatal(err)
	}
	_ = in.Close()
	if _, err := p.State(ctx); !errors.Is(err, client.ErrNotRunning) {
		t.Fatal(err)
	}
}
