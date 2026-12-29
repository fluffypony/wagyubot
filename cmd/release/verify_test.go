package main

import (
	"context"
	"errors"
	"os"
	"path/filepath"
	"runtime"
	"strings"
	"testing"

	"github.com/fluffypony/wagyubot/internal/release"
)

// testKey is not the key of today, as in a version from before a change of keys.
const testKey = "b2xk"

// source is a small stand-in for this repository, with a tag v1.2.3.
func source(t *testing.T) string {
	t.Helper()
	root := t.TempDir()
	for name, text := range map[string]string{
		"go.mod":                      "module github.com/fluffypony/wagyubot\n\ngo " + strings.TrimPrefix(runtime.Version(), "go") + "\n",
		"cmd/wagyubot/main.go":        "package main\n\nimport _ \"github.com/fluffypony/wagyubot/internal/release\"\n\nvar version = \"dev\"\n\nfunc main() { println(\"wagyubot\", version) }\n",
		"internal/release/release.go": "package release\n\nconst Key = \"" + testKey + "\"\n\nvar key = Key\n\nfunc init() { println(key) }\n",
	} {
		put(t, filepath.Join(root, name), text)
	}
	for _, args := range [][]string{{"init", "-q"}, {"add", "."}, {"commit", "-q", "-m", "one"}, {"tag", "v1.2.3"}} {
		inGit(t, root, args...)
	}
	t.Chdir(root)
	return root
}

func put(t *testing.T, path, text string) {
	t.Helper()
	if err := os.MkdirAll(filepath.Dir(path), 0o755); err != nil {
		t.Fatal(err)
	}
	if err := os.WriteFile(path, []byte(text), 0o644); err != nil {
		t.Fatal(err)
	}
}

func inGit(t *testing.T, dir string, args ...string) {
	t.Helper()
	args = append([]string{"-c", "user.name=t", "-c", "user.email=t@example.invalid", "-c", "commit.gpgsign=false", "-c", "tag.gpgsign=false"}, args...)
	if _, err := git(dir, args...); err != nil {
		t.Fatal(err)
	}
}

// released builds the program in root as a release of version 1.2.3 does.
func released(t *testing.T, root string) string {
	t.Helper()
	toolchain, err := toolchainOf(root)
	if err != nil {
		t.Fatal(err)
	}
	to := filepath.Join(t.TempDir(), "wagyubot")
	if err := build(root, to, runtime.GOOS, runtime.GOARCH, "1.2.3", testKey, toolchain); err != nil {
		t.Fatal(err)
	}
	return to
}

// website makes the website list a program, built from the commit of the tag.
func website(t *testing.T, program []byte, err error) {
	t.Helper()
	commit, e := git(".", "rev-parse", "v1.2.3^{commit}")
	if e != nil {
		t.Fatal(e)
	}
	lists(t, program, commit, err)
}

func lists(t *testing.T, program []byte, commit string, err error) {
	t.Helper()
	old := published
	t.Cleanup(func() { published = old })
	published = func(context.Context, string, string, string) ([]byte, string, error) { return program, commit, err }
}

func verified(t *testing.T, args ...string) (string, error) {
	t.Helper()
	var out strings.Builder
	err := run(append([]string{"verify"}, args...), &out)
	return out.String(), err
}

func says(t *testing.T, out string, err error, ok bool, words ...string) {
	t.Helper()
	all := out
	if err != nil {
		all += err.Error()
	}
	if (err == nil) != ok {
		t.Fatalf("error %v\n%s", err, out)
	}
	for _, w := range words {
		if !strings.Contains(all, w) {
			t.Fatalf("does not say %q:\n%s", w, all)
		}
	}
}

func TestVerify(t *testing.T) {
	root := source(t)
	file := released(t, root)
	program, _ := os.ReadFile(file)

	website(t, program, nil)
	out, err := verified(t, file)
	says(t, out, err, true, "Identical: the file, the build of v1.2.3 and the website's signed release are the same")
	if strings.Contains(out, "Note:") {
		t.Fatal(out)
	}

	website(t, nil, &release.NotListed{Newest: "2.0.0"})
	out, err = verified(t, file)
	says(t, out, err, true, "not compared: it lists version 2.0.0", "was not compared with the website")

	website(t, nil, &release.Unreachable{Err: errors.New("cannot reach it")})
	out, err = verified(t, file)
	says(t, out, err, true, "not compared: cannot reach it", "was not compared with the website")

	website(t, nil, errors.New("the list is not signed"))
	out, err = verified(t, file)
	says(t, out, err, false, "is what the source of v1.2.3 builds", "NOT IN ORDER: the list is not signed")
	if strings.Contains(out, "Identical") {
		t.Fatal(out)
	}

	website(t, []byte("another"), nil)
	out, err = verified(t, file)
	says(t, out, err, false, "the website lists another program")

	lists(t, program, "0123456789", nil)
	out, err = verified(t, file)
	says(t, out, err, false, "somebody has moved the tag")

	// What is changed or added here does not get into the build, and is pointed out.
	website(t, program, nil)
	put(t, filepath.Join(root, "cmd/wagyubot/extra.go"), "package main\n\nfunc init() { println(\"extra\") }\n")
	out, err = verified(t, file)
	says(t, out, err, true, "has changes that v1.2.3 does not have", "git worktree add ../wagyubot-1.2.3 v1.2.3", "Identical")

	// A program built from that changed folder is not the one of the tag.
	changed := released(t, root)
	out, err = verified(t, changed)
	says(t, out, err, false, "NOT IDENTICAL", "this file is another one")
	bad, _ := os.ReadFile(changed)
	website(t, bad, nil)
	out, err = verified(t, changed)
	says(t, out, err, false, "NOT IDENTICAL", "the source of the tag does not give it")

	inGit(t, root, "add", ".")
	inGit(t, root, "commit", "-q", "-m", "two")
	website(t, program, nil)
	out, err = verified(t, file)
	says(t, out, err, true, "is at another commit than v1.2.3", "Identical")

	_, err = verified(t, "-version", "9.9.9", file)
	says(t, "", err, false, "there is no tag v9.9.9", "git fetch --tags", "v1.2.3")

	inGit(t, root, "tag", "-d", "v1.2.3")
	_, err = verified(t, file)
	says(t, "", err, false, "no tag of this clone", "The tags here: none")

	_, err = verified(t, filepath.Join(root, "go.mod"))
	says(t, "", err, false, "does not say how it was built")
}

func TestOtherGo(t *testing.T) {
	root := source(t)
	// Nowhere to fetch it from, as on a computer that may not.
	t.Setenv("GOPROXY", "off")
	err := haveGo(root, &target{goos: runtime.GOOS, goarch: runtime.GOARCH, goVersion: "go1.2.3"})
	says(t, "", err, false, "was built with go1.2.3", "Install go1.2.3 from https://go.dev/dl/")
}

func TestReleaseOnlyFromItsTag(t *testing.T) {
	root := source(t)
	commit, err := atTag(root, "1.2.3")
	if head, _ := git(root, "rev-parse", "HEAD"); err != nil || len(commit) != 40 || commit != head {
		t.Fatal(commit, err)
	}
	refuses := func(version string, words ...string) {
		t.Helper()
		_, err := atTag(root, version)
		says(t, "", err, false, words...)
	}
	refuses("1.2.4", "there is no tag v1.2.4")
	put(t, filepath.Join(root, "new.go"), "package new\n")
	refuses("1.2.3", "has changes that v1.2.3 does not have", "new.go")
	inGit(t, root, "add", ".")
	inGit(t, root, "commit", "-q", "-m", "two")
	refuses("1.2.3", "is not at the tag v1.2.3")
}
