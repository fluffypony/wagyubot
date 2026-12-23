package awake

import (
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
