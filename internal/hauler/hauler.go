// Package hauler is the sending side: it plans a transfer, sends chunks over several streams, and has the target verify and commit each file.
package hauler

import (
	"bytes"
	"context"
	"crypto/rand"
	"encoding/hex"
	"errors"
	"fmt"
	"io"
	"io/fs"
	"os"
	"path"
	"path/filepath"
	"runtime"
	"sort"
	"strings"
	"sync"
	"sync/atomic"
	"time"

	"github.com/zeebo/xxh3"
	"golang.org/x/text/unicode/norm"
	"google.golang.org/protobuf/proto"

	"github.com/snskArora/haulpass/internal/agent"
	"github.com/snskArora/haulpass/internal/fsx"
	"github.com/snskArora/haulpass/internal/hashes"
	"github.com/snskArora/haulpass/internal/transport"
	"github.com/snskArora/haulpass/internal/wire"
)

type Options struct {
	Version string
	Root    string
	Dest    string
	// KeepNames makes a source folder land in Dest/<its name>, as a file manager copies it, and not as its bare contents.
	KeepNames    bool
	Hash         string
	Ledger       string
	Streams      int
	ChunkSize    int
	MemoryCap    int64
	RequirePaths []string
	MinFree      uint64
	DryRun       bool
	// Compression is "auto", "on" or "off". Level is the zstd level for "on" and the starting level for "auto",
	// which then moves between LevelMin and LevelMax.
	Compression        string
	Level              int
	LevelMin, LevelMax int
	// BatchBelow: smaller files travel together in batches; negative switches batching off.
	// TestAbove: files of at least this size are tested for compression.
	BatchBelow int
	TestAbove  int64
	// SkipCompress lists file extensions that are never tested for compression. Nil means DefaultSkip;
	// an empty list tests every type.
	SkipCompress []string
	// Only, when set, limits the haul to these paths below Root, out of everything the sources hold.
	Only []string
	// Repair makes the target read back every file a rerun would skip; one that no longer matches is replaced.
	Repair bool
	// Limit caps the bytes put on the wire per second, over all streams together. Zero is no cap.
	Limit uint64
	// SameMachine says the target is this machine, so a source can be checked against its own destination.
	SameMachine bool
	// Overwrite lets this one transfer replace files whose content differs. Replaced files are kept in the
	// target's trash for Trash (default 5 days); a negative Trash deletes them at once.
	Overwrite bool
	Trash     time.Duration
}

// Defaults fills every unset option.
func (o *Options) Defaults() {
	if o.Streams < 1 {
		o.Streams = 4
	}
	if o.ChunkSize < 1 {
		o.ChunkSize = 16 << 20
	}
	if o.MemoryCap < 1 {
		o.MemoryCap = 1 << 30
	}
	if o.Compression == "" {
		o.Compression = CompressAuto
	}
	if o.Level == 0 {
		o.Level = 3
	}
	if o.LevelMin == 0 {
		o.LevelMin = 2
	}
	if o.LevelMax == 0 {
		o.LevelMax = 12
	}
	if o.BatchBelow == 0 {
		o.BatchBelow = 5 << 20
	}
	if o.TestAbove == 0 {
		o.TestAbove = 64 << 20
	}
	if o.SkipCompress == nil {
		o.SkipCompress = DefaultSkip
	}
	if o.Trash == 0 {
		o.Trash = 5 * 24 * time.Hour
	}
}

type Kind string

const (
	Planned Kind = "planned"
	Skipped Kind = "skipped"
	Started Kind = "started"
	Hauling Kind = "hauling"
	Customs Kind = "customs"
	// Comparing reports the check that comes before sending: files the target already lists are read here and
	// hashed. Bytes of Total are read so far; Message says the same for a person.
	Comparing Kind = "comparing"
	Stamped   Kind = "stamped"
	Note      Kind = "note"
	Warning   Kind = "warning"
	Failed    Kind = "failed"
)

type Event struct {
	Kind    Kind   `json:"kind"`
	Path    string `json:"path,omitempty"`
	Bytes   uint64 `json:"bytes,omitempty"`
	Total   uint64 `json:"total,omitempty"`
	Message string `json:"message,omitempty"`
}

type Result struct {
	Sent    int
	Skipped int
	Bytes   uint64
	// Raw is the file data put on the wire this run, Wire what it weighed after compression.
	Raw, Wire uint64
	// Level is the compression effort at the end of the run.
	Level string
	// Streams is how many connections carried the haul.
	Streams int
	Failed  map[string]error
}

// ConflictError lists what the target already holds under the same paths with other content.
type ConflictError struct {
	// Paths describe each file for a person; Rels are the same files as paths below the root.
	Paths, Rels []string
}

func (e *ConflictError) Error() string {
	return fmt.Sprintf("held back, the target already has:\n  %s\noverwrite must be enabled for a transfer to replace these files; the other files are not affected", strings.Join(e.Paths, "\n  "))
}

// RemoteError is a refusal reported by the agent, as opposed to a broken connection.
type RemoteError struct {
	Code    wire.Code
	Message string
}

func (e *RemoteError) Error() string { return e.Message }

func isCode(err error, c wire.Code) bool {
	var re *RemoteError
	return errors.As(err, &re) && re.Code == c
}

type item struct {
	src     string
	rel     string
	size    uint64
	mtime   time.Time
	replace bool
	resume  bool
}

type conn struct {
	s       transport.Stream
	buf     []byte
	control bool
}

type statused interface{ GetStatus() *wire.Status }

// as checks that the target answered with the expected kind of message.
func as[T proto.Message](m proto.Message, err error) (T, error) {
	var zero T
	if err != nil {
		return zero, err
	}
	t, ok := m.(T)
	if !ok {
		return zero, fmt.Errorf("unexpected reply %T from the target", m)
	}
	return t, nil
}

func (c *conn) call(m proto.Message, payload []byte, progress func(*wire.Progress)) (proto.Message, error) {
	if err := wire.Write(c.s, m, payload); err != nil {
		return nil, err
	}
	for {
		r, _, err := wire.Read(c.s, &c.buf)
		if err != nil {
			if err == io.EOF {
				err = io.ErrUnexpectedEOF
			}
			return nil, err
		}
		if p, ok := r.(*wire.Progress); ok {
			if progress != nil {
				progress(p)
			}
			continue
		}
		if s, ok := r.(statused); ok {
			if st := s.GetStatus(); st != nil && st.Code != wire.Code_OK {
				return r, &RemoteError{Code: st.Code, Message: st.Message}
			}
		}
		return r, nil
	}
}

type run struct {
	ctx     context.Context
	cancel  context.CancelCauseFunc
	opt     Options
	dialer  transport.Dialer
	session string
	pool    chan *conn
	live    atomic.Int32
	bufs    chan []byte
	comp    *compressor
	kept    atomic.Uint64
	skip    map[string]bool
	limit   limiter
	raw     atomic.Uint64
	wired   atomic.Uint64
	emitMu  sync.Mutex
	emitFn  func(Event)
	openMu  sync.Mutex
	open    map[*conn]struct{}
}

func (r *run) track(c *conn) {
	r.openMu.Lock()
	defer r.openMu.Unlock()
	r.open[c] = struct{}{}
}

func (r *run) closeConn(c *conn) {
	r.openMu.Lock()
	delete(r.open, c)
	r.openMu.Unlock()
	c.s.Close()
}

// interrupt closes every stream so that calls blocked on the network return at once. Part files stay on the
// target, which is what a later run resumes from.
func (r *run) interrupt() {
	r.openMu.Lock()
	defer r.openMu.Unlock()
	for c := range r.open {
		c.s.Close()
	}
}

func (r *run) emit(e Event) {
	if r.emitFn == nil {
		return
	}
	r.emitMu.Lock()
	defer r.emitMu.Unlock()
	r.emitFn(e)
}

// Haul transfers the sources into Dest below Root on the target the dialer reaches. A source file lands in Dest
// under its own name; a source folder is walked and its contents land in Dest, without the folder's own name.
func Haul(ctx context.Context, dialer transport.Dialer, opt Options, sources []string, events func(Event)) (*Result, error) {
	opt.Defaults()
	if opt.ChunkSize > wire.MaxPayload {
		return nil, fmt.Errorf("chunk size above %d bytes", wire.MaxPayload)
	}
	comp, err := newCompressor(opt)
	if err != nil {
		return nil, err
	}
	defer comp.close()
	if _, err := hashes.New(opt.Hash); err != nil {
		return nil, err
	}
	items, warnings, err := collect(sources, opt.Dest, opt.KeepNames)
	if err != nil {
		return nil, err
	}
	if opt.Only != nil {
		only := map[string]bool{}
		for _, rel := range opt.Only {
			only[rel] = true
		}
		kept := items[:0]
		for _, it := range items {
			if only[it.rel] {
				kept = append(kept, it)
			}
		}
		items = kept
	}
	if opt.SameMachine {
		for _, it := range items {
			dst := filepath.Join(opt.Root, filepath.FromSlash(it.rel))
			a, aerr := os.Stat(it.src)
			b, berr := os.Stat(dst)
			if aerr == nil && berr == nil && os.SameFile(a, b) {
				return nil, fmt.Errorf("source and destination are the same file on this machine: %s", dst)
			}
		}
	}
	id := make([]byte, 12)
	if _, err := rand.Read(id); err != nil {
		return nil, err
	}
	ctx, cancel := context.WithCancelCause(ctx)
	defer cancel(nil)
	r := &run{ctx: ctx, cancel: cancel, opt: opt, dialer: dialer, session: hex.EncodeToString(id), emitFn: events, comp: comp, open: map[*conn]struct{}{}, skip: skipSet(opt.SkipCompress), limit: limiter{rate: float64(opt.Limit)}}
	stop := context.AfterFunc(ctx, r.interrupt)
	defer stop()
	for _, w := range warnings {
		r.emit(Event{Kind: Warning, Message: w})
	}
	res := &Result{Failed: map[string]error{}}
	if len(items) == 0 {
		return res, errors.New("nothing to send")
	}

	control, err := r.dial(true)
	for _, wait := range []time.Duration{100 * time.Millisecond, 400 * time.Millisecond, time.Second} {
		if !isCode(err, wire.Code_LOCKED) {
			break
		}
		select {
		case <-time.After(wait):
		case <-ctx.Done():
			return nil, ctx.Err()
		}
		control, err = r.dial(true)
	}
	if err != nil {
		return nil, err
	}
	r.pool = make(chan *conn, opt.Streams)
	r.pool <- control
	r.live.Store(1)
	defer r.closeAll()

	// widen opens the other streams, once
	var widened sync.Once
	widen := func() {
		widened.Do(func() {
			var dialErr error
			var dmu sync.Mutex
			var dwg sync.WaitGroup
			for i := 1; i < opt.Streams; i++ {
				dwg.Add(1)
				go func() {
					defer dwg.Done()
					c, err := r.dial(false)
					if err != nil {
						dmu.Lock()
						dialErr = err
						dmu.Unlock()
						return
					}
					r.live.Add(1)
					r.pool <- c
				}()
			}
			dwg.Wait()
			if dialErr != nil {
				r.emit(Event{Kind: Warning, Message: fmt.Sprintf("running on %d of %d streams: %v", r.live.Load(), opt.Streams, dialErr)})
			}
		})
	}
	if opt.Repair {
		// a repair has the target read its copies back during planning; with every stream open it reads several at once
		widen()
	}
	p, err := r.preflight(items)
	if err != nil {
		return res, err
	}
	var need uint64
	for _, it := range p.now {
		need += it.size
	}
	// files that turn out to need sending later are checked as they join
	if need > 0 && (p.free < need || p.free-need < opt.MinFree) {
		return res, p.short(need, opt.MinFree)
	}
	for _, it := range p.now {
		r.emit(Event{Kind: Planned, Path: it.rel, Total: it.size})
	}

	per := int64(opt.ChunkSize)
	if comp != nil {
		per *= 2
	}
	n := int(opt.MemoryCap / per)
	if n > opt.Streams*2 {
		n = opt.Streams * 2
	}
	if n < 1 {
		n = 1
	}
	r.bufs = make(chan []byte, n)
	for i := 0; i < n; i++ {
		r.bufs <- nil
	}

	// mu guards the result, the conflicts and the bytes committed to the target's free space
	var mu sync.Mutex
	committed, tried := need, len(p.now)
	record := func(it item, err error) {
		if err != nil {
			// only a refusal by the target makes the part file worthless; after an interruption it is what a later run resumes from
			var re *RemoteError
			if ctx.Err() == nil && errors.As(err, &re) {
				r.abort(it)
			}
		}
		mu.Lock()
		defer mu.Unlock()
		if err != nil {
			res.Failed[it.rel] = err
			msg := err.Error()
			if ctx.Err() != nil {
				msg = "interrupted; what reached the target is kept for the next run"
			}
			r.emit(Event{Kind: Failed, Path: it.rel, Message: msg})
			return
		}
		res.Sent++
		res.Bytes += it.size
		r.emit(Event{Kind: Stamped, Path: it.rel, Bytes: it.size, Total: it.size})
	}

	// Files the target already lists are judged while the others travel: each original is read here, and one
	// that has to be sent after all joins the haul through late.
	late := make(chan item, len(p.compare))
	judged := func(it item, sum []byte, err error) {
		e := p.existing[it.rel]
		it.resume = e.HasPart
		if err != nil {
			if ctx.Err() == nil {
				mu.Lock()
				tried++
				res.Failed[it.rel] = err
				r.emit(Event{Kind: Failed, Path: it.rel, Message: "the original could not be read: " + err.Error()})
				mu.Unlock()
			}
			return
		}
		same := bytes.Equal(sum, e.LedgerHash)
		damaged := same && e.OnDisk && opt.Repair && !r.intact(it, e.LedgerHash)
		mu.Lock()
		defer mu.Unlock()
		switch {
		case damaged:
			r.emit(Event{Kind: Note, Path: it.rel, Message: "damaged on the target; sending it again"})
			it.replace = true
		case same && e.OnDisk:
			res.Skipped++
			r.emit(Event{Kind: Skipped, Path: it.rel, Message: "already on the target with the same content"})
			return
		case same:
			r.emit(Event{Kind: Note, Path: it.rel, Message: "the ledger lists this file but the target lacks it; sending it again"})
		case opt.Overwrite:
			it.replace = true
		case e.OnDisk:
			p.conflict(it, it.rel+" (different content)")
			return
		default:
			p.conflict(it, it.rel+" (in the ledger but missing from the target)")
			return
		}
		tried++
		if p.free < committed+it.size || p.free-(committed+it.size) < opt.MinFree {
			err := p.short(committed+it.size, opt.MinFree)
			res.Failed[it.rel] = err
			r.emit(Event{Kind: Failed, Path: it.rel, Message: err.Error()})
			return
		}
		committed += it.size
		r.emit(Event{Kind: Planned, Path: it.rel, Total: it.size})
		late <- it
	}
	go func() {
		r.compare(p.compare, len(items), judged)
		close(late)
	}()
	// take waits for the next file that joined and returns it with every other one that is ready; nil at the end
	take := func() []item {
		it, ok := <-late
		if !ok {
			return nil
		}
		out := []item{it}
		for {
			select {
			case it, ok := <-late:
				if !ok {
					return out
				}
				out = append(out, it)
			default:
				return out
			}
		}
	}

	var wg sync.WaitGroup
	finishers := make(chan struct{}, opt.Streams)
	dispatch := func(todo []item) {
		if opt.DryRun || len(todo) == 0 {
			return
		}
		widen()
		var small, large []item
		for _, it := range todo {
			if opt.BatchBelow > 0 && it.size < uint64(opt.BatchBelow) && it.size <= uint64(opt.ChunkSize) {
				small = append(small, it)
			} else {
				large = append(large, it)
			}
		}
		for len(small) > 0 && ctx.Err() == nil {
			var size uint64
			k := 0
			for k < len(small) && k < maxBatchFiles && size+small[k].size <= uint64(opt.ChunkSize) {
				size += small[k].size
				k++
			}
			group := small[:k]
			small = small[k:]
			buf, err := r.buffer()
			if err != nil {
				break
			}
			b := r.readBatch(group, buf, record)
			wg.Add(1)
			go func() {
				defer wg.Done()
				defer func() { r.bufs <- buf }()
				r.haulBatch(b, record)
			}()
		}
		for _, it := range large {
			if ctx.Err() != nil {
				break
			}
			r.emit(Event{Kind: Started, Path: it.rel, Total: it.size})
			sum, err := r.sendChunks(it)
			if err != nil {
				record(it, err)
				continue
			}
			finishers <- struct{}{}
			wg.Add(1)
			go func() {
				defer wg.Done()
				defer func() { <-finishers }()
				err := r.inspect(it, sum)
				if isCode(err, wire.Code_HASH_MISMATCH) {
					err = r.again(it, err)
				}
				record(it, err)
			}()
		}
	}
	dispatch(p.now)
	for batch := take(); batch != nil; batch = take() {
		dispatch(batch)
	}
	wg.Wait()
	res.Raw, res.Wire, res.Level, res.Streams = r.raw.Load(), r.wired.Load(), r.comp.describe(), int(r.live.Load())
	if kept := r.kept.Load(); kept > 0 {
		r.emit(Event{Kind: Note, Bytes: kept, Message: fmt.Sprintf("resumed: %d bytes were already on the target from an earlier run", kept)})
	}
	if cause := context.Cause(ctx); cause != nil {
		return res, cause
	}
	if len(p.conflicts) > 0 {
		sort.Strings(p.conflicts)
		sort.Strings(p.rels)
		return res, &ConflictError{Paths: p.conflicts, Rels: p.rels}
	}
	if len(res.Failed) > 0 {
		return res, fmt.Errorf("%d of %d files failed", len(res.Failed), tried)
	}
	return res, nil
}

// again sends a file that failed customs one more time, whole.
func (r *run) again(it item, why error) error {
	r.emit(Event{Kind: Warning, Path: it.rel, Message: why.Error() + "; sending it again"})
	sum, err := r.sendChunks(it)
	if err != nil {
		return err
	}
	return r.inspect(it, sum)
}

func (r *run) buffer() ([]byte, error) {
	start := time.Now()
	select {
	case buf := <-r.bufs:
		if r.comp != nil && r.comp.tuner != nil {
			r.comp.tuner.readerWaited(time.Since(start))
		}
		if buf == nil {
			buf = make([]byte, r.opt.ChunkSize)
		}
		return buf, nil
	case <-r.ctx.Done():
		return nil, context.Cause(r.ctx)
	}
}

func collect(sources []string, dest string, keepNames bool) ([]item, []string, error) {
	dest = strings.Trim(filepath.ToSlash(dest), "/")
	var items []item
	var warnings []string
	seen := map[string]string{}
	add := func(src, rel string, fi fs.FileInfo) error {
		rel = norm.NFC.String(path.Join(dest, filepath.ToSlash(rel)))
		if err := agent.ValidRel(rel); err != nil {
			return err
		}
		key := strings.ToLower(rel)
		if other, dup := seen[key]; dup {
			return fmt.Errorf("%s and %s would land on the same path, or on paths differing only by case (%q)", other, src, rel)
		}
		seen[key] = src
		items = append(items, item{src: src, rel: rel, size: uint64(fi.Size()), mtime: fi.ModTime()})
		return nil
	}
	for _, src := range sources {
		src = filepath.Clean(src)
		fi, err := os.Stat(src)
		if err != nil {
			return nil, nil, err
		}
		base := filepath.Base(src)
		if !fi.IsDir() {
			if !fi.Mode().IsRegular() {
				warnings = append(warnings, src+" is not a regular file; skipped")
				continue
			}
			if err := add(src, base, fi); err != nil {
				return nil, nil, err
			}
			continue
		}
		err = filepath.WalkDir(src, func(p string, d fs.DirEntry, err error) error {
			if err != nil {
				return err
			}
			if d.IsDir() {
				return nil
			}
			if !d.Type().IsRegular() {
				warnings = append(warnings, p+" is not a regular file; skipped")
				return nil
			}
			fi, err := d.Info()
			if err != nil {
				return err
			}
			sub, err := filepath.Rel(src, p)
			if err != nil {
				return err
			}
			if keepNames {
				sub = filepath.Join(base, sub)
			}
			return add(p, sub, fi)
		})
		if err != nil {
			return nil, nil, err
		}
	}
	return items, warnings, nil
}

func (r *run) dial(control bool) (*conn, error) {
	s, err := r.dialer.Dial(r.ctx)
	if err != nil {
		return nil, err
	}
	c := &conn{s: s, control: control}
	hello, err := as[*wire.HelloReply](c.call(&wire.Hello{
		Protocol:     wire.Protocol,
		Version:      r.opt.Version,
		Root:         r.opt.Root,
		Hash:         r.opt.Hash,
		Session:      r.session,
		Control:      control,
		Ledger:       r.opt.Ledger,
		TrashSeconds: int64(max(r.opt.Trash, 0) / time.Second),
	}, nil, nil))
	if err != nil {
		s.Close()
		return nil, err
	}
	if control && hello.Version != r.opt.Version {
		r.emit(Event{Kind: Warning, Message: fmt.Sprintf("the target runs another haulpass build (%s there, %s here): \"haulpass agent upgrade\" brings it in step", hello.Version, r.opt.Version)})
	}
	r.track(c)
	return c, nil
}

func (r *run) closeAll() {
	for {
		select {
		case c := <-r.pool:
			if r.ctx.Err() == nil {
				_, _ = c.call(&wire.Bye{}, nil, nil)
			}
			r.closeConn(c)
		default:
			return
		}
	}
}

// withConn runs fn on a pooled stream. A refusal by the agent is returned as is; a broken stream is replaced and fn tried again.
func (r *run) withConn(fn func(*conn) error) error {
	_, err := r.withConnTimed(fn)
	return err
}

// withConnTimed also reports how long the first attempt waited for a free stream.
func (r *run) withConnTimed(fn func(*conn) error) (wait time.Duration, last error) {
	start := time.Now()
	for attempt := 0; attempt < 4; attempt++ {
		if r.ctx.Err() != nil {
			if last != nil {
				return wait, last
			}
			return wait, context.Cause(r.ctx)
		}
		var c *conn
		select {
		case c = <-r.pool:
		case <-r.ctx.Done():
			if last != nil {
				return wait, last
			}
			return wait, context.Cause(r.ctx)
		}
		if attempt == 0 {
			wait = time.Since(start)
		}
		err := fn(c)
		var re *RemoteError
		if err == nil || errors.As(err, &re) {
			r.pool <- c
			return wait, err
		}
		last = err
		r.closeConn(c)
		r.replace(err, c.control)
	}
	return wait, last
}

// ship sends one data frame, again when it arrives damaged, and feeds the compression tuner.
func (r *run) ship(m proto.Message, payload []byte, raw int) (reply proto.Message, err error) {
	for attempt := 0; attempt < 3; attempt++ {
		r.limit.wait(r.ctx, len(payload))
		var wait time.Duration
		wait, err = r.withConnTimed(func(c *conn) error {
			var cerr error
			reply, cerr = c.call(m, payload, func(p *wire.Progress) {
				r.emit(Event{Kind: Customs, Path: p.Path, Bytes: p.Bytes})
			})
			return cerr
		})
		if r.comp != nil && r.comp.tuner != nil {
			r.comp.tuner.observe(wait, raw, len(payload) < raw)
		}
		if err == nil {
			r.raw.Add(uint64(raw))
			r.wired.Add(uint64(len(payload)))
		}
		if !isCode(err, wire.Code_BAD_CHECKSUM) {
			return reply, err
		}
	}
	return reply, err
}

// replace opens a stream in place of a broken one. The stream that held the root's lock is replaced by one that takes it again.
func (r *run) replace(cause error, control bool) {
	if r.ctx.Err() != nil {
		return
	}
	for _, wait := range []time.Duration{200 * time.Millisecond, time.Second, 3 * time.Second} {
		c, err := r.dial(control)
		if err == nil {
			r.pool <- c
			return
		}
		select {
		case <-time.After(wait):
		case <-r.ctx.Done():
			return
		}
	}
	if r.live.Add(-1) == 0 {
		r.cancel(fmt.Errorf("every connection to the target was lost: %w", cause))
	}
}

// planned is what the target's answer to the preflight makes of the sources.
type planned struct {
	// now can be sent at once: the target does not have them
	now []item
	// compare are listed in the target's ledger: the original is read first, and sent only when it has to be
	compare  []item
	existing map[string]*wire.Existing
	// conflicts are held back: the target has other content under the same path
	conflicts, rels []string
	// free is the room on the filesystem the files land on, which the target measured at the folder freeAt
	free   uint64
	freeAt string
}

// short says that what is to be sent does not fit.
func (p *planned) short(need, keep uint64) error {
	return fmt.Errorf("not enough space on the target: %s to send, %s free on the filesystem that holds %s, %s must stay free",
		sizeText(need), sizeText(p.free), p.freeAt, sizeText(keep))
}

func (p *planned) conflict(it item, why string) {
	p.conflicts, p.rels = append(p.conflicts, why), append(p.rels, it.rel)
}

func (r *run) preflight(items []item) (*planned, error) {
	req := &wire.Preflight{RequirePaths: r.opt.RequirePaths}
	for _, it := range items {
		req.Files = append(req.Files, &wire.FileSpec{Path: it.rel, Size: it.size})
	}
	var pre *wire.PreflightReply
	err := r.withConn(func(c *conn) error {
		var err error
		pre, err = as[*wire.PreflightReply](c.call(req, nil, nil))
		return err
	})
	if err != nil {
		return nil, err
	}
	if len(pre.MissingRequired) > 0 {
		return nil, fmt.Errorf("required paths missing on the target: %s", strings.Join(pre.MissingRequired, ", "))
	}
	p := &planned{existing: map[string]*wire.Existing{}, free: pre.FreeBytes, freeAt: pre.FreeAt}
	if p.freeAt == "" {
		// an agent from before the field measures at the root
		p.freeAt = r.opt.Root
	}
	for _, e := range pre.Existing {
		p.existing[e.Path] = e
	}
	for _, it := range items {
		e := p.existing[it.rel]
		if e == nil {
			p.now = append(p.now, it)
			continue
		}
		it.resume = e.HasPart
		switch {
		case e.CollidesWith != "":
			p.conflict(it, fmt.Sprintf("%s (differs only by case from %s)", it.rel, e.CollidesWith))
		case e.LedgerHash != nil:
			p.compare = append(p.compare, it)
		case !e.OnDisk:
			p.now = append(p.now, it)
		case r.opt.Overwrite:
			it.replace = true
			p.now = append(p.now, it)
		default:
			p.conflict(it, it.rel+" (on the target but not in the ledger)")
		}
	}
	return p, nil
}

// compare reads the originals of the files the target already lists and hands each hash to judged, from several
// goroutines at once. It reports its progress, and ends that report with an empty Comparing event.
func (r *run) compare(items []item, of int, judged func(it item, sum []byte, err error)) {
	if len(items) == 0 {
		return
	}
	var total uint64
	for _, it := range items {
		total += it.size
	}
	// several readers at once help on an SSD and hurt on a spinning disk, where they make the head jump
	workers := min(max(runtime.NumCPU(), 2), 8)
	if fsx.Rotational(items[0].src) {
		workers = 1
	}
	r.emit(Event{Kind: Note, Message: fmt.Sprintf("the target already lists %d of %d files: reading the originals here to compare them (%s) while the others are sent",
		len(items), of, sizeText(total))})
	var (
		mu    sync.Mutex
		read  uint64
		done  int
		began = time.Now()
		shown time.Time
	)
	// called with mu held
	report := func(path string, force bool) {
		if !force && time.Since(shown) < 250*time.Millisecond {
			return
		}
		shown = time.Now()
		msg := fmt.Sprintf("%d/%d files  %s of %s", done, len(items), sizeText(read), sizeText(total))
		if secs := time.Since(began).Seconds(); secs >= 1 {
			msg += fmt.Sprintf("  %s/s", sizeText(uint64(float64(read)/secs)))
		}
		r.emit(Event{Kind: Comparing, Path: path, Bytes: read, Total: total, Message: msg})
	}
	queue := make(chan item)
	var wg sync.WaitGroup
	for range workers {
		wg.Add(1)
		go func() {
			defer wg.Done()
			for it := range queue {
				sum, err := hashFileCtx(r.ctx, it.src, r.opt.Hash, func(n uint64) {
					mu.Lock()
					read += n
					report(it.rel, false)
					mu.Unlock()
				})
				mu.Lock()
				done++
				report(it.rel, done == len(items))
				mu.Unlock()
				judged(it, sum, err)
			}
		}()
	}
feed:
	for _, it := range items {
		select {
		case queue <- it:
		case <-r.ctx.Done():
			break feed
		}
	}
	close(queue)
	wg.Wait()
	r.emit(Event{Kind: Comparing})
}

// intact asks the target to read the file back. A target that cannot answer counts as intact: repair never
// replaces a file on a guess.
func (r *run) intact(it item, sum []byte) bool {
	same := true
	_ = r.withConn(func(c *conn) error {
		reply, err := as[*wire.CheckReply](c.call(&wire.Check{Path: it.rel, Hash: sum}, nil,
			func(p *wire.Progress) { r.emit(Event{Kind: Customs, Path: it.rel, Bytes: p.Bytes, Total: it.size}) }))
		if err != nil {
			if _, refused := err.(*RemoteError); refused {
				r.emit(Event{Kind: Warning, Path: it.rel, Message: "could not be checked: " + err.Error()})
				return nil
			}
			return err
		}
		same = reply.Same
		return nil
	})
	return same
}

func hashFile(name, algo string) ([]byte, error) {
	return hashFileCtx(context.Background(), name, algo, nil)
}

// hashFileCtx hashes a file, tells read how many bytes each block had, and stops when the context ends.
func hashFileCtx(ctx context.Context, name, algo string, read func(uint64)) ([]byte, error) {
	h, err := hashes.New(algo)
	if err != nil {
		return nil, err
	}
	f, err := os.Open(name)
	if err != nil {
		return nil, err
	}
	defer f.Close()
	buf := make([]byte, 1<<20)
	for {
		if err := ctx.Err(); err != nil {
			return nil, err
		}
		n, err := f.Read(buf)
		h.Write(buf[:n])
		if read != nil && n > 0 {
			read(uint64(n))
		}
		if err == io.EOF {
			return h.Sum(nil), nil
		}
		if err != nil {
			return nil, err
		}
	}
}

func sizeText(n uint64) string {
	for _, u := range []struct {
		suffix string
		mult   uint64
	}{{"TiB", 1 << 40}, {"GiB", 1 << 30}, {"MiB", 1 << 20}, {"KiB", 1 << 10}} {
		if n >= u.mult {
			return fmt.Sprintf("%.1f %s", float64(n)/float64(u.mult), u.suffix)
		}
	}
	return fmt.Sprintf("%d B", n)
}

// sendChunks reads the source once, hashing it while its chunks go out, and returns the whole-file hash.
func (r *run) sendChunks(it item) ([]byte, error) {
	f, err := os.Open(it.src)
	if err != nil {
		return nil, err
	}
	defer f.Close()
	h, _ := hashes.New(r.opt.Hash)

	var wg sync.WaitGroup
	var mu sync.Mutex
	var firstErr error
	var sent atomic.Uint64
	failed := func() bool {
		mu.Lock()
		defer mu.Unlock()
		return firstErr != nil
	}
	var state *fileState
	if r.comp != nil && int64(it.size) >= r.opt.TestAbove && !r.rawType(it.rel) {
		state = &fileState{}
	}
	var offset uint64
	for index := 0; offset < it.size && !failed(); index++ {
		buf, err := r.buffer()
		if err != nil {
			wg.Wait()
			return nil, err
		}
		want := uint64(r.opt.ChunkSize)
		if rest := it.size - offset; rest < want {
			want = rest
		}
		n, err := io.ReadFull(f, buf[:want])
		if err != nil {
			r.bufs <- buf
			wg.Wait()
			return nil, fmt.Errorf("%s changed while it was being read: %w", it.src, err)
		}
		h.Write(buf[:n])
		var packed []byte
		first := state != nil && index == 0
		if first {
			var worth bool
			packed, worth = r.comp.pack(buf[:n])
			state.note(worth)
		}
		wg.Add(1)
		go func(off uint64, data []byte) {
			defer wg.Done()
			defer func() { r.bufs <- buf }()
			if state != nil && !first && state.try(index) {
				var worth bool
				packed, worth = r.comp.pack(data)
				state.note(worth)
			}
			defer r.comp.release(packed)
			err := r.sendChunk(it, off, data, packed)
			if err != nil {
				mu.Lock()
				if firstErr == nil {
					firstErr = err
				}
				mu.Unlock()
				return
			}
			r.emit(Event{Kind: Hauling, Path: it.rel, Bytes: sent.Add(uint64(len(data))), Total: it.size})
		}(offset, buf[:n])
		offset += uint64(n)
	}
	wg.Wait()
	if firstErr != nil {
		return nil, firstErr
	}
	var one [1]byte
	if n, _ := f.Read(one[:]); n != 0 {
		return nil, fmt.Errorf("%s grew while it was being read", it.src)
	}
	if fi, err := f.Stat(); err != nil || !fi.ModTime().Equal(it.mtime) {
		return nil, fmt.Errorf("%s changed while it was being read", it.src)
	}
	return h.Sum(nil), nil
}

func (r *run) sendChunk(it item, off uint64, data, packed []byte) error {
	m := &wire.Chunk{Path: it.rel, Offset: off, Checksum: xxh3.Hash(data), FileSize: it.size}
	if it.resume {
		var have bool
		err := r.withConn(func(c *conn) error {
			reply, err := as[*wire.HaveReply](c.call(&wire.Have{Path: it.rel, Offset: off, Length: uint32(len(data)), Checksum: m.Checksum}, nil, nil))
			if err == nil {
				have = reply.Have
			}
			return err
		})
		if err != nil {
			return err
		}
		if have {
			r.kept.Add(uint64(len(data)))
			return nil
		}
	}
	payload := data
	if packed != nil {
		m.Flags, m.RawLen, payload = wire.FlagCompressed, uint32(len(data)), packed
	}
	_, err := r.ship(m, payload, len(data))
	return err
}

func (r *run) inspect(it item, sum []byte) error {
	return r.withConn(func(c *conn) error {
		fr, err := as[*wire.InspectReply](c.call(&wire.Inspect{Path: it.rel, Size: it.size, Hash: sum, MtimeNs: it.mtime.UnixNano()}, nil,
			func(p *wire.Progress) { r.emit(Event{Kind: Customs, Path: it.rel, Bytes: p.Bytes, Total: it.size}) }))
		if err != nil {
			return err
		}
		if fr.Stamped {
			return nil
		}
		if len(fr.SameContent) > 0 {
			r.emit(Event{Kind: Warning, Path: it.rel, Message: "same content already on the target as " + strings.Join(fr.SameContent, ", ")})
		}
		sr, err := as[*wire.StampReply](c.call(&wire.Stamp{Path: it.rel, Overwrite: it.replace}, nil, nil))
		if err == nil {
			r.replaced(it, sr.Trashed)
		}
		return err
	})
}

func (r *run) replaced(it item, trashed string) {
	switch {
	case !it.replace:
	case trashed == "":
		r.emit(Event{Kind: Note, Path: it.rel, Message: "replaced"})
	default:
		r.emit(Event{Kind: Note, Path: it.rel, Message: "replaced; the old copy is kept at " + trashed})
	}
}

func (r *run) abort(it item) {
	_ = r.withConn(func(c *conn) error {
		_, err := c.call(&wire.Abort{Path: it.rel}, nil, nil)
		return err
	})
}

// limiter spaces frames out so the bytes sent per second stay under rate. Frames are whole chunks, so the pace
// is right on average and coarse within a second.
type limiter struct {
	mu   sync.Mutex
	rate float64
	next time.Time
}

func (l *limiter) wait(ctx context.Context, n int) {
	if l.rate <= 0 || n == 0 {
		return
	}
	l.mu.Lock()
	now := time.Now()
	if l.next.Before(now) {
		l.next = now
	}
	pause := l.next.Sub(now)
	l.next = l.next.Add(time.Duration(float64(n) / l.rate * float64(time.Second)))
	l.mu.Unlock()
	if pause > 0 {
		select {
		case <-time.After(pause):
		case <-ctx.Done():
		}
	}
}

// Original is a local file as a haul would place it on the target, with its hash.
type Original struct {
	Src, Rel string
	Size     uint64
	Sum      []byte
}

// Manifest maps sources to their paths below dest, exactly as Haul would, and hashes each file.
func Manifest(ctx context.Context, sources []string, dest, hash string, each func(Original)) ([]Original, error) {
	if _, err := hashes.New(hash); err != nil {
		return nil, err
	}
	items, _, err := collect(sources, dest, false)
	if err != nil {
		return nil, err
	}
	out := make([]Original, len(items))
	var (
		mu    sync.Mutex
		first error
		wg    sync.WaitGroup
		queue = make(chan int)
	)
	for range min(max(runtime.NumCPU(), 2), 8) {
		wg.Add(1)
		go func() {
			defer wg.Done()
			for i := range queue {
				it := items[i]
				sum, err := hashFile(it.src, hash)
				mu.Lock()
				switch {
				case err != nil && first == nil:
					first = err
				case err == nil:
					out[i] = Original{Src: it.src, Rel: it.rel, Size: it.size, Sum: sum}
					if each != nil {
						each(out[i])
					}
				}
				mu.Unlock()
			}
		}()
	}
	for i := range items {
		mu.Lock()
		stop := first != nil
		mu.Unlock()
		if stop || ctx.Err() != nil {
			break
		}
		queue <- i
	}
	close(queue)
	wg.Wait()
	if first == nil {
		first = ctx.Err()
	}
	if first != nil {
		return nil, first
	}
	return out, nil
}
