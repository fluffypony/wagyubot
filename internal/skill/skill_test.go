package skill

import (
	"io/fs"
	"os"
	"path/filepath"
	"runtime"
	"slices"
	"strings"
	"testing"
	"unicode/utf8"
)

func clean(t *testing.T) string {
	t.Helper()
	home := t.TempDir()
	t.Setenv("HOME", home)
	t.Setenv("USERPROFILE", home)
	t.Setenv("CLAUDE_CONFIG_DIR", "")
	t.Setenv("HERMES_HOME", "")
	return home
}

func rel(home string, files []string) []string {
	out := []string{}
	for _, f := range files {
		r, _ := filepath.Rel(home, f)
		out = append(out, filepath.ToSlash(r))
	}
	return out
}

func TestSkill(t *testing.T) {
	s := string(text)
	head, body, ok := strings.Cut(strings.TrimPrefix(s, "---\n"), "\n---\n")
	if !ok || !strings.HasPrefix(s, "---\n") {
		t.Fatal("no frontmatter")
	}
	var description string
	for _, line := range strings.Split(head, "\n") {
		if d, ok := strings.CutPrefix(line, "description: "); ok {
			description = strings.Trim(d, `"`)
		}
	}
	if n := utf8.RuneCountInString(description); n == 0 || n >= 160 {
		t.Error("the description has", n, "letters")
	}
	// Hermes shows the first 60.
	for _, key := range []string{"WagyuBot", "HXMR", "Monero"} {
		if !strings.Contains(description[:60], key) {
			t.Error(key, "is not in the first 60 letters")
		}
	}
	if !strings.Contains(head, "name: "+Name+"\n") || strings.Count(body, "\n") >= 200 || len(s) >= 24_000 {
		t.Error("name or size")
	}
	if strings.ContainsRune(s, '\u2014') {
		t.Error("an em dash")
	}
}

func TestInstall(t *testing.T) {
	home := clean(t)
	files, err := Install(home)
	want := []string{".agents/skills/wagyubot-supervise/SKILL.md", ".claude/skills/wagyubot-supervise/SKILL.md"}
	if err != nil || !slices.Equal(rel(home, files), want) {
		t.Fatal(files, err)
	}
	for _, dir := range []string{".hermes", ".cline", ".gemini/antigravity-cli"} {
		os.MkdirAll(filepath.Join(home, dir), 0o700)
	}
	// An older copy of ours is replaced.
	os.WriteFile(files[0], []byte("---\nname: wagyubot-supervise\nmetadata:\n  generator: wagyubot\n---\nold\n"), 0o644)
	files, err = Install(home)
	want = append(want, ".hermes/skills/wagyubot-supervise/SKILL.md", ".cline/skills/wagyubot-supervise/SKILL.md", ".gemini/config/skills/wagyubot-supervise/SKILL.md")
	if err != nil || !slices.Equal(rel(home, files), want) {
		t.Fatal(rel(home, files), err)
	}
	for _, f := range files {
		if b, _ := os.ReadFile(f); string(b) != string(text) {
			t.Error(f, "differs")
		}
	}
	// The user put a note of their own next to it.
	note := filepath.Join(filepath.Dir(files[1]), "mine.md")
	os.WriteFile(note, []byte("mine"), 0o644)
	if err := Remove(home); err != nil {
		t.Fatal(err)
	}
	for _, f := range files {
		if _, err := os.Stat(f); err == nil {
			t.Error(f, "is still there")
		}
	}
	if _, err := os.Stat(note); err != nil {
		t.Error("the user's note is gone")
	}
	if err := Remove(home); err != nil {
		t.Error(err)
	}
}

func TestNoEmptyFoldersStay(t *testing.T) {
	home := clean(t)
	round := func(want ...string) {
		t.Helper()
		if _, err := Install(home); err != nil {
			t.Fatal(err)
		}
		if err := Remove(home); err != nil {
			t.Fatal(err)
		}
		got := []string{}
		filepath.WalkDir(home, func(path string, _ fs.DirEntry, err error) error {
			if path != home {
				got = append(got, path)
			}
			return err
		})
		if got = rel(home, got); !slices.Equal(got, want) {
			t.Error(got)
		}
	}
	os.Mkdir(filepath.Join(home, ".hermes"), 0o700)
	round(".hermes")
	if runtime.GOOS == "windows" {
		return
	}
	// Skills that live in a folder of the user's own, which is empty by chance.
	os.Mkdir(filepath.Join(home, "dotfiles"), 0o700)
	os.Mkdir(filepath.Join(home, ".claude"), 0o700)
	os.Symlink(filepath.Join(home, "dotfiles"), filepath.Join(home, ".claude", "skills"))
	round(".claude", ".claude/skills", ".hermes", "dotfiles")
}

func TestOthersFileStays(t *testing.T) {
	home := clean(t)
	path := filepath.Join(home, ".claude", "skills", Name, "SKILL.md")
	os.MkdirAll(filepath.Dir(path), 0o700)
	// The mark in the text does not count, only in the frontmatter.
	mine := "---\nname: wagyubot-supervise\n---\nmy own\n  generator: wagyubot\n"
	os.WriteFile(path, []byte(mine), 0o644)
	files, err := Install(home)
	if err == nil || !strings.Contains(err.Error(), path) || len(files) != 1 {
		t.Fatal(files, err)
	}
	if err := Remove(home); err != nil {
		t.Fatal(err)
	}
	if b, _ := os.ReadFile(path); string(b) != mine {
		t.Errorf("%q", b)
	}
}

func TestMovedFolderAndLink(t *testing.T) {
	home := clean(t)
	moved := t.TempDir()
	t.Setenv("CLAUDE_CONFIG_DIR", moved)
	files, err := Install(home)
	if err != nil || files[1] != filepath.Join(moved, "skills", Name, "SKILL.md") {
		t.Fatal(files, err)
	}
	// Installing into another folder is not moved by the user's variables.
	other := t.TempDir()
	files, _ = Install(other)
	if files[1] != filepath.Join(other, ".claude", "skills", Name, "SKILL.md") {
		t.Error(files)
	}
	if runtime.GOOS == "windows" {
		return
	}
	real := filepath.Join(home, "dotfiles.md")
	os.Rename(filepath.Join(home, ".agents", "skills", Name, "SKILL.md"), real)
	link := filepath.Join(home, ".agents", "skills", Name, "SKILL.md")
	os.WriteFile(real, []byte("---\nmetadata:\n  generator: wagyubot\n---\n"), 0o644)
	os.Symlink(real, link)
	if _, err := Install(home); err != nil {
		t.Fatal(err)
	}
	if info, _ := os.Lstat(link); info.Mode()&os.ModeSymlink == 0 {
		t.Error("the link became a file")
	}
}
