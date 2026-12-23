//go:build darwin || linux

package awake

import (
	"os"
	"path/filepath"
	"runtime"
	"strconv"
	"strings"
	"syscall"
	"testing"
	"time"
)

// The hold must end with release, and the helper is told to end with this process.
func TestKeep(t *testing.T) {
	bin := t.TempDir()
	record := filepath.Join(bin, "record")
	name, script := "caffeinate", "echo \"$$ $*\" >"+record+"\nexec sleep 30"
	if runtime.GOOS == "linux" {
		name, script = "systemd-inhibit", "echo \"$$ $*\" >"+record+"\nexec cat"
	}
	if err := os.WriteFile(filepath.Join(bin, name), []byte("#!/bin/sh\n"+script+"\n"), 0o755); err != nil {
		t.Fatal(err)
	}
	t.Setenv("PATH", bin+":/usr/bin:/bin")
	release, err := Keep()
	if err != nil {
		t.Fatal(err)
	}
	var said []string
	for end := time.Now().Add(5 * time.Second); len(said) == 0; time.Sleep(10 * time.Millisecond) {
		b, _ := os.ReadFile(record)
		said = strings.Fields(string(b))
		if time.Now().After(end) {
			t.Fatal("the helper did not start")
		}
	}
	if runtime.GOOS == "darwin" && strings.Join(said[1:], " ") != "-i -w "+strconv.Itoa(os.Getpid()) {
		t.Fatal(said)
	}
	pid, _ := strconv.Atoi(said[0])
	release()
	release() // twice does no harm
	if syscall.Kill(pid, 0) == nil {
		t.Fatal("the helper still runs")
	}
}

func TestKeepWithoutHelper(t *testing.T) {
	t.Setenv("PATH", t.TempDir())
	release, err := Keep()
	if err == nil {
		t.Fatal("no helper, but no error")
	}
	release()
}
