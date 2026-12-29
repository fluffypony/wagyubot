package awake

import (
	"context"
	"os"
	"os/exec"
	"path/filepath"
	"strings"
	"testing"
)

// Windows lists who keeps it awake, for administrators.
func TestKeep(t *testing.T) {
	holds := func() bool {
		out, err := exec.Command("powercfg", "/requests").CombinedOutput()
		if err != nil {
			t.Skipf("powercfg: %v %s", err, out)
		}
		return strings.Contains(string(out), filepath.Base(os.Args[0]))
	}
	release, err := Keep()
	if err != nil {
		t.Fatal(err)
	}
	if !holds() {
		t.Error("Windows does not know that it must stay awake")
	}
	release()
	if holds() {
		t.Error("the hold did not end")
	}
}

// The word that the computer is awake can get lost. The program runs, so it is awake.
func TestAwakeWithoutTheWord(t *testing.T) {
	heard(suspend, func(context.Context) {}, func() { t.Error("awake already") })
	if !Full() {
		t.Error("asleep for ever if no word comes")
	}
}
