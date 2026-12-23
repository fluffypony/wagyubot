//go:build unix

package notify

import (
	"context"
	"os"
	"os/exec"
	"path/filepath"
	"runtime"
	"strings"
	"testing"
)

const nasty = "a \"quote\" 'and' $(touch /tmp/x) `id` <b>&\n-e do shell script \"id\""

// The text reaches the program as data, never as part of a script.
func TestShow(t *testing.T) {
	old := goos
	defer func() { goos = old }()
	for _, x := range []struct{ system, program, wants string }{
		{"darwin", "osascript", "--\nWagyuBot\n" + nasty},
		{"linux", "notify-send", "--app-name=WagyuBot\n--\nWagyuBot\na \"quote\" 'and' $(touch /tmp/x) `id` &lt;b&gt;&amp;\n-e do shell script \"id\""},
		{"windows", "powershell", "TEXT=" + nasty},
	} {
		goos = x.system
		bin := t.TempDir()
		record := filepath.Join(bin, "record")
		script := "#!/bin/sh\nfor a in \"$@\"; do printf '%s\\n' \"$a\"; done >" + record + "\nprintf 'TEXT=%s' \"$WAGYUBOT_TEXT\" >>" + record + "\n"
		if err := os.WriteFile(filepath.Join(bin, x.program), []byte(script), 0o755); err != nil {
			t.Fatal(err)
		}
		t.Setenv("PATH", bin)
		if err := Show("WagyuBot", nasty); err != nil {
			t.Fatal(err)
		}
		got, _ := os.ReadFile(record)
		if !strings.Contains(string(got), x.wants) {
			t.Fatalf("%s got:\n%s", x.program, got)
		}
		if x.system == "windows" && strings.Contains(strings.Split(string(got), "TEXT=")[0], "touch") {
			t.Fatal("the text is in the script")
		}
	}
	t.Setenv("PATH", t.TempDir())
	if Show("a", "b") == nil {
		t.Fatal("no program, but no error")
	}
}

// The real osascript, with a script of the same shape that returns its arguments
// and shows nothing.
func TestArgumentsInAppleScript(t *testing.T) {
	if runtime.GOOS != "darwin" {
		t.Skip("macOS only")
	}
	old := goos
	goos = "darwin"
	defer func() { goos = old }()
	args := command(context.Background(), "-title", nasty).Args
	for i, a := range args {
		if strings.HasPrefix(a, "display notification") {
			args[i] = "return (item 1 of argv) & \"|\" & (item 2 of argv)"
		}
	}
	out, err := exec.Command("/usr/bin/osascript", args[1:]...).Output()
	if err != nil || strings.TrimRight(string(out), "\n") != "-title|"+nasty {
		t.Fatalf("%v %q", err, out)
	}
}

func TestClip(t *testing.T) {
	if got := []rune(clip(strings.Repeat("é", 1000))); len(got) != longest {
		t.Fatal(len(got))
	}
}
