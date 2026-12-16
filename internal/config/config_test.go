package config

import (
	"os"
	"path/filepath"
	"strings"
	"testing"
)

func ptr[T any](v T) *T { return &v }

func write(t *testing.T, path, body string) {
	t.Helper()
	if err := os.WriteFile(path, []byte(body), 0o600); err != nil {
		t.Fatal(err)
	}
}

func TestExampleLoadsAndResolves(t *testing.T) {
	main := filepath.Join(t.TempDir(), "config.toml")
	write(t, main, Example)
	f, err := Load(main)
	if err != nil {
		t.Fatal(err)
	}
	s, err := f.Resolve("library")
	if err != nil {
		t.Fatal(err)
	}
	if *s.To != "user@host" || *s.Streams != 4 || *s.Hash != "sha256" {
		t.Fatalf("%+v", s)
	}
}

func TestLayersBaseThenInlineThenFile(t *testing.T) {
	dir := t.TempDir()
	standalone := filepath.Join(dir, "lab.toml")
	write(t, standalone, "hash = \"xxh3-128\"\nstreams = 8\n")
	main := filepath.Join(dir, "config.toml")
	write(t, main, `default = "lab"
profiles = ["lab", "plain"]
[base]
streams = 2
compression = "off"
root = "/srv/base"
[profile.lab]
to = "me@lab"
hash = "blake3"
streams = 6
file = "`+standalone+`"
[profile.plain]
to = "local"
`)
	f, err := Load(main)
	if err != nil {
		t.Fatal(err)
	}
	lab, err := f.Resolve("lab")
	if err != nil {
		t.Fatal(err)
	}
	if *lab.Hash != "xxh3-128" || *lab.Streams != 8 || *lab.Compression != "off" || *lab.To != "me@lab" || *lab.Root != "/srv/base" {
		t.Fatalf("file should win over inline, inline over base: %+v", lab)
	}
	plain, _ := f.Resolve("plain")
	if *plain.Streams != 2 || plain.Hash != nil {
		t.Fatalf("%+v", plain)
	}
}

func TestRejectsBadFiles(t *testing.T) {
	dir := t.TempDir()
	cases := map[string]string{
		"unknown key":         "profiles = []\n[base]\nstreems = 4\n",
		"listed, no section":  "profiles = [\"a\"]\n",
		"section, not listed": "profiles = []\n[profile.a]\nto = \"local\"\n",
		"default not listed":  "default = \"z\"\nprofiles = []\n",
		"base with file":      "profiles = []\n[base]\nfile = \"/x\"\n",
	}
	for name, body := range cases {
		p := filepath.Join(dir, "c.toml")
		write(t, p, body)
		if _, err := Load(p); err == nil {
			t.Errorf("%s: accepted", name)
		}
	}
	p := filepath.Join(dir, "c.toml")
	write(t, p, "profiles = [\"a\", \"b\", \"c\"]\n[profile.a]\nto = \"local\"\nroot = \"relative\"\n[profile.b]\nto = \"local\"\nroot = \"/r\"\nfile = \"relative.toml\"\n[profile.c]\nto = \"local\"\nroot = \"/r\"\nhash = \"md5\"\nchunk_size = \"big\"\n")
	f, err := Load(p)
	if err != nil {
		t.Fatal(err)
	}
	for _, n := range []string{"a", "b", "c"} {
		if _, err := f.Resolve(n); err == nil {
			t.Errorf("profile %s resolved", n)
		}
	}
}

func TestAddReferenceKeepsCommentsAndValidatesTheFile(t *testing.T) {
	dir := t.TempDir()
	main := filepath.Join(dir, "config.toml")
	write(t, main, Example)
	if _, err := AddReference(main, "lab", "relative.toml"); err == nil {
		t.Fatal("relative path accepted")
	}
	if _, err := AddReference(main, "lab", filepath.Join(dir, "missing.toml")); err == nil {
		t.Fatal("missing file accepted")
	}
	broken := filepath.Join(dir, "broken.toml")
	write(t, broken, "streems = 1\n")
	if _, err := AddReference(main, "lab", broken); err == nil {
		t.Fatal("file with an unknown key accepted")
	}
	good := filepath.Join(dir, "lab.toml")
	if err := WriteStandalone(good, Settings{To: ptr("me@lab"), Root: ptr("/srv/pool"), Hash: ptr("xxh3-128")}); err != nil {
		t.Fatal(err)
	}
	f, err := AddReference(main, "lab", good)
	if err != nil {
		t.Fatal(err)
	}
	s, err := f.Resolve("lab")
	if err != nil || *s.Hash != "xxh3-128" || *s.Streams != 4 {
		t.Fatalf("%+v %v", s, err)
	}
	text, _ := os.ReadFile(main)
	if !strings.Contains(string(text), "# Settings every profile inherits") || !strings.Contains(string(text), `profiles = ["library", "lab"]`) {
		t.Fatalf("comments or list not preserved:\n%s", text)
	}
	if _, err := AddReference(main, "lab", good); err == nil {
		t.Fatal("duplicate profile accepted")
	}
	after, _ := os.ReadFile(main)
	if string(after) != string(text) {
		t.Fatal("a refused change modified the file")
	}

	if _, err := SetDefault(main, "lab"); err != nil {
		t.Fatal(err)
	}
	if _, err := SetDefault(main, "nope"); err == nil {
		t.Fatal("unknown default accepted")
	}
	if f, _ := Load(main); f.Default != "lab" {
		t.Fatalf("default is %q", f.Default)
	}
}

func TestFirstProfileCreatesTheMainFile(t *testing.T) {
	dir := t.TempDir()
	main := filepath.Join(dir, "sub", "config.toml")
	good := filepath.Join(dir, "p.toml")
	WriteStandalone(good, Settings{To: ptr("local"), Root: ptr("/srv/x")})
	f, err := AddReference(main, "first", good)
	if err != nil || f.Default != "first" {
		t.Fatal(f, err)
	}
	if _, err := f.Resolve("first"); err != nil {
		t.Fatal(err)
	}
}

func TestSetInline(t *testing.T) {
	main := filepath.Join(t.TempDir(), "config.toml")
	if _, err := SetInline(main, "a", Settings{To: ptr("local"), Root: ptr("/srv/a")}); err != nil {
		t.Fatal(err)
	}
	f, err := SetInline(main, "b", Settings{To: ptr("x@y"), Root: ptr("/srv/b"), RequirePaths: []string{".branch-a"}})
	if err != nil {
		t.Fatal(err)
	}
	s, err := f.Resolve("b")
	if err != nil || len(s.RequirePaths) != 1 || f.Default != "a" {
		t.Fatalf("%+v %v", s, err)
	}
}

func TestFieldsRoundTrip(t *testing.T) {
	var s Settings
	for _, f := range Fields() {
		if f.Key == "file" {
			t.Fatal("file must not be asked")
		}
		val := map[string]string{"streams": "8", "level": "3", "level_min": "2", "level_max": "9", "trash_days": "2.5", "verify_days": "30", "require_paths": ".a, .b"}[f.Key]
		if val == "" {
			val = "x"
		}
		if err := f.Set(&s, val); err != nil {
			t.Fatal(f.Key, err)
		}
		if got, ok := f.Get(s); !ok || got != val {
			t.Fatalf("%s: %q %v", f.Key, got, ok)
		}
	}
	fs := Fields()
	if err := fs[5].Set(&s, "many"); err == nil && fs[5].Key == "streams" {
		t.Fatal("text accepted as a number")
	}
	fs[0].Clear(&s)
	if _, ok := fs[0].Get(s); ok {
		t.Fatal("clear did not unset")
	}
}

func TestParseSize(t *testing.T) {
	for in, want := range map[string]uint64{"0": 0, "42": 42, "16MiB": 16 << 20, "1.5GiB": 3 << 29, "2 KB": 2000} {
		if got, err := ParseSize(in); err != nil || got != want {
			t.Errorf("%s: %d %v", in, got, err)
		}
	}
	for _, in := range []string{"", "big", "-1MiB"} {
		if _, err := ParseSize(in); err == nil {
			t.Errorf("%q accepted", in)
		}
	}
}

func TestListItemsMayHoldCommas(t *testing.T) {
	list := []string{"films/Crouching Tiger, Hidden Dragon", "*.nfo"}
	text := JoinList(list)
	got := SplitList(text)
	if len(got) != 2 || got[0] != list[0] || got[1] != list[1] {
		t.Fatalf("%q came back as %q", text, got)
	}
	if got = SplitList(" a ,, b "); len(got) != 2 || got[0] != "a" || got[1] != "b" {
		t.Fatalf("plain list: %q", got)
	}
}
