package service

import (
	"os"
	"path/filepath"
	"strings"
	"testing"

	"golang.org/x/sys/windows"
)

// The directory holds the bot's key, so nobody else on the computer may look into it.
func TestMakeDir(t *testing.T) {
	rights := func(path string) string {
		t.Helper()
		s, err := windows.GetNamedSecurityInfo(path, windows.SE_FILE_OBJECT, windows.DACL_SECURITY_INFORMATION)
		if err != nil {
			t.Fatal(err)
		}
		return s.String()
	}
	me, err := windows.GetCurrentProcessToken().GetTokenUser()
	if err != nil {
		t.Fatal(err)
	}
	// Windows writes some accounts in another way, so let it write what we expect too.
	want, err := windows.SecurityDescriptorFromString("D:P(A;OICI;FA;;;SY)(A;OICI;FA;;;BA)(A;OICI;FA;;;" + me.User.Sid.String() + ")")
	if err != nil {
		t.Fatal(err)
	}
	private := func(path string) bool {
		t.Helper()
		how, list, _ := strings.Cut(rights(path), "(")
		_, ours, _ := strings.Cut(want.String(), "(")
		return strings.HasPrefix(how, "D:P") && list == ours // nothing comes from the folder above
	}
	file := func(path string) string {
		t.Helper()
		if err := os.WriteFile(path, nil, 0o600); err != nil {
			t.Fatal(err)
		}
		return path
	}

	dir := filepath.Join(t.TempDir(), "a", "bot")
	for range 2 {
		if err := MakeDir(dir); err != nil {
			t.Fatal(err)
		}
	}
	if !private(dir) {
		t.Error(rights(dir), want)
	}
	if s := rights(file(filepath.Join(dir, "key.json"))); strings.Count(s, "(") != 3 {
		t.Error(s)
	}

	// The user made the folder first. It becomes private while it is empty, and keeps
	// its rights when it holds something.
	empty, full := t.TempDir(), t.TempDir()
	file(filepath.Join(full, "mine.txt"))
	before := rights(full)
	for _, d := range []string{empty, full} {
		if err := MakeDir(d); err != nil {
			t.Fatal(err)
		}
	}
	if !private(empty) {
		t.Error(rights(empty), want)
	}
	if got := rights(full); got != before || private(full) {
		t.Error(got, before)
	}
}
