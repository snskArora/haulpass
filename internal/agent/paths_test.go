package agent

import (
	"os"
	"path/filepath"
	"testing"
)

func TestValidRel(t *testing.T) {
	for _, bad := range []string{"", ".", "/etc/passwd", "../x", "a/../../x", "a//b", "a/./b", "a\\b", "a\nb", ".haulpass/lock", "x.haulpass-part", "e\u0301.mkv"} {
		if ValidRel(bad) == nil {
			t.Errorf("%q accepted", bad)
		}
	}
	for _, good := range []string{"a", "videos/2026 trip/clip 1.mkv", "é.mkv", ".hidden"} {
		if err := ValidRel(good); err != nil {
			t.Errorf("%q refused: %v", good, err)
		}
	}
}

func TestResolveRefusesSymlinkEscape(t *testing.T) {
	root, err := filepath.EvalSymlinks(t.TempDir())
	if err != nil {
		t.Fatal(err)
	}
	outside := t.TempDir()
	if err := os.Symlink(outside, filepath.Join(root, "link")); err != nil {
		t.Fatal(err)
	}
	if _, err := resolve(root, "link/file"); err == nil {
		t.Fatal("path through an escaping symlink accepted")
	}
	if _, err := resolve(root, "link"); err == nil {
		t.Fatal("symlink as a target accepted")
	}
	got, err := resolve(root, "new/deep/file")
	if err != nil || got != filepath.Join(root, "new", "deep", "file") {
		t.Fatal(got, err)
	}
}
