// Release builds WagyuBot for every platform, packs and signs it, and builds the engine
// for the website's page /try. It also checks a released program against this source.
//
//	release keygen                           make a signing key
//	release -version 1.2.3 [-date …] <dir>   build a release into dir
//	release verify [-version 1.2.3] [file]   is that program built from this source?
//	release licences                         write THIRD-PARTY.txt again
//
// A release is built from a clean checkout of the tag of its version, v1.2.3, so
// that anybody can build the same bytes again.
//
// WAGYUBOT_RELEASE_KEY names the file with the signing key. The folder that comes
// out holds the archives, latest.json with its signature, and the two installers.
// The same folder holds try.wasm and the wasm_exec.js of the Go that built it.
// "node site/build.mjs <dir> <new folder>" puts it all where the website has it.
package main

import (
	"archive/tar"
	"archive/zip"
	"bytes"
	"compress/flate"
	"compress/gzip"
	"crypto/ed25519"
	"crypto/rand"
	"crypto/sha256"
	"encoding/base64"
	"encoding/hex"
	"encoding/json"
	"errors"
	"flag"
	"fmt"
	"io"
	"os"
	"os/exec"
	"path/filepath"
	"regexp"
	"runtime"
	"strings"
	"time"

	"github.com/fluffypony/wagyubot/internal/release"
)

const keyEnv = "WAGYUBOT_RELEASE_KEY"

// The website cannot hold a larger file.
const largest = 25 << 20

var targets = []struct{ os, arch string }{
	{"darwin", "arm64"}, {"darwin", "amd64"},
	{"linux", "arm64"}, {"linux", "amd64"},
	{"windows", "amd64"}, {"windows", "arm64"},
}

// packed is the time on every file in an archive, so that the same source gives the
// same bytes.
var packed = time.Date(2026, 1, 1, 0, 0, 0, 0, time.UTC)

// builtKey is the key that released programs trust. A test changes it.
var builtKey = release.Key

func main() {
	if err := run(os.Args[1:], os.Stdout); err != nil {
		fmt.Fprintln(os.Stderr, err)
		os.Exit(1)
	}
}

func run(args []string, out io.Writer) error {
	if len(args) > 0 && args[0] == "verify" {
		return verify(args[1:], out)
	}
	f := flag.NewFlagSet("release", flag.ContinueOnError)
	version := f.String("version", "", "the version, such as 1.2.3")
	date := f.String("date", time.Now().UTC().Format(time.DateOnly), "the date of the release")
	if err := f.Parse(args); err != nil {
		return err
	}
	if f.Arg(0) == "keygen" && f.NArg() == 1 {
		return keygen(out)
	}
	if f.Arg(0) == "licences" && f.NArg() == 1 {
		return writeLicences()
	}
	if f.NArg() != 1 || !release.Valid(*version) {
		return errors.New("usage: release keygen\n       release -version 1.2.3 <output folder>\n       release verify [-version 1.2.3] [file]\n       release licences")
	}
	key, err := signingKey()
	if err != nil {
		return err
	}
	public := base64.StdEncoding.EncodeToString(key.Public().(ed25519.PublicKey))
	if builtKey != "" && builtKey != public {
		return errors.New("this key is not the one in internal/release.Key: programs would refuse the release")
	}
	if builtKey == "" {
		fmt.Fprintln(out, "internal/release.Key is empty. The programs of this build trust the key that signs it.")
	}
	root, err := moduleRoot()
	if err != nil {
		return err
	}
	toolchain, err := toolchainOf(root)
	if err != nil {
		return err
	}
	// Only what the real key signs goes to users. A test signs with its own.
	var commit string
	if builtKey != "" && builtKey == release.Key {
		if commit, err = atTag(root, *version); err != nil {
			return err
		}
	}
	dir, err := filepath.Abs(f.Arg(0))
	if err != nil {
		return err
	}
	if err := os.MkdirAll(dir, 0o755); err != nil {
		return err
	}
	work, err := os.MkdirTemp("", "wagyubot-release-*")
	if err != nil {
		return err
	}
	defer os.RemoveAll(work)

	m := release.Manifest{Version: *version, Date: *date, Commit: commit, Go: toolchain, Files: map[string]release.File{}}
	for _, t := range targets {
		program := filepath.Join(work, t.os+"-"+t.arch)
		if err := build(root, program, t.os, t.arch, *version, public, toolchain); err != nil {
			return err
		}
		data, err := os.ReadFile(program)
		if err != nil {
			return err
		}
		name := release.ArchiveName(*version, t.os, t.arch)
		archive, err := pack(t.os, data)
		if err != nil {
			return err
		}
		if len(archive) > largest {
			return fmt.Errorf("%s is %d bytes, and the website takes at most %d", name, len(archive), largest)
		}
		if err := os.WriteFile(filepath.Join(dir, name), archive, 0o644); err != nil {
			return err
		}
		sum := sha256.Sum256(archive)
		m.Files[t.os+"-"+t.arch] = release.File{Name: name, Size: int64(len(archive)), SHA256: hex.EncodeToString(sum[:])}
		fmt.Fprintf(out, "%-42s %5.1f MB\n", name, float64(len(archive))/1e6)
	}

	if err := web(root, dir, toolchain, out); err != nil {
		return err
	}

	list, err := json.MarshalIndent(m, "", "  ")
	if err != nil {
		return err
	}
	list = append(list, '\n')
	if err := os.WriteFile(filepath.Join(dir, "latest.json"), list, 0o644); err != nil {
		return err
	}
	sig := base64.StdEncoding.EncodeToString(ed25519.Sign(key, list)) + "\n"
	if err := os.WriteFile(filepath.Join(dir, "latest.json.sig"), []byte(sig), 0o644); err != nil {
		return err
	}
	for _, name := range []string{"install.sh", "install.ps1"} {
		if err := fill(filepath.Join(root, "site", name+".tmpl"), filepath.Join(dir, name), m); err != nil {
			return err
		}
	}
	fmt.Fprintf(out, "Version %s is in %s\n", *version, dir)
	return nil
}

func keygen(out io.Writer) error {
	path := os.Getenv(keyEnv)
	if path == "" {
		return fmt.Errorf("set %s to the file that will hold the key", keyEnv)
	}
	public, private, err := ed25519.GenerateKey(rand.Reader)
	if err != nil {
		return err
	}
	// Never over an old key: without it, installed programs can no longer upgrade.
	f, err := os.OpenFile(path, os.O_CREATE|os.O_EXCL|os.O_WRONLY, 0o600)
	if err != nil {
		return err
	}
	_, err = f.WriteString(hex.EncodeToString(private.Seed()) + "\n")
	if cerr := f.Close(); err == nil {
		err = cerr
	}
	if err != nil {
		return err
	}
	fmt.Fprintln(out, "Put this public key in internal/release.Key:")
	fmt.Fprintln(out, base64.StdEncoding.EncodeToString(public))
	return nil
}

func signingKey() (ed25519.PrivateKey, error) {
	path := os.Getenv(keyEnv)
	if path == "" {
		return nil, fmt.Errorf("set %s to the file with the signing key", keyEnv)
	}
	st, err := os.Stat(path)
	if err != nil {
		return nil, err
	}
	if runtime.GOOS != "windows" && st.Mode().Perm()&0o077 != 0 {
		return nil, fmt.Errorf("others can read %s; run: chmod 600 %s", path, path)
	}
	raw, err := os.ReadFile(path)
	if err != nil {
		return nil, err
	}
	seed, err := hex.DecodeString(strings.TrimSpace(string(raw)))
	if err != nil || len(seed) != ed25519.SeedSize {
		return nil, fmt.Errorf("%s does not hold a key: it must be %d bytes in hex", path, ed25519.SeedSize)
	}
	return ed25519.NewKeyFromSeed(seed), nil
}

func moduleRoot() (string, error) {
	out, err := exec.Command("go", "env", "GOMOD").Output()
	mod := strings.TrimSpace(string(out))
	if err != nil || filepath.Base(mod) != "go.mod" {
		return "", errors.New("run this in the source folder of WagyuBot, with go on the PATH")
	}
	return filepath.Dir(mod), nil
}

// atTag refuses to release anything but the source that the tag of the version names,
// and returns its commit.
func atTag(root, version string) (string, error) {
	tag := "v" + version
	at, err := git(root, "rev-parse", "--verify", "-q", tag+"^{commit}")
	if err != nil {
		return "", fmt.Errorf("there is no tag %s. Commit, then run: git tag %s", tag, tag)
	}
	head, err := git(root, "rev-parse", "HEAD")
	if err != nil {
		return "", err
	}
	changed, err := git(root, "status", "--porcelain")
	switch {
	case err != nil:
		return "", err
	case head != at:
		return "", fmt.Errorf("this folder is not at the tag %s; run: git checkout %s", tag, tag)
	case changed != "":
		return "", fmt.Errorf("this folder has changes that %s does not have, so nobody could build the same program:\n%s", tag, changed)
	}
	return at, nil
}

func git(dir string, args ...string) (string, error) {
	cmd := exec.Command("git", append([]string{"-C", dir}, args...)...)
	var out, said bytes.Buffer
	cmd.Stdout, cmd.Stderr = &out, &said
	if err := cmd.Run(); err != nil {
		return "", fmt.Errorf("git %s: %w %s", strings.Join(args, " "), err, strings.TrimSpace(said.String()))
	}
	return strings.TrimSpace(out.String()), nil
}

var (
	goLine  = regexp.MustCompile(`(?m)^go (\S+)$`)
	keyLine = regexp.MustCompile(`(?m)^const Key = "([^"]+)"$`)
)

// keyOf is the key that a release of the source in root trusts.
func keyOf(root string) (string, error) {
	raw, err := os.ReadFile(filepath.Join(root, "internal", "release", "release.go"))
	if err != nil {
		return "", err
	}
	m := keyLine.FindSubmatch(raw)
	if m == nil {
		return "", errors.New("internal/release/release.go names no release key")
	}
	return string(m[1]), nil
}

// toolchainOf is the Go that the source in root asks for, such as go1.27.1.
func toolchainOf(root string) (string, error) {
	raw, err := os.ReadFile(filepath.Join(root, "go.mod"))
	if err != nil {
		return "", err
	}
	m := goLine.FindSubmatch(raw)
	if m == nil {
		return "", errors.New("go.mod does not say which Go it needs")
	}
	return "go" + string(m[1]), nil
}

// goEnv is the environment of a release build. Whatever changes the bytes is set
// here, so that the settings of the computer that builds do not count.
func goEnv(goos, goarch, toolchain string) []string {
	return append(os.Environ(), "CGO_ENABLED=0", "GOOS="+goos, "GOARCH="+goarch, "GOTOOLCHAIN="+toolchain,
		"GOENV=off", "GOFLAGS=", "GOWORK=off", "GOEXPERIMENT=", "GOFIPS140=off", "GOAMD64=v1", "GOARM64=v8.0", "GOWASM=")
}

func build(root, to, goos, goarch, version, public, toolchain string) error {
	flags := "-s -w -X main.version=" + version + " -X github.com/fluffypony/wagyubot/internal/release.key=" + public
	cmd := exec.Command("go", "build", "-trimpath", "-buildvcs=false", "-ldflags", flags, "-o", to, "./cmd/wagyubot")
	cmd.Dir = root
	cmd.Env = goEnv(goos, goarch, toolchain)
	if out, err := cmd.CombinedOutput(); err != nil {
		return fmt.Errorf("cannot build for %s-%s: %w\n%s", goos, goarch, err, out)
	}
	return nil
}

// web builds cmd/web for the browser, and puts beside it the script of the same Go, which
// runs it there.
func web(root, dir, toolchain string, out io.Writer) error {
	ask := func(args ...string) ([]byte, error) {
		cmd := exec.Command("go", args...)
		cmd.Dir, cmd.Env = root, goEnv("js", "wasm", toolchain)
		var said bytes.Buffer
		cmd.Stderr = &said
		text, err := cmd.Output()
		if err != nil {
			return nil, fmt.Errorf("cannot build for the browser: %w\n%s", err, said.String())
		}
		return bytes.TrimSpace(text), nil
	}
	to := filepath.Join(dir, "try.wasm")
	if _, err := ask("build", "-trimpath", "-buildvcs=false", "-ldflags", "-s -w", "-o", to, "./cmd/web"); err != nil {
		return err
	}
	st, err := os.Stat(to)
	if err != nil {
		return err
	}
	if st.Size() > largest {
		return fmt.Errorf("try.wasm is %d bytes, and the website takes at most %d", st.Size(), largest)
	}
	goroot, err := ask("env", "GOROOT")
	if err != nil {
		return err
	}
	script, err := os.ReadFile(filepath.Join(string(goroot), "lib", "wasm", "wasm_exec.js"))
	if err != nil {
		return err
	}
	fmt.Fprintf(out, "%-42s %5.1f MB\n", "try.wasm", float64(st.Size())/1e6)
	return os.WriteFile(filepath.Join(dir, "wasm_exec.js"), script, 0o644)
}

// pack puts the program alone into a tar.gz, or a zip for Windows.
func pack(goos string, program []byte) ([]byte, error) {
	var out bytes.Buffer
	name := release.ProgramName(goos)
	if goos == "windows" {
		z := zip.NewWriter(&out)
		z.RegisterCompressor(zip.Deflate, func(w io.Writer) (io.WriteCloser, error) { return flate.NewWriter(w, flate.BestCompression) })
		h := &zip.FileHeader{Name: name, Method: zip.Deflate, Modified: packed}
		h.SetMode(0o755)
		w, err := z.CreateHeader(h)
		if err != nil {
			return nil, err
		}
		if _, err := w.Write(program); err != nil {
			return nil, err
		}
		err = z.Close()
		return out.Bytes(), err
	}
	gz, err := gzip.NewWriterLevel(&out, gzip.BestCompression)
	if err != nil {
		return nil, err
	}
	t := tar.NewWriter(gz)
	h := &tar.Header{Name: name, Mode: 0o755, Size: int64(len(program)), ModTime: packed, Typeflag: tar.TypeReg, Format: tar.FormatUSTAR}
	if err := t.WriteHeader(h); err != nil {
		return nil, err
	}
	if _, err := t.Write(program); err != nil {
		return nil, err
	}
	if err := errors.Join(t.Close(), gz.Close()); err != nil {
		return nil, err
	}
	return out.Bytes(), nil
}

var blank = regexp.MustCompile(`__[A-Z0-9_]+__`)

// fill writes an installer with the version and the sums of this release in it.
func fill(template, to string, m release.Manifest) error {
	raw, err := os.ReadFile(template)
	if err != nil {
		return err
	}
	pairs := []string{"__VERSION__", m.Version}
	for platform, f := range m.Files {
		pairs = append(pairs, "__SHA256_"+strings.ToUpper(strings.ReplaceAll(platform, "-", "_"))+"__", f.SHA256)
	}
	text := strings.NewReplacer(pairs...).Replace(string(raw))
	if left := blank.FindString(text); left != "" {
		return fmt.Errorf("%s asks for %s, which this release does not have", template, left)
	}
	return os.WriteFile(to, []byte(text), 0o755)
}
