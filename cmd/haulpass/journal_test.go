package main

import (
	"os"
	"path/filepath"
	"strings"
	"testing"
)

func TestOutputForAPersonGoesToTheLogFile(t *testing.T) {
	root, _, base := lib(t)
	path := filepath.Join(t.TempDir(), "haulpass.log")
	do := func(args ...string) error {
		t.Helper()
		cmd := newRoot()
		record(cmd, path, args)
		cmd.SetArgs(args)
		cmd.SetOut(os.Stdout)
		cmd.SetErr(os.Stderr)
		err := cmd.Execute()
		journal.Close()
		journal = nil
		return err
	}
	os.WriteFile(filepath.Join(root, "trip", "a.txt"), []byte("ALPHA"), 0o644)
	if err := do(append([]string{"customs"}, base...)...); err == nil {
		t.Fatal("damage not found")
	}
	b, _ := os.ReadFile(path)
	for _, want := range []string{"  customs  started: haulpass customs --to local", "  customs  mismatch  trip/a.txt", "2 files checked"} {
		if !strings.Contains(string(b), want) {
			t.Fatalf("the log lacks %q:\n%s", want, b)
		}
	}
	if strings.Contains(string(b), "\x1b") || strings.Contains(string(b), "\r") {
		t.Fatalf("control codes in the log:\n%q", b)
	}
	// output meant for a program, and commands that do not touch a library, leave the log alone
	before := len(b)
	_ = do(append([]string{"customs", "--json"}, base...)...)
	_ = do("plugin", "list")
	if b, _ = os.ReadFile(path); len(b) != before {
		t.Fatalf("the log grew:\n%s", b[before:])
	}
}
