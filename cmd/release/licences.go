package main

import (
	"bytes"
	"fmt"
	"maps"
	"os"
	"os/exec"
	"path/filepath"
	"regexp"
	"slices"
	"strings"
)

const licencesName = "THIRD-PARTY.txt"

var licenceFile = regexp.MustCompile(`(?i)^(licen[cs]e|copying|notice)`)

// licences gathers the licence texts of the libraries that a release holds, on every
// system and in the browser. Modules with the same text share it.
func licences(root, toolchain string) (string, error) {
	const of = `{{with .Module}}{{if not .Main}}{{.Path}}	{{.Version}}	{{.Dir}}{{end}}{{end}}`
	dirs := map[string]string{}
	list := func(goos, goarch, program string) error {
		cmd := exec.Command("go", "list", "-deps", "-f", of, program)
		cmd.Dir, cmd.Env = root, goEnv(goos, goarch, toolchain)
		var said bytes.Buffer
		cmd.Stderr = &said
		out, err := cmd.Output()
		if err != nil {
			return fmt.Errorf("cannot list the libraries of %s on %s: %w\n%s", program, goos, err, said.String())
		}
		for line := range strings.Lines(string(out)) {
			if x := strings.Split(strings.TrimSpace(line), "\t"); len(x) == 3 {
				dirs[x[0]+" "+x[1]] = x[2]
			}
		}
		return nil
	}
	for _, t := range targets {
		if err := list(t.os, t.arch, "./cmd/wagyubot"); err != nil {
			return "", err
		}
	}
	if err := list("js", "wasm", "./cmd/web"); err != nil {
		return "", err
	}
	dirs["the typeface Gabarito"] = filepath.Join(root, "internal", "web", "site", "brand")

	var texts []string
	users := map[string][]string{}
	for _, name := range slices.Sorted(maps.Keys(dirs)) {
		files, err := os.ReadDir(dirs[name])
		if err != nil {
			return "", err
		}
		found := false
		for _, f := range files {
			if f.IsDir() || !licenceFile.MatchString(f.Name()) && f.Name() != "gabarito-OFL.txt" {
				continue
			}
			raw, err := os.ReadFile(filepath.Join(dirs[name], f.Name()))
			if err != nil {
				return "", err
			}
			text := strings.TrimSpace(strings.ReplaceAll(string(raw), "\r\n", "\n"))
			if users[text] == nil {
				texts = append(texts, text)
			}
			users[text], found = append(users[text], name), true
			if strings.HasPrefix(name, "golang.org/x/sys ") {
				users[text] = append(users[text], "Go's own library and runtime")
			}
		}
		if !found {
			return "", fmt.Errorf("%s has no licence: do not use it", name)
		}
	}
	var out strings.Builder
	out.WriteString("WagyuBot is built with the code of others. These are their licences.\n")
	rule := strings.Repeat("=", 80)
	for _, text := range texts {
		names := slices.Compact(users[text]) // a module can hold the same text twice
		fmt.Fprintf(&out, "\n%s\n%s\n%s\n\n%s\n", rule, strings.Join(names, "\n"), rule, text)
	}
	return out.String(), nil
}

func writeLicences() error {
	root, err := moduleRoot()
	if err != nil {
		return err
	}
	toolchain, err := toolchainOf(root)
	if err != nil {
		return err
	}
	text, err := licences(root, toolchain)
	if err != nil {
		return err
	}
	return os.WriteFile(filepath.Join(root, licencesName), []byte(text), 0o644)
}
