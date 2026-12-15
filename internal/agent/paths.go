package agent

import (
	"errors"
	"fmt"
	"io/fs"
	"os"
	"path"
	"path/filepath"
	"strings"

	"golang.org/x/text/unicode/norm"
)

const (
	StateDir    = ".haulpass"
	partSuffix  = ".haulpass-part"
	trashSuffix = ".haulpass-trash"
)

// ValidRel reports whether rel is an acceptable path below a root: relative, clean, NFC, free of characters the ledger cannot hold.
func ValidRel(rel string) error {
	switch {
	case rel == "" || rel == ".":
		return errors.New("empty path")
	case strings.HasPrefix(rel, "/") || path.Clean(rel) != rel || rel == ".." || strings.HasPrefix(rel, "../"):
		return fmt.Errorf("%q is not a clean relative path", rel)
	case strings.ContainsAny(rel, "\\\n\r\x00"):
		return fmt.Errorf("%q contains a backslash or control character", rel)
	case !norm.NFC.IsNormalString(rel):
		return fmt.Errorf("%q is not NFC-normalised", rel)
	case rel == StateDir || strings.HasPrefix(rel, StateDir+"/"):
		return fmt.Errorf("%q is reserved", rel)
	case strings.HasSuffix(rel, partSuffix), strings.HasSuffix(rel, trashSuffix):
		return fmt.Errorf("%q is reserved", rel)
	}
	return nil
}

func within(root, p string) bool {
	return p == root || strings.HasPrefix(p, root+string(filepath.Separator))
}

// resolve maps rel to a path inside root and refuses anything that would leave it, symlinks included.
func resolve(root, rel string) (string, error) {
	if err := ValidRel(rel); err != nil {
		return "", err
	}
	full := filepath.Join(root, filepath.FromSlash(rel))
	for dir := filepath.Dir(full); ; dir = filepath.Dir(dir) {
		real, err := filepath.EvalSymlinks(dir)
		if err == nil {
			if !within(root, real) {
				return "", fmt.Errorf("%q leaves the root through a symlink", rel)
			}
			break
		}
		if !errors.Is(err, fs.ErrNotExist) {
			return "", err
		}
		if dir == root {
			break
		}
	}
	if fi, err := os.Lstat(full); err == nil && fi.Mode()&os.ModeSymlink != 0 {
		return "", fmt.Errorf("%q is a symlink", rel)
	}
	return full, nil
}

func partPath(full string) string {
	return filepath.Join(filepath.Dir(full), "."+filepath.Base(full)+partSuffix)
}

// Internal reports whether a name below the root belongs to haulpass and not to the library.
func Internal(rel string) bool {
	base := path.Base(rel)
	return rel == StateDir || strings.HasPrefix(rel, StateDir+"/") || strings.HasSuffix(base, partSuffix) || strings.HasSuffix(base, trashSuffix)
}

// IsPart reports whether name is a part file left by an unfinished transfer.
func IsPart(name string) bool { return strings.HasSuffix(name, partSuffix) }
