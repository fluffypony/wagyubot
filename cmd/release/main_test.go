package main

import (
	"bytes"
	"crypto/ed25519"
	"crypto/sha256"
	"encoding/base64"
	"encoding/hex"
	"encoding/json"
	"io"
	"os"
	"os/exec"
	"path/filepath"
	"runtime"
	"strings"
	"testing"

	"github.com/fluffypony/wagyubot/internal/release"
)

func newKey(t *testing.T) (path string, public ed25519.PublicKey) {
	t.Helper()
	path = filepath.Join(t.TempDir(), "key")
	t.Setenv(keyEnv, path)
	var out bytes.Buffer
	if err := run([]string{"keygen"}, &out); err != nil {
		t.Fatal(err)
	}
	lines := strings.Fields(out.String())
	public, err := base64.StdEncoding.DecodeString(lines[len(lines)-1])
	if err != nil || len(public) != ed25519.PublicKeySize {
		t.Fatal(out.String())
	}
	seed, _ := os.ReadFile(path)
	if strings.Contains(out.String(), strings.TrimSpace(string(seed))) {
		t.Fatal("keygen printed the secret")
	}
	return path, public
}

func TestKey(t *testing.T) {
	path, public := newKey(t)
	if st, err := os.Stat(path); err != nil || runtime.GOOS != "windows" && st.Mode().Perm() != 0o600 {
		t.Fatal(st, err)
	}
	if err := run([]string{"keygen"}, io.Discard); err == nil {
		t.Fatal("wrote over a key")
	}
	key, err := signingKey()
	if err != nil || !key.Public().(ed25519.PublicKey).Equal(public) {
		t.Fatal(err)
	}
	if runtime.GOOS != "windows" {
		if err := os.Chmod(path, 0o644); err != nil {
			t.Fatal(err)
		}
		if _, err := signingKey(); err == nil || !strings.Contains(err.Error(), "chmod 600") {
			t.Fatal(err)
		}
		_ = os.Chmod(path, 0o600)
	}
	old := builtKey
	defer func() { builtKey = old }()
	builtKey = base64.StdEncoding.EncodeToString(make([]byte, 32))
	if err := run([]string{"-version", "1.0.0", t.TempDir()}, io.Discard); err == nil || !strings.Contains(err.Error(), "not the one") {
		t.Fatal(err)
	}
	for _, args := range [][]string{{}, {"-version", "one", "x"}, {"-version", "1.0.0"}} {
		if err := run(args, io.Discard); err == nil || !strings.Contains(err.Error(), "usage") {
			t.Fatal(args, err)
		}
	}
}

// A real release, built twice.
func TestRelease(t *testing.T) {
	if testing.Short() {
		t.Skip("builds the program for six platforms")
	}
	_, public := newKey(t)
	old := builtKey
	defer func() { builtKey = old }()
	builtKey = ""
	a, b := t.TempDir(), t.TempDir()
	for _, dir := range []string{a, b} {
		if err := run([]string{"-version", "1.2.3", "-date", "2026-12-23", dir}, io.Discard); err != nil {
			t.Fatal(err)
		}
	}
	list, err := os.ReadFile(filepath.Join(a, "latest.json"))
	if err != nil {
		t.Fatal(err)
	}
	sig, _ := os.ReadFile(filepath.Join(a, "latest.json.sig"))
	raw, err := base64.StdEncoding.DecodeString(strings.TrimSpace(string(sig)))
	if err != nil || !ed25519.Verify(public, list, raw) {
		t.Fatal("the signature is not over the list", err)
	}
	var m release.Manifest
	if err := json.Unmarshal(list, &m); err != nil || m.Version != "1.2.3" || len(m.Files) != len(targets) {
		t.Fatal(err, m)
	}
	install, _ := os.ReadFile(filepath.Join(a, "install.sh"))
	ps, _ := os.ReadFile(filepath.Join(a, "install.ps1"))
	for platform, f := range m.Files {
		data, err := os.ReadFile(filepath.Join(a, f.Name))
		if err != nil {
			t.Fatal(err)
		}
		sum := sha256.Sum256(data)
		if int64(len(data)) != f.Size || hex.EncodeToString(sum[:]) != f.SHA256 || f.Size > largest {
			t.Fatal(platform, f)
		}
		if again, _ := os.ReadFile(filepath.Join(b, f.Name)); !bytes.Equal(data, again) {
			t.Fatal(f.Name, "differs between two builds of the same source")
		}
		script := install
		if strings.HasPrefix(platform, "windows") {
			script = ps
		}
		if !bytes.Contains(script, []byte(f.SHA256)) || !bytes.Contains(script, []byte("1.2.3")) {
			t.Fatal("the installer lacks the sum of", platform)
		}
	}
	for _, name := range []string{"try.wasm", "wasm_exec.js"} {
		one, err := os.ReadFile(filepath.Join(a, name))
		if two, _ := os.ReadFile(filepath.Join(b, name)); err != nil || len(one) == 0 || len(one) > largest || !bytes.Equal(one, two) {
			t.Fatal(name, len(one), err)
		}
	}
	if runtime.GOOS != "windows" {
		if out, err := exec.Command("sh", "-n", filepath.Join(a, "install.sh")).CombinedOutput(); err != nil {
			t.Fatalf("%s", out)
		}
	}
}
