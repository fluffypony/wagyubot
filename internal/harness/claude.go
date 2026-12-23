package harness

import (
	"context"
	"errors"
	"fmt"
	"os"
	"os/exec"
	"slices"
	"strings"
	"time"
)

// Claude Code writes its own list of servers, and its command keeps what else is in
// the file. The permission to use the bot's tools goes into the user's settings,
// which the editor changes.

// allow lets every tool of the bot's server run without a question. The daemon
// limits what the tools can do.
const allow = "mcp__" + serverName + "__*"

var allowPath = []string{"permissions", "allow"}

func claudeSettings() string { return claudeDir() + string(os.PathSeparator) + "settings.json" }

func connectClaude(ctx context.Context, h Harness, a app, bin string) (did []string, err error) {
	// Look at both files first: nothing changes unless both can be changed.
	list, err := open(a.file())
	if err != nil {
		return nil, err
	}
	server, err := read(a, list.text)
	if err != nil {
		return nil, fmt.Errorf("%s was left as it is: %w", short(list.path), err)
	}
	switch {
	case server["url"] != nil:
		return nil, errForeign
	case starts(server, bin):
		return nil, nil
	}
	s, err := open(claudeSettings())
	if err != nil {
		return nil, err
	}
	text, err := putAllow(s.text)
	if err != nil {
		return nil, fmt.Errorf("%s was left as it is: %w", short(s.path), err)
	}
	// The rule goes in before the first registration, and never after it: a user who
	// took it away wants to be asked.
	had := s.exists && string(text) == string(s.text)
	switch {
	case had:
		// It may be the user's own. The copy says so, when it is time to disconnect.
		err = s.backup()
	case server == nil:
		err = s.change(text)
	}
	if err != nil {
		return nil, err
	}
	if server != nil {
		if err := claude(ctx, h, "mcp", "remove", "-s", "user", serverName); err != nil {
			return nil, err
		}
	}
	if err := claude(ctx, h, append([]string{"mcp", "add", "-s", "user", serverName, "--", bin}, serverArgs...)...); err != nil {
		return nil, err
	}
	did = []string{"registered in " + short(list.path)}
	if !had && server == nil {
		did = append(did, "its tools may run without a question ("+short(s.path)+")")
	}
	return did, nil
}

func putAllow(text []byte) ([]byte, error) {
	d, err := readJSON(text, false)
	if err != nil {
		return nil, err
	}
	rules, err := d.get(allowPath...)
	switch {
	case err != nil:
		return nil, err
	case rules == nil:
		err = d.set([]string{allow}, allowPath...)
	case rules.open != '[':
		return nil, errors.New("permissions.allow is not a list")
	case !slices.ContainsFunc(rules.children, isAllow):
		err = d.insert(rules, func(string) string { return quote(allow) })
	}
	return d.text, err
}

func isAllow(c child) bool { return c.val.open == 0 && c.val.value == allow }

func dropAllow(text, backup []byte) ([]byte, error) {
	d, err := readJSON(text, false)
	if err != nil {
		return nil, err
	}
	was := there(backup, false)
	if old, err := readJSON(backup, false); err == nil {
		if n, err := old.get(allowPath...); err == nil && n != nil && slices.ContainsFunc(n.children, isAllow) {
			return text, nil // The user had the rule before the bot came.
		}
	}
	rules, err := d.get(allowPath...)
	if err != nil || rules == nil || rules.open != '[' {
		return text, err
	}
	i := slices.IndexFunc(rules.children, isAllow)
	if i < 0 {
		return text, nil
	}
	if err := d.drop(rules, i); err != nil {
		return nil, err
	}
	rules, err = d.get(allowPath...)
	if err != nil {
		return nil, err
	}
	// The list and the object above it go too, if the bot made them.
	if len(rules.children) == 0 && d.bare(rules) && !was(allowPath) {
		err = d.remove(was, allowPath...)
	}
	return d.text, err
}

func disconnectClaude(ctx context.Context, h Harness) error {
	list, err := open(claudeFile())
	if err != nil {
		return err
	}
	var errs []error
	if strings.Contains(string(list.text), serverName) {
		d, err := readJSON(list.text, false)
		if err != nil {
			errs = append(errs, fmt.Errorf("%s was left as it is: %w", short(list.path), err))
		} else if n, err := d.get("mcpServers", serverName); err != nil {
			errs = append(errs, err)
		} else if n != nil {
			errs = append(errs, claude(ctx, h, "mcp", "remove", "-s", "user", serverName))
		}
	}
	s, err := open(claudeSettings())
	if err != nil || !strings.Contains(string(s.text), allow) {
		return errors.Join(append(errs, err)...)
	}
	text, err := dropAllow(s.text, s.before())
	if err != nil {
		return errors.Join(append(errs, fmt.Errorf("%s was left as it is: %w", short(s.path), err))...)
	}
	return errors.Join(append(errs, s.undo(text))...)
}

// claude runs Claude Code's own command.
func claude(ctx context.Context, h Harness, args ...string) error {
	if h.Path == "" {
		return errors.New("the program claude is not on this computer any more")
	}
	ctx, stop := context.WithTimeout(ctx, time.Minute)
	defer stop()
	cmd := exec.CommandContext(ctx, h.Path, args...)
	cmd.Env, cmd.Dir, cmd.WaitDelay = environ(h.Path), home(), time.Second
	out, err := cmd.CombinedOutput()
	if err != nil {
		return fmt.Errorf("claude %s failed: %s", strings.Join(args[:2], " "), lastLine(string(out), err))
	}
	return nil
}
