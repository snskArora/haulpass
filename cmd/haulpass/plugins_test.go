package main

import (
	"context"
	"errors"
	"fmt"
	"net/http"
	"net/http/httptest"
	"os"
	"path/filepath"
	"strings"
	"sync"
	"testing"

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
	if out, _, err := run(t, "", "plugin", "list"); err != nil || !strings.Contains(out, "hook") {
		t.Fatal(out, err)
	}
}
