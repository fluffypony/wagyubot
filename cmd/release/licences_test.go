package main

import (
	"os"
	"path/filepath"
	"strings"
	"testing"
)

// Whoever adds or updates a library must bring its licence along.
func TestLicences(t *testing.T) {
	root, err := moduleRoot()
	if err != nil {
		t.Fatal(err)
	}
	toolchain, err := toolchainOf(root)
	if err != nil {
		t.Fatal(err)
	}
	want, err := licences(root, toolchain)
	if err != nil {
		t.Fatal(err)
	}
	have, err := os.ReadFile(filepath.Join(root, licencesName))
	if err != nil {
		t.Fatal(err)
	}
	if strings.ReplaceAll(string(have), "\r\n", "\n") != want {
		t.Fatalf("%s is old. Run: go run ./cmd/release licences", licencesName)
	}
}
