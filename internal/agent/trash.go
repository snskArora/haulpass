package agent

import (
	"bufio"
	"fmt"
	"os"
	"path/filepath"
	"strconv"
	"strings"
	"time"
)

const (
	trashDir       = "trash"
	trashElsewhere = "elsewhere"
)

// trash moves a file that is about to be replaced out of the way and returns where it went, relative to the root.
// With no retention the file is deleted. The trash folder is tried first; when the file cannot be renamed into it
// (a pool can refuse renames across its disks) the file stays in its own folder under a hidden name, noted in a list.
func (s *state) trash(full, rel string) (string, error) {
	if s.trashFor <= 0 {
		return "", os.Remove(full)
	}
	base := filepath.Join(s.root, StateDir, trashDir)
	var stamp, dst string
	for ts := time.Now().Unix(); ; ts++ {
		// a second copy of the same path trashed within one second must not land on the first
		stamp = strconv.FormatInt(ts, 10)
		dst = filepath.Join(base, stamp, filepath.FromSlash(rel))
		if _, err := os.Lstat(dst); err != nil {
			break
		}
	}
	if err := os.MkdirAll(filepath.Dir(dst), 0o755); err != nil {
		return "", err
	}
	if err := os.Rename(full, dst); err == nil {
		return filepath.ToSlash(strings.TrimPrefix(dst, s.root+string(filepath.Separator))), nil
	}
	beside := filepath.Join(filepath.Dir(full), "."+filepath.Base(full)+"."+stamp+trashSuffix)
	if err := os.Rename(full, beside); err != nil {
		return "", err
	}
	besideRel := filepath.ToSlash(strings.TrimPrefix(beside, s.root+string(filepath.Separator)))
	f, err := os.OpenFile(filepath.Join(base, trashElsewhere), os.O_WRONLY|os.O_APPEND|os.O_CREATE, 0o644)
	if err != nil {
		return besideRel, err
	}
	defer f.Close()
	_, err = fmt.Fprintf(f, "%s\t%s\n", stamp, besideRel)
	return besideRel, err
}

// PurgeTrash is purgeTrash for the housekeeping command.
func PurgeTrash(root string, keep time.Duration, now time.Time) { purgeTrash(root, keep, now) }

// purgeTrash deletes trashed files older than keep. Errors are ignored: whatever is left is tried again next time.
func purgeTrash(root string, keep time.Duration, now time.Time) {
	base := filepath.Join(root, StateDir, trashDir)
	cutoff := now.Add(-keep).Unix()
	ents, err := os.ReadDir(base)
	if err != nil {
		return
	}
	for _, e := range ents {
		if ts, err := strconv.ParseInt(e.Name(), 10, 64); err == nil && e.IsDir() && ts <= cutoff {
			os.RemoveAll(filepath.Join(base, e.Name()))
		}
	}
	list := filepath.Join(base, trashElsewhere)
	f, err := os.Open(list)
	if err != nil {
		return
	}
	var keepLines []string
	sc := bufio.NewScanner(f)
	for sc.Scan() {
		stamp, rel, ok := strings.Cut(sc.Text(), "\t")
		ts, err := strconv.ParseInt(stamp, 10, 64)
		if !ok || err != nil {
			continue
		}
		if ts > cutoff {
			keepLines = append(keepLines, sc.Text())
			continue
		}
		if strings.HasSuffix(rel, trashSuffix) && !strings.Contains(rel, "..") {
			os.Remove(filepath.Join(root, filepath.FromSlash(rel)))
		}
	}
	f.Close()
	if len(keepLines) == 0 {
		os.Remove(list)
		return
	}
	os.WriteFile(list, []byte(strings.Join(keepLines, "\n")+"\n"), 0o644)
}
