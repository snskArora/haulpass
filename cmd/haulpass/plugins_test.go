package main

import (
	"context"
	"errors"
	"fmt"
	"net/http"
	"net/http/httptest"
	"os"
	"os/exec"
	"path/filepath"
	"runtime"
	"strings"
	"sync"
	"testing"
	"time"

	"github.com/snskArora/haulpass/internal/config"

	"github.com/snskArora/haulpass/plugin"
)

// pinger stands in for a plugin with its own profile section: it calls its url after a haul.
type pinger struct{ url string }

func (*pinger) Name() string { return "pinger" }

func (p *pinger) Configure(settings map[string]string, _ plugin.Asker) error {
	if p.url = settings["url"]; p.url == "" {
		return errors.New("no url")
	}
	return nil
}

func (p *pinger) AfterHaul(ctx context.Context, r plugin.Report) (string, error) {
	resp, err := http.Post(p.url, "text/plain", nil)
	if err != nil {
		return "", err
	}
	resp.Body.Close()
	return fmt.Sprintf("pinged for %d files", len(r.Stamped)), nil
}

var registerOnce sync.Once

func TestAfterHaulHookGetsTheStampedPaths(t *testing.T) {
	dir := t.TempDir()
	root, src, got := filepath.Join(dir, "root"), filepath.Join(dir, "src"), filepath.Join(dir, "got")
	os.MkdirAll(root, 0o755)
	os.MkdirAll(src, 0o755)
	os.WriteFile(filepath.Join(src, "a.txt"), []byte("a"), 0o644)
	hook := `{ echo "$HAULPASS_DEST $HAULPASS_STAMPED"; cat; } > '` + got + `'; echo told`
	args := []string{"haul", "--to", "local", "--root", root, "-d", "docs", "-s", src, "--after-haul", hook}
	_, errOut, err := run(t, "", args...)
	if err != nil || !strings.Contains(errOut, "plugin  hook  told") {
		t.Fatalf("%v\n%s", err, errOut)
	}
	if b, _ := os.ReadFile(got); string(b) != "docs 1\ndocs/a.txt\n" {
		t.Fatalf("the hook saw %q", b)
	}
	os.Remove(got)
	if _, errOut, err = run(t, "", args...); err != nil || strings.Contains(errOut, "plugin") {
		t.Fatalf("the hook ran for a haul that stamped nothing: %v\n%s", err, errOut)
	}
	if _, err := os.Stat(got); err == nil {
		t.Fatal("the hook ran though nothing was stamped")
	}
	// a failing hook is a warning: the files are stamped already
	_, errOut, err = run(t, "", "haul", "--to", "local", "--root", root, "-d", "more", "-s", src, "--after-haul", "exit 3")
	if err != nil || !strings.Contains(errOut, "warning  plugin hook") {
		t.Fatalf("%v\n%s", err, errOut)
	}
}

func TestPluginFromAProfileSectionAndUnknownPlugin(t *testing.T) {
	registerOnce.Do(func() { plugin.Register("pinger-for-test", func() plugin.Plugin { return &pinger{} }) })
	scans := 0
	srv := httptest.NewServer(http.HandlerFunc(func(w http.ResponseWriter, r *http.Request) {
		scans++
		w.WriteHeader(http.StatusNoContent)
	}))
	defer srv.Close()
	dir := t.TempDir()
	root, src, cfg := filepath.Join(dir, "root"), filepath.Join(dir, "src"), filepath.Join(dir, "config.toml")
	os.MkdirAll(root, 0o755)
	os.MkdirAll(src, 0o755)
	os.WriteFile(filepath.Join(src, "a.mkv"), []byte("a"), 0o644)
	// the test registers the plugin under another name, so its section is found by the plugin's own name
	os.WriteFile(cfg, []byte(`default = "lib"
profiles = ["lib"]

[base]

[profile.lib]
to = "local"
root = "`+root+`"
plugins = ["pinger-for-test"]

[profile.lib.plugin.pinger]
url = "`+srv.URL+`"
`), 0o644)
	_, errOut, err := run(t, "", "--config", cfg, "haul", "-d", "films", "-s", src)
	if err != nil || scans != 1 || !strings.Contains(errOut, "plugin  pinger  pinged for 1 files") {
		t.Fatalf("%v scans=%d\n%s", err, scans, errOut)
	}
	_, _, err = run(t, "", "haul", "--to", "local", "--root", root, "-d", "x", "-s", src, "--plugins", "nope")
	if err == nil || !strings.Contains(err.Error(), `no plugin named "nope"`) {
		t.Fatal("an unknown plugin did not stop the run:", err)
	}
	if _, err := os.Stat(filepath.Join(root, "x")); err == nil {
		t.Fatal("files were sent before the plugin problem was noticed")
	}
	if out, _, err := run(t, "", "plugin", "list"); err != nil || !strings.Contains(out, "hook") || !strings.Contains(out, "plugin protocol 1") {
		t.Fatal(out, err)
	}
}

func example(t *testing.T, name string) string {
	t.Helper()
	if runtime.GOOS == "windows" {
		t.Skip("the example plugins are scripts with a #! line")
	}
	path, err := filepath.Abs(filepath.Join("..", "..", "plugin", "examples", name))
	if err != nil {
		t.Fatal(err)
	}
	return path
}

func TestAPluginThatIsAProgram(t *testing.T) {
	sh := example(t, "example.sh")
	dir := t.TempDir()
	root, src, cfg := filepath.Join(dir, "root"), filepath.Join(dir, "src"), filepath.Join(dir, "config.toml")
	os.MkdirAll(root, 0o755)
	os.MkdirAll(src, 0o755)
	os.WriteFile(filepath.Join(src, "a.mkv"), []byte("12345"), 0o644)
	target := []string{"--to", "local", "--root", root}
	base := append([]string{"-s", src}, target...)

	_, errOut, err := run(t, "", append([]string{"haul", "-d", "one", "--plugins", sh}, base...)...)
	if err != nil || !strings.Contains(errOut, "plugin  example-sh  5 bytes moved") {
		t.Fatalf("%v\n%s", err, errOut)
	}
	out, _, err := run(t, "", append([]string{"haul", "-d", "json", "--json", "--plugins", sh}, base...)...)
	if err != nil || !strings.Contains(out, `{"kind":"plugin","message":"plugin  example-sh  5 bytes moved"}`) {
		t.Fatalf("%v\n%s", err, out)
	}
	if out, _, err = run(t, "", "plugin", "check", sh); err != nil || out != "example-sh, protocol 1, over stdio, answers: after_haul\n" {
		t.Fatal(out, err)
	}
	out, _, err = run(t, "", append([]string{"doctor", "--plugins", sh + ",hook"}, target...)...)
	if err != nil || !strings.Contains(out, "ok    plugin         "+sh+": example-sh, protocol 1, over stdio") || !strings.Contains(out, "ok    plugin         hook, built in") {
		t.Fatalf("%v\n%s", err, out)
	}

	// what cannot work stops the run before a file is sent, and doctor says the same
	for entry, want := range map[string]string{
		filepath.Join(dir, "jellyfin.so"): "no longer loads .so files",
		filepath.Join(dir, "missing"):     "no such file",
		sh + "," + sh:                     "two plugins of this profile are named example-sh",
		"lib/plugin":                      "must be given as an absolute path",
	} {
		if _, _, err = run(t, "", append([]string{"haul", "-d", "never", "--plugins", entry}, base...)...); err == nil || !strings.Contains(err.Error(), want) {
			t.Fatalf("%s: %v, want %q", entry, err, want)
		}
	}
	if _, err := os.Stat(filepath.Join(root, "never")); err == nil {
		t.Fatal("files were sent before the plugin problem was noticed")
	}
	if out, _, err = run(t, "", append([]string{"doctor", "--plugins", filepath.Join(dir, "missing")}, target...)...); err == nil || !strings.Contains(out, "FAIL  plugin") {
		t.Fatalf("%v\n%s", err, out)
	}

	// a plugin in another language, with a section of its own and a question it cannot ask here
	if _, lerr := exec.LookPath("python3"); lerr != nil {
		t.Skip("no python3 here")
	}
	py := example(t, "example.py")
	profile := func(section string) {
		os.WriteFile(cfg, []byte(`default = "lib"
profiles = ["lib"]

[base]

[profile.lib]
to = "local"
root = "`+root+`"
plugins = ["`+py+`", "`+sh+`"]
`+section), 0o644)
	}
	profile("\n[profile.lib.plugin.example]\ngreeting = \"well met\"\n")
	_, errOut, err = run(t, "", "--config", cfg, "haul", "-d", "two", "-s", src)
	if err != nil || !strings.Contains(errOut, "plugin  example  well met, 1 files reached two") || !strings.Contains(errOut, "plugin  example-sh  5 bytes moved") {
		t.Fatalf("%v\n%s", err, errOut)
	}
	profile("")
	_, _, err = run(t, "", "--config", cfg, "haul", "-d", "three", "-s", src)
	if err == nil || !strings.Contains(err.Error(), "plugin example: no greeting: cannot ask (Greeting for the example plugin): not a terminal") {
		t.Fatal(err)
	}
}

// In the interface a plugin lives across hauls. One that stops is started again for the next haul.
func TestAStoppedPluginIsStartedAgain(t *testing.T) {
	if runtime.GOOS == "windows" {
		t.Skip("needs a shell script")
	}
	dir := t.TempDir()
	once := filepath.Join(dir, "once")
	os.WriteFile(once, []byte(`#!/bin/sh
read -r line; echo '{"protocol":1,"name":"once","supports":["after_haul"]}'
read -r line; echo "{\"ok\":true,\"note\":\"process $$\"}"
`), 0o755)
	s := config.Settings{Plugins: []string{once}}
	session := &sessionPlugins{sets: map[string]pluginSet{}}
	defer session.close()
	first := session.after(s, "lib", plugin.Report{})
	if len(first) != 1 || !strings.HasPrefix(first[0], "plugin  once  process ") {
		t.Fatal(first)
	}
	for range 200 {
		if !session.sets["lib"].alive() {
			break
		}
		time.Sleep(10 * time.Millisecond)
	}
	second := session.after(s, "lib", plugin.Report{})
	if len(second) != 1 || !strings.HasPrefix(second[0], "plugin  once  process ") || second[0] == first[0] {
		t.Fatal(first, second)
	}
}
