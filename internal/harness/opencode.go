package harness

import (
	"context"
	"fmt"
	"os/exec"
	"regexp"
	"strconv"
	"strings"
	"time"
)

// openCodeFiles are the two names that its settings file may have.
func openCodeFiles() []string {
	return []string{xdg("opencode", "opencode.jsonc"), xdg("opencode", "opencode.json")}
}

// openCode writes the entry in the shape that the file or the program has: version 1
// kept servers right under "mcp", version 2 under "mcp.servers", and each rejects or
// ignores the other.
func openCode(ctx context.Context, h Harness, s settings, bin string) ([]table, error) {
	command := object{{"type", "local"}, {"command", append([]string{bin}, serverArgs...)}}
	v2 := []table{{path: []string{"mcp", "servers", serverName}, set: command}}
	v1 := []table{{path: []string{"mcp", serverName}, set: command, add: object{{"enabled", true}}}}
	d, err := readJSON(s.text, false)
	if err != nil {
		return nil, fmt.Errorf("%s was left as it is: %w", short(s.path), err)
	}
	mcp, err := d.get("mcp")
	if err != nil {
		return nil, err
	}
	if mcp != nil && mcp.open == '{' {
		for _, c := range mcp.children {
			switch {
			case c.key == "servers":
				return v2, nil
			case c.key == serverName:
			case c.val.open == '{':
				if t, _ := c.val.get("type"); t != nil {
					return v1, nil
				}
			}
		}
	}
	major, err := openCodeVersion(ctx, h.Path)
	if err != nil {
		return nil, err
	}
	if major < 2 {
		return v1, nil
	}
	return v2, nil
}

var versionNumber = regexp.MustCompile(`(\d+)\.\d+`)

func openCodeVersion(ctx context.Context, path string) (int, error) {
	ctx, stop := context.WithTimeout(ctx, 30*time.Second)
	defer stop()
	cmd := exec.CommandContext(ctx, path, "--version")
	cmd.Env = environ(path)
	cmd.WaitDelay = time.Second
	out, err := cmd.Output()
	if err != nil {
		return 0, fmt.Errorf("cannot ask OpenCode for its version: %w", err)
	}
	m := versionNumber.FindStringSubmatch(strings.TrimSpace(string(out)))
	if m == nil {
		return 0, fmt.Errorf("OpenCode's version %q is not one that WagyuBot knows", strings.TrimSpace(string(out)))
	}
	return strconv.Atoi(m[1])
}
