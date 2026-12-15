// Package customs is the check every hauled file must pass before it is stamped into the ledger.
package customs

import (
	"bytes"
	"io"
	"os"
	"time"

	"github.com/snskArora/haulpass/internal/fsx"
	"github.com/snskArora/haulpass/internal/hashes"
)

// Officer inspects files: it reads them back from the disk and hashes what is really there.
type Officer struct {
	Hash string
	// Report, when set, is called a few times a second with the bytes inspected so far.
	Report func(done uint64) error
}

// Inspect drops the file from the page cache, reads all of it and returns its hash.
func (o Officer) Inspect(f *os.File) ([]byte, error) {
	h, err := hashes.New(o.Hash)
	if err != nil {
		return nil, err
	}
	fsx.DropCache(f)
	buf := make([]byte, 1<<20)
	var done uint64
	last := time.Now()
	for {
		n, err := f.ReadAt(buf, int64(done))
		h.Write(buf[:n])
		done += uint64(n)
		if err == io.EOF {
			return h.Sum(nil), nil
		}
		if err != nil {
			return nil, err
		}
		if o.Report != nil && time.Since(last) > 250*time.Millisecond {
			last = time.Now()
			if err := o.Report(done); err != nil {
				return nil, err
			}
		}
	}
}

// Pass reports whether what the officer found is what the sender declared.
func Pass(declared, found []byte) bool {
	return len(declared) > 0 && bytes.Equal(declared, found)
}
