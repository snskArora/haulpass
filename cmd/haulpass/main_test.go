package main

import (
	"bytes"
	"os"
	"path/filepath"
	"strings"
	"testing"
)

func run(t *testing.T, stdin string, args ...string) (stdout, stderr string, err error) {
	t.Helper()
	root := newRoot()
	var out, errOut bytes.Buffer
	root.SetIn(strings.NewReader(stdin))
	root.SetOut(&out)
	root.SetErr(&errOut)
	root.SetArgs(args)
	err = root.Execute()
	return out.String(), errOut.String(), err
}

// answers builds wizard input: the given keys in question order, Enter for the rest.
func answers(t *testing.T, set map[string]string) string {
	t.Helper()
	order := []string{"to", "root", "dest", "hash", "ledger", "streams", "chunk_size", "memory", "min_free", "require_paths",
		"compression", "level", "level_min", "level_max", "batch_below", "compress_above", "no_compress", "limit", "trash_days", "verify_days", "housekeeping", "plugins", "after_haul", "agent_path", "known_hosts", "scan.docks", "scan.embargos"}
	var b strings.Builder
	for _, k := range order {
		b.WriteString(set[k] + "\n")
	}
	return b.String()
}

func TestCreateProfileThenHaulWithIt(t *testing.T) {
	dir := t.TempDir()
	cfg := filepath.Join(dir, "cfg", "config.toml")
	root := filepath.Join(dir, "root")
	src := filepath.Join(dir, "trip")
	os.MkdirAll(root, 0o755)
	os.MkdirAll(src, 0o755)
	os.WriteFile(filepath.Join(src, "a.txt"), []byte("hello customs"), 0o600)

	in := answers(t, map[string]string{"to": "local", "root": root, "dest": "in/trip", "hash": "xxh3-128", "streams": "2"})
	if _, errOut, err := run(t, in, "--config", cfg, "config", "create", "lab"); err != nil {
		t.Fatal(err, errOut)
	}
	if _, err := os.Stat(filepath.Join(dir, "cfg", "profiles", "lab.toml")); err != nil {
		t.Fatal("the profile was not written to its own file:", err)
	}
	out, _, err := run(t, "", "--config", cfg, "config", "list")
	if err != nil || !strings.Contains(out, "* lab") || !strings.Contains(out, "ok") {
		t.Fatal(out, err)
	}

	if _, errOut, err := run(t, "", "--config", cfg, "haul", src); err != nil {
		t.Fatal(err, errOut)
	}
	if b, err := os.ReadFile(filepath.Join(root, "in", "trip", "a.txt")); err != nil || string(b) != "hello customs" {
		t.Fatal(string(b), err)
	}
	if _, err := os.Stat(filepath.Join(root, ".manifest.xxh3-128")); err != nil {
		t.Fatal("the profile's hash was not used:", err)
	}

	// a flag overrides the profile; a second hash on a root that already has a ledger is refused
	if _, _, err := run(t, "", "--config", cfg, "haul", "-d", "other", "--hash", "sha256", "-s", src); err == nil || !strings.Contains(err.Error(), ".manifest.xxh3-128") {
		t.Fatal("a flag did not override the profile, or a second ledger was started:", err)
	}

	in = answers(t, map[string]string{"dest": "changed", "streams": "-"})
	if _, errOut, err := run(t, in, "--config", cfg, "config", "update", "lab"); err != nil {
		t.Fatal(err, errOut)
	}
	out, _, err = run(t, "", "--config", cfg, "config", "show", "lab")
	if err != nil || !strings.Contains(out, "dest = 'changed'") && !strings.Contains(out, `dest = "changed"`) || strings.Contains(out, "streams") {
		t.Fatal(out, err)
	}
}

func TestWizardRefusesInvalidAndWritesNothing(t *testing.T) {
	dir := t.TempDir()
	cfg := filepath.Join(dir, "config.toml")
	in := answers(t, map[string]string{"to": "local", "root": "relative/path"})
	if _, _, err := run(t, in, "--config", cfg, "config", "create", "bad"); err == nil {
		t.Fatal("an invalid profile was accepted")
	}
	if ents, _ := os.ReadDir(dir); len(ents) != 0 {
		t.Fatalf("files were written: %v", ents)
	}
	if _, _, err := run(t, "local\n", "--config", cfg, "config", "create", "short"); err == nil {
		t.Fatal("truncated input was accepted")
	}
}

func TestInlineProfileAndExistingFile(t *testing.T) {
	dir := t.TempDir()
	cfg := filepath.Join(dir, "config.toml")
	in := answers(t, map[string]string{"to": "local", "root": "/srv/a"})
	if _, errOut, err := run(t, in, "--config", cfg, "config", "create", "a", "--inline"); err != nil {
		t.Fatal(err, errOut)
	}
	text, _ := os.ReadFile(cfg)
	if !strings.Contains(string(text), "[profile.a]") || strings.Contains(string(text), "file =") {
		t.Fatalf("not inline:\n%s", text)
	}
	existing := filepath.Join(dir, "elsewhere.toml")
	os.WriteFile(existing, []byte("to = \"me@host\"\nroot = \"/srv/b\"\n"), 0o600)
	if _, errOut, err := run(t, "", "--config", cfg, "config", "create", "b", "--file", existing, "--default"); err != nil {
		t.Fatal(err, errOut)
	}
	out, _, _ := run(t, "", "--config", cfg, "config", "list")
	if !strings.Contains(out, "* b") || !strings.Contains(out, existing) {
		t.Fatal(out)
	}
	os.WriteFile(existing, []byte("to = 1\n"), 0o600)
	out, _, _ = run(t, "", "--config", cfg, "config", "list")
	if !strings.Contains(out, "BROKEN") {
		t.Fatal("a broken profile file is not reported:", out)
	}
	unusable := filepath.Join(dir, "unusable.toml")
	os.WriteFile(unusable, []byte("to = \"local\"\nroot = \"not/absolute\"\n"), 0o600)
	before, _ := os.ReadFile(cfg)
	if _, _, err := run(t, "", "--config", cfg, "config", "create", "d", "--file", unusable); err == nil || !strings.Contains(err.Error(), "not referenced") {
		t.Fatalf("an unusable profile file was referenced: %v", err)
	}
	if after, _ := os.ReadFile(cfg); string(after) != string(before) {
		t.Fatal("a refused reference changed the config")
	}
	if _, _, err := run(t, "", "--config", cfg, "config", "create", "c", "--file", "relative.toml"); err == nil {
		t.Fatal("relative --file accepted")
	}
}

func TestHaulNeedsATarget(t *testing.T) {
	dir := t.TempDir()
	if _, _, err := run(t, "", "--config", filepath.Join(dir, "none.toml"), "haul", dir); err == nil || !strings.Contains(err.Error(), "config create") {
		t.Fatalf("%v", err)
	}
	if _, _, err := run(t, "", "--config", filepath.Join(dir, "none.toml"), "haul", "--to", "local", dir); err == nil || !strings.Contains(err.Error(), "root is not set") {
		t.Fatalf("%v", err)
	}
}

func TestDryRunListsAndSendsNothing(t *testing.T) {
	dir := t.TempDir()
	root, src := filepath.Join(dir, "root"), filepath.Join(dir, "trip")
	os.MkdirAll(root, 0o755)
	os.MkdirAll(src, 0o755)
	os.WriteFile(filepath.Join(src, "a.txt"), []byte("x"), 0o600)
	out, errOut, err := run(t, "", "--config", filepath.Join(dir, "none.toml"), "haul", "--to", "local", "--root", root, "--dry-run", src)
	if err != nil || !strings.Contains(errOut, "would haul  a.txt") {
		t.Fatal(out, errOut, err)
	}
	if _, err := os.Stat(filepath.Join(root, "trip")); err == nil {
		t.Fatal("a dry run wrote files")
	}
	out, _, err = run(t, "", "--config", filepath.Join(dir, "none.toml"), "haul", "--to", "local", "--root", root, "--json", src)
	if err != nil || !strings.Contains(out, `"kind":"summary"`) || !strings.Contains(out, `"stamped":1`) {
		t.Fatal(out, err)
	}
}
