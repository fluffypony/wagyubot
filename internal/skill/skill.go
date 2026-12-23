// Package skill holds the instructions for the AI agent that looks after the bot, and
// puts them where the harnesses look for skills.
package skill

import (
	"bytes"
	_ "embed"
	"errors"
	"fmt"
	"io/fs"
	"os"
	"path/filepath"
)

// Name of the skill, and of its folder.
const Name = "wagyubot-supervise"

//go:embed SKILL.md
var text []byte

// mark in the frontmatter says that a file is ours to replace and to remove.
var mark = []byte("\n  generator: wagyubot\n")

// place is one folder of skills. Harnesses that read only their own get a copy when
// they are on this computer; the two shared folders always do.
type place struct {
	skills string
	needs  []string // one of these folders must exist; none means always
}

func places(home string) []place {
	// A variable that moves a harness's folder is about the user's own home, not
	// about another folder that somebody installs into.
	own, _ := os.UserHomeDir()
	moved := func(name, usual string) string {
		if v := os.Getenv(name); v != "" && home == own {
			return v
		}
		return filepath.Join(home, usual)
	}
	claude, hermes := moved("CLAUDE_CONFIG_DIR", ".claude"), moved("HERMES_HOME", ".hermes")
	cline := filepath.Join(home, ".cline")
	gemini := filepath.Join(home, ".gemini")
	return []place{
		{skills: filepath.Join(home, ".agents", "skills")},
		{skills: filepath.Join(claude, "skills")},
		{filepath.Join(hermes, "skills"), []string{hermes}},
		{filepath.Join(cline, "skills"), []string{cline}},
		{filepath.Join(gemini, "config", "skills"), []string{filepath.Join(gemini, "config"), filepath.Join(gemini, "antigravity-cli")}},
	}
}

func (p place) file() string { return filepath.Join(p.skills, Name, "SKILL.md") }

func (p place) wanted() bool {
	for _, dir := range p.needs {
		if info, err := os.Stat(dir); err == nil && info.IsDir() {
			return true
		}
	}
	return len(p.needs) == 0
}

// look reads a skill file and says whether it may be replaced: ours, or not there.
func look(path string) (have []byte, ours bool, err error) {
	have, err = os.ReadFile(path)
	if errors.Is(err, fs.ErrNotExist) {
		return nil, true, nil
	}
	head, _, _ := bytes.Cut(bytes.TrimPrefix(bytes.ReplaceAll(have, []byte("\r\n"), []byte("\n")), []byte("---\n")), []byte("\n---"))
	return have, err == nil && bytes.Contains(append(append([]byte("\n"), head...), '\n'), mark), err
}

// Install writes the skill below a home directory and returns the files. A file of
// that name that somebody else wrote stays, and the error names it.
func Install(home string) ([]string, error) {
	if !filepath.IsAbs(home) {
		return nil, fmt.Errorf("the home directory %q is not an absolute path", home)
	}
	var files []string
	var errs []error
	for _, p := range places(home) {
		if !p.wanted() {
			continue
		}
		path := p.file()
		switch have, ours, err := look(path); {
		case err != nil:
			errs = append(errs, err)
		case !ours:
			errs = append(errs, fmt.Errorf("%s is not WagyuBot's, so it stays as it is", path))
		case bytes.Equal(have, text):
			files = append(files, path)
		default:
			if err := write(path); err != nil {
				errs = append(errs, err)
				continue
			}
			files = append(files, path)
		}
	}
	return files, errors.Join(errs...)
}

// write puts the file there whole or not at all.
func write(path string) error {
	// A link stays a link: the file behind it gets the new text.
	if to, err := filepath.EvalSymlinks(path); err == nil {
		path = to
	}
	if err := os.MkdirAll(filepath.Dir(path), 0o755); err != nil {
		return err
	}
	f, err := os.CreateTemp(filepath.Dir(path), ".SKILL.*")
	if err != nil {
		return err
	}
	defer os.Remove(f.Name())
	_, err = f.Write(text)
	if err := errors.Join(err, f.Chmod(0o644), f.Close()); err != nil {
		return err
	}
	return os.Rename(f.Name(), path)
}

// Remove takes all copies away again.
func Remove(home string) error {
	if !filepath.IsAbs(home) {
		return fmt.Errorf("the home directory %q is not an absolute path", home)
	}
	var errs []error
	for _, p := range places(home) {
		path := p.file()
		have, ours, err := look(path)
		switch {
		case err != nil:
			errs = append(errs, err)
		case have == nil || !ours:
		default:
			errs = append(errs, os.Remove(path))
			p.tidy()
		}
	}
	return errors.Join(errs...)
}

// tidy takes away the folders that Install may have made, when nothing is in them.
// The folder of a harness that had to be there is not ours, and neither is a link.
func (p place) tidy() {
	dirs := []string{filepath.Dir(p.file()), p.skills}
	if len(p.needs) == 0 {
		dirs = append(dirs, filepath.Dir(p.skills))
	}
	for _, dir := range dirs {
		if info, err := os.Lstat(dir); err != nil || !info.IsDir() || os.Remove(dir) != nil {
			return
		}
	}
}
