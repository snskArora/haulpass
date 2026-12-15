package hauler

import (
	"context"
	"sort"
	"strings"
	"sync"

	"github.com/snskArora/haulpass/internal/transport"
	"github.com/snskArora/haulpass/internal/wire"
)

// Entry is one name in a folder on the target.
type Entry struct {
	Name    string
	Dir     bool
	Size    uint64
	Stamped bool
}

// Browser reads folders below the root over one read-only stream. It takes no lock and can run beside a haul.
type Browser struct {
	mu     sync.Mutex
	ctx    context.Context
	dialer transport.Dialer
	opt    Options
	c      *conn
}

func Browse(ctx context.Context, dialer transport.Dialer, opt Options) (*Browser, error) {
	opt.Defaults()
	b := &Browser{ctx: ctx, dialer: dialer, opt: opt}
	return b, b.dial()
}

func (b *Browser) dial() error {
	s, err := b.dialer.Dial(b.ctx)
	if err != nil {
		return err
	}
	c := &conn{s: s}
	if _, err := as[*wire.HelloReply](c.call(&wire.Hello{Protocol: wire.Protocol, Version: b.opt.Version, Root: b.opt.Root,
		Hash: b.opt.Hash, Ledger: b.opt.Ledger, Browse: true}, nil, nil)); err != nil {
		s.Close()
		return err
	}
	b.c = c
	return nil
}

// List returns the folder's entries, folders first, then by name without regard to case.
func (b *Browser) List(rel string) ([]Entry, error) {
	b.mu.Lock()
	defer b.mu.Unlock()
	var reply *wire.ListReply
	var err error
	for attempt := 0; attempt < 2; attempt++ {
		if b.c == nil {
			if err = b.dial(); err != nil {
				return nil, err
			}
		}
		reply, err = as[*wire.ListReply](b.c.call(&wire.List{Path: rel}, nil, nil))
		if _, refused := err.(*RemoteError); err == nil || refused {
			break
		}
		b.c.s.Close()
		b.c = nil
	}
	if err != nil {
		return nil, err
	}
	out := make([]Entry, 0, len(reply.Entries))
	for _, e := range reply.Entries {
		out = append(out, Entry{Name: e.Name, Dir: e.Dir, Size: e.Size, Stamped: e.Stamped})
	}
	sort.Slice(out, func(i, j int) bool {
		if out[i].Dir != out[j].Dir {
			return out[i].Dir
		}
		return strings.ToLower(out[i].Name) < strings.ToLower(out[j].Name)
	})
	return out, nil
}

func (b *Browser) Close() {
	b.mu.Lock()
	defer b.mu.Unlock()
	if b.c != nil {
		_, _ = b.c.call(&wire.Bye{}, nil, nil)
		b.c.s.Close()
		b.c = nil
	}
}
