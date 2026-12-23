package harness

import (
	"bytes"
	"errors"
	"fmt"
	"io/fs"
	"os"
	"path/filepath"
	"strings"
)

// These are other programs' settings, and people depend on them. So a file is
// written whole or not at all, keeps its mode and its symlink, and the first change
// leaves a copy of what was there next to it.

// backupSuffix is what the copy of a settings file is called, after its own name.
const backupSuffix = ".before-wagyubot"

// noFile is what the copy says when the bot made the file. Without it, a later setup
// would take the bot's own entries for the user's.
const noFile = "WagyuBot made this file. There was none before.\n"

// settings is a file as it was read.
type settings struct {
	path   string
	text   []byte
	exists bool
	mode   fs.FileMode
}

func open(path string) (settings, error) {
	s := settings{path: path, mode: 0o600}
	info, err := os.Stat(path)
	if errors.Is(err, fs.ErrNotExist) {
		return s, nil
	}
	if err != nil {
		return s, err
	}
	if !info.Mode().IsRegular() {
		return s, fmt.Errorf("%s is not a file", path)
	}
	s.exists, s.mode = true, info.Mode().Perm()
	s.text, err = os.ReadFile(path)
	return s, err
}

// target follows the symlinks, so that a link into a folder of dotfiles stays one.
func target(path string) (string, error) {
	for range 40 {
		info, err := os.Lstat(path)
		if errors.Is(err, fs.ErrNotExist) || err == nil && info.Mode()&fs.ModeSymlink == 0 {
			return path, nil
		}
		if err != nil {
			return "", err
		}
		to, err := os.Readlink(path)
		if err != nil {
			return "", err
		}
		if !filepath.IsAbs(to) {
			dir, err := filepath.EvalSymlinks(filepath.Dir(path))
			if err != nil {
				return "", err
			}
			to = filepath.Join(dir, to)
		}
		path = to
	}
	return "", fmt.Errorf("%s is a link that leads back to itself", path)
}

// backup keeps the file as it was, once.
func (s settings) backup() error {
	text := s.text
	if !s.exists {
		text = []byte(noFile)
		if err := os.MkdirAll(filepath.Dir(s.path), 0o700); err != nil {
			return err
		}
	}
	f, err := os.OpenFile(s.path+backupSuffix, os.O_WRONLY|os.O_CREATE|os.O_EXCL, s.mode)
	if errors.Is(err, fs.ErrExist) {
		return nil
	}
	if err != nil {
		return err
	}
	_, err = f.Write(text)
	err = errors.Join(err, f.Chmod(s.mode), f.Close())
	if err != nil {
		_ = os.Remove(s.path + backupSuffix)
	}
	return err
}

// write replaces the file, unless somebody else changed it since it was read.
func (s settings) write(text []byte) error {
	path, err := target(s.path)
	if err != nil {
		return err
	}
	if err := os.MkdirAll(filepath.Dir(path), 0o700); err != nil {
		return err
	}
	f, err := os.CreateTemp(filepath.Dir(path), "."+filepath.Base(path)+".*")
	if err != nil {
		return err
	}
	defer os.Remove(f.Name())
	_, err = f.Write(text)
	if err := errors.Join(err, f.Chmod(s.mode), f.Sync(), f.Close()); err != nil {
		return err
	}
	now, err := os.ReadFile(path)
	if s.exists != !errors.Is(err, fs.ErrNotExist) || s.exists && !bytes.Equal(now, s.text) {
		return fmt.Errorf("%s changed while WagyuBot was about to write it; run: wagyubot setup", s.path)
	}
	return os.Rename(f.Name(), path)
}

// change writes a new text, after the backup.
func (s settings) change(text []byte) error {
	if s.exists && bytes.Equal(text, s.text) {
		return nil
	}
	if err := s.backup(); err != nil {
		return err
	}
	return s.write(text)
}

// undo writes the text without the bot's entry. It gives the file exactly its old
// bytes back when only the spacing differs from the backup, and takes away a file
// that held nothing but what the bot put there.
func (s settings) undo(text []byte) error {
	if !s.exists {
		return nil
	}
	before, err := os.ReadFile(s.path + backupSuffix)
	if bytes.Equal(text, s.text) {
		if err == nil && (bytes.Equal(text, before) || string(before) == noFile) {
			return os.Remove(s.path + backupSuffix)
		}
		return nil
	}
	switch {
	case errors.Is(err, fs.ErrNotExist) || string(before) == noFile:
		info, err := os.Lstat(s.path)
		if t := squeeze(text); (t == "" || t == "{}") && err == nil && info.Mode().IsRegular() {
			err = os.Remove(s.path)
		} else {
			err = s.write(text)
		}
		if err != nil {
			return err
		}
		if err = os.Remove(s.path + backupSuffix); errors.Is(err, fs.ErrNotExist) {
			return nil
		}
		return err
	case err != nil:
		return err
	}
	if squeeze(text) == squeeze(before) {
		text = before
	}
	if err := s.write(text); err != nil {
		return err
	}
	if bytes.Equal(text, before) {
		return os.Remove(s.path + backupSuffix)
	}
	return nil
}

func squeeze(b []byte) string { return strings.Join(strings.Fields(string(b)), "") }

func (s settings) before() []byte {
	b, err := os.ReadFile(s.path + backupSuffix)
	if err != nil || string(b) == noFile {
		return nil
	}
	return b
}
