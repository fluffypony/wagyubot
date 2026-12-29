package release

import (
	"archive/tar"
	"archive/zip"
	"bytes"
	"compress/gzip"
	"context"
	"crypto/ed25519"
	"crypto/rand"
	"crypto/sha256"
	"encoding/base64"
	"encoding/hex"
	"encoding/json"
	"errors"
	"net/http"
	"net/http/httptest"
	"os"
	"path/filepath"
	"runtime"
	"strings"
	"testing"
)

// program is a stand-in for the bot: a script that answers "version".
func program(version string) []byte {
	return []byte("#!/bin/sh\necho 'wagyubot " + version + "'\n")
}

func targz(t *testing.T, files map[string][]byte) []byte {
	t.Helper()
	var out bytes.Buffer
	gz := gzip.NewWriter(&out)
	w := tar.NewWriter(gz)
	for name, data := range files {
		if err := w.WriteHeader(&tar.Header{Name: name, Mode: 0o755, Size: int64(len(data)), Typeflag: tar.TypeReg}); err != nil {
			t.Fatal(err)
		}
		_, _ = w.Write(data)
	}
	if err := errors.Join(w.Close(), gz.Close()); err != nil {
		t.Fatal(err)
	}
	return out.Bytes()
}

type shelf struct {
	files   map[string][]byte
	private ed25519.PrivateKey
}

// publish puts a signed release on a local website. change may spoil the manifest
// before it is signed.
func publish(t *testing.T, version string, archive []byte, change func(*Manifest)) *shelf {
	t.Helper()
	public, private, err := ed25519.GenerateKey(rand.Reader)
	if err != nil {
		t.Fatal(err)
	}
	sum := sha256.Sum256(archive)
	name := ArchiveName(version, runtime.GOOS, runtime.GOARCH)
	m := Manifest{Version: version, Date: "2026-12-23", Files: map[string]File{
		runtime.GOOS + "-" + runtime.GOARCH: {Name: name, Size: int64(len(archive)), SHA256: hex.EncodeToString(sum[:])}}}
	if change != nil {
		change(&m)
	}
	list, err := json.Marshal(m)
	if err != nil {
		t.Fatal(err)
	}
	s := &shelf{private: private, files: map[string][]byte{
		"/releases/latest.json":     list,
		"/releases/latest.json.sig": []byte(base64.StdEncoding.EncodeToString(ed25519.Sign(private, list)) + "\n"),
		"/releases/" + name:         archive,
	}}
	web := httptest.NewServer(http.HandlerFunc(func(w http.ResponseWriter, r *http.Request) {
		if b, ok := s.files[r.URL.Path]; ok {
			_, _ = w.Write(b)
			return
		}
		http.NotFound(w, r)
	}))
	t.Cleanup(web.Close)
	oldSite, oldKey, oldClient := site, key, client
	site, key, client = web.URL, base64.StdEncoding.EncodeToString(public), web.Client()
	t.Cleanup(func() { site, key, client = oldSite, oldKey, oldClient })
	return s
}

func installed(t *testing.T, version string) string {
	t.Helper()
	if runtime.GOOS == "windows" {
		t.Skip("the stand-in programs are scripts")
	}
	path := filepath.Join(t.TempDir(), "wagyubot")
	if err := os.WriteFile(path, program(version), 0o755); err != nil {
		t.Fatal(err)
	}
	return path
}

// unchanged checks that the old program is still there and nothing else is.
func unchanged(t *testing.T, path string) {
	t.Helper()
	b, err := os.ReadFile(path)
	if err != nil || !bytes.Equal(b, program("1.0.0")) {
		t.Fatalf("the program changed: %v %q", err, b)
	}
	left, _ := os.ReadDir(filepath.Dir(path))
	if len(left) != 1 {
		t.Fatal("left behind:", left)
	}
}

func TestUpgrade(t *testing.T) {
	path := installed(t, "1.0.0")
	publish(t, "1.2.0", targz(t, map[string][]byte{"wagyubot": program("1.2.0")}), nil)
	ctx := context.Background()
	if v, err := Newest(ctx, "1.0.0"); v != "1.2.0" || err != nil {
		t.Fatal(v, err)
	}
	for _, current := range []string{"1.2.0", "1.10.0", "2.0.0", "dev", ""} {
		if v, err := Newest(ctx, current); v != "" || err != nil {
			t.Fatal(current, v, err)
		}
	}
	// A link stays a link; what it points at is replaced.
	link := filepath.Join(t.TempDir(), "wagyubot")
	if err := os.Symlink(path, link); err != nil {
		t.Fatal(err)
	}
	v, err := Upgrade(ctx, link)
	if v != "1.2.0" || err != nil {
		t.Fatal(v, err)
	}
	if b, _ := os.ReadFile(path); !bytes.Equal(b, program("1.2.0")) {
		t.Fatalf("%q", b)
	}
	if st, err := os.Lstat(link); err != nil || st.Mode()&os.ModeSymlink == 0 {
		t.Fatal("the link is gone")
	}
	if _, err := Upgrade(ctx, path); !errors.Is(err, ErrNewest) {
		t.Fatal(err)
	}
}

func TestRefuses(t *testing.T) {
	good := func(t *testing.T) []byte { return targz(t, map[string][]byte{"wagyubot": program("1.2.0")}) }
	for _, x := range []struct {
		name    string
		version string
		archive func(*testing.T) []byte
		change  func(*Manifest)
		after   func(*shelf)
		says    string
	}{
		{name: "a changed list", after: func(s *shelf) {
			s.files["/releases/latest.json"] = bytes.Replace(s.files["/releases/latest.json"], []byte("1.2.0"), []byte("9.9.9"), 1)
		}, says: "not signed"},
		{name: "no signature", after: func(s *shelf) { delete(s.files, "/releases/latest.json.sig") }, says: "HTTP 404"},
		{name: "another key's signature", after: func(s *shelf) {
			_, other, _ := ed25519.GenerateKey(rand.Reader)
			s.files["/releases/latest.json.sig"] = []byte(base64.StdEncoding.EncodeToString(ed25519.Sign(other, s.files["/releases/latest.json"])))
		}, says: "not signed"},
		{name: "an old version", version: "0.9.0", says: "newest version"},
		{name: "the same version", version: "1.0.0", says: "newest version"},
		{name: "a changed file", after: func(s *shelf) {
			for name, b := range s.files {
				if strings.HasSuffix(name, ".tar.gz") {
					b[len(b)-1] ^= 1
				}
			}
		}, says: "not the one that was released"},
		{name: "a longer file", after: func(s *shelf) {
			for name, b := range s.files {
				if strings.HasSuffix(name, ".tar.gz") {
					s.files[name] = append(b, 0)
				}
			}
		}, says: "larger than"},
		{name: "another file name", change: func(m *Manifest) {
			for k, f := range m.Files {
				f.Name = "../../evil.tar.gz"
				m.Files[k] = f
			}
		}, says: "cannot be right"},
		{name: "a version that is a path", change: func(m *Manifest) { m.Version = "../1.2.0" }, says: "has the version"},
		{name: "no file for this computer", change: func(m *Manifest) { m.Files = nil }, says: "no file for"},
		{name: "two files", archive: func(t *testing.T) []byte {
			return targz(t, map[string][]byte{"wagyubot": program("1.2.0"), "extra": program("1.2.0")})
		}, says: "exactly the program"},
		{name: "a file elsewhere", archive: func(t *testing.T) []byte {
			return targz(t, map[string][]byte{"../wagyubot": program("1.2.0")})
		}, says: "exactly the program"},
		{name: "a program that does not start", archive: func(t *testing.T) []byte {
			return targz(t, map[string][]byte{"wagyubot": []byte("#!/bin/sh\nexit 1\n")})
		}, says: "does not start"},
		{name: "a program of another version", archive: func(t *testing.T) []byte {
			return targz(t, map[string][]byte{"wagyubot": program("1.1.0")})
		}, says: "and not 1.2.0"},
	} {
		t.Run(x.name, func(t *testing.T) {
			path := installed(t, "1.0.0")
			if x.version == "" {
				x.version = "1.2.0"
			}
			if x.archive == nil {
				x.archive = good
			}
			s := publish(t, x.version, x.archive(t), x.change)
			if x.after != nil {
				x.after(s)
			}
			if _, err := Upgrade(context.Background(), path); err == nil || !strings.Contains(err.Error(), x.says) {
				t.Fatalf("got %v, want %q", err, x.says)
			}
			unchanged(t, path)
		})
	}
}

func TestNoKey(t *testing.T) {
	old := key
	key = ""
	defer func() { key = old }()
	if v, err := Newest(context.Background(), "1.0.0"); v != "" || err != nil {
		t.Fatal("a build without a key must not ask:", v, err)
	}
	if _, err := Upgrade(context.Background(), installed(t, "1.0.0")); err == nil || !strings.Contains(err.Error(), "no release key") {
		t.Fatal(err)
	}
}

func TestNewer(t *testing.T) {
	order := []string{"0.9.0", "1.0.0-rc.2", "1.0.0-rc.10", "1.0.0", "1.0.1", "1.2.0", "1.10.0", "2.0.0"}
	for i, a := range order {
		for j, b := range order {
			if Newer(a, b) != (i > j) {
				t.Errorf("Newer(%s, %s) = %v", a, b, Newer(a, b))
			}
		}
	}
}

// The Windows archive is a zip with the one file in it.
func TestUnpackZip(t *testing.T) {
	pack := func(names ...string) (*os.File, int64) {
		var out bytes.Buffer
		z := zip.NewWriter(&out)
		for _, n := range names {
			w, err := z.Create(n)
			if err != nil {
				t.Fatal(err)
			}
			_, _ = w.Write([]byte("MZ"))
		}
		if err := z.Close(); err != nil {
			t.Fatal(err)
		}
		path := filepath.Join(t.TempDir(), "a.zip")
		if err := os.WriteFile(path, out.Bytes(), 0o600); err != nil {
			t.Fatal(err)
		}
		f, err := os.Open(path)
		if err != nil {
			t.Fatal(err)
		}
		t.Cleanup(func() { f.Close() })
		return f, int64(out.Len())
	}
	var got bytes.Buffer
	f, n := pack("wagyubot.exe")
	if err := unpack(f, n, &got, "wagyubot.exe"); err != nil || got.String() != "MZ" {
		t.Fatal(err)
	}
	for _, names := range [][]string{{"wagyubot.exe", "x.dll"}, {`..\wagyubot.exe`}, {}} {
		f, n := pack(names...)
		if err := unpack(f, n, &got, "wagyubot.exe"); err == nil {
			t.Fatal("took", names)
		}
	}
}

func TestPublished(t *testing.T) {
	pack := targz(t, map[string][]byte{"wagyubot": program("1.2.0")})
	s := publish(t, "1.2.0", pack, nil)
	ctx := context.Background()
	// The stand-in website has this computer's platform, whose archive is a zip on Windows.
	if runtime.GOOS == "windows" {
		t.Skip("the stand-in archive is a tar.gz")
	}
	got, _, err := Published(ctx, "1.2.0", runtime.GOOS, runtime.GOARCH)
	if err != nil || !bytes.Equal(got, program("1.2.0")) {
		t.Fatal(string(got), err)
	}
	var old *NotListed
	if _, _, err := Published(ctx, "1.1.0", runtime.GOOS, runtime.GOARCH); !errors.As(err, &old) || old.Newest != "1.2.0" {
		t.Fatal(err)
	}
	// A website that does not answer is one thing, a release that is not in order another.
	fails := func(away bool, word string) {
		t.Helper()
		var e *Unreachable
		if _, _, err := Published(ctx, "1.2.0", runtime.GOOS, runtime.GOARCH); err == nil || errors.As(err, &e) != away || !strings.Contains(err.Error(), word) {
			t.Fatal(err)
		}
	}
	archive := "/releases/" + ArchiveName("1.2.0", runtime.GOOS, runtime.GOARCH)
	s.files[archive] = targz(t, map[string][]byte{"wagyubot": program("6.6.6")})
	fails(false, "not the one")
	delete(s.files, archive)
	fails(true, "HTTP 404")
	s.files["/releases/latest.json.sig"] = []byte("AAAA")
	fails(false, "not signed")
	site = "http://127.0.0.1:1"
	fails(true, "cannot reach")
}
