package logfile

import (
	"fmt"
	"os"
	"path/filepath"
	"strings"
	"testing"
)

func TestTheLogNeverGrowsPastItsCapAndKeepsTheNewestLines(t *testing.T) {
	path := filepath.Join(t.TempDir(), "state", "haulpass.log")
	l, err := Open(path, 50)
	if err != nil {
		t.Fatal(err)
	}
	for i := 0; i < 500; i++ {
		l.Line("haul", fmt.Sprintf("line %d\nsecond half %d  ", i, i))
		b, _ := os.ReadFile(path)
		if n := strings.Count(string(b), "\n"); n > 50 {
			t.Fatalf("%d lines after %d writes", n, i)
		}
	}
	l.Close()
	b, _ := os.ReadFile(path)
	lines := strings.Split(strings.TrimSpace(string(b)), "\n")
	if last := lines[len(lines)-1]; !strings.HasSuffix(last, "  haul  second half 499") {
		t.Fatalf("newest line: %q", last)
	}
	if len(lines) < 40 || strings.Contains(string(b), "line 3\n") {
		t.Fatalf("%d lines kept, oldest: %q", len(lines), lines[0])
	}
	// a log left too long by another writer is cut when it is opened
	os.WriteFile(path, []byte(strings.Repeat("x\n", 300)), 0o600)
	l, _ = Open(path, 50)
	l.Close()
	if b, _ = os.ReadFile(path); strings.Count(string(b), "\n") != 45 {
		t.Fatalf("after opening an overlong log: %d lines", strings.Count(string(b), "\n"))
	}
	var none *Log
	none.Line("x", "nothing happens")
	none.Close()
}
