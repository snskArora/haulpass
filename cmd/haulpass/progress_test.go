package main

import (
	"bytes"
	"crypto/ecdsa"
	"crypto/ed25519"
	"crypto/elliptic"
	"crypto/rand"
	"os"
	"path/filepath"
	"reflect"
	"testing"
	"time"

	"golang.org/x/crypto/ssh"
	"golang.org/x/crypto/ssh/knownhosts"

	"github.com/snskArora/haulpass/internal/hauler"
)

func TestProgressLineCountsBytesOfTheWholeHaul(t *testing.T) {
	var out bytes.Buffer
	p := newProgress(&out, func() int { return 100 })
	at := time.Unix(1000, 0)
	p.now = func() time.Time { return at }
	p.planned(hauler.Event{Path: "a", Total: 3 << 30})
	p.planned(hauler.Event{Path: "b", Total: 1 << 30})
	p.update(hauler.Event{Kind: hauler.Hauling, Path: "a", Bytes: 1 << 30})
	at = at.Add(2 * time.Second)
	p.update(hauler.Event{Kind: hauler.Hauling, Path: "a", Bytes: 2 << 30})
	p.update(hauler.Event{Kind: hauler.Stamped, Path: "b", Bytes: 1 << 30})

	want := "[==============================>         ]  75%  (1/2 files) (3.0/4.0 GiB)  1.5 GiB/s  ETA 0:01"
	if got := p.line(at); got != want {
		t.Fatalf("line\n got %q\nwant %q", got, want)
	}
	// a file sent again after failing customs starts over and must not count twice
	p.update(hauler.Event{Kind: hauler.Hauling, Path: "a", Bytes: 1 << 20})
	if p.sent != 1<<30+1<<20 {
		t.Fatalf("sent = %d after a resend", p.sent)
	}
	p.width = func() int { return 30 }
	if got := p.line(at); len(got) > 29 {
		t.Fatalf("line is %d wide on a 30 column terminal: %q", len(got), got)
	}
}

func TestKnownAlgorithmsFollowKnownHosts(t *testing.T) {
	pub, _, _ := ed25519.GenerateKey(rand.Reader)
	ed, _ := ssh.NewPublicKey(pub)
	ec, _ := ecdsa.GenerateKey(elliptic.P256(), rand.Reader)
	ecPub, _ := ssh.NewPublicKey(&ec.PublicKey)
	path := filepath.Join(t.TempDir(), "known_hosts")
	lines := knownhosts.Line([]string{"10.9.8.7"}, ed) + "\n" + knownhosts.Line([]string{"[other]:2222"}, ecPub) + "\n"
	if err := os.WriteFile(path, []byte(lines), 0o600); err != nil {
		t.Fatal(err)
	}
	check, err := knownhosts.New(path)
	if err != nil {
		t.Fatal(err)
	}
	for addr, want := range map[string][]string{
		"10.9.8.7:22": {ssh.KeyAlgoED25519},
		"other:2222":  {ssh.KeyAlgoECDSA256},
		"unknown:22":  nil,
	} {
		if got := knownAlgorithms(check, addr); !reflect.DeepEqual(got, want) {
			t.Errorf("%s: got %v, want %v", addr, got, want)
		}
	}
}
