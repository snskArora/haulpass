// Package hashes provides the whole-file hashes a ledger can use.
package hashes

import (
	"crypto/sha256"
	"fmt"
	"hash"

	"github.com/zeebo/blake3"
	"github.com/zeebo/xxh3"
)

const (
	SHA256 = "sha256"
	XXH3   = "xxh3-128"
	BLAKE3 = "blake3"
)

func New(algo string) (hash.Hash, error) {
	switch algo {
	case "", SHA256:
		return sha256.New(), nil
	case XXH3:
		return &xxh128{h: xxh3.New()}, nil
	case BLAKE3:
		return blake3.New(), nil
	}
	return nil, fmt.Errorf("unknown hash %q (want %s, %s or %s)", algo, SHA256, XXH3, BLAKE3)
}

func Name(algo string) string {
	if algo == "" {
		return SHA256
	}
	return algo
}

type xxh128 struct{ h *xxh3.Hasher }

func (x *xxh128) Write(p []byte) (int, error) { return x.h.Write(p) }
func (x *xxh128) Reset()                      { x.h.Reset() }
func (x *xxh128) Size() int                   { return 16 }
func (x *xxh128) BlockSize() int              { return x.h.BlockSize() }
func (x *xxh128) Sum(b []byte) []byte {
	s := x.h.Sum128().Bytes()
	return append(b, s[:]...)
}
