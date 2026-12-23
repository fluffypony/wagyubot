package harness

import (
	"os"
	"os/exec"
	"path/filepath"
	"runtime"
	"slices"
	"strconv"
	"strings"
)

// systemDirs are where programs are installed for everybody. Tests change it.
var systemDirs = []string{"/opt/homebrew/bin", "/usr/local/bin", "/home/linuxbrew/.linuxbrew/bin"}

// searchDirs are PATH and the usual places. A background service has a short PATH,
// so it does not see what a terminal sees.
func searchDirs() []string {
	dirs := filepath.SplitList(os.Getenv("PATH"))
	dirs = append(dirs, inHome(".local", "bin"))
	dirs = append(dirs, systemDirs...)
	dirs = append(dirs,
		inHome(".npm-global", "bin"),
		env("PNPM_HOME", ".local", "share", "pnpm"),
		inHome("Library", "pnpm"),
		filepath.Join(env("BUN_INSTALL", ".bun"), "bin"),
		filepath.Join(env("VOLTA_HOME", ".volta"), "bin"),
		nodeDir(),
		inHome(".opencode", "bin"),
		inHome(".claude", "local"),
		inHome(".amp", "bin"),
		inHome(".grok", "bin"),
		inHome(".cargo", "bin"),
	)
	if runtime.GOOS == "windows" {
		if d := os.Getenv("APPDATA"); d != "" {
			dirs = append(dirs, filepath.Join(d, "npm"))
		}
		if d := os.Getenv("LOCALAPPDATA"); d != "" {
			more, _ := filepath.Glob(filepath.Join(d, "Programs", "*"))
			for _, p := range more {
				dirs = append(dirs, p, filepath.Join(p, "bin"))
			}
		}
	}
	// A relative entry would find programs in whatever folder we stand in.
	return slices.DeleteFunc(dirs, func(d string) bool { return !filepath.IsAbs(d) })
}

// nodeDir is the programs of nvm's current Node, or of its newest.
func nodeDir() string {
	nvm := env("NVM_DIR", ".nvm")
	if cur := filepath.Join(nvm, "current", "bin"); isDir(cur) {
		return cur
	}
	all, _ := filepath.Glob(filepath.Join(nvm, "versions", "node", "v*"))
	if len(all) == 0 {
		return ""
	}
	return filepath.Join(slices.MaxFunc(all, func(a, b string) int {
		return slices.Compare(numbers(filepath.Base(a)), numbers(filepath.Base(b)))
	}), "bin")
}

// numbers reads a version such as v22.11.0.
func numbers(v string) []int {
	var out []int
	for _, p := range strings.Split(strings.TrimPrefix(v, "v"), ".") {
		n, _ := strconv.Atoi(p)
		out = append(out, n)
	}
	return out
}

func isDir(path string) bool {
	info, err := os.Stat(path)
	return err == nil && info.IsDir()
}

func program(names []string, dirs []string) string {
	for _, name := range names {
		for _, dir := range dirs {
			// With a folder in it, LookPath only checks that one file, and knows the
			// endings of Windows.
			if p, err := exec.LookPath(filepath.Join(dir, name)); err == nil {
				return p
			}
		}
	}
	return ""
}

// pathFor is a PATH on which a harness finds its own tools, Node for one.
func pathFor(path string) string {
	dirs := append([]string{filepath.Dir(path)}, searchDirs()...)
	var out []string
	for _, d := range dirs {
		if !slices.Contains(out, d) {
			out = append(out, d)
		}
	}
	return strings.Join(out, string(os.PathListSeparator))
}
