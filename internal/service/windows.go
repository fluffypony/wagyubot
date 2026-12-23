package service

import (
	"errors"
	"fmt"
	"strings"
)

// windowsRun looks after the bot on Windows without administrator rights: an entry
// in the user's Run key starts a hidden process at login, which starts the bot again
// after a crash (Keep).
type windowsRun struct{}

// command is the value in the Run key. A backslash before a closing quote would
// escape it, so the directory has none at its end.
func command(bin, dir string) string {
	c := fmt.Sprintf(`"%s" keep --dir "%s"`, bin, strings.TrimRight(dir, `\`))
	for _, v := range environment(dir) {
		if v[0] == "WAGYUBOT_PORT" {
			c += fmt.Sprintf(` --port "%s"`, v[1])
		}
	}
	return c + " --detach"
}

// parts splits a command line that command made.
func parts(c string) (bin, dir, port string) {
	q := strings.Split(c, `"`)
	for i := 1; i < len(q); i += 2 {
		switch before := strings.TrimSpace(q[i-1]); {
		case i == 1:
			bin = q[i]
		case strings.HasSuffix(before, "--dir"):
			dir = q[i]
		case strings.HasSuffix(before, "--port"):
			port = q[i]
		}
	}
	return bin, dir, port
}

func (w windowsRun) install(bin, dir string) error {
	if err := w.stop(); err != nil {
		return err
	}
	if err := setRunValue(runKey, command(bin, dir)); err != nil {
		return err
	}
	return w.start()
}

func (windowsRun) start() error {
	c, ok := runValue(runKey)
	if !ok {
		return errors.New("there is no service")
	}
	bin, dir, port := parts(c)
	args := []string{"keep", "--dir", dir}
	if port != "" {
		args = append(args, "--port", port)
	}
	return detach(bin, dir, args...)
}

func (w windowsRun) stop() error {
	dir, _, _, ok := w.installed()
	if !ok {
		return nil
	}
	return Halt(dir)
}

func (w windowsRun) remove() error {
	if _, ok := runValue(runKey); !ok {
		return nil
	}
	if err := w.stop(); err != nil {
		return err
	}
	return deleteRunValue(runKey)
}

func (windowsRun) installed() (string, string, string, bool) {
	c, ok := runValue(runKey)
	if !ok {
		return "", "", "", false
	}
	_, dir, port := parts(c)
	return dir, port, "an entry in your Run key that starts when you log in", true
}
