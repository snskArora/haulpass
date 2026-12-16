// Package ledger reads and appends the target's record of accepted files, in the format of sha256sum and its relatives.
package ledger

import (
	"bytes"
	"encoding/hex"
	"errors"
	"fmt"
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
	// stale counts lines that a later line for the same path has replaced
	stale int
}

func DefaultName(algo string) string { return ".manifest." + algo }

// Other returns the name of a ledger in root kept under another name, when the one asked for does not exist.
// It is the sign of a profile whose hash was changed without migrating the ledger.
func Other(root, name string) string {
	if _, err := os.Lstat(filepath.Join(root, name)); err == nil {
		return ""
	}
	found, _ := filepath.Glob(filepath.Join(root, ".manifest.*"))
	for _, p := range found {
		base := filepath.Base(p)
		if fi, err := os.Lstat(p); err == nil && fi.Mode().IsRegular() && fi.Size() > 0 && !strings.HasSuffix(base, ".tmp") {
			return base
		}
	}
	return ""
}

// Mismatch is the refusal for a root whose ledger is not the one the settings name.
func Mismatch(want, have string) error {
	const prefix = ".manifest."
	if strings.HasPrefix(have, prefix) && strings.HasPrefix(want, prefix) {
		is, asked := have[len(prefix):], want[len(prefix):]
		return fmt.Errorf("this root's ledger uses %s (%s), but the settings say %s. Set hash = %q in the profile, or pass --hash %s. (To move the root to %s instead: \"haulpass ledger migrate --hash %s --new-hash %s\")",
			is, have, asked, is, is, asked, is, asked)
	}
	return fmt.Errorf("the settings name the ledger %s, but this root's ledger is %s: set ledger (or hash) to match it, or move it over with \"haulpass ledger migrate\"", want, have)
}

// Open loads the ledger at path. A missing file is an empty ledger. lockPath is the file writers lock; it is
// separate from the ledger because Replace swaps the ledger file itself.
func Open(path, lockPath string) (*Ledger, error) {
	l := &Ledger{path: path, lock: lockPath}
	return l, l.load()
}

func (l *Ledger) load() error {
	l.byPath = map[string]string{}
	l.byHash = map[string][]string{}
	l.size, l.info, l.stale = 0, nil, 0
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
			l.stale++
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
		f, err := os.OpenFile(l.path, os.O_RDWR|os.O_APPEND|os.O_CREATE, 0o644)
		if err != nil {
			return err
		}
		defer f.Close()
		text := b.String()
		// a line cut short by a crash must not swallow the one written after it
		if fi, err := f.Stat(); err == nil && fi.Size() > 0 {
			last := make([]byte, 1)
			if _, err := f.ReadAt(last, fi.Size()-1); err == nil && last[0] != '\n' {
				text = "\n" + text
			}
		}
		if _, err := f.WriteString(text); err != nil {
			return err
		}
		return f.Sync()
	})
}

// Replace records new content for a path that already has a line. The new line is appended and wins from then
// on; the old one stays in the file until Compact drops it. Rewriting the whole ledger for every replaced file
// would cost its full size each time.
func (l *Ledger) Replace(rel string, sum []byte) error {
	return l.Append(rel, sum)
}

// Compact drops every line that a later line for the same path has replaced, by writing a new ledger and
// renaming it into place. It does nothing when there is no such line.
func (l *Ledger) Compact() error {
	return l.locked(func() error {
		if err := l.load(); err != nil || l.stale == 0 {
			return err
		}
		old, err := os.ReadFile(l.path)
		if err != nil {
			return err
		}
		lines := strings.SplitAfter(string(old), "\n")
		last := map[string]int{}
		for i, ln := range lines {
			if _, r, ok := parse(strings.TrimRight(ln, "\n")); ok {
				last[r] = i
			}
		}
		var b strings.Builder
		for i, ln := range lines {
			if _, r, ok := parse(strings.TrimRight(ln, "\n")); ok && last[r] != i {
				continue
			}
			b.WriteString(ln)
		}
		return l.swap(b.String())
	})
}

// Remove drops every line for the path.
func (l *Ledger) Remove(rel string) error {
	return l.RemoveMany([]string{rel})
}

// RemoveMany drops every line for the paths, with one rewrite of the ledger.
func (l *Ledger) RemoveMany(rels []string) error {
	drop := make(map[string]bool, len(rels))
	for _, r := range rels {
		drop[r] = true
	}
	return l.locked(func() error {
		old, err := os.ReadFile(l.path)
		if err != nil && !errors.Is(err, fs.ErrNotExist) {
			return err
		}
		var b strings.Builder
		for _, ln := range strings.SplitAfter(string(old), "\n") {
			if _, r, ok := parse(strings.TrimRight(ln, "\n")); ok && drop[r] {
				continue
			}
			b.WriteString(ln)
		}
		return l.swap(b.String())
	})
}

// swap replaces the ledger file with content, through a synced temporary file. The caller holds the lock.
func (l *Ledger) swap(content string) error {
	tmp := l.path + ".tmp"
	f, err := os.OpenFile(tmp, os.O_WRONLY|os.O_CREATE|os.O_TRUNC, 0o644)
	if err != nil {
		return err
	}
	_, err = f.WriteString(content)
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
}
