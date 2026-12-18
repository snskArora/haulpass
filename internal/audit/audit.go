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
	"path"
	"path/filepath"
	"runtime"
	"sort"
	"strings"
	"sync"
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
	// Rate is bytes per second since the run started, on progress events that know it.
	Rate uint64 `json:"rate,omitempty"`
}

// Problem reports whether the event is a finding the user has to act on.
func (e Event) Problem() bool {
	return e.Kind == Missing || e.Kind == Mismatch || e.Kind == Unread || e.Kind == Untracked
}

type Library struct {
	Root   string
	Hash   string
	Ledger string
	// Docks are the folders below Root that a scan walks for untracked files. Empty means the whole root.
	Docks []string
	// Jobs is how many files a verify reads at the same time. Zero picks by the processors of this machine.
	Jobs int
	// Embargos are left out of a scan: a path below Root, or a name pattern that applies at any depth.
	Embargos []string
}

// embargoed reports whether rel is left out of a scan. An entry with a slash is matched against the path below
// the root, one without against the file or folder name; both may use * and ?.
func (l Library) embargoed(rel string) bool {
	for _, e := range l.Embargos {
		e = strings.Trim(filepath.ToSlash(strings.TrimSpace(e)), "/")
		if e == "" {
			continue
		}
		target := rel
		if !strings.Contains(e, "/") {
			target = path.Base(rel)
		}
		if ok, _ := path.Match(e, target); ok || e == rel {
			return true
		}
	}
	return false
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
	if other := ledger.Other(l.Root, name); other != "" {
		return nil, "", ledger.Mismatch(name, other)
	}
	led, err := ledger.Open(filepath.Join(l.Root, name), filepath.Join(l.Root, agent.StateDir, "ledger.lock"))
	return led, name, err
}

// Workers turns a jobs setting into a worker count: zero means one per processor, at least 2 and at most 16.
func Workers(jobs int) int {
	if jobs < 1 {
		return min(max(runtime.NumCPU(), 2), 16)
	}
	return jobs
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
	if prefix != "" {
		if err := agent.ValidRel(prefix); err != nil {
			return 0, fmt.Errorf("path: %w", err)
		}
	}
	// an explicit path wins over the docks
	starts := []string{prefix}
	if prefix == "" && len(l.Docks) > 0 {
		starts = nil
		for _, d := range l.Docks {
			d = strings.Trim(filepath.ToSlash(d), "/")
			if err := agent.ValidRel(d); err != nil {
				return 0, fmt.Errorf("scan.docks: %w", err)
			}
			starts = append(starts, d)
		}
	}
	// a haul may stamp or replace files while this runs; the ledger is read again before a file is called bad
	current := func(rel string) ([]byte, bool) {
		_ = led.Refresh()
		return led.Hash(rel)
	}
	var todo []ledger.Entry
	for _, e := range led.Entries() {
		if within(e.Path, prefix) {
			todo = append(todo, e)
		}
	}
	var mu sync.Mutex
	find := func(kind, p, msg string) {
		bad++
		emit(Event{Kind: kind, Path: p, Message: msg})
	}
	var bytesDone uint64
	done := 0
	last, began := time.Now(), time.Now()
	rate := func() uint64 {
		if secs := time.Since(began).Seconds(); secs >= 1 {
			return uint64(float64(bytesDone) / secs)
		}
		return 0
	}
	// everything the workers share is touched with the lock held: the counters, the ledger and the event stream
	inspect := func(e ledger.Entry) {
		kind, msg := "", ""
		var sum []byte
		f, err := os.Open(filepath.Join(l.Root, filepath.FromSlash(e.Path)))
		switch {
		case errors.Is(err, fs.ErrNotExist):
			kind, msg = Missing, "in the ledger, not on the disk"
		case err != nil:
			kind, msg = Unread, err.Error()
		default:
			var seen uint64
			sum, err = customs.Officer{Hash: l.Hash, Report: func(n uint64) error {
				mu.Lock()
				bytesDone += n - seen
				seen = n
				emit(Event{Kind: Progress, Path: e.Path, Done: done, Total: len(todo), Bytes: bytesDone, Rate: rate()})
				mu.Unlock()
				return nil
			}}.Inspect(f)
			if fi, serr := f.Stat(); serr == nil && err == nil && uint64(fi.Size()) > seen {
				mu.Lock()
				bytesDone += uint64(fi.Size()) - seen
				mu.Unlock()
			}
			f.Close()
			switch {
			case err != nil:
				kind, msg = Unread, err.Error()
			case !bytes.Equal(sum, e.Sum):
				kind, msg = Mismatch, "content no longer matches the ledger"
			}
		}
		mu.Lock()
		defer mu.Unlock()
		done++
		switch kind {
		case Missing:
			if _, still := current(e.Path); still {
				find(kind, e.Path, msg)
			}
		case Mismatch:
			if now, ok := current(e.Path); !ok || !bytes.Equal(sum, now) {
				find(kind, e.Path, msg)
			}
		case Unread:
			find(kind, e.Path, msg)
		}
		if time.Since(last) > 500*time.Millisecond || done == len(todo) {
			last = time.Now()
			emit(Event{Kind: Progress, Done: done, Total: len(todo), Bytes: bytesDone, Rate: rate()})
		}
	}
	queue := make(chan ledger.Entry)
	var wg sync.WaitGroup
	for range Workers(l.Jobs) {
		wg.Add(1)
		go func() {
			defer wg.Done()
			for e := range queue {
				inspect(e)
			}
		}()
	}
	for _, e := range todo {
		queue <- e
	}
	close(queue)
	wg.Wait()
	if scan {
		// folders are read several at a time; what looks untracked is confirmed against the ledger afterwards
		var (
			fmu       sync.Mutex
			untracked []string
			unread    [][2]string
			dirs      sync.WaitGroup
			slots     = make(chan struct{}, Workers(l.Jobs))
		)
		consider := func(p string, d fs.DirEntry) (descend bool) {
			rel, _ := filepath.Rel(l.Root, p)
			rel = filepath.ToSlash(rel)
			if rel != "." && (agent.Internal(rel) || l.embargoed(rel)) {
				return false
			}
			if d.IsDir() {
				return true
			}
			if !d.Type().IsRegular() || (filepath.Dir(p) == l.Root && (d.Name() == name || strings.HasPrefix(d.Name(), ".manifest."))) {
				return false
			}
			if _, ok := led.Hash(rel); !ok {
				fmu.Lock()
				untracked = append(untracked, rel)
				fmu.Unlock()
			}
			return false
		}
		var walk func(dir string)
		walk = func(dir string) {
			defer dirs.Done()
			slots <- struct{}{}
			entries, err := os.ReadDir(dir)
			<-slots
			if err != nil {
				if !errors.Is(err, fs.ErrNotExist) {
					fmu.Lock()
					rel, _ := filepath.Rel(l.Root, dir)
					unread = append(unread, [2]string{filepath.ToSlash(rel), err.Error()})
					fmu.Unlock()
				}
				return
			}
			for _, d := range entries {
				if p := filepath.Join(dir, d.Name()); consider(p, d) {
					dirs.Add(1)
					go walk(p)
				}
			}
		}
		for _, from := range starts {
			start := filepath.Join(l.Root, filepath.FromSlash(from))
			fi, err := os.Lstat(start)
			if err != nil {
				continue
			}
			if consider(start, fs.FileInfoToDirEntry(fi)) {
				dirs.Add(1)
				go walk(start)
			}
		}
		dirs.Wait()
		sort.Slice(unread, func(i, j int) bool { return unread[i][0] < unread[j][0] })
		for _, u := range unread {
			find(Unread, u[0], u[1])
		}
		sort.Strings(untracked)
		for _, rel := range untracked {
			if _, ok := current(rel); !ok {
				find(Untracked, rel, "on the disk, not in the ledger")
			}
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
	var (
		mu    sync.Mutex
		add   []ledger.Entry
		seen  int
		wg    sync.WaitGroup
		queue = make(chan Claim)
	)
	// the copies on the target are read back several at a time; counters and events are touched with the lock held
	prove := func(c Claim, want []byte) {
		kind, msg := "", ""
		f, err := os.Open(filepath.Join(l.Root, filepath.FromSlash(c.Path)))
		switch {
		case errors.Is(err, fs.ErrNotExist):
			kind, msg = Missing, "not on the target"
		case err != nil:
			kind, msg = Unread, err.Error()
		default:
			var sum []byte
			if fi, serr := f.Stat(); serr == nil && fi.Mode().IsRegular() && uint64(fi.Size()) == c.Size {
				sum, err = customs.Officer{Hash: l.Hash, Report: func(n uint64) error {
					mu.Lock()
					emit(Event{Kind: Progress, Path: c.Path, Done: seen, Total: len(claims), Bytes: n})
					mu.Unlock()
					return nil
				}}.Inspect(f)
			}
			f.Close()
			switch {
			case err != nil:
				kind, msg = Unread, err.Error()
			case !bytes.Equal(sum, want):
				kind, msg = Mismatch, "the copy on the target differs from the original"
			}
		}
		mu.Lock()
		defer mu.Unlock()
		seen++
		if kind != "" {
			find(kind, c.Path, msg)
			return
		}
		add = append(add, ledger.Entry{Path: c.Path, Sum: want})
		emit(Event{Kind: Adopted, Path: c.Path})
	}
	for range Workers(l.Jobs) {
		wg.Add(1)
		go func() {
			defer wg.Done()
			for c := range queue {
				want, _ := hex.DecodeString(c.Hash)
				prove(c, want)
			}
		}()
	}
	claimed := map[string]bool{}
	for _, c := range claims {
		if claimed[c.Path] {
			continue
		}
		claimed[c.Path] = true
		want, herr := hex.DecodeString(c.Hash)
		mu.Lock()
		verr := agent.ValidRel(c.Path)
		have, known := led.Hash(c.Path)
		switch {
		case verr != nil || herr != nil || len(want) == 0:
			seen++
			find(Unread, c.Path, "not a usable path or hash")
		case known && bytes.Equal(have, want):
			seen++
			emit(Event{Kind: Known, Path: c.Path})
		case known:
			seen++
			find(Mismatch, c.Path, "the ledger already lists this path with other content")
		}
		mu.Unlock()
		if verr == nil && herr == nil && len(want) > 0 && !known {
			queue <- c
		}
	}
	close(queue)
	wg.Wait()
	sort.Slice(add, func(i, j int) bool { return add[i].Path < add[j].Path })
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
	// the lock says who holds it; a note left by an earlier holder must not be taken for this one
	if err := lock.Truncate(0); err == nil {
		_, _ = lock.WriteAt([]byte(fmt.Sprintf("housekeeping %d\n", os.Getpid())), 0)
		defer func() { _ = lock.Truncate(0) }()
	}
	// a haul that ended without its goodbye leaves replaced lines in the ledger; they are dropped here
	if led, _, err := l.open(); err == nil {
		_ = led.Compact()
	}
	if k.Trash >= 0 {
		// zero retention means nothing is kept, so whatever an earlier setting left behind goes too
		agent.PurgeTrash(l.Root, max(k.Trash, time.Nanosecond), now)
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
	FreeAt     string   `json:"free_at,omitempty"`
	Missing    []string `json:"missing,omitempty"`
	Entries    int      `json:"entries"`
	Ledger     string   `json:"ledger"`
	Busy       bool     `json:"busy"`
	LastVerify int64    `json:"last_verify,omitempty"`
	LastBad    int      `json:"last_bad,omitempty"`
}

// Probe looks at the library without changing it. Free space is measured where files sent into dest, a folder
// below the root, would land; an empty dest is the root itself.
func (l Library) Probe(require []string, dest string) Health {
	var h Health
	led, name, err := l.open()
	if err != nil {
		h.RootError = err.Error()
		return h
	}
	h.Ledger, h.Entries = name, len(led.Entries())
	h.FreeAt = fsx.Landing(l.Root, filepath.Join(l.Root, filepath.FromSlash(strings.Trim(filepath.ToSlash(dest), "/"))))
	h.Free, _ = fsx.FreeBytes(h.FreeAt)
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
