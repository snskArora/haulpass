package hauler_test

import (
	"context"
	"os"
	"path/filepath"
	"strings"
	"testing"

	"github.com/snskArora/haulpass/internal/agent"
	"github.com/snskArora/haulpass/internal/hauler"
)

// The states a target can be left in when the agent dies part-way through stamping must all heal on the next run.
func TestNextRunHealsAnInterruptedStamp(t *testing.T) {
	src, content := makeTree(t)
	root := t.TempDir()
	opt := options(root, "sha256")
	if _, err := hauler.Haul(context.Background(), agent.Local{}, opt, []string{src}, nil); err != nil {
		t.Fatal(err)
	}
	dir := filepath.Join(root, "videos", "trip")

	// stamped in the ledger, never renamed into place: one large file, one batched file
	for _, name := range []string{"sub/big.bin", "tiny.txt"} {
		final := filepath.Join(dir, filepath.FromSlash(name))
		part := filepath.Join(filepath.Dir(final), "."+filepath.Base(final)+".haulpass-part")
		if err := os.Rename(final, part); err != nil {
			t.Fatal(err)
		}
	}
	// stamped in the ledger, gone altogether, including an empty file
	os.Remove(filepath.Join(dir, "exact.bin"))
	os.Remove(filepath.Join(dir, "empty.bin"))

	var notes int
	res, err := hauler.Haul(context.Background(), agent.Local{}, opt, []string{src}, func(e hauler.Event) {
		if e.Kind == hauler.Note && strings.Contains(e.Message, "the ledger lists this file") {
			notes++
		}
	})
	if err != nil || res.Sent != 4 || res.Skipped != len(content)-4 || notes != 4 {
		t.Fatalf("%+v %v notes=%d", res, err, notes)
	}
	checkTarget(t, root, "sha256", content)
}

func TestMissingFileWithDifferentSourceNeedsOverwrite(t *testing.T) {
	src, content := makeTree(t)
	root := t.TempDir()
	opt := options(root, "sha256")
	if _, err := hauler.Haul(context.Background(), agent.Local{}, opt, []string{src}, nil); err != nil {
		t.Fatal(err)
	}
	os.Remove(filepath.Join(root, "videos", "trip", "tiny.txt"))
	content["tiny.txt"] = []byte("not what the ledger lists")
	os.WriteFile(filepath.Join(src, "tiny.txt"), content["tiny.txt"], 0o600)
	if _, err := hauler.Haul(context.Background(), agent.Local{}, opt, []string{src}, nil); err == nil || !strings.Contains(err.Error(), "in the ledger but missing") {
		t.Fatalf("not refused: %v", err)
	}
	opt.Overwrite = true
	if _, err := hauler.Haul(context.Background(), agent.Local{}, opt, []string{src}, nil); err != nil {
		t.Fatal(err)
	}
	checkTarget(t, root, "sha256", content)
}

func TestUntrackedFileOnTheTargetIsRefused(t *testing.T) {
	src, content := makeTree(t)
	root := t.TempDir()
	dir := filepath.Join(root, "videos", "trip")
	os.MkdirAll(dir, 0o755)
	os.WriteFile(filepath.Join(dir, "tiny.txt"), []byte("put here by hand"), 0o644)
	opt := options(root, "sha256")
	if _, err := hauler.Haul(context.Background(), agent.Local{}, opt, []string{src}, nil); err == nil || !strings.Contains(err.Error(), "not in the ledger") {
		t.Fatalf("not refused: %v", err)
	}
	if b, _ := os.ReadFile(filepath.Join(dir, "tiny.txt")); string(b) != "put here by hand" {
		t.Fatal("a refused transfer touched the file")
	}
	opt.Overwrite = true
	if _, err := hauler.Haul(context.Background(), agent.Local{}, opt, []string{src}, nil); err != nil {
		t.Fatal(err)
	}
	checkTarget(t, root, "sha256", content)
}
