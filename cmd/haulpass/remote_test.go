package main

import (
	"fmt"
	"github.com/snskArora/haulpass/internal/audit"
	"os"
	"path/filepath"
	"strings"
	"testing"

	"golang.org/x/crypto/ssh/knownhosts"
)

// TestMain lets the test binary stand in for haulpass on the "target": the SSH server in these tests runs a
// wrapper script that starts this binary with HAULPASS_TEST_AS_CLI set.
func TestMain(m *testing.M) {
	if os.Getenv("HAULPASS_TEST_AS_CLI") == "1" {
		if err := newRoot().Execute(); err != nil {
			fmt.Fprintln(os.Stderr, "error:", err)
			os.Exit(1)
		}
		os.Exit(0)
	}
	os.Exit(m.Run())
}

func TestEverythingOverSSH(t *testing.T) {
	self, err := os.Executable()
	if err != nil {
		t.Skip(err)
	}
	home := t.TempDir()
	d, key := shellServer(t, home)
	dir := t.TempDir()
	root, src, kh := filepath.Join(home, "library"), filepath.Join(dir, "trip"), filepath.Join(dir, "known_hosts")
	os.MkdirAll(root, 0o755)
	os.MkdirAll(filepath.Join(src, "day1"), 0o755)
	os.WriteFile(filepath.Join(src, "a.txt"), []byte("alpha"), 0o644)
	os.WriteFile(filepath.Join(src, "day1", "b.txt"), []byte("bravo"), 0o644)
	os.WriteFile(kh, []byte(knownhosts.Line([]string{knownhosts.Normalize(d.Addr)}, key)+"\n"), 0o600)
	os.MkdirAll(filepath.Join(home, "bin"), 0o755)
	os.WriteFile(filepath.Join(home, "bin", "haulpass"), []byte("#!/bin/sh\nHAULPASS_TEST_AS_CLI=1 exec '"+self+"' \"$@\"\n"), 0o755)

	asked := 0
	old := readPassword
	readPassword = func(string) (string, error) { asked++; return "pw", nil }
	defer func() { readPassword = old }()
	base := []string{"--to", "u@" + d.Addr, "--root", root, "--known-hosts", kh, "--agent-path", "bin/haulpass"}
	do := func(args ...string) (string, string, error) { return run(t, "", append(args, base...)...) }

	if _, errOut, err := do("haul", "-d", "trip", "-s", src, "--streams", "3"); err != nil || !strings.Contains(errOut, "2 stamped") || !strings.Contains(errOut, "over 3 streams") {
		t.Fatalf("haul: %v\n%s", err, errOut)
	}
	if asked != 1 {
		t.Fatalf("the password was asked %d times for one haul", asked)
	}
	if b, _ := os.ReadFile(filepath.Join(root, "trip", "day1", "b.txt")); string(b) != "bravo" {
		t.Fatal("content wrong on the target")
	}

	if out, errOut, err := do("customs", "--scan"); err != nil || !strings.Contains(errOut, "2 files checked") {
		t.Fatalf("customs on a clean library: %v\n%s%s", err, out, errOut)
	}
	os.WriteFile(filepath.Join(root, "trip", "a.txt"), []byte("ALPHA"), 0o644)
	os.WriteFile(filepath.Join(root, "trip", "c.txt"), []byte("charlie"), 0o644)
	if out, _, _ := do("customs", "--scan", "--scan-docks", "elsewhere"); strings.Contains(out, "untracked") || !strings.Contains(out, "mismatch  trip/a.txt") {
		t.Fatalf("docks over SSH: the scan left its docks, or the ledger check was cut short:\n%s", out)
	}
	out, errOut, err := do("customs", "--scan")
	if err == nil || !strings.Contains(out, "mismatch  trip/a.txt") || !strings.Contains(out, "untracked  trip/c.txt") || !strings.Contains(errOut, "2 problems") {
		t.Fatalf("customs after damage: %v\n%s%s", err, out, errOut)
	}

	os.WriteFile(filepath.Join(src, "c.txt"), []byte("charlie"), 0o644)
	if out, errOut, err = do("import", "-d", "trip", "-s", filepath.Join(src, "c.txt")); err != nil || !strings.Contains(out, "adopted  trip/c.txt") {
		t.Fatalf("import: %v\n%s%s", err, out, errOut)
	}
	// repair the damaged file by hauling the original again
	if _, errOut, err = do("haul", "-d", "trip", "-s", src); err != nil || !strings.Contains(errOut, "0 stamped, 3 skipped") {
		t.Fatalf("a plain rerun is expected to trust the ledger: %v\n%s", err, errOut)
	}
	if _, errOut, err = do("haul", "-d", "trip", "-s", src, "--repair"); err != nil || !strings.Contains(errOut, "1 stamped, 2 skipped") || !strings.Contains(errOut, "damaged on the target") {
		t.Fatalf("repair: %v\n%s", err, errOut)
	}
	if out, errOut, err = do("customs", "--scan"); err != nil || !strings.Contains(errOut, "3 files checked") {
		t.Fatalf("customs after repair: %v\n%s%s", err, out, errOut)
	}

	// the last verify is recorded to the second, so it is made old enough to be due
	os.WriteFile(filepath.Join(root, ".haulpass", "last-verify"), []byte("1000 3 0\n"), 0o644)
	if out, _, err = do("housekeeping", "--verify-days", "0.000001"); err != nil || !strings.Contains(out, "part files removed") || !strings.Contains(out, "verify finished: 3 files, 0 problems") {
		t.Fatalf("housekeeping: %v\n%s", err, out)
	}
	out, _, err = do("doctor")
	if err != nil || !strings.Contains(out, "agent") || !strings.Contains(out, "with 3 files") || strings.Contains(out, "FAIL") {
		t.Fatalf("doctor: %v\n%s", err, out)
	}
	if out, _, err = run(t, "", "doctor", "--to", "u@"+d.Addr, "--root", root, "--known-hosts", kh, "--agent-path", "bin/nothing"); err == nil || !strings.Contains(out, "agent install") {
		t.Fatalf("doctor did not point at agent install: %v\n%s", err, out)
	}
	// move the ledger to another hash: one file is damaged first and has to be left out
	os.WriteFile(filepath.Join(root, "trip", "c.txt"), []byte("CHARLIE"), 0o644)
	out, errOut, err = do("ledger", "migrate", "--new-hash", "xxh3-128")
	if err == nil || !strings.Contains(out, "mismatch  trip/c.txt") || !strings.Contains(errOut, "2 of 3 entries migrated to .manifest.xxh3-128") || !strings.Contains(errOut, `hash = "xxh3-128"`) {
		t.Fatalf("migrate: %v\n%s%s", err, out, errOut)
	}
	if _, err := os.Stat(filepath.Join(root, ".manifest.sha256")); err == nil {
		t.Fatal("the old ledger is still in the root")
	}
	if b, _ := os.ReadFile(filepath.Join(root, ".haulpass", "migrate-left-out.xxh3-128.txt")); string(b) != "mismatch\ttrip/c.txt\n" {
		t.Fatalf("the list of files left out: %q", b)
	}
	if out2, _, err2 := do("doctor", "--hash", "xxh3-128"); err2 != nil || strings.Contains(out2, "FAIL") {
		t.Fatalf("doctor after a migration that left a file out: %v\n%s", err2, out2)
	}
	// it ran as a job on the target: asking again shows how it went, and there is nothing left to stop
	if out2, errOut2, _ := do("ledger", "migrate", "--new-hash", "xxh3-128"); !strings.Contains(out2, "mismatch  trip/c.txt") || !strings.Contains(errOut2, "2 of 3 entries migrated") {
		t.Fatalf("following a finished migration: %s%s", out2, errOut2)
	}
	if out2, _, err2 := do("ledger", "migrate", "--stop"); err2 != nil || !strings.Contains(out2, "no migration is running") {
		t.Fatalf("stop with nothing running: %v\n%s", err2, out2)
	}
	if held, _ := (audit.Library{Root: root}).Holder(); held {
		t.Fatal("the finished migration still holds the root")
	}
	if kept, _ := filepath.Glob(filepath.Join(root, ".haulpass", "manifest.sha256.*")); len(kept) != 1 {
		t.Fatalf("the old ledger was not kept as a backup: %v", kept)
	}
	// the settings still say sha256: everything refuses until the hash is set
	if _, _, err = do("haul", "-d", "trip", "-s", src); err == nil || !strings.Contains(err.Error(), "ledger migrate") {
		t.Fatalf("a haul with the old hash went through: %v", err)
	}
	if _, _, err = do("customs"); err == nil {
		t.Fatal("customs with the old hash went through")
	}
	if _, errOut, err = do("customs", "--hash", "xxh3-128"); err != nil || !strings.Contains(errOut, "2 files checked") {
		t.Fatalf("customs on the migrated ledger: %v\n%s", err, errOut)
	}
	// the file left out is stamped again by hauling the original over it
	if _, errOut, err = do("haul", "-d", "trip", "-s", src, "--hash", "xxh3-128", "--overwrite"); err != nil || !strings.Contains(errOut, "1 stamped, 2 skipped") {
		t.Fatalf("haul after migration: %v\n%s", err, errOut)
	}
	if out, errOut, err = do("customs", "--scan", "--hash", "xxh3-128"); err != nil || !strings.Contains(errOut, "3 files checked") {
		t.Fatalf("customs at the end: %v\n%s%s", err, out, errOut)
	}

	fresh := filepath.Join(dir, "newer")
	os.WriteFile(fresh, []byte("#!/bin/sh\necho haulpass version 2\n"), 0o755)
	inst := []string{"agent", "upgrade", "--to", "u@" + d.Addr, "--known-hosts", kh, "--agent-path", "bin/second", "--binary", fresh}
	if out, _, err = run(t, "", inst...); err != nil || !strings.Contains(out, "bin/second  installed: haulpass version 2") {
		t.Fatalf("agent install over SSH: %v\n%s", err, out)
	}
	if out, _, err = run(t, "", inst...); err != nil || !strings.Contains(out, "already up to date") {
		t.Fatalf("second install: %v\n%s", err, out)
	}
	if fi, err := os.Stat(filepath.Join(home, "bin", "second")); err != nil || fi.Mode().Perm() != 0o755 {
		t.Fatal("the installed agent is not executable")
	}
	if _, _, err = run(t, "", "customs", "--to", "u@"+d.Addr, "--root", root, "--known-hosts", kh, "--agent-path", "bin/nothing"); err == nil {
		t.Fatal("customs with no agent on the target reported success")
	}
}
