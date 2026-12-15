package hauler_test

import (
	"bytes"
	"context"
	"crypto/rand"
	"fmt"
	"os"
	"path/filepath"
	"strings"
	"sync"
	"sync/atomic"
	"testing"

	"github.com/snskArora/haulpass/internal/agent"
	"github.com/snskArora/haulpass/internal/hauler"
	"github.com/snskArora/haulpass/internal/transport"
)

func writeTree(t *testing.T, content map[string][]byte) string {
	t.Helper()
	dir := filepath.Join(t.TempDir(), "trip")
	for name, b := range content {
		p := filepath.Join(dir, filepath.FromSlash(name))
		if err := os.MkdirAll(filepath.Dir(p), 0o755); err != nil {
			t.Fatal(err)
		}
		if err := os.WriteFile(p, b, 0o600); err != nil {
			t.Fatal(err)
		}
	}
	return dir
}

type counting struct {
	transport.Stream
	n *atomic.Int64
}

func (c counting) Write(p []byte) (int, error) {
	c.n.Add(int64(len(p)))
	return c.Stream.Write(p)
}

func counted(n *atomic.Int64) transport.Dialer {
	return faulty{agent.Local{}, func(s transport.Stream) transport.Stream { return counting{s, n} }}
}

func text(n int) []byte {
	return bytes.Repeat([]byte("the quick brown fox jumps over the lazy dog\n"), n/44+1)[:n]
}

// prose compresses to roughly a third: random picks from a small vocabulary.
func prose(n int) []byte {
	words := strings.Fields("customs officer stamp ledger haul pass cargo manifest border desk queue seal crate dock lorry permit")
	pick := noise(n/4 + 1)
	var b bytes.Buffer
	for i := 0; b.Len() < n; i++ {
		b.WriteString(words[int(pick[i%len(pick)])%len(words)])
		b.WriteByte(' ')
	}
	return b.Bytes()[:n]
}

func noise(n int) []byte {
	b := make([]byte, n)
	rand.Read(b)
	return b
}

func TestCompressibleDataShrinksOnTheWire(t *testing.T) {
	content := map[string][]byte{
		"log.txt":     text(6*chunk + 11),
		"notes/a.txt": text(900),
		"notes/b.txt": text(1200),
	}
	var raw int64
	for _, b := range content {
		raw += int64(len(b))
	}
	for _, mode := range []string{hauler.CompressOn, hauler.CompressOff} {
		t.Run(mode, func(t *testing.T) {
			src, root := writeTree(t, content), t.TempDir()
			opt := options(root, "sha256")
			opt.Compression, opt.TestAbove = mode, 1
			var wire atomic.Int64
			if _, err := hauler.Haul(context.Background(), counted(&wire), opt, []string{src}, nil); err != nil {
				t.Fatal(err)
			}
			checkTarget(t, root, "sha256", content)
			if mode == hauler.CompressOn && wire.Load() > raw/4 {
				t.Fatalf("%d bytes on the wire for %d raw: not compressed", wire.Load(), raw)
			}
			if mode == hauler.CompressOff && wire.Load() < raw {
				t.Fatalf("%d bytes on the wire for %d raw with compression off", wire.Load(), raw)
			}
		})
	}
}

func TestIncompressibleDataTravelsRaw(t *testing.T) {
	content := map[string][]byte{"clip.mkv": noise(5*chunk + 3), "thumb.jpg": noise(3000)}
	src, root := writeTree(t, content), t.TempDir()
	opt := options(root, "sha256")
	opt.Compression, opt.TestAbove = hauler.CompressOn, 1
	var wire atomic.Int64
	if _, err := hauler.Haul(context.Background(), counted(&wire), opt, []string{src}, nil); err != nil {
		t.Fatal(err)
	}
	checkTarget(t, root, "sha256", content)
	if raw := int64(5*chunk + 3003); wire.Load() > raw+raw/20 {
		t.Fatalf("%d bytes on the wire for %d raw: compression inflated it", wire.Load(), raw)
	}
}

func TestMixedFileSwitchesCompressionPerChunk(t *testing.T) {
	mixed := append(append(text(3*chunk), noise(3*chunk)...), text(2*chunk+5)...)
	content := map[string][]byte{"mixed.bin": mixed}
	src, root := writeTree(t, content), t.TempDir()
	opt := options(root, "blake3")
	opt.Compression, opt.TestAbove = hauler.CompressOn, 1
	if _, err := hauler.Haul(context.Background(), agent.Local{}, opt, []string{src}, nil); err != nil {
		t.Fatal(err)
	}
	checkTarget(t, root, "blake3", content)
}

func TestManySmallFilesAreBatched(t *testing.T) {
	content := map[string][]byte{}
	for i := 0; i < 400; i++ {
		content[fmt.Sprintf("d%d/f%03d.txt", i%7, i)] = text(200 + i*3)
	}
	content["d0/empty"] = nil
	src, root := writeTree(t, content), t.TempDir()
	var frames atomic.Int64
	d := faulty{agent.Local{}, func(s transport.Stream) transport.Stream { return frameCounter{s, &frames} }}
	res, err := hauler.Haul(context.Background(), d, options(root, "xxh3-128"), []string{src}, nil)
	if err != nil || res.Sent != len(content) {
		t.Fatalf("%+v %v", res, err)
	}
	checkTarget(t, root, "xxh3-128", content)
	if frames.Load() > 60 {
		t.Fatalf("%d writes for %d small files: not batched", frames.Load(), len(content))
	}
}

type frameCounter struct {
	transport.Stream
	n *atomic.Int64
}

func (c frameCounter) Write(p []byte) (int, error) {
	c.n.Add(1)
	return c.Stream.Write(p)
}

func TestBatchedFileDamagedOnDiskIsResentAlone(t *testing.T) {
	src, content := makeTree(t)
	root := t.TempDir()
	var once sync.Once
	var hit atomic.Bool
	d := agent.Local{Options: agent.Options{BeforeInspect: func(part string) {
		if strings.Contains(part, "tiny.txt") {
			once.Do(func() { damage(part); hit.Store(true) })
		}
	}}}
	var resent atomic.Bool
	res, err := hauler.Haul(context.Background(), d, options(root, "sha256"), []string{src}, func(e hauler.Event) {
		if e.Kind == hauler.Warning && strings.Contains(e.Path, "tiny.txt") {
			resent.Store(true)
		}
	})
	if err != nil || !hit.Load() || !resent.Load() || res.Sent != len(content) {
		t.Fatalf("%+v %v hit=%v resent=%v", res, err, hit.Load(), resent.Load())
	}
	checkTarget(t, root, "sha256", content)
}

func TestCompressedPayloadDamagedInTransitIsResent(t *testing.T) {
	content := map[string][]byte{"log.txt": prose(12 * chunk)}
	src, root := writeTree(t, content), t.TempDir()
	opt := options(root, "sha256")
	opt.Compression, opt.TestAbove = hauler.CompressOn, 1
	var armed atomic.Bool
	armed.Store(true)
	d := faulty{agent.Local{}, func(s transport.Stream) transport.Stream { return flipLarge{s, &armed} }}
	if _, err := hauler.Haul(context.Background(), d, opt, []string{src}, nil); err != nil {
		t.Fatal(err)
	}
	if armed.Load() {
		t.Fatal("fault was never injected")
	}
	checkTarget(t, root, "sha256", content)
}

type flipLarge struct {
	transport.Stream
	armed *atomic.Bool
}

func (c flipLarge) Write(p []byte) (int, error) {
	if len(p) >= 2000 && c.armed.CompareAndSwap(true, false) {
		q := bytes.Clone(p)
		q[len(q)/2] ^= 0xff
		_, err := c.Stream.Write(q)
		return len(p), err
	}
	return c.Stream.Write(p)
}

func TestBatchingCanBeSwitchedOff(t *testing.T) {
	content := map[string][]byte{}
	for i := 0; i < 30; i++ {
		content[fmt.Sprintf("f%02d.txt", i)] = text(100 + i)
	}
	src, root := writeTree(t, content), t.TempDir()
	opt := options(root, "sha256")
	opt.BatchBelow = -1
	var frames atomic.Int64
	d := faulty{agent.Local{}, func(s transport.Stream) transport.Stream { return frameCounter{s, &frames} }}
	if _, err := hauler.Haul(context.Background(), d, opt, []string{src}, nil); err != nil {
		t.Fatal(err)
	}
	checkTarget(t, root, "sha256", content)
	if frames.Load() < 90 {
		t.Fatalf("only %d writes for 30 files sent one by one", frames.Load())
	}
}

func TestCompressedFileTypesSkipTheTest(t *testing.T) {
	src := t.TempDir()
	text := bytes.Repeat([]byte("the same line again and again\n"), 40000)
	os.WriteFile(filepath.Join(src, "film.MKV"), text, 0o644)
	run := func(skip []string) *hauler.Result {
		opt := options(t.TempDir(), "sha256")
		opt.Compression, opt.TestAbove, opt.BatchBelow, opt.SkipCompress = hauler.CompressOn, 1, -1, skip
		res, err := hauler.Haul(context.Background(), agent.Local{}, opt, []string{src}, nil)
		if err != nil {
			t.Fatal(err)
		}
		return res
	}
	if res := run(nil); res.Wire != res.Raw {
		t.Fatalf("an .mkv was compressed: %d bytes sent as %d", res.Raw, res.Wire)
	}
	if res := run([]string{}); res.Wire >= res.Raw/2 {
		t.Fatalf("with an empty list the file should be compressed: %d sent as %d", res.Raw, res.Wire)
	}
}
