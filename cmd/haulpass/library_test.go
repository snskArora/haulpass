package main

import (
	"bytes"
	"context"
	"fmt"
	"io"
	"os"
	"path/filepath"
	"strings"
	"testing"
	"time"

	"github.com/snskArora/haulpass/internal/audit"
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
	if _, _, err = run(t, "", append([]string{"customs", "--scan", "--path", "../.."}, base...)...); err == nil || !strings.Contains(err.Error(), "path") {
		t.Fatal("a path outside the root was accepted:", err)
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
	twice := strings.Repeat(`{"path":"trip/c2.txt","size":7,"hash":"`+"00"+`"}`+"\n", 2)
	if out, _, _ = run(t, twice, "agent", "adopt", "--root", root); strings.Count(out, "trip/c2.txt") != 1 {
		t.Fatalf("a path claimed twice was handled twice:\n%s", out)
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
	// free space is that of the filesystem a haul into the destination would land on, and the line names the folder
	if out, _, err = run(t, "", append([]string{"doctor"}, base...)...); err != nil || !strings.Contains(out, "free on the filesystem that holds "+root+",") {
		t.Fatalf("doctor without a destination: %v\n%s", err, out)
	}
	if out, _, err = run(t, "", append([]string{"doctor", "-d", "trip/new season"}, base...)...); err != nil || !strings.Contains(out, "free on the filesystem that holds "+filepath.Join(root, "trip")+",") {
		t.Fatalf("doctor with a destination: %v\n%s", err, out)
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

func TestMigrateResumesAndGuardsTheOldHash(t *testing.T) {
	dir := t.TempDir()
	root, src := filepath.Join(dir, "root"), filepath.Join(dir, "src")
	os.MkdirAll(root, 0o755)
	os.MkdirAll(src, 0o755)
	for _, n := range []string{"a", "b", "c"} {
		os.WriteFile(filepath.Join(src, n+".txt"), []byte(n), 0o644)
	}
	base := []string{"--to", "local", "--root", root}
	do := func(args ...string) (string, string, error) { return run(t, "", append(args, base...)...) }
	if _, errOut, err := do("haul", "-d", "d", "-s", src); err != nil {
		t.Fatalf("%v\n%s", err, errOut)
	}
	if _, _, err := do("ledger", "migrate", "--new-hash", "sha256"); err == nil {
		t.Fatal("migrating to the same hash went through")
	}
	// an interrupted run left one entry in the new ledger already; a wrong line there must not be redone
	os.WriteFile(filepath.Join(root, ".manifest.blake3"), []byte("00ff  ./d/a.txt\n"), 0o644)
	_, errOut, err := do("ledger", "migrate", "--new-hash", "blake3")
	if err != nil || !strings.Contains(errOut, "3 of 3 entries migrated to .manifest.blake3") {
		t.Fatalf("%v\n%s", err, errOut)
	}
	b, _ := os.ReadFile(filepath.Join(root, ".manifest.blake3"))
	if strings.Count(string(b), "\n") != 3 || !strings.Contains(string(b), "00ff  ./d/a.txt") {
		t.Fatalf("the new ledger is not the kept line plus two new ones:\n%s", b)
	}
	// asked again with the settings still on the old hash: it says the root is done and what to set
	if _, errOut, err = do("ledger", "migrate", "--new-hash", "blake3"); err != nil || !strings.Contains(errOut, "already on blake3") || !strings.Contains(errOut, `hash = "blake3"`) {
		t.Fatalf("migrate after it finished: %v\n%s", err, errOut)
	}
	if _, _, err = do("customs"); err == nil || !strings.Contains(err.Error(), `Set hash = "blake3"`) {
		t.Fatalf("the refusal does not say what to set: %v", err)
	}
	if _, _, err = do("ledger", "migrate", "--new-hash", "xxh3-128"); err == nil || !strings.Contains(err.Error(), ".manifest.blake3") {
		t.Fatalf("a second migrate with the old hash should name the ledger that is there: %v", err)
	}
	out, _, err := do("doctor")
	if err == nil || !strings.Contains(out, "ledger migrate") {
		t.Fatalf("doctor did not report the hash that no longer matches: %v\n%s", err, out)
	}
}

func TestScanWalksOnlyTheDocks(t *testing.T) {
	dir := t.TempDir()
	root, src := filepath.Join(dir, "root"), filepath.Join(dir, "src")
	os.MkdirAll(src, 0o755)
	os.WriteFile(filepath.Join(src, "a.txt"), []byte("a"), 0o644)
	for _, d := range []string{"films", "shows", ".Trash-1000"} {
		os.MkdirAll(filepath.Join(root, d), 0o755)
		os.WriteFile(filepath.Join(root, d, "stray.txt"), []byte(d), 0o644)
	}
	base := []string{"--to", "local", "--root", root}
	if _, errOut, err := run(t, "", append([]string{"haul", "-d", "films", "-s", src}, base...)...); err != nil {
		t.Fatalf("%v\n%s", err, errOut)
	}
	out, _, err := run(t, "", append([]string{"customs", "--scan"}, base...)...)
	if err == nil || strings.Count(out, "untracked") != 3 {
		t.Fatalf("without docks the whole root is walked: %v\n%s", err, out)
	}
	out, errOut, err := run(t, "", append([]string{"customs", "--scan", "--scan-docks", "films, gone"}, base...)...)
	if err == nil || strings.Count(out, "untracked") != 1 || !strings.Contains(out, "untracked  films/stray.txt") || !strings.Contains(errOut, "1 files checked") {
		t.Fatalf("with docks only films is walked: %v\n%s%s", err, out, errOut)
	}
	out, _, err = run(t, "", append([]string{"customs", "--scan", "--scan-docks", "films", "--path", "shows"}, base...)...)
	if err == nil || !strings.Contains(out, "untracked  shows/stray.txt") || strings.Contains(out, "films/stray.txt") {
		t.Fatalf("--path should win over the docks: %v\n%s", err, out)
	}
	if _, _, err = run(t, "", append([]string{"customs", "--scan", "--scan-docks", "../x"}, base...)...); err == nil {
		t.Fatal("a dock outside the root was accepted")
	}
}

func TestScanSectionInAProfileWithEmbargos(t *testing.T) {
	dir := t.TempDir()
	root, cfg := filepath.Join(dir, "root"), filepath.Join(dir, "config.toml")
	for _, p := range []string{"films/a.mkv", "films/a.nfo", "films/extras/b.mkv", "shows/c.mkv", "shows/tmp/d.mkv", ".Trash-1000/e.mkv"} {
		os.MkdirAll(filepath.Dir(filepath.Join(root, p)), 0o755)
		os.WriteFile(filepath.Join(root, p), []byte(p), 0o644)
	}
	write := func(scan string) {
		os.WriteFile(cfg, []byte("default = \"lib\"\nprofiles = [\"lib\"]\n\n[base]\n\n[profile.lib]\nto = \"local\"\nroot = \""+root+"\"\n"+scan), 0o644)
	}
	untracked := func(args ...string) string {
		out, _, _ := run(t, "", append([]string{"--config", cfg, "customs", "--scan"}, args...)...)
		var got []string
		for _, ln := range strings.Split(out, "\n") {
			if f := strings.Fields(ln); len(f) > 1 && f[0] == "untracked" {
				got = append(got, f[1])
			}
		}
		return strings.Join(got, " ")
	}
	write("")
	if got := untracked(); strings.Count(got, " ") != 5 {
		t.Fatalf("no scan section: everything is walked, got %q", got)
	}
	write("\n[profile.lib.scan]\nembargos = [\".Trash-1000\", \"*.nfo\", \"shows/tmp\"]\n")
	if got := untracked(); got != "films/a.mkv films/extras/b.mkv shows/c.mkv" {
		t.Fatalf("embargos only: %q", got)
	}
	write("\n[profile.lib.scan]\ndocks = [\"films\"]\nembargos = [\"extras\"]\n")
	if got := untracked(); got != "films/a.mkv films/a.nfo" {
		t.Fatalf("docks and embargos: %q", got)
	}
	if got := untracked("--path", "shows", "--scan-embargos", "tmp"); got != "shows/c.mkv" {
		t.Fatalf("--path overrides the docks, and a flag replaces the profile's embargos: %q", got)
	}
	out, _, err := run(t, "", "--config", cfg, "config", "show", "lib")
	if err != nil || !strings.Contains(out, "[scan]") || !strings.Contains(out, "docks = ['films']") {
		t.Fatalf("config show: %v\n%s", err, out)
	}
}

func TestMigrateInParallelGivesALedgerThatVerifies(t *testing.T) {
	dir := t.TempDir()
	root, src := filepath.Join(dir, "root"), filepath.Join(dir, "src")
	os.MkdirAll(root, 0o755)
	for i := 0; i < 400; i++ {
		p := filepath.Join(src, fmt.Sprintf("d%d", i%7), fmt.Sprintf("f%d.bin", i))
		os.MkdirAll(filepath.Dir(p), 0o755)
		os.WriteFile(p, bytes.Repeat([]byte{byte(i), byte(i >> 8)}, 1+i*37), 0o644)
	}
	base := []string{"--to", "local", "--root", root}
	if _, errOut, err := run(t, "", append([]string{"haul", "-d", "lib", "-s", src}, base...)...); err != nil {
		t.Fatalf("%v\n%s", err, errOut)
	}
	os.Remove(filepath.Join(root, "lib", "d1", "f1.bin"))
	os.WriteFile(filepath.Join(root, "lib", "d2", "f2.bin"), []byte("changed"), 0o644)
	out, errOut, err := run(t, "", append([]string{"ledger", "migrate", "--new-hash", "xxh3-128", "--jobs", "8"}, base...)...)
	if err == nil || !strings.Contains(out, "missing  lib/d1/f1.bin") || !strings.Contains(out, "mismatch  lib/d2/f2.bin") || !strings.Contains(errOut, "398 of 400 entries migrated") {
		t.Fatalf("%v\n%s%s", err, out, errOut)
	}
	b, _ := os.ReadFile(filepath.Join(root, ".manifest.xxh3-128"))
	if strings.Count(string(b), "\n") != 398 {
		t.Fatalf("the new ledger has %d lines", strings.Count(string(b), "\n"))
	}
	// customs hashes every file again by itself: a wrong line from a mixed-up worker would show here
	if _, errOut, err = run(t, "", append([]string{"customs", "--hash", "xxh3-128"}, base...)...); err != nil || !strings.Contains(errOut, "398 files checked") {
		t.Fatalf("the migrated ledger does not verify: %v\n%s", err, errOut)
	}
}

func TestReplacedFilesLeaveOneLedgerLineEach(t *testing.T) {
	dir := t.TempDir()
	root, src := filepath.Join(dir, "root"), filepath.Join(dir, "src")
	os.MkdirAll(root, 0o755)
	os.MkdirAll(src, 0o755)
	big := bytes.Repeat([]byte("0123456789abcdef"), 400_000) // above batch_below, so it takes the single-file path
	write := func(tag string) {
		for i := 0; i < 30; i++ {
			os.WriteFile(filepath.Join(src, fmt.Sprintf("small%d.txt", i)), []byte(tag+fmt.Sprint(i)), 0o644)
		}
		os.WriteFile(filepath.Join(src, "big.bin"), append([]byte(tag), big...), 0o644)
	}
	base := []string{"--to", "local", "--root", root, "-d", "lib", "-s", src}
	write("first")
	if _, errOut, err := run(t, "", append([]string{"haul"}, base...)...); err != nil {
		t.Fatalf("%v\n%s", err, errOut)
	}
	write("second")
	if _, errOut, err := run(t, "", append([]string{"haul", "--overwrite"}, base...)...); err != nil || !strings.Contains(errOut, "31 stamped") {
		t.Fatalf("%v\n%s", err, errOut)
	}
	b, _ := os.ReadFile(filepath.Join(root, ".manifest.sha256"))
	if n := strings.Count(string(b), "\n"); n != 31 {
		t.Fatalf("the ledger has %d lines for 31 files:\n%s", n, b)
	}
	if _, errOut, err := run(t, "", "customs", "--scan", "--to", "local", "--root", root); err != nil || !strings.Contains(errOut, "31 files checked") {
		t.Fatalf("the ledger does not describe what is on the disk: %v\n%s", err, errOut)
	}
}

func TestMigrateAfterAStopRereadsWhatChangedSince(t *testing.T) {
	dir := t.TempDir()
	root, src := filepath.Join(dir, "root"), filepath.Join(dir, "src")
	os.MkdirAll(root, 0o755)
	os.MkdirAll(src, 0o755)
	for _, n := range []string{"a", "b", "c"} {
		os.WriteFile(filepath.Join(src, n+".txt"), []byte(n), 0o644)
	}
	base := []string{"--to", "local", "--root", root}
	do := func(args ...string) (string, string, error) { return run(t, "", append(args, base...)...) }
	if _, errOut, err := do("haul", "-d", "d", "-s", src); err != nil {
		t.Fatalf("%v\n%s", err, errOut)
	}
	// a stop is honoured before anything is judged: nothing is left out, the old ledger stays
	ctx, cancel := context.WithCancel(context.Background())
	cancel()
	bad, err := audit.Library{Root: root, Hash: "sha256"}.Migrate(ctx, "blake3", 2, func(audit.Event) {})
	if err == nil || bad != 0 || !strings.Contains(err.Error(), "interrupted") {
		t.Fatalf("a stopped migration: %d left out, %v", bad, err)
	}
	if _, err := os.Stat(filepath.Join(root, ".manifest.sha256")); err != nil {
		t.Fatal("the old ledger went away on a stopped run")
	}
	if b, _ := os.ReadFile(filepath.Join(root, ".haulpass", "lock")); len(b) != 0 {
		t.Fatalf("the lock still names the migration: %q", b)
	}
	// the stopped run had a.txt done and knew a file the old ledger has dropped since; then a.txt was replaced
	os.WriteFile(filepath.Join(root, ".manifest.blake3"), []byte("00ff  ./d/a.txt\n11ee  ./d/gone.txt\n"), 0o644)
	time.Sleep(30 * time.Millisecond)
	os.WriteFile(filepath.Join(src, "a.txt"), []byte("changed"), 0o644)
	if _, errOut, err := do("haul", "-d", "d", "-s", src, "--overwrite"); err != nil {
		t.Fatalf("%v\n%s", err, errOut)
	}
	if _, errOut, err := do("ledger", "migrate", "--new-hash", "blake3"); err != nil || !strings.Contains(errOut, "3 of 3 entries migrated") {
		t.Fatalf("%v\n%s", err, errOut)
	}
	b, _ := os.ReadFile(filepath.Join(root, ".manifest.blake3"))
	if strings.Count(string(b), "\n") != 3 || strings.Contains(string(b), "00ff") || strings.Contains(string(b), "gone.txt") {
		t.Fatalf("entries of the stopped run that no longer hold were kept:\n%s", b)
	}
	if _, errOut, err := do("customs", "--hash", "blake3"); err != nil {
		t.Fatalf("the migrated ledger does not verify: %v\n%s", err, errOut)
	}
}
