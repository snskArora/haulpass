//go:build !linux

package fsx

import (
	"errors"
	"math"
	"os"
	"time"
)

func Changed(fi os.FileInfo) time.Time { return fi.ModTime() }

func DropCache(f *os.File) {}

func RenameNoReplace(from, to string) error { return linkRename(from, to) }

func FreeBytes(path string) (uint64, error) { return math.MaxUint64, nil }

func Device(path string) (uint64, bool) { return 0, false }

var ErrLocked = errors.New("locked by another process")

func Lock(f *os.File, wait bool) error { return nil }

func Unlock(f *os.File) {}

func Rotational(path string) bool { return false }
