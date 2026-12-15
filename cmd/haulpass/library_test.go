package main

import (
	"io"
	"os"
	"path/filepath"
	"strings"
	"testing"
	"time"

	"github.com/snskArora/haulpass/internal/config"
)

func lib(t *testing.T) (root, src string, base []string) {
	t.Helper()
	dir := t.TempDir()
	root, src = filepath.Join(dir, "root"), filepath.Join(dir, "trip")
	os.MkdirAll(root, 0o755)
	os.MkdirAll(filepath.Join(src, "day1"), 0o755)
	os.WriteFile(filepath.Join(src, "a.txt"), []byte("alpha"), 0o644)
	os.WriteFile(filepath.Join(src, "day1", "b.txt"), []byte("bravo"), 0o644)
	base = []string{"--to", "local", "--root", root}
	if _, _, err := run(t, "", append([]string{"haul", "-d", "trip", "-s", src}, base...)...); err != nil {
		t.Fatal(err)
	}
	return root, src, base
}

func TestCustomsFindsDamageMissingAndUntracked(t *testing.T) {
	root, _, base := lib(t)
	out, errOut, err := run(t, "", append([]string{"customs", "--scan"}, base...)...)
	if err != nil || !strings.Contains(errOut, "2 files checked") || !strings.Contains(errOut, "0 problems") {
		t.Fatalf("a clean library did not pass: %v\n%s%s", err, out, errOut)
	}
	os.WriteFile(filepath.Join(root, "trip", "a.txt"), []byte("ALPHA"), 0o644)
	os.Remove(filepath.Join(root, "trip", "day1", "b.txt"))
	os.WriteFile(filepath.Join(root, "trip", "stray.txt"), []byte("stray"), 0o644)
	out, _, err = run(t, "", append([]string{"customs"}, base...)...)
	if err == nil || !strings.Contains(out, "mismatch  trip/a.txt") || !strings.Contains(out, "missing  trip/day1/b.txt") || strings.Contains(out, "stray") {
		t.Fatalf("verify without scan: %v\n%s", err, out)
	}
	out, _, err = run(t, "", append([]string{"customs", "--scan", "--json"}, base...)...)
	if err == nil || !strings.Contains(out, `"kind":"untracked","path":"trip/stray.txt"`) || !strings.Contains(out, `"kind":"summary"`) {
		t.Fatalf("scan: %v\n%s", err, out)
	}
	if out, _, err = run(t, "", append([]string{"customs", "--path", "trip/day1"}, base...)...); err == nil || strings.Contains(out, "a.txt") {
		t.Fatalf("--path did not narrow the check: %v\n%s", err, out)
	}
}

func TestImportStampsOnlyWhatMatchesItsOriginal(t *testing.T) {
	root, src, base := lib(t)
	os.WriteFile(filepath.Join(src, "c.txt"), []byte("charlie"), 0o644)
	os.WriteFile(filepath.Join(src, "d.txt"), []byte("delta"), 0o644)
	os.WriteFile(filepath.Join(src, "e.txt"), []byte("echo"), 0o644)
	// c and d were copied to the target by hand; d was damaged on the way; e never arrived
	os.WriteFile(filepath.Join(root, "trip", "c.txt"), []byte("charlie"), 0o644)
	os.WriteFile(filepath.Join(root, "trip", "d.txt"), []byte("delta"[:4]+"X"), 0o644)
	out, errOut, err := run(t, "", append([]string{"import", "-d", "trip", "-s", src}, base...)...)
	if err == nil || !strings.Contains(out, "adopted  trip/c.txt") || !strings.Contains(out, "mismatch  trip/d.txt") ||
		!strings.Contains(out, "missing  trip/e.txt") || !strings.Contains(errOut, "1 of 5 stamped, 2 refused") {
		t.Fatalf("import: %v\n%s%s", err, out, errOut)
	}
	ledger, _ := os.ReadFile(filepath.Join(root, ".manifest.sha256"))
	if !strings.Contains(string(ledger), "./trip/c.txt") || strings.Contains(string(ledger), "d.txt") {
		t.Fatalf("ledger after import:\n%s", ledger)
	}
	// the target's half, as the client would call it over SSH
	claim := `{"path":"trip/d.txt","size":5,"hash":"00"}` + "\n"
	if out, _, err = run(t, claim, "agent", "adopt", "--root", root); err == nil || !strings.Contains(out, `"kind":"mismatch"`) {
		t.Fatalf("adopt accepted a wrong hash: %v\n%s", err, out)
	}
}

func TestHousekeepingTidiesAndVerifiesWhenDue(t *testing.T) {
	root, _, base := lib(t)
	old := filepath.Join(root, "trip", ".gone.mkv.haulpass-part")
	fresh := filepath.Join(root, "trip", ".recent.mkv.haulpass-part")
	os.WriteFile(old, []byte("x"), 0o644)
	os.WriteFile(fresh, []byte("x"), 0o644)
	long := time.Now().Add(-10 * 24 * time.Hour)
	os.Chtimes(old, long, long)
	out, _, err := run(t, "", append([]string{"housekeeping"}, base...)...)
	if err != nil || !strings.Contains(out, "1 stale part files removed") || !strings.Contains(out, "verify is off") {
		t.Fatalf("housekeeping: %v\n%s", err, out)
	}
	if _, err := os.Stat(old); err == nil {
		t.Fatal("the stale part is still there")
	}
	if _, err := os.Stat(fresh); err != nil {
		t.Fatal("a recent part was removed")
	}
	if out, _, err = run(t, "", append([]string{"housekeeping", "--verify-days", "7"}, base...)...); err != nil || !strings.Contains(out, "verify finished: 2 files, 0 problems") {
		t.Fatalf("verify when due: %v\n%s", err, out)
	}
	if out, _, err = run(t, "", append([]string{"housekeeping", "--verify-days", "7"}, base...)...); err != nil || !strings.Contains(out, "verify not due") {
		t.Fatalf("verify ran again though not due: %v\n%s", err, out)
	}
	out, _, err = run(t, "", append([]string{"doctor", "--min-free", "1KiB"}, base...)...)
	if err != nil || !strings.Contains(out, "ledger") || !strings.Contains(out, "with 2 files") || strings.Contains(out, "FAIL") {
		t.Fatalf("doctor: %v\n%s", err, out)
	}
	if out, _, err = run(t, "", append([]string{"doctor", "--require-paths", ".branch-x"}, base...)...); err == nil || !strings.Contains(out, "missing: .branch-x") {
		t.Fatalf("doctor missed a required path: %v\n%s", err, out)
	}
}

type fakeShell struct{ ran []string }

func (f *fakeShell) Run(command string, stdin io.Reader) (string, error) {
	if stdin != nil {
		b, _ := io.ReadAll(stdin)
		command += "\n" + string(b)
	}
	f.ran = append(f.ran, command)
	return "", nil
}

func TestTimerUnitsRunHousekeepingForTheProfile(t *testing.T) {
	root, hash, days := "/srv/my pool", "xxh3-128", 30.0
	s := config.Settings{To: str("u@h"), Root: &root, Hash: &hash, VerifyDays: &days}
	sh := &fakeShell{}
	status, err := installTimer(sh, "lab", s, ".local/bin/haulpass")
	if err != nil || !strings.Contains(status, "haulpass-lab.timer enabled (daily)") || !strings.Contains(status, "enable-linger") {
		t.Fatal(status, err)
	}
	all := strings.Join(sh.ran, "\n")
	for _, want := range []string{`ExecStart="%h/.local/bin/haulpass" housekeeping --to local --root "/srv/my pool" --hash xxh3-128 --verify-days 30`,
		"OnCalendar=daily", "Persistent=true", "haulpass-lab.service", "systemctl --user enable --now haulpass-lab.timer"} {
		if !strings.Contains(all, want) {
			t.Fatalf("missing %q in:\n%s", want, all)
		}
	}
	if _, err := installTimer(sh, "bad name;rm", s, "x"); err == nil {
		t.Fatal("an unsafe profile name reached the shell")
	}
}

func str(s string) *string { return &s }
