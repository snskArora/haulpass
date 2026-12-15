package main

import (
	"fmt"
	"io"
	"strings"
	"time"

	"github.com/snskArora/haulpass/internal/hauler"
)

// progress keeps one bar on the last terminal line, measured in bytes of the whole haul.
type progress struct {
	out     io.Writer
	width   func() int
	now     func() time.Time
	files   int
	done    int
	total   uint64
	sent    uint64
	perFile map[string]uint64
	start   time.Time
	drawn   time.Time
	phase   hauler.Kind
}

func newProgress(out io.Writer, width func() int) *progress {
	return &progress{out: out, width: width, now: time.Now, perFile: map[string]uint64{}}
}

func (p *progress) planned(e hauler.Event) {
	p.files++
	p.total += e.Total
}

func (p *progress) set(path string, n uint64) {
	p.sent += n - p.perFile[path]
	p.perFile[path] = n
}

func (p *progress) update(e hauler.Event) {
	if p.start.IsZero() {
		p.start = p.now()
	}
	switch e.Kind {
	case hauler.Hauling:
		p.phase = hauler.Hauling
		p.set(e.Path, e.Bytes)
	case hauler.Customs:
		if p.sent >= p.total {
			p.phase = hauler.Customs
		}
	case hauler.Stamped:
		p.done++
		p.set(e.Path, e.Bytes)
	}
}

func (p *progress) clear() { fmt.Fprint(p.out, "\r\033[K") }

func (p *progress) draw(force bool) {
	if p.files == 0 {
		return
	}
	t := p.now()
	if !force && t.Sub(p.drawn) < 100*time.Millisecond {
		return
	}
	p.drawn = t
	fmt.Fprint(p.out, "\r\033[K"+p.line(t))
}

func (p *progress) line(t time.Time) string {
	sent := min(p.sent, p.total)
	frac := 1.0
	if p.total > 0 {
		frac = float64(sent) / float64(p.total)
	}
	tail := fmt.Sprintf(" %3.0f%%  (%d/%d files) (%s)", frac*100, p.done, p.files, pair(sent, p.total))
	if secs := t.Sub(p.start).Seconds(); secs >= 1 && sent > 0 {
		rate := float64(sent) / secs
		tail += fmt.Sprintf("  %s/s", human(uint64(rate)))
		switch {
		case sent < p.total:
			tail += "  ETA " + clock(time.Duration(float64(p.total-sent)/rate*float64(time.Second)))
		case p.phase == hauler.Customs:
			tail += "  customs"
		}
	}
	cols := p.width()
	if cols <= 0 {
		cols = 80
	}
	bar := min(cols-len(tail)-3, 40)
	if bar < 5 {
		return strings.TrimSpace(tail)[:min(len(strings.TrimSpace(tail)), max(cols-1, 0))]
	}
	fill := int(frac * float64(bar))
	body := strings.Repeat("=", fill)
	if fill < bar {
		body += ">" + strings.Repeat(" ", bar-fill-1)
	}
	return "[" + body + "]" + tail
}

// pair prints done and total in the unit that suits the total, as "3.1/8.3 GiB".
func pair(done, total uint64) string {
	for _, u := range units {
		if total >= u.mult {
			return fmt.Sprintf("%.1f/%.1f %s", float64(done)/float64(u.mult), float64(total)/float64(u.mult), u.suffix)
		}
	}
	return fmt.Sprintf("%d/%d B", done, total)
}

func clock(d time.Duration) string {
	s := int(d.Seconds() + 0.5)
	if s >= 3600 {
		return fmt.Sprintf("%d:%02d:%02d", s/3600, s%3600/60, s%60)
	}
	return fmt.Sprintf("%d:%02d", s/60, s%60)
}
