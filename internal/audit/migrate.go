package audit

import (
	"bytes"
	"context"
	"errors"
	"fmt"
	"io"
	"io/fs"
	"os"
	"path/filepath"
	"strings"
	"sync"
	"time"

	"github.com/snskArora/haulpass/internal/agent"
	"github.com/snskArora/haulpass/internal/fsx"
	"github.com/snskArora/haulpass/internal/hashes"
	"github.com/snskArora/haulpass/internal/ledger"
)

const Migrated = "migrated"

// Already is the event of a migration that found the root on the new hash: there is nothing left to do.
const Already = "already"

// MigrateJob is the first word of the lock file while a migration holds the root.
const MigrateJob = "migrate"

// Holder reports whether something holds the root right now, and the note it left in the lock file. A haul
// leaves its session id; a migration leaves "migrate <pid> <start> <new hash>".
func (l Library) Holder() (held bool, note []string) {
	f, err := os.Open(filepath.Join(l.Root, agent.StateDir, "lock"))
	if err != nil {
		return false, nil
	}
	defer f.Close()
	if fsx.Lock(f, false) == nil {
		return false, nil
	}
	b, _ := os.ReadFile(f.Name())
	return true, strings.Fields(string(b))
}

// counter hands the bytes that passed through it on in lumps, so many workers do not fight over one lock.
type counter struct {
	n    uint64
	tick func(uint64)
}

func (c *counter) Write(p []byte) (int, error) {
	if c.n += uint64(len(p)); c.n >= 32<<20 {
		c.flush()
	}
	return len(p), nil
}

func (c *counter) flush() {
	if c.n > 0 {
		c.tick(c.n)
		c.n = 0
	}
}

// until reads from r until the context ends, so a stop does not wait for a large file to be read to its end.
type until struct {
	ctx context.Context
	r   io.Reader
}

func (u until) Read(p []byte) (int, error) {
	if err := u.ctx.Err(); err != nil {
		return 0, err
	}
	return u.r.Read(p)
}

// Migrate moves the ledger to another hash. Each file is read once and hashed both ways; it enters the new ledger
// only when its old hash still matches. Files that are missing, unreadable or changed are reported and left out.
// Files are read by several workers at once (zero picks one per processor, 16 at most). The root is locked
// against hauls meanwhile. An interrupted run is continued by running it again. When every
// entry was looked at, the old ledger is moved into the state folder as a backup.
func (l Library) Migrate(ctx context.Context, to string, workers int, emit func(Event)) (bad int, err error) {
	from := hashes.Name(l.Hash)
	if _, err := hashes.New(to); err != nil {
		return 0, err
	}
	newName := ledger.DefaultName(to)
	if was := l.Ledger; filepath.IsAbs(l.Root) {
		if was == "" {
			was = ledger.DefaultName(from)
		}
		// asked again after it finished, with settings that still name the old hash: say so, do not refuse
		if was != newName && ledger.Other(l.Root, was) == newName {
			n := 0
			if led, err := ledger.Open(filepath.Join(l.Root, newName), ""); err == nil {
				n = len(led.Entries())
			}
			emit(Event{Kind: Already, Path: newName, Done: n})
			return 0, nil
		}
	}
	old, oldName, err := l.open()
	if err != nil {
		return 0, err
	}
	if to == from || newName == oldName {
		return 0, fmt.Errorf("the ledger already uses %s", from)
	}
	all := old.Entries()
	if len(all) == 0 {
		return 0, fmt.Errorf("%s has no entries: nothing to migrate", oldName)
	}
	state := filepath.Join(l.Root, agent.StateDir)
	if err := os.MkdirAll(state, 0o755); err != nil {
		return 0, err
	}
	lock, err := os.OpenFile(filepath.Join(state, "lock"), os.O_RDWR|os.O_CREATE, 0o644)
	if err != nil {
		return 0, err
	}
	defer lock.Close()
	// whoever asks "is the root held?" takes the lock for an instant; a few tries tell that from a transfer
	for try := 0; ; try++ {
		if err = fsx.Lock(lock, false); err == nil {
			break
		}
		if try == 9 {
			return 0, errors.New("a transfer holds the root: migrate when it has finished")
		}
		time.Sleep(50 * time.Millisecond)
	}
	// the lock says who holds it, so a refused haul can name the migration and a client can find the job
	if err := lock.Truncate(0); err == nil {
		_, _ = lock.WriteAt([]byte(fmt.Sprintf("%s %d %d %s\n", MigrateJob, os.Getpid(), time.Now().Unix(), to)), 0)
		defer func() { _ = lock.Truncate(0) }()
	}
	fresh, err := ledger.Open(filepath.Join(l.Root, newName), filepath.Join(state, "ledger.lock"))
	if err != nil {
		return 0, err
	}
	// what is left out is also written down, so the list survives a lost connection. Every run looks at all of
	// them again, so every run writes the list anew.
	leftOut := filepath.Join(agent.StateDir, "migrate-left-out."+to+".txt")
	out, _ := os.OpenFile(filepath.Join(l.Root, leftOut), os.O_WRONLY|os.O_CREATE|os.O_TRUNC, 0o644)
	if out != nil {
		defer func() {
			fi, err := out.Stat()
			out.Close()
			if err == nil && fi.Size() == 0 {
				os.Remove(out.Name())
			}
		}()
	}
	// An earlier run that was stopped left its entries in the new ledger. One is kept only while its file has
	// not changed since: a haul between the two runs may have replaced the file, or the old ledger dropped it.
	var earlier time.Time
	if fi, err := os.Stat(filepath.Join(l.Root, newName)); err == nil {
		earlier = fi.ModTime()
	}
	var todo []ledger.Entry
	var drop []string
	inOld := make(map[string]bool, len(all))
	moved := 0
	for _, e := range all {
		inOld[e.Path] = true
		if _, done := fresh.Hash(e.Path); done {
			fi, err := os.Stat(filepath.Join(l.Root, filepath.FromSlash(e.Path)))
			if err != nil || !fsx.Changed(fi).After(earlier) {
				moved++
				continue
			}
			drop = append(drop, e.Path)
		}
		todo = append(todo, e)
	}
	for _, e := range fresh.Entries() {
		if !inOld[e.Path] {
			drop = append(drop, e.Path)
		}
	}
	if len(drop) > 0 {
		if err := fresh.RemoveMany(drop); err != nil {
			return 0, err
		}
	}
	workers = Workers(workers)
	var (
		mu        sync.Mutex
		pending   []ledger.Entry
		flushed   = time.Now()
		shown     = time.Now()
		began     = time.Now()
		bytesDone uint64
		seen      = moved
		writeErr  error
	)
	flush := func() {
		if len(pending) == 0 || writeErr != nil {
			return
		}
		writeErr = fresh.AppendMany(pending)
		pending, flushed = pending[:0], time.Now()
	}
	// called with the lock held
	progress := func(p string, force bool) {
		if force || time.Since(shown) > 500*time.Millisecond {
			shown = time.Now()
			e := Event{Kind: Progress, Path: p, Done: seen, Total: len(all), Bytes: bytesDone}
			if secs := time.Since(began).Seconds(); secs >= 1 {
				e.Rate = uint64(float64(bytesDone) / secs)
			}
			emit(e)
		}
	}
	work := func(e ledger.Entry, buf []byte) {
		kind, msg := "", ""
		var sum []byte
		f, err := os.Open(filepath.Join(l.Root, filepath.FromSlash(e.Path)))
		switch {
		case errors.Is(err, fs.ErrNotExist):
			kind, msg = Missing, "in the ledger, not on the disk"
		case err != nil:
			kind, msg = Unread, err.Error()
		default:
			was, _ := hashes.New(from)
			now, _ := hashes.New(to)
			count := &counter{tick: func(n uint64) {
				mu.Lock()
				bytesDone += n
				progress(e.Path, false)
				mu.Unlock()
			}}
			_, err = io.CopyBuffer(io.MultiWriter(was, now, count), until{ctx, f}, buf)
			f.Close()
			count.flush()
			if err != nil && ctx.Err() != nil {
				// stopped in the middle of the file: it says nothing about the file, which is read again next time
				return
			}
			switch {
			case err != nil:
				kind, msg = Unread, err.Error()
			case !bytes.Equal(was.Sum(nil), e.Sum):
				kind, msg = Mismatch, "content no longer matches the old ledger"
			default:
				sum = now.Sum(nil)
			}
		}
		mu.Lock()
		defer mu.Unlock()
		seen++
		if kind != "" {
			bad++
			if out != nil {
				fmt.Fprintf(out, "%s\t%s\n", kind, e.Path)
			}
			emit(Event{Kind: kind, Path: e.Path, Message: msg})
			return
		}
		moved++
		pending = append(pending, ledger.Entry{Path: e.Path, Sum: sum})
		if len(pending) >= 512 || time.Since(flushed) > 2*time.Second {
			flush()
		}
		progress(e.Path, false)
	}
	jobs := make(chan ledger.Entry)
	var wg sync.WaitGroup
	for range workers {
		wg.Add(1)
		go func() {
			defer wg.Done()
			buf := make([]byte, 1<<20)
			for e := range jobs {
				work(e, buf)
			}
		}()
	}
	stopped := false
feed:
	for _, e := range todo {
		mu.Lock()
		failed := writeErr != nil
		mu.Unlock()
		if failed {
			break
		}
		select {
		case jobs <- e:
		case <-ctx.Done():
			stopped = true
			break feed
		}
	}
	close(jobs)
	wg.Wait()
	flush()
	if writeErr != nil {
		return bad, writeErr
	}
	if stopped {
		return bad, errors.New("interrupted; run it again to continue where it stopped")
	}
	progress("", true)
	backup := filepath.Join(agent.StateDir, oldName[1:]+"."+time.Now().Format("2006-01-02-150405"))
	if err := os.Rename(filepath.Join(l.Root, oldName), filepath.Join(l.Root, backup)); err != nil {
		return bad, err
	}
	_ = fsx.SyncDir(l.Root)
	// every file now in the ledger was just read and matched; what did not match is no longer in it
	_ = os.WriteFile(filepath.Join(state, "last-verify"), []byte(fmt.Sprintf("%d %d %d\n", time.Now().Unix(), moved, 0)), 0o644)
	if bad == 0 || out == nil {
		leftOut = ""
	}
	emit(Event{Kind: Migrated, Path: newName, Message: backup, Bad: bad})
	if leftOut != "" {
		emit(Event{Kind: "note", Message: "files left out are listed in " + leftOut + " in the root"})
	}
	emit(Event{Kind: Summary, Done: moved, Total: len(all), Bytes: bytesDone, Bad: bad})
	return bad, nil
}
