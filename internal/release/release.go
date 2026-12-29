// Package release finds new versions of the bot, checks that they are genuine, and
// installs them.
package release

import (
	"archive/tar"
	"archive/zip"
	"bytes"
	"compress/gzip"
	"context"
	"crypto/ed25519"
	"crypto/sha256"
	"encoding/base64"
	"encoding/hex"
	"encoding/json"
	"errors"
	"fmt"
	"io"
	"net/http"
	"os"
	"os/exec"
	"path/filepath"
	"regexp"
	"runtime"
	"slices"
	"strconv"
	"strings"
	"time"

	"github.com/fluffypony/wagyubot/internal/outside"
)

// Site is where releases come from.
const Site = "https://wagyubot.com"

// Key is the public half of the key that signs releases, in base64. A program that
// was built without one never upgrades itself.
const Key = "JA9FgM/lEgl1gViQTnbVLqcjMQGjKM0Elw8vModnhxE="

// What tests use instead. A release sets the key with -ldflags -X.
var (
	site   = Site
	key    = Key
	client = outside.Client(0, strings.TrimPrefix(Site, "https://"))
)

// Manifest is releases/latest.json: what the newest version is and what each file of
// it must be.
type Manifest struct {
	Version string          `json:"version"`
	Date    string          `json:"date"`
	Commit  string          `json:"commit"` // the source that the files are built from
	Go      string          `json:"go"`     // and the Go that built them
	Files   map[string]File `json:"files"`  // by system and processor, as darwin-arm64
}

// File is the archive for one platform.
type File struct {
	Name   string `json:"name"`
	Size   int64  `json:"size"`
	SHA256 string `json:"sha256"`
}

// ArchiveName is what the archive of a version for a platform is called.
func ArchiveName(version, goos, goarch string) string {
	end := ".tar.gz"
	if goos == "windows" {
		end = ".zip"
	}
	return "wagyubot-" + version + "-" + goos + "-" + goarch + end
}

// ProgramName is the one file in it.
func ProgramName(goos string) string {
	if goos == "windows" {
		return "wagyubot.exe"
	}
	return "wagyubot"
}

var versionForm = regexp.MustCompile(`^(\d{1,9})\.(\d{1,9})\.(\d{1,9})(-[0-9A-Za-z][0-9A-Za-z.]*)?$`)

// Valid says whether a version has the form 1.2.3 or 1.2.3-rc.1.
func Valid(version string) bool { return versionForm.MatchString(version) }

// Newer says whether a is a later version than b. A version with a suffix comes
// before the same without one.
func Newer(a, b string) bool {
	x, y := versionForm.FindStringSubmatch(a), versionForm.FindStringSubmatch(b)
	if x == nil || y == nil {
		return false
	}
	for i := 1; i <= 3; i++ {
		m, _ := strconv.Atoi(x[i])
		n, _ := strconv.Atoi(y[i])
		if m != n {
			return m > n
		}
	}
	switch {
	case x[4] == y[4]:
		return false
	case x[4] == "" || y[4] == "":
		return x[4] == ""
	}
	// rc.10 comes after rc.9.
	return slices.CompareFunc(strings.Split(x[4], "."), strings.Split(y[4], "."), func(p, q string) int {
		m, e1 := strconv.Atoi(p)
		n, e2 := strconv.Atoi(q)
		if e1 == nil && e2 == nil {
			return m - n
		}
		return strings.Compare(p, q)
	}) > 0
}

// Unreachable means that the website did not give a file. That says nothing about what
// it has.
type Unreachable struct{ Err error }

func (e *Unreachable) Error() string { return e.Err.Error() }
func (e *Unreachable) Unwrap() error { return e.Err }

// get fetches a file of the site and refuses one that is larger than it may be.
func get(ctx context.Context, path string, limit int64, to io.Writer) error {
	req, err := http.NewRequestWithContext(ctx, http.MethodGet, site+path, nil)
	if err != nil {
		return err
	}
	req.Header.Set("User-Agent", "wagyubot (+https://wagyubot.com)")
	res, err := client.Do(req)
	if err != nil {
		return &Unreachable{fmt.Errorf("cannot reach %s: %w. Check the connection", site, err)}
	}
	defer res.Body.Close()
	if res.StatusCode != http.StatusOK {
		return &Unreachable{fmt.Errorf("%s answered with HTTP %d", site+path, res.StatusCode)}
	}
	switch n, err := io.Copy(to, io.LimitReader(res.Body, limit+1)); {
	case err != nil:
		return &Unreachable{fmt.Errorf("%s stopped halfway: %w", site+path, err)}
	case n > limit:
		return fmt.Errorf("%s is larger than %d bytes", site+path, limit)
	}
	return nil
}

// latest reads the manifest and believes it only with a good signature.
func latest(ctx context.Context) (*Manifest, error) {
	public, err := base64.StdEncoding.DecodeString(key)
	if err != nil || len(public) != ed25519.PublicKeySize {
		return nil, errors.New("this build has no release key, so it cannot upgrade itself; install again from " + Site)
	}
	ctx, done := context.WithTimeout(ctx, 30*time.Second)
	defer done()
	var body, sig bytes.Buffer
	if err := get(ctx, "/releases/latest.json", 64<<10, &body); err != nil {
		return nil, err
	}
	if err := get(ctx, "/releases/latest.json.sig", 1<<10, &sig); err != nil {
		return nil, err
	}
	raw, err := base64.StdEncoding.DecodeString(strings.TrimSpace(sig.String()))
	if err != nil || !ed25519.Verify(public, body.Bytes(), raw) {
		return nil, errors.New("the list of releases is not signed by WagyuBot's key; nothing was changed")
	}
	var m Manifest
	if err := json.Unmarshal(body.Bytes(), &m); err != nil {
		return nil, fmt.Errorf("the list of releases cannot be read: %w", err)
	}
	if !Valid(m.Version) {
		return nil, fmt.Errorf("the list of releases has the version %q", m.Version)
	}
	return &m, nil
}

// Newest returns the version to upgrade to, or "" if current is the newest.
func Newest(ctx context.Context, current string) (string, error) {
	// A build from source has no version to compare.
	if key == "" || !Valid(current) {
		return "", nil
	}
	m, err := latest(ctx)
	if err != nil {
		return "", err
	}
	if _, ok := m.Files[runtime.GOOS+"-"+runtime.GOARCH]; !ok || !Newer(m.Version, current) {
		return "", nil
	}
	return m.Version, nil
}

// ErrNewest means that there is nothing to upgrade to.
var ErrNewest = errors.New("you have the newest version")

// Upgrade replaces the program at path with the newest version and returns its number.
func Upgrade(ctx context.Context, path string) (string, error) {
	path, err := filepath.EvalSymlinks(path)
	if err != nil {
		return "", err
	}
	current, err := versionOf(ctx, path)
	if err != nil {
		return "", err
	}
	m, err := latest(ctx)
	if err != nil {
		return "", err
	}
	// An old list with a good signature must not bring back an old version.
	if Valid(current) && !Newer(m.Version, current) {
		return "", ErrNewest
	}
	dir := filepath.Dir(path)
	// The name keeps .exe: Windows starts nothing else.
	program, err := os.CreateTemp(dir, ".wagyubot-new-*"+filepath.Ext(ProgramName(runtime.GOOS)))
	if err != nil {
		return "", fmt.Errorf("cannot write to %s: %w. Install again the way you installed it", dir, err)
	}
	defer os.Remove(program.Name()) // gone already when it took the old one's place
	err = download(ctx, m, runtime.GOOS, runtime.GOARCH, dir, program)
	if cerr := program.Close(); err == nil {
		err = cerr
	}
	if err != nil {
		return "", err
	}
	if err := os.Chmod(program.Name(), 0o755); err != nil {
		return "", err
	}
	switch got, err := versionOf(ctx, program.Name()); {
	case err != nil:
		return "", fmt.Errorf("the new version does not start, so the old one stays: %w", err)
	case got != m.Version:
		return "", fmt.Errorf("the new file says that it is %q and not %s, so the old one stays", got, m.Version)
	}
	return m.Version, swap(program.Name(), path)
}

// download fetches the archive of one platform, checks that it is the one in the signed
// list and writes the program in it to w. The archive waits in dir meanwhile.
func download(ctx context.Context, m *Manifest, goos, goarch, dir string, w io.Writer) error {
	f, ok := m.Files[goos+"-"+goarch]
	if !ok {
		return fmt.Errorf("version %s has no file for %s-%s", m.Version, goos, goarch)
	}
	// The name is part of an address, so it is not taken on trust.
	if f.Name != ArchiveName(m.Version, goos, goarch) || f.Size <= 0 || f.Size > 200<<20 {
		return errors.New("the list of releases describes a file that cannot be right")
	}
	archive, err := os.CreateTemp(dir, ".wagyubot-download-*")
	if err != nil {
		return err
	}
	defer os.Remove(archive.Name())
	defer archive.Close()
	sum := sha256.New()
	ctx, done := context.WithTimeout(ctx, 10*time.Minute)
	defer done()
	if err := get(ctx, "/releases/"+f.Name, f.Size, io.MultiWriter(archive, sum)); err != nil {
		return err
	}
	if st, err := archive.Stat(); err != nil || st.Size() != f.Size || !strings.EqualFold(hex.EncodeToString(sum.Sum(nil)), f.SHA256) {
		return errors.New("the downloaded file is not the one that was released; nothing was changed")
	}
	return unpack(archive, f.Size, w, ProgramName(goos))
}

// NotListed means that the website no longer lists a version, only a newer one.
type NotListed struct{ Newest string }

func (e *NotListed) Error() string { return "the website lists only version " + e.Newest }

// Published is the program of a version for a platform as the website has it, checked
// against the signed list, and the commit that the list names. It is for "release
// verify". An error that is neither NotListed nor Unreachable means that what the website
// has is not in order.
func Published(ctx context.Context, version, goos, goarch string) (program []byte, commit string, err error) {
	m, err := latest(ctx)
	if err != nil {
		return nil, "", err
	}
	if m.Version != version {
		return nil, "", &NotListed{m.Version}
	}
	var b bytes.Buffer
	if err := download(ctx, m, goos, goarch, "", &b); err != nil {
		return nil, "", err
	}
	return b.Bytes(), m.Commit, nil
}

// versionOf runs "program version", which prints "wagyubot 1.2.3".
func versionOf(ctx context.Context, program string) (string, error) {
	ctx, done := context.WithTimeout(ctx, 30*time.Second)
	defer done()
	out, err := exec.CommandContext(ctx, program, "version").Output()
	if err != nil {
		return "", fmt.Errorf("%s version: %w", program, err)
	}
	fields := strings.Fields(string(out))
	if len(fields) < 2 {
		return "", fmt.Errorf("%s version says nothing", program)
	}
	return fields[1], nil
}

// largest is far more than the program will ever be.
const largest = 300 << 20

// unpack writes the archive's one file to w. Anything else in it is refused.
func unpack(archive *os.File, size int64, w io.Writer, name string) error {
	wrong := errors.New("the archive does not hold exactly the program; nothing was changed")
	write := func(r io.Reader) error {
		n, err := io.Copy(w, io.LimitReader(r, largest+1))
		if err == nil && n > largest {
			err = wrong
		}
		return err
	}
	if strings.HasSuffix(name, ".exe") {
		z, err := zip.NewReader(archive, size)
		if err != nil {
			return err
		}
		if len(z.File) != 1 || z.File[0].Name != name || !z.File[0].Mode().IsRegular() {
			return wrong
		}
		r, err := z.File[0].Open()
		if err != nil {
			return err
		}
		defer r.Close()
		return write(r)
	}
	if _, err := archive.Seek(0, io.SeekStart); err != nil {
		return err
	}
	gz, err := gzip.NewReader(archive)
	if err != nil {
		return err
	}
	t := tar.NewReader(gz)
	h, err := t.Next()
	if err != nil {
		return err
	}
	if h.Name != name || h.Typeflag != tar.TypeReg {
		return wrong
	}
	if err := write(t); err != nil {
		return err
	}
	if _, err := t.Next(); err != io.EOF {
		return wrong
	}
	return nil
}

// old is where Windows keeps the running program while the new one takes its place.
func old(path string) string { return path + ".old" }

// swap puts the new program where the old one is, in one step where the system can.
func swap(from, to string) error {
	if runtime.GOOS != "windows" {
		return os.Rename(from, to)
	}
	// Windows cannot replace a running program, but can rename it.
	_ = os.Remove(old(to))
	if err := os.Rename(to, old(to)); err != nil {
		return err
	}
	if err := os.Rename(from, to); err != nil {
		return errors.Join(err, os.Rename(old(to), to))
	}
	return nil
}

// Tidy removes what an earlier upgrade of the program at path left behind.
func Tidy(path string) { _ = os.Remove(old(path)) }
