package hauler

import (
	"fmt"
	"path"
	"strings"
	"sync"
	"sync/atomic"
	"time"

	"github.com/klauspost/compress/zstd"
)

const (
	CompressOff  = "off"
	CompressOn   = "on"
	CompressAuto = "auto"
)

// tiers are the effort steps the pure-Go zstd has; numeric zstd levels map onto them.
func tiers(min, max int) []zstd.EncoderLevel {
	lo, hi := zstd.EncoderLevelFromZstd(min), zstd.EncoderLevelFromZstd(max)
	var out []zstd.EncoderLevel
	for l := lo; l <= hi; l++ {
		out = append(out, l)
	}
	return out
}

type compressor struct {
	conc  int
	mu    sync.Mutex
	encs  map[zstd.EncoderLevel]*zstd.Encoder
	fixed zstd.EncoderLevel
	tuner *tuner
	pool  sync.Pool
}

func newCompressor(opt Options) (*compressor, error) {
	switch opt.Compression {
	case CompressOff:
		return nil, nil
	case CompressOn:
		return &compressor{conc: opt.Streams, encs: map[zstd.EncoderLevel]*zstd.Encoder{}, fixed: zstd.EncoderLevelFromZstd(opt.Level)}, nil
	case CompressAuto:
		if opt.LevelMin > opt.LevelMax {
			return nil, fmt.Errorf("compression level range %d to %d is empty", opt.LevelMin, opt.LevelMax)
		}
		ts := tiers(opt.LevelMin, opt.LevelMax)
		start := 0
		for i, t := range ts {
			if t <= zstd.EncoderLevelFromZstd(opt.Level) {
				start = i
			}
		}
		return &compressor{conc: opt.Streams, encs: map[zstd.EncoderLevel]*zstd.Encoder{}, tuner: &tuner{tiers: ts, at: start}}, nil
	}
	return nil, fmt.Errorf("unknown compression mode %q (want %s, %s or %s)", opt.Compression, CompressAuto, CompressOn, CompressOff)
}

// level is the effort to use now; ok is false when compression is currently switched off.
func (c *compressor) level() (zstd.EncoderLevel, bool) {
	if c == nil {
		return 0, false
	}
	if c.tuner == nil {
		return c.fixed, true
	}
	return c.tuner.level()
}

// describe names the effort in use as the nearest zstd level.
func (c *compressor) describe() string {
	l, ok := c.level()
	if !ok {
		return "off"
	}
	n := map[zstd.EncoderLevel]int{zstd.SpeedFastest: 1, zstd.SpeedDefault: 3, zstd.SpeedBetterCompression: 7, zstd.SpeedBestCompression: 11}[l]
	return fmt.Sprintf("zstd %d", n)
}

// pack compresses src and reports whether the result is worth sending. The returned buffer goes back with release.
func (c *compressor) pack(src []byte) (out []byte, worth bool) {
	l, ok := c.level()
	if !ok || len(src) == 0 {
		return nil, false
	}
	c.mu.Lock()
	enc := c.encs[l]
	if enc == nil {
		var err error
		// the two high tiers keep far more state per worker; four of them are plenty on a link slow enough to want them
		conc := c.conc
		if l >= zstd.SpeedBetterCompression && conc > 4 {
			conc = 4
		}
		enc, err = zstd.NewWriter(nil, zstd.WithEncoderLevel(l), zstd.WithEncoderConcurrency(conc))
		if err != nil {
			c.mu.Unlock()
			return nil, false
		}
		c.encs[l] = enc
	}
	c.mu.Unlock()
	dst, _ := c.pool.Get().([]byte)
	out = enc.EncodeAll(src, dst[:0])
	if len(src)-len(out) < len(src)/minSavingPart {
		c.release(out)
		return nil, false
	}
	return out, true
}

func (c *compressor) release(b []byte) {
	if c != nil && b != nil {
		c.pool.Put(b[:0])
	}
}

func (c *compressor) close() {
	if c == nil {
		return
	}
	c.mu.Lock()
	defer c.mu.Unlock()
	for _, e := range c.encs {
		e.Close()
	}
}

// tuner moves the effort between its tiers while a transfer runs. A stream that was free at once means the
// network is waiting on us: when the reader is also held up, compression is the bottleneck and the effort drops,
// below the lowest tier to "off". A wait for a stream means the network is the bottleneck and the effort rises.
// Every move is judged by the throughput of the next window: a move that cost more than a tenth is undone and
// the tuner then holds still for a while.
type tuner struct {
	mu        sync.Mutex
	tiers     []zstd.EncoderLevel
	at        int
	net, cpu  int
	n         int
	packed    int
	readerHot atomic.Bool

	now      func() time.Time
	start    time.Time
	bytes    uint64
	prevRate float64
	lastMove int
	hold     int
}

// minSavingPart: a frame travels compressed only when that saves at least one part in this many (2%).
const minSavingPart = 50

const (
	tunerWindow = 16
	busyWait    = 2 * time.Millisecond
	holdWindows = 8
)

func (t *tuner) level() (zstd.EncoderLevel, bool) {
	t.mu.Lock()
	defer t.mu.Unlock()
	if t.at < 0 {
		return 0, false
	}
	return t.tiers[t.at], true
}

func (t *tuner) readerWaited(d time.Duration) { t.readerHot.Store(d > busyWait) }

func (t *tuner) clock() time.Time {
	if t.now != nil {
		return t.now()
	}
	return time.Now()
}

func (t *tuner) observe(streamWait time.Duration, raw int, packed bool) {
	t.mu.Lock()
	defer t.mu.Unlock()
	if t.start.IsZero() {
		t.start = t.clock()
	}
	t.n++
	t.bytes += uint64(raw)
	if packed {
		t.packed++
	}
	switch {
	case streamWait > busyWait:
		t.net++
	case t.readerHot.Load():
		t.cpu++
	}
	if t.n < tunerWindow {
		return
	}
	now := t.clock()
	rate := 0.0
	if el := now.Sub(t.start).Seconds(); el > 0 {
		rate = float64(t.bytes) / el
	}
	switch {
	case t.lastMove != 0 && t.prevRate > 0 && rate < t.prevRate*0.9:
		t.at -= t.lastMove
		t.lastMove, t.prevRate, t.hold = 0, 0, holdWindows
	case t.hold > 0:
		t.hold--
	default:
		move := 0
		switch {
		// more effort only pays when the data shrinks at all
		case t.net*4 >= t.n*3 && t.packed*2 >= t.n && t.at < len(t.tiers)-1:
			move = 1
		case t.cpu*4 >= t.n*3 && t.at >= 0:
			move = -1
		}
		t.at += move
		t.lastMove, t.prevRate = move, rate
	}
	t.n, t.net, t.cpu, t.packed, t.bytes, t.start = 0, 0, 0, 0, 0, now
}

// fileState tracks whether one large file is worth compressing: it starts from a test of the first chunk and re-tests now and then.
type fileState struct {
	mu     sync.Mutex
	on     bool
	misses int
}

const (
	retestEvery = 32
	giveUpAfter = 8
)

func (f *fileState) try(index int) bool {
	f.mu.Lock()
	defer f.mu.Unlock()
	return f.on || index%retestEvery == 0
}

func (f *fileState) note(shrunk bool) {
	f.mu.Lock()
	defer f.mu.Unlock()
	if shrunk {
		f.on, f.misses = true, 0
		return
	}
	if f.misses++; f.misses >= giveUpAfter {
		f.on = false
	}
}

// DefaultSkip lists file types that are compressed already; they are sent raw without being tested.
var DefaultSkip = strings.Fields(`mkv mp4 m4v mov avi webm wmv flv ts m2ts mpg mpeg 3gp
	mp3 aac m4a flac ogg opus wma
	jpg jpeg png gif webp heic heif avif
	zip gz tgz bz2 tbz2 xz txz zst lz4 br 7z rar
	pdf docx xlsx pptx odt ods odp epub
	apk jar deb rpm`)

func skipSet(types []string) map[string]bool {
	set := map[string]bool{}
	for _, t := range types {
		if t = strings.ToLower(strings.TrimPrefix(strings.TrimSpace(t), ".")); t != "" {
			set[t] = true
		}
	}
	return set
}

func (r *run) rawType(name string) bool {
	return r.skip[strings.ToLower(strings.TrimPrefix(path.Ext(name), "."))]
}
