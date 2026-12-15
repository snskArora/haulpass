// Package audit works on a library where it lives: it checks files against the ledger, finds what the ledger
// does not know, adopts files after proof, and does the housekeeping. It runs on the target itself.
package audit

import (
	"bytes"
	"encoding/hex"
	"errors"
	"fmt"
	"io/fs"
	"os"
	"path/filepath"
	"strings"
	"time"

	"github.com/snskArora/haulpass/internal/agent"
	"github.com/snskArora/haulpass/internal/customs"
	"github.com/snskArora/haulpass/internal/fsx"
	"github.com/snskArora/haulpass/internal/hashes"
	"github.com/snskArora/haulpass/internal/ledger"
)

const (
	Progress  = "progress"
	Missing   = "missing"
	Mismatch  = "mismatch"
	Unread    = "unreadable"
	Untracked = "untracked"
	Adopted   = "adopted"
	Known     = "known"
	Summary   = "summary"
)

// Event is one line of a report; the same shape travels as JSON from a target to the client.
type Event struct {
	Kind    string `json:"kind"`
	Path    string `json:"path,omitempty"`
	Message string `json:"message,omitempty"`
	Done    int    `json:"done,omitempty"`
	Total   int    `json:"total,omitempty"`
	Bytes   uint64 `json:"bytes,omitempty"`
	Bad     int    `json:"bad,omitempty"`
}

// Problem reports whether the event is a finding the user has to act on.
func (e Event) Problem() bool {
	return e.Kind == Missing || e.Kind == Mismatch || e.Kind == Unread || e.Kind == Untracked
}

type Library struct {
	Root   string
	Hash   string
	Ledger string
}

func (l Library) open() (*ledger.Ledger, string, error) {
	if !filepath.IsAbs(l.Root) {
		return nil, "", fmt.Errorf("root %q is not absolute", l.Root)
	}
	if fi, err := os.Stat(l.Root); err != nil || !fi.IsDir() {
		return nil, "", fmt.Errorf("root %s is not a folder on this machine", l.Root)
	}
	if _, err := hashes.New(l.Hash); err != nil {
		return nil, "", err
	}
	name := l.Ledger
	if name == "" {
		name = ledger.DefaultName(hashes.Name(l.Hash))
	}
	led, err := ledger.Open(filepath.Join(l.Root, name), filepath.Join(l.Root, agent.StateDir, "ledger.lock"))
	return led, name, err
}

func within(rel, prefix string) bool {
	return prefix == "" || rel == prefix || strings.HasPrefix(rel, prefix+"/")
}

// Verify reads every file the ledger lists (below prefix, when given) back from the disk and compares hashes.
// With scan it also walks the library for files the ledger does not know. It changes nothing in the library.
func (l Library) Verify(prefix string, scan bool, emit func(Event)) (bad int, err error) {
	led, name, err := l.open()
	if err != nil {
		return 0, err
	}
	prefix = strings.Trim(filepath.ToSlash(prefix), "/")
	var todo []ledger.Entry
	for _, e := range led.Entries() {
		if within(e.Path, prefix) {
			todo = append(todo, e)
		}
	}
	find := func(kind, p, msg string) {
		bad++
		emit(Event{Kind: kind, Path: p, Message: msg})
	}
	var bytesDone uint64
	last := time.Now()
	for i, e := range todo {
		full := filepath.Join(l.Root, filepath.FromSlash(e.Path))
		f, err := os.Open(full)
		switch {
		case errors.Is(err, fs.ErrNotExist):
			find(Missing, e.Path, "in the ledger, not on the disk")
		case err != nil:
			find(Unread, e.Path, err.Error())
		default:
			base := bytesDone
			sum, err := customs.Officer{Hash: l.Hash, Report: func(n uint64) error {
				emit(Event{Kind: Progress, Path: e.Path, Done: i, Total: len(todo), Bytes: base + n})
				return nil
			}}.Inspect(f)
			if fi, serr := f.Stat(); serr == nil {
				bytesDone += uint64(fi.Size())
			}
			f.Close()
			switch {
			case err != nil:
				find(Unread, e.Path, err.Error())
			case !bytes.Equal(sum, e.Sum):
				find(Mismatch, e.Path, "content no longer matches the ledger")
			}
		}
		if time.Since(last) > 500*time.Millisecond || i == len(todo)-1 {
			last = time.Now()
			emit(Event{Kind: Progress, Done: i + 1, Total: len(todo), Bytes: bytesDone})
		}
	}
	if scan {
		start := l.Root
		if prefix != "" {
			start = filepath.Join(l.Root, filepath.FromSlash(prefix))
		}
		werr := filepath.WalkDir(start, func(p string, d fs.DirEntry, err error) error {
			if err != nil {
				if !errors.Is(err, fs.ErrNotExist) {
					find(Unread, p, err.Error())
				}
				return nil
			}
			rel, _ := filepath.Rel(l.Root, p)
			rel = filepath.ToSlash(rel)
			if agent.Internal(rel) {
				if d.IsDir() {
					return filepath.SkipDir
				}
				return nil
			}
			if d.IsDir() || !d.Type().IsRegular() || (filepath.Dir(p) == l.Root && (d.Name() == name || strings.HasPrefix(d.Name(), ".manifest."))) {
				return nil
			}
			if _, ok := led.Hash(rel); !ok {
				find(Untracked, rel, "on the disk, not in the ledger")
			}
			return nil
		})
		if werr != nil {
			return bad, werr
		}
	}
	emit(Event{Kind: Summary, Done: len(todo), Total: len(todo), Bytes: bytesDone, Bad: bad})
	if prefix == "" && os.MkdirAll(filepath.Join(l.Root, agent.StateDir), 0o755) == nil {
		_ = os.WriteFile(filepath.Join(l.Root, agent.StateDir, "last-verify"),
			[]byte(fmt.Sprintf("%d %d %d\n", time.Now().Unix(), len(todo), bad)), 0o644)
	}
	return bad, nil
}

// Claim is what the client knows about an original: where its copy should be on the target, and its hash.
type Claim struct {
	Path string `json:"path"`
	Size uint64 `json:"size"`
	Hash string `json:"hash"`
}

// Adopt stamps files that are already on the target into the ledger, each only after its content was read back
// and found equal to the original's hash. Nothing is copied, moved or changed.
func (l Library) Adopt(claims []Claim, emit func(Event)) (bad int, err error) {
	led, _, err := l.open()
	if err != nil {
		return 0, err
	}
	if err := os.MkdirAll(filepath.Join(l.Root, agent.StateDir), 0o755); err != nil {
		return 0, err
	}
	find := func(kind, p, msg string) {
		bad++
		emit(Event{Kind: kind, Path: p, Message: msg})
	}
	var add []ledger.Entry
	for i, c := range claims {
		want, herr := hex.DecodeString(c.Hash)
		if err := agent.ValidRel(c.Path); err != nil || herr != nil || len(want) == 0 {
			find(Unread, c.Path, "not a usable path or hash")
			continue
		}
		if have, ok := led.Hash(c.Path); ok {
			if bytes.Equal(have, want) {
				emit(Event{Kind: Known, Path: c.Path})
			} else {
				find(Mismatch, c.Path, "the ledger already lists this path with other content")
			}
			continue
		}
		f, err := os.Open(filepath.Join(l.Root, filepath.FromSlash(c.Path)))
		if errors.Is(err, fs.ErrNotExist) {
			find(Missing, c.Path, "not on the target")
			continue
		}
		if err != nil {
			find(Unread, c.Path, err.Error())
			continue
		}
		var sum []byte
		if fi, serr := f.Stat(); serr == nil && fi.Mode().IsRegular() && uint64(fi.Size()) == c.Size {
			sum, err = customs.Officer{Hash: l.Hash, Report: func(n uint64) error {
				emit(Event{Kind: Progress, Path: c.Path, Done: i, Total: len(claims), Bytes: n})
				return nil
			}}.Inspect(f)
		}
		f.Close()
		switch {
		case err != nil:
			find(Unread, c.Path, err.Error())
		case !bytes.Equal(sum, want):
			find(Mismatch, c.Path, "the copy on the target differs from the original")
		default:
			add = append(add, ledger.Entry{Path: c.Path, Sum: want})
			emit(Event{Kind: Adopted, Path: c.Path})
		}
	}
	if len(add) > 0 {
		if err := led.AppendMany(add); err != nil {
			return bad, err
		}
	}
	emit(Event{Kind: Summary, Done: len(add), Total: len(claims), Bad: bad})
	return bad, nil
}

// Keep says what housekeeping may remove.
type Keep struct {
	Trash time.Duration
	Parts time.Duration
}

// Tidy purges the trash and removes part files nobody came back for. It does nothing while a transfer holds the root.
func (l Library) Tidy(k Keep, now time.Time) (parts int, busy bool, err error) {
	if _, _, err := l.open(); err != nil {
		return 0, false, err
	}
	state := filepath.Join(l.Root, agent.StateDir)
	if err := os.MkdirAll(state, 0o755); err != nil {
		return 0, false, err
	}
	lock, err := os.OpenFile(filepath.Join(state, "lock"), os.O_RDWR|os.O_CREATE, 0o644)
	if err != nil {
		return 0, false, err
	}
	defer lock.Close()
	if err := fsx.Lock(lock, false); err != nil {
		return 0, true, nil
	}
	if k.Trash > 0 {
		agent.PurgeTrash(l.Root, k.Trash, now)
	}
	if k.Parts <= 0 {
		return 0, false, nil
	}
	err = filepath.WalkDir(l.Root, func(p string, d fs.DirEntry, err error) error {
		if err != nil {
			return nil
		}
		if d.IsDir() {
			if d.Name() == agent.StateDir {
				return filepath.SkipDir
			}
			return nil
		}
		if !agent.IsPart(d.Name()) {
			return nil
		}
		if fi, err := d.Info(); err == nil && now.Sub(fi.ModTime()) > k.Parts && os.Remove(p) == nil {
			parts++
		}
		return nil
	})
	return parts, false, err
}

// LastVerify returns when a whole-library verify last finished, and how many problems it found.
func (l Library) LastVerify() (at time.Time, bad int, ok bool) {
	b, err := os.ReadFile(filepath.Join(l.Root, agent.StateDir, "last-verify"))
	if err != nil {
		return time.Time{}, 0, false
	}
	var ts int64
	var n int
	if _, err := fmt.Sscan(string(b), &ts, &n, &bad); err != nil {
		return time.Time{}, 0, false
	}
	return time.Unix(ts, 0), bad, true
}

// Health is what doctor wants to know about a library.
type Health struct {
	RootError  string   `json:"root_error,omitempty"`
	Free       uint64   `json:"free"`
	Missing    []string `json:"missing,omitempty"`
	Entries    int      `json:"entries"`
	Ledger     string   `json:"ledger"`
	Busy       bool     `json:"busy"`
	LastVerify int64    `json:"last_verify,omitempty"`
	LastBad    int      `json:"last_bad,omitempty"`
}

// Probe looks at the library without changing it.
func (l Library) Probe(require []string) Health {
	var h Health
	led, name, err := l.open()
	if err != nil {
		h.RootError = err.Error()
		return h
	}
	h.Ledger, h.Entries = name, len(led.Entries())
	h.Free, _ = fsx.FreeBytes(l.Root)
	for _, p := range require {
		full := p
		if !filepath.IsAbs(p) {
			full = filepath.Join(l.Root, filepath.FromSlash(p))
		}
		if _, err := os.Stat(full); err != nil {
			h.Missing = append(h.Missing, p)
		}
	}
	if lock, err := os.Open(filepath.Join(l.Root, agent.StateDir, "lock")); err == nil {
		h.Busy = fsx.Lock(lock, false) != nil
		lock.Close()
	}
	if at, bad, ok := l.LastVerify(); ok {
		h.LastVerify, h.LastBad = at.Unix(), bad
	}
	return h
}
