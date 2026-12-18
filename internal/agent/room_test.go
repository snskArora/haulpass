package agent

import (
	"errors"
	"os"
	"path/filepath"
	"strings"
	"testing"
)

// mounts makes room see the folders in free as filesystems of their own, each with that much space left.
func mounts(t *testing.T, free map[string]uint64) (asked *[]string) {
	t.Helper()
	under := func(path string) string {
		best := ""
		for m := range free {
			if (path == m || strings.HasPrefix(path, m+string(filepath.Separator))) && len(m) > len(best) {
				best = m
			}
		}
		return best
	}
	ids := map[string]uint64{}
	asked = new([]string)
	oldFree, oldDev := freeBytes, deviceOf
	t.Cleanup(func() { freeBytes, deviceOf = oldFree, oldDev })
	freeBytes = func(path string) (uint64, error) {
		*asked = append(*asked, path)
		m := under(path)
		if m == "" {
			return 0, errors.New("no filesystem at " + path)
		}
		return free[m], nil
	}
	deviceOf = func(path string) (uint64, bool) {
		m := under(path)
		if _, ok := ids[m]; !ok {
			ids[m] = uint64(len(ids) + 1)
		}
		return ids[m], m != ""
	}
	return asked
}

func TestRoomIsMeasuredWhereTheFilesLandNotAtTheRoot(t *testing.T) {
	root := t.TempDir()
	pool := filepath.Join(root, "pool")
	if err := os.MkdirAll(filepath.Join(pool, "wbs"), 0o755); err != nil {
		t.Fatal(err)
	}
	// the root is on a small system disk; the pool mounted below it has the room
	asked := mounts(t, map[string]uint64{root: 61 << 30, pool: 1200 << 30})
	free, at, err := room(root, []string{filepath.Join(pool, "wbs", "new show"), filepath.Join(pool, "wbs", "new show", "season 1")})
	if err != nil || free != 1200<<30 || at != filepath.Join(pool, "wbs") {
		t.Fatalf("free %d at %q, %v", free, at, err)
	}
	if len(*asked) != 1 {
		t.Fatalf("one filesystem was asked %d times: %v", len(*asked), *asked)
	}
	// a destination that does not exist at all lands in the root
	if free, at, err = room(root, []string{filepath.Join(root, "fresh", "sub")}); err != nil || free != 61<<30 || at != root {
		t.Fatalf("free %d at %q, %v", free, at, err)
	}
	// nothing to place: the root
	if free, at, err = room(root, nil); err != nil || free != 61<<30 || at != root {
		t.Fatalf("free %d at %q, %v", free, at, err)
	}
}

func TestRoomReportsTheTightestOfSeveralFilesystems(t *testing.T) {
	root := t.TempDir()
	a, b := filepath.Join(root, "a"), filepath.Join(root, "b")
	for _, dir := range []string{filepath.Join(a, "x"), filepath.Join(a, "y"), b} {
		if err := os.MkdirAll(dir, 0o755); err != nil {
			t.Fatal(err)
		}
	}
	asked := mounts(t, map[string]uint64{root: 900 << 30, a: 500 << 30, b: 50 << 30})
	free, at, err := room(root, []string{filepath.Join(a, "x"), filepath.Join(a, "y"), filepath.Join(a, "x", "new"), filepath.Join(b, "new")})
	if err != nil || free != 50<<30 || at != b {
		t.Fatalf("free %d at %q, %v", free, at, err)
	}
	// two filesystems hold the files, so two are asked; the root holds none of them and is left alone
	if len(*asked) != 2 {
		t.Fatalf("asked %v", *asked)
	}
}

func TestRoomFailsWhenAFilesystemCannotBeAsked(t *testing.T) {
	root := t.TempDir()
	mounts(t, map[string]uint64{filepath.Join(root, "elsewhere"): 1})
	if _, _, err := room(root, []string{filepath.Join(root, "new")}); err == nil {
		t.Fatal("no error")
	}
}
