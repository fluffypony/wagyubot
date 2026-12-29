package main

import (
	"bytes"
	"context"
	"crypto/sha256"
	"debug/buildinfo"
	"encoding/hex"
	"errors"
	"flag"
	"fmt"
	"io"
	"os"
	"os/exec"
	"path/filepath"
	"regexp"
	"runtime"
	"slices"
	"strings"
	"time"

	"github.com/fluffypony/wagyubot/internal/release"
)

// Verify builds the program again from the tag of its version and compares the bytes.
// The program on the computer is only read, never run: what it would say about
// itself is worth nothing.

// published fetches what the website has. A test replaces it.
var published = release.Published

var goForm = regexp.MustCompile(`^go[0-9]+\.[0-9]+(\.[0-9]+)?(rc[0-9]+|beta[0-9]+)?$`)

// target is what the file says about how it was built.
type target struct {
	path                    string
	data                    []byte
	goos, goarch, goVersion string
}

func verify(args []string, out io.Writer) error {
	f := flag.NewFlagSet("release verify", flag.ContinueOnError)
	version := f.String("version", "", "the version that the file should be, such as 1.2.3")
	if err := f.Parse(args); err != nil {
		return err
	}
	if f.NArg() > 1 || *version != "" && !release.Valid(*version) {
		return errors.New("usage: release verify [-version 1.2.3] [file]")
	}
	t, err := read(f.Arg(0))
	if err != nil {
		return err
	}
	fmt.Fprintf(out, "File:      %s\n           %s\n           for %s-%s, built with %s\n", t.path, sum(t.data), t.goos, t.goarch, t.goVersion)

	root, err := moduleRoot()
	if err != nil {
		return err
	}
	versions, err := candidates(root, *version, t.data)
	if err != nil {
		return err
	}
	work, err := os.MkdirTemp("", "wagyubot-verify-*")
	if err != nil {
		return err
	}
	defer os.RemoveAll(work)

	var built []byte
	var found, commit string
	for _, v := range versions {
		fmt.Fprintf(out, "Building version %s from the tag v%s. This takes a minute or two.\n", v, v)
		b, at, err := rebuild(root, filepath.Join(work, v), v, t, out)
		if err != nil {
			return err
		}
		if built == nil || bytes.Equal(b, t.data) {
			built, found, commit = b, v, at
		}
		if bytes.Equal(b, t.data) {
			break
		}
	}
	fmt.Fprintf(out, "Source:    tag v%s, commit %s\n", found, commit)
	fmt.Fprintf(out, "Built:     %s\n", sum(built))
	note(root, found, commit, out)
	return judge(t, built, found, commit, out)
}

// read looks at the file without running it.
func read(path string) (*target, error) {
	if path == "" {
		var err error
		if path, err = installed(); err != nil {
			return nil, err
		}
	}
	path, err := filepath.Abs(path)
	if err != nil {
		return nil, err
	}
	if real, err := filepath.EvalSymlinks(path); err == nil {
		path = real
	}
	data, err := os.ReadFile(path)
	if err != nil {
		return nil, err
	}
	info, err := buildinfo.Read(bytes.NewReader(data))
	if err != nil {
		return nil, fmt.Errorf("%s does not say how it was built, so it is not a released WagyuBot (an archive must be unpacked first): %w", path, err)
	}
	if info.Path != "github.com/fluffypony/wagyubot/cmd/wagyubot" {
		return nil, fmt.Errorf("%s is not WagyuBot: it says that it is %q", path, info.Path)
	}
	t := &target{path: path, data: data, goVersion: info.GoVersion}
	for _, s := range info.Settings {
		switch s.Key {
		case "GOOS":
			t.goos = s.Value
		case "GOARCH":
			t.goarch = s.Value
		}
	}
	// These words go to the go command, and the file may be anybody's.
	if !goForm.MatchString(t.goVersion) || !slices.ContainsFunc(targets, func(x struct{ os, arch string }) bool { return x.os == t.goos && x.arch == t.goarch }) {
		return nil, fmt.Errorf("%s says that it was built with %q for %q-%q, which no release is", path, t.goVersion, t.goos, t.goarch)
	}
	return t, nil
}

// installed is where the installers put the program, else what the PATH finds.
func installed() (string, error) {
	home, err := os.UserHomeDir()
	if err != nil {
		return "", err
	}
	path := filepath.Join(home, ".local", "bin", "wagyubot")
	if runtime.GOOS == "windows" {
		path = filepath.Join(os.Getenv("LOCALAPPDATA"), "Programs", "wagyubot", "wagyubot.exe")
	}
	if _, err := os.Stat(path); err == nil {
		return path, nil
	}
	if found, err := exec.LookPath(release.ProgramName(runtime.GOOS)); err == nil {
		return found, nil
	}
	return "", fmt.Errorf("there is no program at %s and none on the PATH; say which file to check", path)
}

// candidates are the versions to build, newest first: the one that was asked for, or
// every tag whose number the file holds.
func candidates(root, asked string, data []byte) ([]string, error) {
	list, err := git(root, "tag", "--list", "v*")
	if err != nil {
		return nil, fmt.Errorf("the source must be a git clone, with its tags: %w", err)
	}
	var tags []string
	for _, tag := range strings.Fields(list) {
		if v := strings.TrimPrefix(tag, "v"); release.Valid(v) {
			tags = append(tags, v)
		}
	}
	slices.SortFunc(tags, func(a, b string) int {
		if release.Newer(a, b) {
			return -1
		}
		return 1
	})
	if asked != "" {
		if !slices.Contains(tags, asked) {
			return nil, fmt.Errorf("there is no tag v%s in this clone, so version %s cannot be built. Run: git fetch --tags\nThe tags here: %s", asked, asked, orNone(tags))
		}
		return []string{asked}, nil
	}
	holds := slices.DeleteFunc(slices.Clone(tags), func(v string) bool { return !bytes.Contains(data, []byte(v)) })
	if len(holds) == 0 {
		return nil, fmt.Errorf("no tag of this clone has a version that the file names, so there is nothing to build. Run: git fetch --tags\nThe tags here: %s\nA program that somebody built from source has no version and cannot be checked", orNone(tags))
	}
	return holds, nil
}

func orNone(tags []string) string {
	if len(tags) == 0 {
		return "none"
	}
	return "v" + strings.Join(tags, ", v")
}

// rebuild makes the program of a version in dir, from a fresh checkout of its tag, so
// that nothing that was changed or added in this folder gets into it.
func rebuild(root, dir, version string, t *target, out io.Writer) (program []byte, commit string, err error) {
	if commit, err = git(root, "rev-parse", "--verify", "v"+version+"^{commit}"); err != nil {
		return nil, "", err
	}
	source := filepath.Join(dir, "source")
	if _, err := git(root, "clone", "-q", "--shared", "--no-checkout", ".", source); err != nil {
		return nil, "", err
	}
	if _, err := git(source, "-c", "core.autocrlf=false", "checkout", "-q", "--detach", commit); err != nil {
		return nil, "", err
	}
	asked, err := toolchainOf(source)
	if err != nil {
		return nil, "", err
	}
	if asked != t.goVersion {
		fmt.Fprintf(out, "Note:      this source asks for %s, and the file was built with %s. Building with %s.\n", asked, t.goVersion, t.goVersion)
	}
	if err := haveGo(source, t); err != nil {
		return nil, "", err
	}
	key, err := keyOf(source) // a later version may trust another one
	if err != nil {
		return nil, "", err
	}
	to := filepath.Join(dir, "program")
	if err := build(source, to, t.goos, t.goarch, version, key, t.goVersion); err != nil {
		return nil, "", err
	}
	program, err = os.ReadFile(to)
	return program, commit, err
}

// haveGo makes sure that the build uses the very Go that made the file. The go command
// fetches it when it can, and checks it against the public checksum database.
func haveGo(source string, t *target) error {
	cmd := exec.Command("go", "env", "GOVERSION")
	cmd.Dir, cmd.Env = source, goEnv(t.goos, t.goarch, t.goVersion)
	var said bytes.Buffer
	cmd.Stderr = &said
	got, err := cmd.Output()
	if have := strings.TrimSpace(string(got)); err != nil || have != t.goVersion {
		return fmt.Errorf("the file was built with %s, and only that Go gives the same bytes. Your go command could not get it (%s %s).\nInstall %s from https://go.dev/dl/ and run this again",
			t.goVersion, have, strings.TrimSpace(said.String()), t.goVersion)
	}
	return nil
}

// note says when the files that somebody may be reading are not the ones that were built.
func note(root, version, commit string, out io.Writer) {
	head, err := git(root, "rev-parse", "HEAD")
	if err != nil {
		return
	}
	changed, err := git(root, "status", "--porcelain")
	if err != nil || head == commit && changed == "" {
		return
	}
	what := "is at another commit than v" + version
	if head == commit {
		what = "has changes that v" + version + " does not have"
	}
	fmt.Fprintf(out, "Note:      the source in this folder %s. The check built the tag, not the files here.\n           To read what was built: git worktree add ../wagyubot-%s v%s\n", what, version, version)
}

// judge compares the three: the file, what the source gives, and what the website has.
func judge(t *target, built []byte, version, commit string, out io.Writer) error {
	ctx, done := context.WithTimeout(context.Background(), 10*time.Minute)
	defer done()
	site, listed, err := published(ctx, version, t.goos, t.goarch)
	var old *release.NotListed
	var away *release.Unreachable
	var bad error // what is wrong with the release on the website
	switch {
	case errors.As(err, &old):
		fmt.Fprintf(out, "Website:   not compared: it lists version %s, not %s.\n", old.Newest, version)
	case errors.As(err, &away):
		fmt.Fprintf(out, "Website:   not compared: %v\n", err)
	case err != nil:
		bad = err
		fmt.Fprintf(out, "Website:   its release is NOT IN ORDER: %v\n", err)
	default:
		fmt.Fprintf(out, "Website:   %s (from the signed list)\n", sum(site))
	}
	if !bytes.Equal(built, t.data) {
		why := "Do not put money in this program."
		switch {
		case site == nil:
		case bytes.Equal(site, t.data):
			why = "The file is the one that the website has, and the source of the tag does not give it. " + why
		case bytes.Equal(site, built):
			why = "The website's program is the one that the source gives; this file is another one. " + why
		}
		return fmt.Errorf("NOT IDENTICAL: the file is not what the source of v%s builds. %s", version, why)
	}
	if bad != nil {
		return fmt.Errorf("the file is what the source of v%s builds, but the release on the website is NOT IN ORDER: %w. Do not install or upgrade from the website", version, bad)
	}
	if site != nil && !bytes.Equal(site, t.data) {
		return fmt.Errorf("NOT IDENTICAL: the file is what the source of v%s builds, but the website lists another program for that version. Do not install from the website", version)
	}
	if site != nil && listed != commit {
		return fmt.Errorf("the program is what the source of v%s builds, but the signed list says that it was built from commit %q and the tag is at %s: somebody has moved the tag", version, listed, commit)
	}
	if site == nil {
		fmt.Fprintf(out, "Identical: the file is what the source of v%s builds. It was not compared with the website.\n", version)
		return nil
	}
	fmt.Fprintf(out, "Identical: the file, the build of v%s and the website's signed release are the same.\nThis says which source the program is. It does not say that the source is safe.\n", version)
	return nil
}

func sum(b []byte) string {
	s := sha256.Sum256(b)
	return "sha256 " + hex.EncodeToString(s[:])
}
