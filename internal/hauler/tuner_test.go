package hauler

import (
	"testing"
	"time"

	"github.com/klauspost/compress/zstd"
)

type fakeClock struct{ t time.Time }

func (c *fakeClock) now() time.Time { return c.t }

// feed runs whole windows; each observation ships 1 MiB and takes perChunk on the fake clock.
func feed(tn *tuner, c *fakeClock, wait time.Duration, readerHeldUp bool, perChunk time.Duration, windows int) {
	if readerHeldUp {
		tn.readerWaited(time.Second)
	} else {
		tn.readerWaited(0)
	}
	for i := 0; i < windows*tunerWindow; i++ {
		c.t = c.t.Add(perChunk)
		tn.observe(wait, 1<<20)
	}
}

func newTuner(t *testing.T) (*tuner, *fakeClock) {
	c, err := newCompressor(Options{Compression: CompressAuto, Level: 3, LevelMin: 2, LevelMax: 12, Streams: 2})
	if err != nil {
		t.Fatal(err)
	}
	clock := &fakeClock{t: time.Unix(1000, 0)}
	c.tuner.now = clock.now
	return c.tuner, clock
}

func TestTunerFollowsTheBottleneck(t *testing.T) {
	tn, c := newTuner(t)
	if l, ok := tn.level(); !ok || l != zstd.SpeedDefault {
		t.Fatalf("starts at %v %v", l, ok)
	}
	feed(tn, c, 50*time.Millisecond, false, time.Millisecond, 5)
	if l, _ := tn.level(); l != zstd.SpeedBestCompression {
		t.Fatalf("network-bound should reach the top tier, got %v", l)
	}
	feed(tn, c, 0, true, time.Millisecond, 10)
	if _, ok := tn.level(); ok {
		t.Fatal("compressor-bound should end with compression off")
	}
	feed(tn, c, 0, false, time.Millisecond, 5)
	if _, ok := tn.level(); ok {
		t.Fatal("source-bound must not change the level")
	}
	feed(tn, c, 50*time.Millisecond, false, time.Millisecond, 1)
	if l, ok := tn.level(); !ok || l != zstd.SpeedFastest {
		t.Fatalf("network-bound again should switch compression back on at the lowest tier, got %v %v", l, ok)
	}
}

func TestTunerUndoesAMoveThatSlowsTheTransfer(t *testing.T) {
	tn, c := newTuner(t)
	feed(tn, c, 50*time.Millisecond, false, time.Millisecond, 1)
	if l, _ := tn.level(); l != zstd.SpeedBetterCompression {
		t.Fatalf("expected one step up, got %v", l)
	}
	feed(tn, c, 50*time.Millisecond, false, 3*time.Millisecond, 1)
	if l, _ := tn.level(); l != zstd.SpeedDefault {
		t.Fatalf("a move that cut throughput to a third should be undone, got %v", l)
	}
	feed(tn, c, 50*time.Millisecond, false, time.Millisecond, holdWindows)
	if l, _ := tn.level(); l != zstd.SpeedDefault {
		t.Fatalf("the tuner should hold still after undoing a move, got %v", l)
	}
	feed(tn, c, 50*time.Millisecond, false, time.Millisecond, 1)
	if l, _ := tn.level(); l != zstd.SpeedBetterCompression {
		t.Fatalf("after the hold it may try again, got %v", l)
	}
}

func TestFixedLevelHasNoTuner(t *testing.T) {
	c, err := newCompressor(Options{Compression: CompressOn, Level: 3, Streams: 1})
	if err != nil || c.tuner != nil {
		t.Fatal(c, err)
	}
	if c, _ := newCompressor(Options{Compression: CompressOff}); c != nil {
		t.Fatal("off should mean no compressor")
	}
	if _, err := newCompressor(Options{Compression: "zip"}); err == nil {
		t.Fatal("unknown mode accepted")
	}
}
