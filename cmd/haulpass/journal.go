package main

import (
	"bytes"
	"io"
	"os"
	"regexp"
	"strings"
	"sync"

	"github.com/spf13/cobra"

	"github.com/snskArora/haulpass/internal/logfile"
)

// journal is the log file of this run, nil when the command keeps none.
var (
	journal    *logfile.Log
	journalTag string
)

var escapes = regexp.MustCompile(`\x1b\[[0-9;?]*[ -/]*[@-~]`)

// tee passes everything on and writes each finished line to the journal. A line redrawn in place, as the
// progress bar is, reaches the journal only in its last form.
type tee struct {
	w   io.Writer
	mu  *sync.Mutex
	buf []byte
}

func (t *tee) Write(p []byte) (int, error) {
	n, err := t.w.Write(p)
	t.mu.Lock()
	defer t.mu.Unlock()
	t.buf = append(t.buf, p[:n]...)
	for {
		i := bytes.IndexByte(t.buf, '\n')
		if i < 0 {
			return n, err
		}
		line := string(t.buf[:i])
		t.buf = t.buf[i+1:]
		if j := strings.LastIndexByte(line, '\r'); j >= 0 {
			line = line[j+1:]
		}
		journal.Line(journalTag, escapes.ReplaceAllString(line, ""))
	}
}

// fileOf finds the file behind a writer, for the checks that ask whether output goes to a terminal.
func fileOf(w io.Writer) (*os.File, bool) {
	if t, ok := w.(*tee); ok {
		w = t.w
	}
	f, ok := w.(*os.File)
	return f, ok
}

// keepsLog says whether a command's output belongs in the journal: the ones that work on a library, when a
// person runs them. Output for another program (--json, a job on a target, the agent) is that program's to keep.
func keepsLog(cmd *cobra.Command) (tag string, ok bool) {
	top := cmd
	for top.HasParent() && top.Parent().HasParent() {
		top = top.Parent()
	}
	if !top.HasParent() {
		return "tui", true
	}
	switch top.Name() {
	case "haul", "customs", "import", "housekeeping", "ledger", "tui":
	default:
		return "", false
	}
	if f := cmd.Flags().Lookup("json"); f != nil && f.Value.String() == "true" {
		return "", false
	}
	if f := cmd.Flags().Lookup("job"); f != nil && f.Value.String() != "" {
		return "", false
	}
	return top.Name(), true
}

// record makes the root command open the journal for the commands that keep one and copy their output to it.
func record(root *cobra.Command, path string, args []string) {
	root.PersistentPreRun = func(cmd *cobra.Command, _ []string) {
		tag, ok := keepsLog(cmd)
		if !ok {
			return
		}
		l, err := logfile.Open(path, logfile.Max)
		if err != nil {
			return
		}
		journal, journalTag = l, tag
		l.Line(tag, "started: haulpass "+strings.Join(args, " "))
		var mu sync.Mutex
		root.SetOut(&tee{w: cmd.OutOrStdout(), mu: &mu})
		root.SetErr(&tee{w: cmd.ErrOrStderr(), mu: &mu})
	}
}
