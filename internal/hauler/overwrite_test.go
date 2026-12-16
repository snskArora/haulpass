package hauler_test

import (
	"bytes"
	"context"
	"os"
	"path/filepath"
	"strconv"
	"strings"
	"sync/atomic"
	"testing"
	"time"

	"github.com/snskArora/haulpass/internal/agent"
	"github.com/snskArora/haulpass/internal/hauler"
)

func trashed(t *testing.T, root string) map[string][]byte {
	t.Helper()
	out := map[string][]byte{}
	base := filepath.Join(root, ".haulpass", "trash")
	filepath.WalkDir(base, func(p string, d os.DirEntry, err error) error {
		if err == nil && d.Type().IsRegular() {
			b, _ := os.ReadFile(p)
			rel, _ := filepath.Rel(base, p)
			out[filepath.ToSlash(rel[strings.IndexByte(rel, filepath.Separator)+1:])] = b
		}
		return nil
	})
	return out
}

func TestOverwriteReplacesAndKeepsTheOldCopyInTrash(t *testing.T) {
	src, content := makeTree(t)
	root := t.TempDir()
	opt := options(root, "sha256")
	if _, err := hauler.Haul(context.Background(), agent.Local{}, opt, []string{src}, nil); err != nil {
		t.Fatal(err)
	}
	old := map[string][]byte{"tiny.txt": content["tiny.txt"], "sub/big.bin": content["sub/big.bin"]}
	for name := range old {
		content[name] = noise(len(content[name]) + 5)
		if err := os.WriteFile(filepath.Join(src, filepath.FromSlash(name)), content[name], 0o600); err != nil {
			t.Fatal(err)
		}
	}
	if _, err := hauler.Haul(context.Background(), agent.Local{}, opt, []string{src}, nil); err == nil || !strings.Contains(err.Error(), "overwrite must be enabled") {
		t.Fatalf("replacement without overwrite not refused: %v", err)
	}
	if len(trashed(t, root)) != 0 {
		t.Fatal("a refused transfer trashed something")
	}

	opt.Overwrite = true
	var notes atomic.Int32
	res, err := hauler.Haul(context.Background(), agent.Local{}, opt, []string{src}, func(e hauler.Event) {
		if e.Kind == hauler.Note && strings.Contains(e.Message, ".haulpass/trash/") {
			notes.Add(1)
		}
	})
	if err != nil || res.Sent != 2 || res.Skipped != len(content)-2 || notes.Load() != 2 {
		t.Fatalf("%+v %v notes=%d", res, err, notes.Load())
	}
	checkTarget(t, root, "sha256", content)
	got := trashed(t, root)
	for name, want := range old {
		if !bytes.Equal(got["videos/trip/"+name], want) {
			t.Fatalf("old copy of %s is not in the trash (have %d entries)", name, len(got))
		}
	}
}

func TestOverwriteWithNoRetentionDeletes(t *testing.T) {
	src, content := makeTree(t)
	root := t.TempDir()
	opt := options(root, "xxh3-128")
	if _, err := hauler.Haul(context.Background(), agent.Local{}, opt, []string{src}, nil); err != nil {
		t.Fatal(err)
	}
	content["tiny.txt"] = []byte("replaced")
	os.WriteFile(filepath.Join(src, "tiny.txt"), content["tiny.txt"], 0o600)
	opt.Overwrite, opt.Trash = true, -1
	if _, err := hauler.Haul(context.Background(), agent.Local{}, opt, []string{src}, nil); err != nil {
		t.Fatal(err)
	}
	checkTarget(t, root, "xxh3-128", content)
	if got := trashed(t, root); len(got) != 0 {
		t.Fatalf("trash should be empty, has %d", len(got))
	}
}

func TestOldTrashIsPurgedWhenATransferStarts(t *testing.T) {
	src, _ := makeTree(t)
	root := t.TempDir()
	base := filepath.Join(root, ".haulpass", "trash")
	oldDir := filepath.Join(base, strconv.FormatInt(time.Now().Add(-6*24*time.Hour).Unix(), 10))
	newDir := filepath.Join(base, strconv.FormatInt(time.Now().Add(-time.Hour).Unix(), 10))
	for _, d := range []string{oldDir, newDir} {
		os.MkdirAll(d, 0o755)
		os.WriteFile(filepath.Join(d, "x"), []byte("x"), 0o644)
	}
	if _, err := hauler.Haul(context.Background(), agent.Local{}, options(root, "sha256"), []string{src}, nil); err != nil {
		t.Fatal(err)
	}
	if _, err := os.Stat(oldDir); err == nil {
		t.Fatal("trash older than the retention was kept")
	}
	if _, err := os.Stat(newDir); err != nil {
		t.Fatal("trash younger than the retention was purged")
	}
}

func TestInterruptedTransferResumes(t *testing.T) {
	const chunks = 40
	content := map[string][]byte{"film.mkv": noise(chunks*chunk + 9)}
	src, root := writeTree(t, content), t.TempDir()
	opt := options(root, "sha256")
	opt.Compression = hauler.CompressOff

	ctx, cancel := context.WithCancel(context.Background())
	var seen atomic.Int32
	_, err := hauler.Haul(ctx, agent.Local{}, opt, []string{src}, func(e hauler.Event) {
		if e.Kind == hauler.Hauling && seen.Add(1) == chunks/2 {
			cancel()
		}
	})
	if err == nil {
		t.Fatal("the interrupted run reported success")
	}
	if _, err := os.Stat(filepath.Join(root, "videos", "trip", "film.mkv")); err == nil {
		t.Fatal("an interrupted file was put in place")
	}
	if _, err := os.Stat(filepath.Join(root, "videos", "trip", ".film.mkv.haulpass-part")); err != nil {
		t.Fatal("no part file left to resume from")
	}

	var wire atomic.Int64
	var resumed atomic.Bool
	res, err := hauler.Haul(context.Background(), counted(&wire), opt, []string{src}, func(e hauler.Event) {
		if e.Kind == hauler.Note && strings.HasPrefix(e.Message, "resumed") {
			resumed.Store(true)
		}
	})
	if err != nil || res.Sent != 1 {
		t.Fatalf("%+v %v", res, err)
	}
	checkTarget(t, root, "sha256", content)
	if !resumed.Load() || wire.Load() > int64(len(content["film.mkv"]))*3/4 {
		t.Fatalf("second run sent %d of %d bytes, resumed=%v", wire.Load(), len(content["film.mkv"]), resumed.Load())
	}
}

func TestStalePartWithWrongBytesIsNotTrusted(t *testing.T) {
	content := map[string][]byte{"film.mkv": noise(6*chunk + 1)}
	src, root := writeTree(t, content), t.TempDir()
	dir := filepath.Join(root, "videos", "trip")
	os.MkdirAll(dir, 0o755)
	os.WriteFile(filepath.Join(dir, ".film.mkv.haulpass-part"), noise(9*chunk), 0o644)
	if _, err := hauler.Haul(context.Background(), agent.Local{}, options(root, "sha256"), []string{src}, nil); err != nil {
		t.Fatal(err)
	}
	checkTarget(t, root, "sha256", content)
}

func TestRepairReplacesDamagedFilesSmallAndLarge(t *testing.T) {
	src, content := makeTree(t)
	root := t.TempDir()
	opt := options(root, "sha256")
	if _, err := hauler.Haul(context.Background(), agent.Local{}, opt, []string{src}, nil); err != nil {
		t.Fatal(err)
	}
	// flip one byte in a batched file and in a chunked one, sizes unchanged
	for _, name := range []string{"tiny.txt", "sub/big.bin"} {
		p := filepath.Join(root, "videos", "trip", filepath.FromSlash(name))
		b, err := os.ReadFile(p)
		if err != nil {
			t.Fatal(err)
		}
		b[0] ^= 0xff
		os.WriteFile(p, b, 0o644)
	}
	res, err := hauler.Haul(context.Background(), agent.Local{}, opt, []string{src}, nil)
	if err != nil || res.Sent != 0 {
		t.Fatalf("a plain rerun should trust the ledger: %+v %v", res, err)
	}
	opt.Repair = true
	res, err = hauler.Haul(context.Background(), agent.Local{}, opt, []string{src}, nil)
	if err != nil || res.Sent != 2 || res.Skipped != len(content)-2 {
		t.Fatalf("repair: %+v %v", res, err)
	}
	checkTarget(t, root, "sha256", content)
	res, err = hauler.Haul(context.Background(), agent.Local{}, opt, []string{src}, nil)
	if err != nil || res.Sent != 0 {
		t.Fatalf("repair of a healthy library sent files: %+v %v", res, err)
	}
}
