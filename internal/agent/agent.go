// Package agent is the receiving side: it writes hauled chunks, sends each finished file through customs, and stamps those that pass into the ledger.
package agent

import (
	"bytes"
	"context"
	"errors"
	"fmt"
	"io"
	"io/fs"
	"net"
	"os"
	"path"
	"path/filepath"
	"sort"
	"strings"
	"time"

	"github.com/klauspost/compress/zstd"
	"github.com/zeebo/xxh3"
	"google.golang.org/protobuf/proto"

	"github.com/snskArora/haulpass/internal/customs"
	"github.com/snskArora/haulpass/internal/fsx"
	"github.com/snskArora/haulpass/internal/hashes"
	"github.com/snskArora/haulpass/internal/ledger"
	"github.com/snskArora/haulpass/internal/transport"
	"github.com/snskArora/haulpass/internal/wire"
)

type Options struct {
	Version string
	// BeforeInspect runs on the part file just before it is read back. Tests use it to damage the file.
	BeforeInspect func(part string)
}

type state struct {
	opt      Options
	rw       io.ReadWriter
	root     string
	algo     string
	ledger   *ledger.Ledger
	lock     *os.File
	browse   bool
	verified map[string][]byte
	dec      *zstd.Decoder
	raw      []byte
	trashFor time.Duration
}

// Serve answers requests on rw until it closes.
func Serve(rw io.ReadWriter, opt Options) error {
	s := &state{opt: opt, rw: rw, verified: map[string][]byte{}}
	defer func() {
		if s.lock != nil {
			s.lock.Close()
		}
	}()
	var buf []byte
	for {
		m, payload, err := wire.Read(rw, &buf)
		if err == io.EOF {
			return nil
		}
		if err != nil {
			return err
		}
		reply := s.handle(m, payload)
		if err := wire.Write(rw, reply, nil); err != nil {
			return err
		}
	}
}

func st(code wire.Code, err error) *wire.Status {
	return &wire.Status{Code: code, Message: err.Error()}
}

func fail(err error) *wire.Status {
	if errors.Is(err, fs.ErrExist) {
		return st(wire.Code_EXISTS, err)
	}
	return st(wire.Code_ERROR, err)
}

func (s *state) handle(m proto.Message, payload []byte) proto.Message {
	if _, ok := m.(*wire.Hello); !ok && s.root == "" {
		return &wire.HelloReply{Status: st(wire.Code_ERROR, errors.New("hello expected first"))}
	}
	if s.browse {
		switch m := m.(type) {
		case *wire.List:
			return s.list(m)
		case *wire.Bye:
			return &wire.ByeReply{}
		}
		return &wire.ListReply{Status: st(wire.Code_ERROR, fmt.Errorf("a browse stream cannot carry %T", m))}
	}
	switch m := m.(type) {
	case *wire.Hello:
		return s.hello(m)
	case *wire.List:
		return s.list(m)
	case *wire.Preflight:
		return s.preflight(m)
	case *wire.Chunk:
		return &wire.ChunkReply{Status: s.chunk(m, payload)}
	case *wire.Inspect:
		return s.inspect(m)
	case *wire.Stamp:
		trashed, bad := s.stamp(m)
		return &wire.StampReply{Status: bad, Trashed: trashed}
	case *wire.Have:
		return s.have(m)
	case *wire.Check:
		return s.check(m)
	case *wire.Abort:
		return &wire.AbortReply{Status: s.abort(m)}
	case *wire.Batch:
		return s.batch(m, payload)
	case *wire.Bye:
		if s.lock != nil {
			// the session that holds the root tidies the ledger once, after every replacement of the haul
			if s.ledger != nil {
				_ = s.ledger.Compact()
			}
			s.lock.Close()
			s.lock = nil
		}
		return &wire.ByeReply{}
	}
	return &wire.HelloReply{Status: st(wire.Code_ERROR, fmt.Errorf("unexpected message %T", m))}
}

func (s *state) hello(m *wire.Hello) *wire.HelloReply {
	r := &wire.HelloReply{Protocol: wire.Protocol, Version: s.opt.Version}
	if m.Protocol != wire.Protocol {
		r.Status = st(wire.Code_ERROR, fmt.Errorf("protocol %d, agent speaks %d", m.Protocol, wire.Protocol))
		return r
	}
	if _, err := hashes.New(m.Hash); err != nil {
		r.Status = st(wire.Code_ERROR, err)
		return r
	}
	if !filepath.IsAbs(m.Root) {
		r.Status = st(wire.Code_BAD_PATH, fmt.Errorf("root %q is not absolute", m.Root))
		return r
	}
	root, err := filepath.EvalSymlinks(m.Root)
	if err == nil {
		var fi os.FileInfo
		if fi, err = os.Stat(root); err == nil && !fi.IsDir() {
			err = fmt.Errorf("root %q is not a directory", m.Root)
		}
	}
	if err != nil {
		r.Status = st(wire.Code_BAD_PATH, err)
		return r
	}
	name := m.Ledger
	if name == "" {
		name = ledger.DefaultName(hashes.Name(m.Hash))
	}
	if strings.ContainsAny(name, "/\\") {
		r.Status = st(wire.Code_BAD_PATH, fmt.Errorf("ledger name %q must not contain a path", name))
		return r
	}
	if other := ledger.Other(root, name); other != "" {
		r.Status = st(wire.Code_ERROR, ledger.Mismatch(name, other))
		return r
	}
	if m.Browse {
		// read-only: the ledger is opened without creating the state folder
		if s.ledger, err = ledger.Open(filepath.Join(root, name), ""); err != nil {
			r.Status = st(wire.Code_ERROR, err)
			return r
		}
		s.root, s.algo, s.browse = root, hashes.Name(m.Hash), true
		return r
	}
	if err := s.session(root, m.Session, m.Control); err != nil {
		code := wire.Code_ERROR
		if errors.Is(err, fsx.ErrLocked) {
			code = wire.Code_LOCKED
		}
		r.Status = st(code, err)
		return r
	}
	if s.ledger, err = ledger.Open(filepath.Join(root, name), filepath.Join(root, StateDir, "ledger.lock")); err != nil {
		r.Status = st(wire.Code_ERROR, err)
		return r
	}
	s.root, s.algo = root, hashes.Name(m.Hash)
	s.trashFor = time.Duration(m.TrashSeconds) * time.Second
	if m.Control && s.trashFor > 0 {
		purgeTrash(root, s.trashFor, time.Now())
	}
	return r
}

// session makes the control connection take the root's lock; data connections must carry the same session id.
func (s *state) session(root, id string, control bool) error {
	if id == "" || strings.ContainsAny(id, "\n ") {
		return errors.New("missing session id")
	}
	dir := filepath.Join(root, StateDir)
	lockPath := filepath.Join(dir, "lock")
	if !control {
		b, err := os.ReadFile(lockPath)
		if err != nil || strings.TrimSpace(string(b)) != id {
			return fmt.Errorf("another transfer holds this root: %w", fsx.ErrLocked)
		}
		return nil
	}
	if err := os.MkdirAll(dir, 0o755); err != nil {
		return err
	}
	f, err := os.OpenFile(lockPath, os.O_RDWR|os.O_CREATE, 0o644)
	if err != nil {
		return err
	}
	if err := fsx.Lock(f, false); err != nil {
		b, _ := os.ReadFile(lockPath)
		f.Close()
		if strings.HasPrefix(string(b), "migrate ") {
			return fmt.Errorf("a ledger migration is running on this root; \"haulpass ledger migrate --new-hash ...\" follows it, with --stop it stops: %w", err)
		}
		return fmt.Errorf("another transfer holds this root: %w", err)
	}
	if err := f.Truncate(0); err == nil {
		_, err = f.WriteAt([]byte(id+"\n"), 0)
	}
	if err != nil {
		f.Close()
		return err
	}
	s.lock = f
	return nil
}

// tests replace these to stand in for several filesystems
var (
	freeBytes = fsx.FreeBytes
	deviceOf  = fsx.Device
)

// room is the free space where files going into dirs land, and the folder it was measured at. A folder that does
// not exist yet is measured at the deepest one above it that does, never above the root: a root can hold mounts,
// and it is the filesystem under the destination that has to have the room. When the folders are on several
// filesystems the tightest one is reported.
func room(root string, dirs []string) (free uint64, at string, err error) {
	spots := map[string]bool{}
	for _, dir := range dirs {
		spots[fsx.Landing(root, dir)] = true
	}
	if len(spots) == 0 {
		spots[root] = true
	}
	names := make([]string, 0, len(spots))
	for spot := range spots {
		names = append(names, spot)
	}
	// a folder sorts before the folders in it, so each filesystem is measured at its shallowest spot
	sort.Strings(names)
	seen := map[uint64]bool{}
	for _, spot := range names {
		if dev, ok := deviceOf(spot); ok {
			if seen[dev] {
				continue
			}
			seen[dev] = true
		}
		n, err := freeBytes(spot)
		if err != nil {
			return 0, "", err
		}
		if at == "" || n < free {
			free, at = n, spot
		}
	}
	return free, at, nil
}

func (s *state) preflight(m *wire.Preflight) *wire.PreflightReply {
	r := &wire.PreflightReply{}
	for _, p := range m.RequirePaths {
		full := p
		if !filepath.IsAbs(p) {
			full = filepath.Join(s.root, filepath.FromSlash(p))
		}
		if _, err := os.Stat(full); err != nil {
			r.MissingRequired = append(r.MissingRequired, p)
		}
	}
	if err := s.ledger.Refresh(); err != nil {
		r.Status = fail(err)
		return r
	}
	listings := map[string][]string{}
	for _, f := range m.Files {
		full, err := resolve(s.root, f.Path)
		if err != nil {
			r.Status = st(wire.Code_BAD_PATH, err)
			return r
		}
		e := &wire.Existing{Path: f.Path}
		if _, err := os.Lstat(full); err == nil {
			e.OnDisk = true
		}
		if sum, ok := s.ledger.Hash(f.Path); ok {
			e.LedgerHash = sum
		}
		dir, base := filepath.Dir(full), filepath.Base(full)
		names, seen := listings[dir]
		if !seen {
			if ents, err := os.ReadDir(dir); err == nil {
				for _, ent := range ents {
					names = append(names, ent.Name())
				}
			}
			listings[dir] = names
		}
		for _, n := range names {
			if n != base && strings.EqualFold(n, base) {
				e.CollidesWith = n
				break
			}
		}
		if _, err := os.Lstat(partPath(full)); err == nil {
			e.HasPart = true
		}
		if e.OnDisk || e.LedgerHash != nil || e.CollidesWith != "" || e.HasPart {
			r.Existing = append(r.Existing, e)
		}
	}
	dirs := make([]string, 0, len(listings))
	for dir := range listings {
		dirs = append(dirs, dir)
	}
	free, at, err := room(s.root, dirs)
	if err != nil {
		r.Status = fail(err)
		return r
	}
	r.FreeBytes, r.FreeAt = free, at
	return r
}

// unpack returns the raw bytes of a payload, decompressing it when flagged, after checking them against the sender's checksum.
func (s *state) unpack(flags, rawLen uint32, checksum uint64, payload []byte) ([]byte, *wire.Status) {
	if flags&wire.FlagCompressed != 0 {
		if rawLen > wire.MaxPayload {
			return nil, st(wire.Code_ERROR, errors.New("declared size above the payload limit"))
		}
		if s.dec == nil {
			dec, err := zstd.NewReader(nil, zstd.WithDecoderConcurrency(1), zstd.WithDecoderMaxMemory(wire.MaxPayload))
			if err != nil {
				return nil, fail(err)
			}
			s.dec = dec
		}
		out, err := s.dec.DecodeAll(payload, s.raw[:0])
		if err != nil {
			return nil, st(wire.Code_BAD_CHECKSUM, fmt.Errorf("payload does not decompress: %w", err))
		}
		s.raw = out
		if uint32(len(out)) != rawLen {
			return nil, st(wire.Code_BAD_CHECKSUM, errors.New("payload decompressed to the wrong size"))
		}
		payload = out
	}
	if xxh3.Hash(payload) != checksum {
		return nil, st(wire.Code_BAD_CHECKSUM, errors.New("payload arrived damaged"))
	}
	return payload, nil
}

func (s *state) chunk(m *wire.Chunk, payload []byte) *wire.Status {
	payload, bad := s.unpack(m.Flags, m.RawLen, m.Checksum, payload)
	if bad != nil {
		return bad
	}
	if m.Offset+uint64(len(payload)) > m.FileSize {
		return st(wire.Code_ERROR, fmt.Errorf("chunk at %d runs past the end of %s", m.Offset, m.Path))
	}
	full, err := resolve(s.root, m.Path)
	if err != nil {
		return st(wire.Code_BAD_PATH, err)
	}
	if err := os.MkdirAll(filepath.Dir(full), 0o755); err != nil {
		return fail(err)
	}
	f, err := os.OpenFile(partPath(full), os.O_WRONLY|os.O_CREATE, 0o644)
	if err != nil {
		return fail(err)
	}
	_, err = f.WriteAt(payload, int64(m.Offset))
	if cerr := f.Close(); err == nil {
		err = cerr
	}
	if err != nil {
		return fail(err)
	}
	return nil
}

func (s *state) inspect(m *wire.Inspect) *wire.InspectReply {
	r := &wire.InspectReply{}
	full, err := resolve(s.root, m.Path)
	if err != nil {
		r.Status = st(wire.Code_BAD_PATH, err)
		return r
	}
	if err := s.ledger.Refresh(); err != nil {
		r.Status = fail(err)
		return r
	}
	part := partPath(full)
	if _, err := os.Lstat(part); errors.Is(err, fs.ErrNotExist) {
		// asked again after the answer to an earlier stamp was lost on the way back
		if sum, ok := s.ledger.Hash(m.Path); ok && bytes.Equal(sum, m.Hash) {
			if _, err := os.Lstat(full); err == nil {
				r.Stamped = true
				return r
			}
		}
	}
	if err := os.MkdirAll(filepath.Dir(full), 0o755); err != nil {
		r.Status = fail(err)
		return r
	}
	f, err := os.OpenFile(part, os.O_RDWR|os.O_CREATE, 0o644)
	if err != nil {
		r.Status = fail(err)
		return r
	}
	defer f.Close()
	fi, err := f.Stat()
	if err == nil && uint64(fi.Size()) > m.Size {
		// a part left by an earlier, longer version of the file; the hash check decides whether the rest is right
		if err = f.Truncate(int64(m.Size)); err == nil {
			fi, err = f.Stat()
		}
	}
	if err == nil && uint64(fi.Size()) != m.Size {
		err = fmt.Errorf("%s is %d bytes on the target, expected %d", m.Path, fi.Size(), m.Size)
	}
	if err == nil {
		err = f.Sync()
	}
	if err != nil {
		r.Status = fail(err)
		return r
	}
	if s.opt.BeforeInspect != nil {
		s.opt.BeforeInspect(part)
	}
	officer := customs.Officer{Hash: s.algo, Report: func(done uint64) error {
		return wire.Write(s.rw, &wire.Progress{Path: m.Path, Bytes: done}, nil)
	}}
	sum, err := officer.Inspect(f)
	if err != nil {
		r.Status = fail(err)
		return r
	}
	r.ActualHash = sum
	if !customs.Pass(m.Hash, sum) {
		os.Remove(part)
		r.Status = st(wire.Code_HASH_MISMATCH, fmt.Errorf("%s read back from the target does not match the original", m.Path))
		return r
	}
	if err := f.Chmod(0o644); err == nil && m.MtimeNs != 0 {
		t := time.Unix(0, m.MtimeNs)
		err = os.Chtimes(part, t, t)
	}
	if err != nil {
		r.Status = fail(err)
		return r
	}
	s.verified[m.Path] = sum
	for _, p := range s.ledger.Paths(sum) {
		if p != m.Path {
			r.SameContent = append(r.SameContent, p)
		}
	}
	return r
}

// stamping is one file on its way from "passed customs" to "in place and in the ledger".
type stamping struct {
	path, full string
	sum, prev  []byte
	had        bool
	trashed    string
}

// prepare checks that the file may be stamped and moves a file it replaces to the trash. It writes nothing else.
func (s *state) prepare(m *wire.Stamp) (*stamping, *wire.Status) {
	sum, ok := s.verified[m.Path]
	if !ok {
		return nil, st(wire.Code_ERROR, fmt.Errorf("%s has not passed customs on this connection", m.Path))
	}
	full, err := resolve(s.root, m.Path)
	if err != nil {
		return nil, st(wire.Code_BAD_PATH, err)
	}
	if err := s.ledger.Refresh(); err != nil {
		return nil, fail(err)
	}
	p := &stamping{path: m.Path, full: full, sum: sum}
	p.prev, p.had = s.ledger.Hash(m.Path)
	fi, lerr := os.Lstat(full)
	switch {
	case lerr == nil && fi.IsDir():
		return nil, st(wire.Code_EXISTS, fmt.Errorf("%s is a folder on the target", m.Path))
	case lerr == nil && !m.Overwrite:
		return nil, st(wire.Code_EXISTS, fmt.Errorf("%s already exists on the target", m.Path))
	case p.had && !bytes.Equal(p.prev, sum) && !m.Overwrite:
		return nil, st(wire.Code_EXISTS, fmt.Errorf("the ledger already lists %s with different content", m.Path))
	}
	if lerr == nil {
		if p.trashed, err = s.trash(full, m.Path); err != nil {
			return nil, fail(err)
		}
	}
	return p, nil
}

// undo puts a trashed file back after a stamp that did not go through.
func (s *state) undo(p *stamping) {
	if p.trashed != "" && os.Rename(filepath.Join(s.root, filepath.FromSlash(p.trashed)), p.full) == nil {
		p.trashed = ""
	}
}

// record writes the ledger line, unless the ledger already holds exactly this one.
func (s *state) record(p *stamping) (wrote bool, err error) {
	switch {
	case p.had && bytes.Equal(p.prev, p.sum):
		return false, nil
	case p.had:
		return true, s.ledger.Replace(p.path, p.sum)
	}
	return true, s.ledger.Append(p.path, p.sum)
}

// place renames the part file into place. If that fails, the ledger line written for it is taken back.
func (s *state) place(p *stamping, wrote bool) *wire.Status {
	err := fsx.RenameNoReplace(partPath(p.full), p.full)
	if err == nil {
		delete(s.verified, p.path)
		return nil
	}
	if wrote && p.had {
		_ = s.ledger.Replace(p.path, p.prev)
	} else if wrote {
		_ = s.ledger.Remove(p.path)
	}
	s.undo(p)
	if errors.Is(err, fs.ErrExist) {
		return st(wire.Code_EXISTS, fmt.Errorf("%s already exists on the target", p.path))
	}
	return fail(err)
}

// stamp records a file that passed customs and puts it in place. The ledger line is written first: if the agent
// dies between the two steps, the ledger names a file that is missing, which a check reports and the next run
// completes. The other order would leave a file the ledger does not know, which nothing would ever notice.
func (s *state) stamp(m *wire.Stamp) (trashed string, bad *wire.Status) {
	p, bad := s.prepare(m)
	if bad != nil {
		return "", bad
	}
	wrote, err := s.record(p)
	if err != nil {
		s.undo(p)
		return p.trashed, fail(err)
	}
	if bad := s.place(p, wrote); bad != nil {
		return p.trashed, bad
	}
	if err := fsx.SyncDir(filepath.Dir(p.full)); err != nil {
		return p.trashed, fail(err)
	}
	return p.trashed, nil
}

// have answers whether a stretch of a part file left by an earlier run already holds the right bytes.
func (s *state) have(m *wire.Have) *wire.HaveReply {
	r := &wire.HaveReply{}
	if m.Length > wire.MaxPayload {
		r.Status = st(wire.Code_ERROR, errors.New("stretch above the payload limit"))
		return r
	}
	full, err := resolve(s.root, m.Path)
	if err != nil {
		r.Status = st(wire.Code_BAD_PATH, err)
		return r
	}
	f, err := os.Open(partPath(full))
	if err != nil {
		return r
	}
	defer f.Close()
	if cap(s.raw) < int(m.Length) {
		s.raw = make([]byte, m.Length)
	}
	buf := s.raw[:m.Length]
	if n, _ := f.ReadAt(buf, int64(m.Offset)); n == len(buf) {
		r.Have = xxh3.Hash(buf) == m.Checksum
	}
	return r
}

// batch takes several small files in one frame; each still goes through customs and gets its own stamp.
func (s *state) batch(m *wire.Batch, payload []byte) *wire.BatchReply {
	r := &wire.BatchReply{}
	data, bad := s.unpack(m.Flags, m.RawLen, m.Checksum, payload)
	if bad != nil {
		r.Status = bad
		return r
	}
	var total uint64
	for _, f := range m.Files {
		if f.Size > uint64(len(data))-total {
			total = ^uint64(0)
			break
		}
		total += f.Size
	}
	if total != uint64(len(data)) {
		r.Status = st(wire.Code_ERROR, errors.New("batch sizes do not add up to its payload"))
		return r
	}
	if err := s.ledger.Refresh(); err != nil {
		r.Status = fail(err)
		return r
	}
	var off uint64
	var queue []queued
	dirs := map[string]bool{}
	seen := map[string]bool{}
	for _, f := range m.Files {
		content := data[off : off+f.Size]
		off += f.Size
		res := &wire.BatchResult{Path: f.Path}
		r.Results = append(r.Results, res)
		if seen[f.Path] {
			res.Status = st(wire.Code_ERROR, fmt.Errorf("%s appears twice in one batch", f.Path))
			continue
		}
		seen[f.Path] = true
		full, err := resolve(s.root, f.Path)
		if err != nil {
			res.Status = st(wire.Code_BAD_PATH, err)
			continue
		}
		// already stamped by an earlier try of this batch, unless the sender means to replace what is there
		if sum, ok := s.ledger.Hash(f.Path); ok && bytes.Equal(sum, f.Hash) && !f.Overwrite {
			if _, err := os.Lstat(full); err == nil {
				continue
			}
		}
		if err := os.MkdirAll(filepath.Dir(full), 0o755); err == nil {
			err = os.WriteFile(partPath(full), content, 0o644)
		}
		if err != nil {
			res.Status = fail(err)
			continue
		}
		ir := s.inspect(&wire.Inspect{Path: f.Path, Size: f.Size, Hash: f.Hash, MtimeNs: f.MtimeNs})
		if ir.Status != nil {
			res.Status = ir.Status
			continue
		}
		res.SameContent = ir.SameContent
		p, bad := s.prepare(&wire.Stamp{Path: f.Path, Overwrite: f.Overwrite})
		if bad != nil {
			os.Remove(partPath(full))
			res.Status = bad
			continue
		}
		if p.had {
			// a line to replace or to keep: rare, done one by one
			wrote, err := s.record(p)
			if err != nil {
				s.undo(p)
				res.Status = fail(err)
			} else {
				res.Status = s.place(p, wrote)
			}
			res.Trashed = p.trashed
			if res.Status != nil {
				os.Remove(partPath(full))
			} else {
				dirs[filepath.Dir(full)] = true
			}
			continue
		}
		queue = append(queue, queued{p, res})
	}
	// the new lines of the whole batch go to the ledger in one write, then the files go into place
	if len(queue) > 0 {
		entries := make([]ledger.Entry, len(queue))
		for i, q := range queue {
			entries[i] = ledger.Entry{Path: q.p.path, Sum: q.p.sum}
		}
		err := s.ledger.AppendMany(entries)
		for _, q := range queue {
			if err != nil {
				s.undo(q.p)
				q.res.Status = fail(err)
			} else {
				q.res.Status = s.place(q.p, true)
			}
			q.res.Trashed = q.p.trashed
			if q.res.Status != nil {
				os.Remove(partPath(q.p.full))
			} else {
				dirs[filepath.Dir(q.p.full)] = true
			}
		}
	}
	for dir := range dirs {
		if err := fsx.SyncDir(dir); err != nil && r.Status == nil {
			r.Status = fail(err)
		}
	}
	return r
}

type queued struct {
	p   *stamping
	res *wire.BatchResult
}

func (s *state) abort(m *wire.Abort) *wire.Status {
	full, err := resolve(s.root, m.Path)
	if err != nil {
		return st(wire.Code_BAD_PATH, err)
	}
	delete(s.verified, m.Path)
	if err := os.Remove(partPath(full)); err != nil && !errors.Is(err, fs.ErrNotExist) {
		return fail(err)
	}
	return nil
}

// Local serves each stream with an agent in this process. It is the transport for a target on the same machine, and for tests.
type Local struct{ Options Options }

func (l Local) Dial(ctx context.Context) (transport.Stream, error) {
	client, server := net.Pipe()
	go func() {
		defer server.Close()
		_ = Serve(server, l.Options)
	}()
	return client, nil
}

// list reads one folder below the root for the browser. Haulpass's own files are left out.
func (s *state) list(m *wire.List) *wire.ListReply {
	r := &wire.ListReply{}
	rel := strings.Trim(m.Path, "/")
	dir := s.root
	if rel != "" {
		var err error
		if dir, err = resolve(s.root, rel); err != nil {
			r.Status = st(wire.Code_BAD_PATH, err)
			return r
		}
	}
	ents, err := os.ReadDir(dir)
	if err != nil {
		r.Status = fail(err)
		return r
	}
	_ = s.ledger.Refresh()
	for _, e := range ents {
		name := e.Name()
		if name == StateDir || strings.HasSuffix(name, partSuffix) || strings.HasPrefix(name, ".haulpass") || (rel == "" && strings.HasPrefix(name, ".manifest.")) {
			continue
		}
		fi, err := e.Info()
		if err != nil {
			continue
		}
		if fi.Mode()&fs.ModeSymlink != 0 {
			if t, err := os.Stat(filepath.Join(dir, name)); err == nil {
				fi = t
			}
		}
		ent := &wire.ListEntry{Name: name, Dir: fi.IsDir()}
		if fi.Mode().IsRegular() {
			ent.Size = uint64(fi.Size())
			_, ent.Stamped = s.ledger.Hash(path.Join(rel, name))
		} else if !fi.IsDir() {
			continue
		}
		r.Entries = append(r.Entries, ent)
	}
	return r
}

// check reads a stamped file back from the disk and says whether it still has the hash the sender expects.
func (s *state) check(m *wire.Check) *wire.CheckReply {
	r := &wire.CheckReply{}
	full, err := resolve(s.root, m.Path)
	if err != nil {
		r.Status = st(wire.Code_BAD_PATH, err)
		return r
	}
	f, err := os.Open(full)
	if errors.Is(err, fs.ErrNotExist) {
		return r
	}
	if err != nil {
		r.Status = fail(err)
		return r
	}
	defer f.Close()
	sum, err := customs.Officer{Hash: s.algo, Report: func(n uint64) error {
		return wire.Write(s.rw, &wire.Progress{Path: m.Path, Bytes: n}, nil)
	}}.Inspect(f)
	if err != nil {
		// a file that cannot be read is as good as damaged: the sender replaces it
		return r
	}
	r.Same = bytes.Equal(sum, m.Hash)
	return r
}
