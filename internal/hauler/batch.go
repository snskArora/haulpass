package hauler

import (
	"fmt"
	"io"
	"os"
	"strings"

	"github.com/zeebo/xxh3"

	"github.com/snskArora/haulpass/internal/hashes"
	"github.com/snskArora/haulpass/internal/wire"
)

const maxBatchFiles = 1024

type batch struct {
	items []item
	sums  [][]byte
	data  []byte
}

// readBatch reads a group of small files into buf, hashing each as it is read. A file that cannot be read is recorded as failed and left out.
func (r *run) readBatch(group []item, buf []byte, record func(item, error)) *batch {
	b := &batch{}
	off := 0
	for _, it := range group {
		sum, err := readSmall(it, buf[off:off+int(it.size)], r.opt.Hash)
		if err != nil {
			record(it, err)
			continue
		}
		b.items = append(b.items, it)
		b.sums = append(b.sums, sum)
		off += int(it.size)
	}
	b.data = buf[:off]
	return b
}

func readSmall(it item, dst []byte, algo string) ([]byte, error) {
	f, err := os.Open(it.src)
	if err != nil {
		return nil, err
	}
	defer f.Close()
	if _, err := io.ReadFull(f, dst); err != nil {
		return nil, fmt.Errorf("%s changed while it was being read: %w", it.src, err)
	}
	var one [1]byte
	if n, _ := f.Read(one[:]); n != 0 {
		return nil, fmt.Errorf("%s grew while it was being read", it.src)
	}
	if fi, err := f.Stat(); err != nil || !fi.ModTime().Equal(it.mtime) {
		return nil, fmt.Errorf("%s changed while it was being read", it.src)
	}
	h, _ := hashes.New(algo)
	h.Write(dst)
	return h.Sum(nil), nil
}

// haulBatch sends the batch as one frame. Files that fail customs on the target are sent again on their own.
func (r *run) haulBatch(b *batch, record func(item, error)) {
	if len(b.items) == 0 {
		return
	}
	m := &wire.Batch{Checksum: xxh3.Hash(b.data)}
	for i, it := range b.items {
		m.Files = append(m.Files, &wire.BatchFile{Path: it.rel, Size: it.size, Hash: b.sums[i], MtimeNs: it.mtime.UnixNano(), Overwrite: it.replace})
	}
	payload := b.data
	var packed []byte
	worth := false
	for _, it := range b.items {
		// a batch made only of compressed types is not worth a test
		if !r.rawType(it.rel) {
			packed, worth = r.comp.pack(b.data)
			break
		}
	}
	if worth {
		m.Flags, m.RawLen, payload = wire.FlagCompressed, uint32(len(b.data)), packed
	}
	reply, err := as[*wire.BatchReply](r.ship(m, payload, len(b.data)))
	r.comp.release(packed)
	if err != nil {
		for _, it := range b.items {
			record(it, err)
		}
		return
	}
	results := map[string]*wire.BatchResult{}
	for _, res := range reply.Results {
		results[res.Path] = res
	}
	for _, it := range b.items {
		res := results[it.rel]
		switch {
		case res == nil:
			record(it, fmt.Errorf("the target did not answer for %s", it.rel))
		case res.Status == nil || res.Status.Code == wire.Code_OK:
			if len(res.SameContent) > 0 {
				r.emit(Event{Kind: Warning, Path: it.rel, Message: "same content already on the target as " + strings.Join(res.SameContent, ", ")})
			}
			r.replaced(it, res.Trashed)
			record(it, nil)
		case res.Status.Code == wire.Code_HASH_MISMATCH:
			record(it, r.again(it, &RemoteError{Code: res.Status.Code, Message: res.Status.Message}))
		default:
			record(it, &RemoteError{Code: res.Status.Code, Message: res.Status.Message})
		}
	}
}
