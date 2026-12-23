// Package harness finds the AI agents on this computer, connects them to the bot, and
// starts them when the bot needs judgement.
package harness

import (
	"context"
	"errors"
	"fmt"
	"os"
	"path/filepath"
	"reflect"
	"slices"
	"strings"
)

// Harness is one program that runs AI agents.
type Harness struct {
	ID   string // claude, codex, opencode, cursor, ...
	Name string // for people: Claude Code
	Path string // the program, or "" if it has none
	// Wakes says whether the bot can start it by itself.
	Wakes bool
}

// Found lists the harnesses on this computer.
func Found() []Harness {
	dirs := searchDirs()
	var out []Harness
	for _, a := range apps {
		h := Harness{ID: a.id, Name: a.name, Path: program(a.programs, dirs)}
		there := h.Path != "" && (a.needs == nil || isDir(a.needs()))
		if a.folders != nil {
			there = there || slices.ContainsFunc(a.folders(), isDir)
		}
		if !there {
			continue
		}
		h.Wakes = a.wakes && h.Path != ""
		out = append(out, h)
	}
	return out
}

func appOf(h Harness) (app, error) {
	i := slices.IndexFunc(apps, func(a app) bool { return a.id == h.ID })
	if i < 0 {
		return app{}, fmt.Errorf("WagyuBot does not know the harness %q", h.ID)
	}
	return apps[i], nil
}

// Connect registers the bot's MCP server, "bin mcp", with a harness. It may be called
// again at any time. The text says what it changed.
func Connect(ctx context.Context, h Harness, bin string) (string, error) {
	a, err := appOf(h)
	if err != nil {
		return "", err
	}
	if !filepath.IsAbs(bin) {
		return "", fmt.Errorf("the program's path %q is not absolute", bin)
	}
	var did []string
	switch a.id {
	case "claude":
		did, err = connectClaude(ctx, h, a, bin)
	default:
		var changed bool
		var s settings
		if s, changed, err = put(ctx, h, a, bin); err == nil && changed {
			verb := "added to "
			if s.exists {
				verb = "written to "
			}
			did = append(did, verb+short(s.path))
		}
	}
	switch {
	case err != nil:
		return "", err
	case len(did) == 0:
		return "connected already", nil
	}
	text := strings.Join(did, "; ")
	if a.note != "" {
		text += ". " + a.note
	}
	return text, nil
}

// put writes the server into a settings file and says whether that changed it.
func put(ctx context.Context, h Harness, a app, bin string) (settings, bool, error) {
	s, err := open(a.file())
	if err != nil {
		return s, false, err
	}
	var tables []table
	if a.id == "opencode" {
		tables, err = openCode(ctx, h, s, bin)
	} else {
		tables = a.server(bin)
	}
	if err != nil {
		return s, false, err
	}
	var text []byte
	switch a.format {
	case tomlFile:
		text, err = putTOML(s.text, tables)
	case yamlFile:
		text, err = putYAML(s.text, tables[0])
	default:
		text, err = putJSON(s.text, tables[0], a.format == json5File)
	}
	if err != nil {
		return s, false, fmt.Errorf("%s was left as it is: %w", short(s.path), err)
	}
	if s.exists && string(text) == string(s.text) {
		return s, false, nil
	}
	return s, true, s.change(text)
}

// errForeign says that there is a server of the bot's name that is something else.
var errForeign = errors.New(`there is a server called "wagyubot" already that is reached over the network, so it is not ours; rename or remove it first`)

func putJSON(text []byte, t table, json5 bool) ([]byte, error) {
	d, err := readJSON(text, json5)
	if err != nil {
		return nil, err
	}
	before := without(d.root, [][]string{t.path})
	server, err := d.get(t.path...)
	if err != nil {
		return nil, err
	}
	if server == nil {
		if err := d.set(append(slices.Clone(t.set), t.add...), t.path...); err != nil {
			return nil, err
		}
	} else {
		if url, err := server.get("url"); err != nil || url != nil {
			return nil, errors.Join(err, errForeign)
		}
		for _, f := range t.set {
			if err := d.set(f.value, append(slices.Clone(t.path), f.key)...); err != nil {
				return nil, err
			}
		}
	}
	return d.text, same(before, without(d.root, [][]string{t.path}))
}

// Connected says whether the harness would start this very program.
func Connected(ctx context.Context, h Harness, bin string) (bool, error) {
	servers, err := servers(h)
	return slices.ContainsFunc(servers, func(s map[string]any) bool { return starts(s, bin) }), err
}

// Registered says whether the harness has a server of the bot's name that Disconnect
// takes away, whichever program it starts.
func Registered(h Harness) (bool, error) {
	servers, err := servers(h)
	return slices.ContainsFunc(servers, func(s map[string]any) bool { return s != nil && s["url"] == nil }), err
}

// servers are what the harness's settings files hold under the bot's name.
func servers(h Harness) ([]map[string]any, error) {
	a, err := appOf(h)
	if err != nil {
		return nil, err
	}
	files := []string{a.file()}
	if a.id == "opencode" {
		files = openCodeFiles()
	}
	var out []map[string]any
	for _, path := range files {
		s, err := open(path)
		if err != nil {
			return out, err
		}
		server, err := read(a, s.text)
		if err != nil {
			return out, fmt.Errorf("cannot read %s: %w", short(path), err)
		}
		out = append(out, server)
	}
	return out, nil
}

// read returns the settings of the bot's server in a file, or nil.
func read(a app, text []byte) (map[string]any, error) {
	paths := [][]string{{"mcp", "servers", serverName}, {"mcp", serverName}}
	if a.id != "opencode" {
		paths = [][]string{a.server("")[0].path}
	}
	for _, path := range paths {
		switch a.format {
		case tomlFile:
			m, err := decodeTOML(text)
			if err != nil {
				return nil, err
			}
			if v, ok := lookup(m, path); ok {
				server, _ := v.(map[string]any)
				return server, nil
			}
		case yamlFile:
			y, err := readYAML(text, path)
			if err != nil {
				return nil, err
			}
			if y.server >= 0 {
				return y.values(), nil
			}
		default:
			d, err := readJSON(text, a.format == json5File)
			if err != nil {
				return nil, err
			}
			n, err := d.get(path...)
			if err != nil {
				return nil, err
			}
			if n != nil {
				server, _ := n.data().(map[string]any)
				return server, nil
			}
		}
	}
	return nil, nil
}

// starts says whether these settings run "bin mcp".
func starts(server map[string]any, bin string) bool {
	if server["disabled"] == true || server["enabled"] == false {
		return false
	}
	var command []any
	switch c := server["command"].(type) {
	case []any:
		command = c
	case string:
		command = []any{c}
	}
	if c, ok := server["cmd"].(string); ok {
		command = []any{c}
	}
	args, _ := server["args"].([]any)
	if l, ok := server["args"].([]string); ok {
		for _, x := range l {
			args = append(args, x)
		}
	}
	command = append(command, args...)
	if len(command) != 2 || command[1] != serverArgs[0] {
		return false
	}
	path, _ := command[0].(string)
	return sameFile(path, bin)
}

func sameFile(a, b string) bool {
	if a == b {
		return true
	}
	x, errX := os.Stat(a)
	y, errY := os.Stat(b)
	return errX == nil && errY == nil && os.SameFile(x, y)
}

// Disconnect takes the registration away.
func Disconnect(ctx context.Context, h Harness) error {
	a, err := appOf(h)
	if err != nil {
		return err
	}
	switch a.id {
	case "claude":
		return disconnectClaude(ctx, h)
	case "opencode":
		var errs []error
		for _, path := range openCodeFiles() {
			errs = append(errs, drop(path, jsonFile, []string{"mcp", "servers", serverName}), drop(path, jsonFile, []string{"mcp", serverName}))
		}
		return errors.Join(errs...)
	}
	return drop(a.file(), a.format, a.server("")[0].path)
}

// drop takes the server out of a settings file.
func drop(path string, f format, server []string) error {
	s, err := open(path)
	// A file that never names the bot is none of our business, broken or not.
	if err != nil || !strings.Contains(string(s.text), serverName) {
		return err
	}
	var text []byte
	switch f {
	case tomlFile:
		text, err = dropTOML(s.text, server)
	case yamlFile:
		text, err = dropYAML(s.text, s.before(), server)
	default:
		text, err = dropJSON(s.text, s.before(), server, f == json5File)
	}
	if err != nil {
		return fmt.Errorf("%s was left as it is: %w", short(s.path), err)
	}
	return s.undo(text)
}

func dropJSON(text, backup []byte, path []string, json5 bool) ([]byte, error) {
	d, err := readJSON(text, json5)
	if err != nil {
		return nil, err
	}
	before := without(d.root, [][]string{path})
	if err := d.remove(there(backup, json5), path...); err != nil {
		return nil, err
	}
	// A file that held no object before holds none again.
	if old, err := readJSON(backup, json5); err == nil && old.root == nil && d.root != nil && len(d.root.children) == 0 && squeeze(d.text) == squeeze(backup)+"{}" {
		return backup, nil
	}
	return d.text, same(before, without(d.root, [][]string{path}))
}

// there says whether a path was in the backup.
func there(backup []byte, json5 bool) func([]string) bool {
	old, err := readJSON(backup, json5)
	return func(path []string) bool {
		if err != nil {
			return false
		}
		n, err := old.get(path...)
		return err == nil && n != nil
	}
}

// same is the last check before a write: apart from the bot's own entry, the new
// text must say what the old one said.
func same(before, after any) error {
	if !reflect.DeepEqual(before, after) {
		return errors.New("the change would alter other settings")
	}
	return nil
}

// short is a path as people write it.
func short(path string) string {
	if rest, ok := strings.CutPrefix(path, home()+string(filepath.Separator)); ok {
		return "~" + string(filepath.Separator) + rest
	}
	return path
}
