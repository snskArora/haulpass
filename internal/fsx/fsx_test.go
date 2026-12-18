package fsx

import (
	"os"
	"path/filepath"
	"testing"
)

func TestLandingIsTheDeepestFolderThatExists(t *testing.T) {
	root := t.TempDir()
	if err := os.MkdirAll(filepath.Join(root, "pool", "wbs"), 0o755); err != nil {
		t.Fatal(err)
	}
	if err := os.WriteFile(filepath.Join(root, "pool", "file"), nil, 0o644); err != nil {
		t.Fatal(err)
	}
	for dir, want := range map[string]string{
		root:                               root,
		filepath.Join(root, "pool"):        filepath.Join(root, "pool"),
		filepath.Join(root, "pool", "wbs"): filepath.Join(root, "pool", "wbs"),
		filepath.Join(root, "pool", "wbs", "show", "season 1"): filepath.Join(root, "pool", "wbs"),
		filepath.Join(root, "new", "deep"):                     root,
		// a file is not a folder to land in
		filepath.Join(root, "pool", "file", "x"): filepath.Join(root, "pool"),
		// never above the root, whatever is asked
		filepath.Dir(root):                 root,
		filepath.Join(root, "..", "other"): root,
	} {
		if got := Landing(root, dir); got != want {
			t.Errorf("Landing(%q) = %q, want %q", dir, got, want)
		}
	}
}
