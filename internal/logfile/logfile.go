// Package logfile keeps a plain text log of what haulpass told the user, capped at a number of lines.
package logfile

import (
	"bytes"
	"os"
	"path/filepath"
	"runtime"
	"strings"
	"sync"
	"time"

	"github.com/snskArora/haulpass/internal/fsx"
)

// Max is the most lines the log holds. When it is reached the oldest tenth is dropped.
const Max = 70000

type Log struct {
	mu    sync.Mutex
	f     *os.File
	max   int
	lines int
	since int
	now   func() time.Time
}

// Path is where the log lives: HAULPASS_LOG when set ("off" for no log), else the user's state folder.
func Path() string {
	switch p := os.Getenv("HAULPASS_LOG"); {
	case p == "off":
		return ""
	case p != "":
		return p
	}
	if dir := os.Getenv("XDG_STATE_HOME"); dir != "" {
		return filepath.Join(dir, "haulpass", "haulpass.log")
	}
	if runtime.GOOS == "windows" || runtime.GOOS == "darwin" {
		if dir, err := os.UserCacheDir(); err == nil {
			return filepath.Join(dir, "haulpass", "haulpass.log")
		}
		return ""
	}
	home, err := os.UserHomeDir()
	if err != nil {
		return ""
	}
	return filepath.Join(home, ".local", "state", "haulpass", "haulpass.log")
}

func Open(path string, max int) (*Log, error) {
	if err := os.MkdirAll(filepath.Dir(path), 0o700); err != nil {
		return nil, err
	}
	f, err := os.OpenFile(path, os.O_RDWR|os.O_APPEND|os.O_CREATE, 0o600)
	if err != nil {
		return nil, err
	}
	l := &Log{f: f, max: max, now: time.Now}
	l.trim()
	return l, nil
}

// Line appends text under a tag, one log line per line of text. A nil log takes nothing.
func (l *Log) Line(tag, text string) {
	if l == nil {
		return
	}
	var b strings.Builder
	n := 0
	stamp := l.now().Format("2006-01-02 15:04:05")
	for _, ln := range strings.Split(strings.ReplaceAll(text, "\r", ""), "\n") {
		if ln = strings.TrimRight(ln, " \t"); ln != "" {
			b.WriteString(stamp + "  " + tag + "  " + ln + "\n")
			n++
		}
	}
	if n == 0 {
		return
	}
	l.mu.Lock()
	defer l.mu.Unlock()
	if fsx.Lock(l.f, true) == nil {
		_, _ = l.f.WriteString(b.String())
		fsx.Unlock(l.f)
	}
	l.lines, l.since = l.lines+n, l.since+n
	// another haulpass may write to the same file, so the count is taken from the file now and then
	if l.lines > l.max || l.since >= 1000 {
		l.trim()
	}
}

// trim counts the lines in the file and, when there are more than max, keeps the newest nine tenths of max.
// It rewrites the file in place, so other processes that hold it open keep appending to the same file.
func (l *Log) trim() {
	if fsx.Lock(l.f, true) != nil {
		return
	}
	defer fsx.Unlock(l.f)
	l.since = 0
	all, err := os.ReadFile(l.f.Name())
	if err != nil {
		return
	}
	l.lines = bytes.Count(all, []byte("\n"))
	if l.lines <= l.max {
		return
	}
	keep := l.max * 9 / 10
	at := len(all)
	for n := 0; n < keep && at > 0; n++ {
		at = bytes.LastIndexByte(all[:at-1], '\n') + 1
	}
	if l.f.Truncate(0) == nil {
		_, _ = l.f.Write(all[at:])
		l.lines = bytes.Count(all[at:], []byte("\n"))
	}
}

func (l *Log) Close() {
	if l != nil {
		l.f.Close()
	}
}
