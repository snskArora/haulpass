package tui

import (
	"fmt"
	"strings"
	"time"

	"github.com/mattn/go-runewidth"
)

var units = []struct {
	suffix string
	mult   uint64
}{{"TiB", 1 << 40}, {"GiB", 1 << 30}, {"MiB", 1 << 20}, {"KiB", 1 << 10}}

func human(n uint64) string {
	for _, u := range units {
		if n >= u.mult {
			return fmt.Sprintf("%.1f %s", float64(n)/float64(u.mult), u.suffix)
		}
	}
	return fmt.Sprintf("%d B", n)
}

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

func clean(s string) string {
	return strings.Map(func(r rune) rune {
		if r < 0x20 || r == 0x7f {
			return ' '
		}
		return r
	}, s)
}

// wrap breaks s into lines of exactly w cells; lines after the first are indented.
func wrap(s string, w int) []string {
	if w < 8 {
		return []string{fit(s, w)}
	}
	s = clean(s)
	var out []string
	room, lead := w, ""
	for runewidth.StringWidth(s) > room {
		head := runewidth.Truncate(s, room, "")
		if head == "" {
			break
		}
		out = append(out, runewidth.FillRight(lead+head, w))
		s, room, lead = s[len(head):], w-4, "    "
	}
	return append(out, runewidth.FillRight(lead+s, w))
}

// fit cuts or pads s to exactly w terminal cells.
func fit(s string, w int) string {
	if w <= 0 {
		return ""
	}
	s = clean(s)
	if runewidth.StringWidth(s) > w {
		s = runewidth.Truncate(s, w, "~")
	}
	return runewidth.FillRight(s, w)
}

// tailFit keeps the end of s, which is the part of a path that tells folders apart.
func tailFit(s string, w int) string {
	if runewidth.StringWidth(s) <= w {
		return s
	}
	return runewidth.TruncateLeft(s, runewidth.StringWidth(s)-w+1, "~")
}

func bar(frac float64, w int) string {
	if w < 3 {
		return ""
	}
	frac = min(max(frac, 0), 1)
	fill := int(frac * float64(w))
	body := strings.Repeat("=", fill)
	if fill < w {
		body += ">" + strings.Repeat(" ", w-fill-1)
	}
	return "[" + body + "]"
}
