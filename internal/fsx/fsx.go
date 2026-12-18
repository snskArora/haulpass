// Package fsx holds the few filesystem calls that differ per operating system.
package fsx

import (
	"errors"
	"io/fs"
	"os"
	"path/filepath"
	"strings"
)

// Landing is the deepest folder at or above dir that exists already, never above root. Folders missing below it
// are created inside it, so its filesystem is the one new files in dir land on.
func Landing(root, dir string) string {
	below := strings.TrimSuffix(root, string(filepath.Separator)) + string(filepath.Separator)
	for dir != root && strings.HasPrefix(dir, below) {
		if fi, err := os.Stat(dir); err == nil && fi.IsDir() {
			return dir
		}
		dir = filepath.Dir(dir)
	}
	return root
}

func linkRename(from, to string) error {
	err := os.Link(from, to)
	if err == nil {
		return os.Remove(from)
	}
	if errors.Is(err, fs.ErrExist) {
		return fs.ErrExist
	}
	if _, serr := os.Lstat(to); serr == nil {
		return fs.ErrExist
	}
	return os.Rename(from, to)
}

func SyncDir(dir string) error {
	d, err := os.Open(dir)
	if err != nil {
		return err
	}
	defer d.Close()
	return d.Sync()
}
