package ledger

import (
	"bytes"
	"os"
	"path/filepath"
	"strings"
	"testing"
)

func TestRefreshSeesAppendsReplacesAndRemovals(t *testing.T) {
	dir := t.TempDir()
	path := filepath.Join(dir, ".manifest.sha256")
	a, _ := Open(path, filepath.Join(dir, "lock"))
	b, _ := Open(path, filepath.Join(dir, "lock"))
	one, two, three := []byte{1, 1}, []byte{2, 2}, []byte{3, 3}

	if err := a.Append("x/one", one); err != nil {
		t.Fatal(err)
	}
	if err := a.AppendMany([]Entry{{"x/two", two}, {"copy of one", one}}); err != nil {
		t.Fatal(err)
	}
	if err := b.Refresh(); err != nil {
		t.Fatal(err)
	}
	if h, ok := b.Hash("x/two"); !ok || !bytes.Equal(h, two) {
		t.Fatal("append not seen")
	}
	if got := b.Paths(one); len(got) != 2 {
		t.Fatalf("paths for one hash: %v", got)
	}

	if err := b.Append("x/late", three); err != nil {
		t.Fatal(err)
	}
	if err := a.Refresh(); err != nil {
		t.Fatal(err)
	}
	if _, ok := a.Hash("x/late"); !ok {
		t.Fatal("a later append by another writer not seen")
	}

	if err := a.Replace("x/one", three); err != nil {
		t.Fatal(err)
	}
	if err := a.Remove("x/two"); err != nil {
		t.Fatal(err)
	}
	if err := b.Refresh(); err != nil {
		t.Fatal(err)
	}
	if h, _ := b.Hash("x/one"); !bytes.Equal(h, three) {
		t.Fatal("replace not seen")
	}
	if _, ok := b.Hash("x/two"); ok {
		t.Fatal("removal not seen")
	}
	if got := b.Paths(one); len(got) != 1 || got[0] != "copy of one" {
		t.Fatalf("paths after replace: %v", got)
	}
	// a replace appends; the replaced line stays until the ledger is compacted
	text, _ := os.ReadFile(path)
	if n := strings.Count(string(text), "\n"); n != 4 || strings.Count(string(text), "./x/one") != 2 {
		t.Fatalf("ledger file before compacting:\n%s", text)
	}
	if err := a.Compact(); err != nil {
		t.Fatal(err)
	}
	text, _ = os.ReadFile(path)
	if n := strings.Count(string(text), "\n"); n != 3 || strings.Count(string(text), "./x/one") != 1 || !strings.Contains(string(text), "0303  ./x/one") {
		t.Fatalf("ledger file after compacting:\n%s", text)
	}
	before, _ := os.Stat(path)
	if err := a.Compact(); err != nil {
		t.Fatal(err)
	}
	if after, _ := os.Stat(path); !os.SameFile(before, after) {
		t.Fatal("a ledger with nothing to drop was rewritten")
	}
	if err := b.Refresh(); err != nil {
		t.Fatal(err)
	}
	if h, _ := b.Hash("x/one"); !bytes.Equal(h, three) || len(b.Entries()) != 3 {
		t.Fatal("the compacted ledger reads differently")
	}
}

func TestReadsSha256sumOutput(t *testing.T) {
	dir := t.TempDir()
	path := filepath.Join(dir, "m")
	os.WriteFile(path, []byte("AB12  ./a b/c.mkv\ncd34 *plain.bin\nnot a line\n\nzz  ./bad hex\n"), 0o644)
	l, err := Open(path, filepath.Join(dir, "lock"))
	if err != nil {
		t.Fatal(err)
	}
	if h, ok := l.Hash("a b/c.mkv"); !ok || !bytes.Equal(h, []byte{0xab, 0x12}) {
		t.Fatal("text-mode line not read")
	}
	if _, ok := l.Hash("plain.bin"); !ok {
		t.Fatal("binary-mode line not read")
	}
	if _, ok := l.Hash("bad hex"); ok {
		t.Fatal("bad hex accepted")
	}
}

func TestHalfWrittenLineIsLeftForLater(t *testing.T) {
	dir := t.TempDir()
	path := filepath.Join(dir, "m")
	os.WriteFile(path, []byte("ab12  ./done\ncd34  ./half-writ"), 0o644)
	l, err := Open(path, filepath.Join(dir, "lock"))
	if err != nil {
		t.Fatal(err)
	}
	if _, ok := l.Hash("half-writ"); ok {
		t.Fatal("a line without its newline was taken as complete")
	}
	f, _ := os.OpenFile(path, os.O_APPEND|os.O_WRONLY, 0o644)
	f.WriteString("ten.mkv\n")
	f.Close()
	if err := l.Refresh(); err != nil {
		t.Fatal(err)
	}
	if _, ok := l.Hash("half-written.mkv"); !ok {
		t.Fatal("the completed line was not read")
	}
	if _, ok := l.Hash("done"); !ok {
		t.Fatal("an earlier line was lost")
	}
}

func TestAppendAfterALineCutShortKeepsBothApart(t *testing.T) {
	dir := t.TempDir()
	path := filepath.Join(dir, ".manifest.sha256")
	os.WriteFile(path, []byte("0101  ./x/one\n0202  ./x/tw"), 0o644)
	l, _ := Open(path, filepath.Join(dir, "lock"))
	if err := l.Append("x/three", []byte{3, 3}); err != nil {
		t.Fatal(err)
	}
	l, _ = Open(path, filepath.Join(dir, "lock"))
	if _, ok := l.Hash("x/three"); !ok {
		b, _ := os.ReadFile(path)
		t.Fatalf("the new line ran into the cut one:\n%s", b)
	}
	if err := l.RemoveMany([]string{"x/one", "x/tw"}); err != nil {
		t.Fatal(err)
	}
	l, _ = Open(path, filepath.Join(dir, "lock"))
	if got := l.Entries(); len(got) != 1 || got[0].Path != "x/three" {
		t.Fatalf("after removing two: %v", got)
	}
}
