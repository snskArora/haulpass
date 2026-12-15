// Package ledger reads and appends the target's record of accepted files, in the format of sha256sum and its relatives.
package ledger

import (
	"bytes"
	"encoding/hex"
	"errors"
	"io"
	"io/fs"
	"os"
	"path/filepath"
	"sort"
	"strings"

	"github.com/snskArora/haulpass/internal/fsx"
)

type Ledger struct {
	path   string
	lock   string
	byPath map[string]string
	byHash map[string][]string
	size   int64
	info   os.FileInfo
}

func DefaultName(algo string) string { return ".manifest." + algo }

// Open loads the ledger at path. A missing file is an empty ledger. lockPath is the file writers lock; it is
// separate from the ledger because Replace swaps the ledger file itself.
func Open(path, lockPath string) (*Ledger, error) {
	l := &Ledger{path: path, lock: lockPath}
	return l, l.load()
}

func (l *Ledger) load() error {
	l.byPath = map[string]string{}
	l.byHash = map[string][]string{}
	l.size, l.info = 0, nil
	return l.read()
}

// read parses the ledger from l.size on, so a ledger that only grew costs its new lines, not all of them.
func (l *Ledger) read() error {
	f, err := os.Open(l.path)
	if errors.Is(err, fs.ErrNotExist) {
		return nil
	}
	if err != nil {
		return err
	}
	defer f.Close()
	fi, err := f.Stat()
	if err != nil {
		return err
	}
	tail := make([]byte, fi.Size()-l.size)
	if _, err := io.ReadFull(io.NewSectionReader(f, l.size, int64(len(tail))), tail); err != nil {
		return err
	}
	// a line still being written by another process is left for the next read
	whole := bytes.LastIndexByte(tail, '\n') + 1
	for _, ln := range strings.Split(string(tail[:whole]), "\n") {
		sum, rel, ok := parse(ln)
		if !ok {
			continue
		}
		if old, dup := l.byPath[rel]; dup {
			l.byHash[old] = remove(l.byHash[old], rel)
		}
		l.byPath[rel] = sum
		l.byHash[sum] = append(l.byHash[sum], rel)
	}
	l.size, l.info = l.size+int64(whole), fi
	return nil
}

func parse(line string) (sum, rel string, ok bool) {
	i := strings.IndexByte(line, ' ')
	if i <= 0 || len(line) < i+3 {
		return "", "", false
	}
	sum = strings.ToLower(line[:i])
	if _, err := hex.DecodeString(sum); err != nil {
		return "", "", false
	}
	rel = strings.TrimPrefix(line[i+2:], "./")
	return sum, rel, rel != ""
}

func remove(s []string, v string) []string {
	out := s[:0]
	for _, x := range s {
		if x != v {
			out = append(out, x)
		}
	}
	return out
}

// Refresh brings the ledger up to date with the file. Lines appended since the last read are added; a file that
// was replaced or shrank is read again from the start.
func (l *Ledger) Refresh() error {
	fi, err := os.Stat(l.path)
	if errors.Is(err, fs.ErrNotExist) {
		if l.info == nil {
			return nil
		}
		return l.load()
	}
	if err != nil {
		return err
	}
	switch {
	case l.info == nil || !os.SameFile(l.info, fi) || fi.Size() < l.size:
		return l.load()
	case fi.Size() == l.size:
		return nil
	}
	return l.read()
}

func (l *Ledger) Hash(rel string) ([]byte, bool) {
	s, ok := l.byPath[rel]
	if !ok {
		return nil, false
	}
	b, _ := hex.DecodeString(s)
	return b, true
}

// Entries returns every path in the ledger with its hash, sorted by path.
func (l *Ledger) Entries() []Entry {
	out := make([]Entry, 0, len(l.byPath))
	for p, h := range l.byPath {
		b, _ := hex.DecodeString(h)
		out = append(out, Entry{p, b})
	}
	sort.Slice(out, func(i, j int) bool { return out[i].Path < out[j].Path })
	return out
}

func (l *Ledger) Paths(sum []byte) []string {
	return append([]string(nil), l.byHash[hex.EncodeToString(sum)]...)
}

func line(rel string, sum []byte) string {
	return hex.EncodeToString(sum) + "  ./" + rel + "\n"
}

func (l *Ledger) locked(fn func() error) error {
	lf, err := os.OpenFile(l.lock, os.O_RDWR|os.O_CREATE, 0o644)
	if err != nil {
		return err
	}
	defer lf.Close()
	if err := fsx.Lock(lf, true); err != nil {
		return err
	}
	return fn()
}

// Entry is one ledger line to write.
type Entry struct {
	Path string
	Sum  []byte
}

// Append records one file. The write is locked against other writers and synced before it returns.
func (l *Ledger) Append(rel string, sum []byte) error {
	return l.AppendMany([]Entry{{rel, sum}})
}

// AppendMany records several files with one write and one sync.
func (l *Ledger) AppendMany(entries []Entry) error {
	var b strings.Builder
	for _, e := range entries {
		b.WriteString(line(e.Path, e.Sum))
	}
	return l.locked(func() error {
		f, err := os.OpenFile(l.path, os.O_WRONLY|os.O_APPEND|os.O_CREATE, 0o644)
		if err != nil {
			return err
		}
		defer f.Close()
		if _, err := f.WriteString(b.String()); err != nil {
			return err
		}
		return f.Sync()
	})
}

// Replace records one file and drops every earlier line for the same path, by writing a new ledger and renaming it into place.
func (l *Ledger) Replace(rel string, sum []byte) error {
	return l.rewrite(rel, line(rel, sum))
}

// Remove drops every line for the path.
func (l *Ledger) Remove(rel string) error {
	return l.rewrite(rel, "")
}

func (l *Ledger) rewrite(rel, add string) error {
	return l.locked(func() error {
		old, err := os.ReadFile(l.path)
		if err != nil && !errors.Is(err, fs.ErrNotExist) {
			return err
		}
		var b strings.Builder
		for _, ln := range strings.SplitAfter(string(old), "\n") {
			if _, r, ok := parse(strings.TrimRight(ln, "\n")); ok && r == rel {
				continue
			}
			b.WriteString(ln)
		}
		if b.Len() > 0 && !strings.HasSuffix(b.String(), "\n") {
			b.WriteByte('\n')
		}
		b.WriteString(add)
		tmp := l.path + ".tmp"
		f, err := os.OpenFile(tmp, os.O_WRONLY|os.O_CREATE|os.O_TRUNC, 0o644)
		if err != nil {
			return err
		}
		_, err = f.WriteString(b.String())
		if err == nil {
			err = f.Sync()
		}
		if cerr := f.Close(); err == nil {
			err = cerr
		}
		if err == nil {
			err = os.Rename(tmp, l.path)
		}
		if err != nil {
			os.Remove(tmp)
			return err
		}
		return fsx.SyncDir(filepath.Dir(l.path))
	})
}
