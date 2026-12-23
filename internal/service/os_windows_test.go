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
	dir := filepath.Join(t.TempDir(), "a", "bot")
	for range 2 {
		if err := MakeDir(dir); err != nil {
			t.Fatal(err)
		}
	}
	rights, err := windows.GetNamedSecurityInfo(dir, windows.SE_FILE_OBJECT, windows.DACL_SECURITY_INFORMATION)
	if err != nil {
		t.Fatal(err)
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
	if rights.String() != want.String() {
		t.Fatal(rights, want)
	}
	key := filepath.Join(dir, "key.json")
	if err := os.WriteFile(key, nil, 0o600); err != nil {
		t.Fatal(err)
	}
	if rights, err = windows.GetNamedSecurityInfo(key, windows.SE_FILE_OBJECT, windows.DACL_SECURITY_INFORMATION); err != nil {
		t.Fatal(err)
	}
	if s := rights.String(); strings.Count(s, "(") != 3 {
		t.Fatal(s)
	}
}
