package hauler_test

import (
	"bytes"
	"context"
	"crypto/ed25519"
	"crypto/rand"
	"crypto/sha256"
	"encoding/hex"
	"errors"
	"fmt"
	"io/fs"
	"net"
	"os"
	"path/filepath"
	"strings"
	"sync"
	"sync/atomic"
	"testing"
	"time"

	"golang.org/x/crypto/ssh"

	"github.com/snskArora/haulpass/internal/agent"
	"github.com/snskArora/haulpass/internal/hashes"
	"github.com/snskArora/haulpass/internal/hauler"
	"github.com/snskArora/haulpass/internal/transport"
)

const chunk = 64 << 10

var sizes = map[string]int{
	"empty.bin":         0,
	"tiny.txt":          10,
	"exact.bin":         chunk,
	"sub/big.bin":       3*chunk + 7,
	"sub/deep/é name.x": 2*chunk - 1,
}

func makeTree(t *testing.T) (dir string, content map[string][]byte) {
	t.Helper()
	dir = filepath.Join(t.TempDir(), "trip")
	content = map[string][]byte{}
	for name, n := range sizes {
		b := make([]byte, n)
		rand.Read(b)
		p := filepath.Join(dir, filepath.FromSlash(name))
		if err := os.MkdirAll(filepath.Dir(p), 0o755); err != nil {
			t.Fatal(err)
		}
		if err := os.WriteFile(p, b, 0o600); err != nil {
			t.Fatal(err)
		}
		content[name] = b
	}
	return dir, content
}

func options(root, hash string) hauler.Options {
	return hauler.Options{Root: root, Dest: "videos/trip", Hash: hash, Streams: 3, ChunkSize: chunk, MemoryCap: 8 * chunk}
}

func checkTarget(t *testing.T, root, hash string, content map[string][]byte) {
	t.Helper()
	ledger, err := os.ReadFile(filepath.Join(root, ".manifest."+hash))
	if err != nil {
		t.Fatal(err)
	}
	if n := strings.Count(string(ledger), "\n"); n != len(content) {
		t.Fatalf("ledger has %d lines, want %d:\n%s", n, len(content), ledger)
	}
	for name, want := range content {
		p := filepath.Join(root, "videos", "trip", filepath.FromSlash(name))
		got, err := os.ReadFile(p)
		if err != nil {
			t.Fatal(err)
		}
		if !bytes.Equal(got, want) {
			t.Fatalf("%s differs on the target", name)
		}
		fi, _ := os.Stat(p)
		if fi.Mode().Perm() != 0o644 {
			t.Errorf("%s has mode %v", name, fi.Mode().Perm())
		}
		h, _ := hashes.New(hash)
		h.Write(want)
		line := hex.EncodeToString(h.Sum(nil)) + "  ./videos/trip/" + name + "\n"
		if !strings.Contains(string(ledger), line) {
			t.Fatalf("ledger lacks %q", line)
		}
	}
	noParts(t, root)
}

func noParts(t *testing.T, root string) {
	t.Helper()
	filepath.WalkDir(root, func(p string, d fs.DirEntry, err error) error {
		if err == nil && strings.HasSuffix(p, ".haulpass-part") {
			t.Errorf("leftover part file %s", p)
		}
		return nil
	})
}

func TestSendEveryHash(t *testing.T) {
	for _, hash := range []string{hashes.SHA256, hashes.XXH3, hashes.BLAKE3} {
		t.Run(hash, func(t *testing.T) {
			src, content := makeTree(t)
			root := t.TempDir()
			res, err := hauler.Haul(context.Background(), agent.Local{}, options(root, hash), []string{src}, nil)
			if err != nil {
				t.Fatal(err)
			}
			if res.Sent != len(content) || res.Skipped != 0 {
				t.Fatalf("%+v", res)
			}
			checkTarget(t, root, hash, content)
		})
	}
}

func TestSha256LedgerMatchesSha256sum(t *testing.T) {
	src, content := makeTree(t)
	root := t.TempDir()
	if _, err := hauler.Haul(context.Background(), agent.Local{}, options(root, "sha256"), []string{src}, nil); err != nil {
		t.Fatal(err)
	}
	ledger, _ := os.ReadFile(filepath.Join(root, ".manifest.sha256"))
	sum := sha256.Sum256(content["tiny.txt"])
	if !strings.Contains(string(ledger), hex.EncodeToString(sum[:])+"  ./videos/trip/tiny.txt\n") {
		t.Fatalf("not in sha256sum format:\n%s", ledger)
	}
}

func TestRerunSkipsAndChangedSourceIsRefused(t *testing.T) {
	src, content := makeTree(t)
	root := t.TempDir()
	opt := options(root, "sha256")
	if _, err := hauler.Haul(context.Background(), agent.Local{}, opt, []string{src}, nil); err != nil {
		t.Fatal(err)
	}
	// a rerun reads the originals to compare them before it skips; that work is reported, and it can be stopped
	var said, last string
	res, err := hauler.Haul(context.Background(), agent.Local{}, opt, []string{src}, func(e hauler.Event) {
		switch e.Kind {
		case hauler.Note:
			said += e.Message
		case hauler.Comparing:
			if e.Message != "" {
				last = e.Message
			}
		}
	})
	if err != nil || res.Skipped != len(content) || res.Sent != 0 {
		t.Fatalf("rerun: %+v %v", res, err)
	}
	if !strings.Contains(said, "reading the originals here to compare") || !strings.HasPrefix(last, fmt.Sprintf("%d/%d files", len(content), len(content))) {
		t.Fatalf("the comparison was not reported: note %q, last progress %q", said, last)
	}
	stopped, stop := context.WithCancel(context.Background())
	stop()
	if _, err := hauler.Haul(stopped, agent.Local{}, opt, []string{src}, nil); err == nil {
		t.Fatal("a cancelled haul went through its comparison")
	}
	checkTarget(t, root, "sha256", content)

	if err := os.WriteFile(filepath.Join(src, "tiny.txt"), []byte("different"), 0o600); err != nil {
		t.Fatal(err)
	}
	_, err = hauler.Haul(context.Background(), agent.Local{}, opt, []string{src}, nil)
	if err == nil || !strings.Contains(err.Error(), "tiny.txt (different content)") {
		t.Fatalf("conflict not refused: %v", err)
	}
	checkTarget(t, root, "sha256", content)
}

func TestSameContentElsewhereWarnsAndCopies(t *testing.T) {
	src, _ := makeTree(t)
	root := t.TempDir()
	opt := options(root, "sha256")
	if _, err := hauler.Haul(context.Background(), agent.Local{}, opt, []string{src}, nil); err != nil {
		t.Fatal(err)
	}
	opt.Dest = "elsewhere"
	var warned atomic.Bool
	res, err := hauler.Haul(context.Background(), agent.Local{}, opt, []string{filepath.Join(src, "tiny.txt")}, func(e hauler.Event) {
		if e.Kind == hauler.Warning && strings.Contains(e.Message, "videos/trip/tiny.txt") {
			warned.Store(true)
		}
	})
	if err != nil || res.Sent != 1 || !warned.Load() {
		t.Fatalf("%+v %v warned=%v", res, err, warned.Load())
	}
}

func TestPreflightRefusals(t *testing.T) {
	src, _ := makeTree(t)
	root := t.TempDir()
	opt := options(root, "sha256")
	opt.RequirePaths = []string{".branch-a"}
	if _, err := hauler.Haul(context.Background(), agent.Local{}, opt, []string{src}, nil); err == nil || !strings.Contains(err.Error(), ".branch-a") {
		t.Fatalf("missing required path not refused: %v", err)
	}
	opt.RequirePaths = nil
	opt.MinFree = 1 << 62
	if _, err := hauler.Haul(context.Background(), agent.Local{}, opt, []string{src}, nil); err == nil || !strings.Contains(err.Error(), "not enough space") {
		t.Fatalf("space shortage not refused: %v", err)
	}
	if ents, _ := os.ReadDir(filepath.Join(root, "videos")); len(ents) != 0 {
		t.Fatal("a refused transfer wrote files")
	}
}

// The room is that of the filesystem the files land on. The refusal names the folder it was measured at: the
// deepest one on the way to the destination that exists, which is the root only when nothing below it does.
func TestSpaceShortageNamesTheFolderThatWasMeasured(t *testing.T) {
	src, _ := makeTree(t)
	root, err := filepath.EvalSymlinks(t.TempDir())
	if err != nil {
		t.Fatal(err)
	}
	opt := options(root, "sha256")
	opt.MinFree = 1 << 62
	_, err = hauler.Haul(context.Background(), agent.Local{}, opt, []string{src}, nil)
	if err == nil || !strings.Contains(err.Error(), "free on the filesystem that holds "+root+", ") {
		t.Fatalf("with no destination yet: %v", err)
	}
	if strings.Contains(err.Error(), "bytes") {
		t.Fatalf("sizes are not in readable units: %v", err)
	}
	if err := os.MkdirAll(filepath.Join(root, "videos"), 0o755); err != nil {
		t.Fatal(err)
	}
	_, err = hauler.Haul(context.Background(), agent.Local{}, opt, []string{src}, nil)
	if err == nil || !strings.Contains(err.Error(), "free on the filesystem that holds "+filepath.Join(root, "videos")+",") {
		t.Fatalf("with part of the destination there: %v", err)
	}
}

func TestSecondClientIsLockedOut(t *testing.T) {
	src, _ := makeTree(t)
	root := t.TempDir()
	started := make(chan struct{})
	release := make(chan struct{})
	var once sync.Once
	slow := agent.Local{Options: agent.Options{BeforeInspect: func(string) {
		once.Do(func() { close(started); <-release })
	}}}
	done := make(chan error, 1)
	go func() {
		_, err := hauler.Haul(context.Background(), slow, options(root, "sha256"), []string{src}, nil)
		done <- err
	}()
	<-started
	_, err := hauler.Haul(context.Background(), agent.Local{}, options(root, "sha256"), []string{src}, nil)
	close(release)
	if err == nil || !strings.Contains(err.Error(), "another transfer") {
		t.Fatalf("second client not refused: %v", err)
	}
	if err := <-done; err != nil {
		t.Fatal(err)
	}
}

type faulty struct {
	inner transport.Dialer
	wrap  func(transport.Stream) transport.Stream
}

func (f faulty) Dial(ctx context.Context) (transport.Stream, error) {
	s, err := f.inner.Dial(ctx)
	if err != nil {
		return nil, err
	}
	return f.wrap(s), nil
}

type corrupting struct {
	transport.Stream
	armed *atomic.Bool
}

func (c corrupting) Write(p []byte) (int, error) {
	if len(p) >= chunk && c.armed.CompareAndSwap(true, false) {
		q := bytes.Clone(p)
		q[len(q)/2] ^= 0xff
		_, err := c.Stream.Write(q)
		return len(p), err
	}
	return c.Stream.Write(p)
}

func TestChunkDamagedInTransitIsResent(t *testing.T) {
	src, content := makeTree(t)
	root := t.TempDir()
	var armed atomic.Bool
	armed.Store(true)
	d := faulty{agent.Local{}, func(s transport.Stream) transport.Stream { return corrupting{s, &armed} }}
	if _, err := hauler.Haul(context.Background(), d, options(root, "sha256"), []string{src}, nil); err != nil {
		t.Fatal(err)
	}
	if armed.Load() {
		t.Fatal("fault was never injected")
	}
	checkTarget(t, root, "sha256", content)
}

type dropping struct {
	transport.Stream
	writes *atomic.Int32
}

func (d dropping) Write(p []byte) (int, error) {
	if d.writes.Add(1) == 9 {
		d.Stream.Close()
		return 0, errors.New("connection reset")
	}
	return d.Stream.Write(p)
}

func TestDroppedConnectionIsReplaced(t *testing.T) {
	src, content := makeTree(t)
	root := t.TempDir()
	var writes atomic.Int32
	d := faulty{agent.Local{}, func(s transport.Stream) transport.Stream { return dropping{s, &writes} }}
	if _, err := hauler.Haul(context.Background(), d, options(root, "sha256"), []string{src}, nil); err != nil {
		t.Fatal(err)
	}
	if writes.Load() < 9 {
		t.Fatal("fault was never injected")
	}
	checkTarget(t, root, "sha256", content)
}

func damage(part string) {
	b, err := os.ReadFile(part)
	if err != nil || len(b) == 0 {
		return
	}
	b[len(b)/2] ^= 0xff
	os.WriteFile(part, b, 0o644)
}

func TestDamageOnDiskIsCaughtAndFileResent(t *testing.T) {
	src, content := makeTree(t)
	root := t.TempDir()
	var once sync.Once
	var hit atomic.Bool
	d := agent.Local{Options: agent.Options{BeforeInspect: func(part string) {
		if strings.Contains(part, "big.bin") {
			once.Do(func() { damage(part); hit.Store(true) })
		}
	}}}
	if _, err := hauler.Haul(context.Background(), d, options(root, "sha256"), []string{src}, nil); err != nil {
		t.Fatal(err)
	}
	if !hit.Load() {
		t.Fatal("fault was never injected")
	}
	checkTarget(t, root, "sha256", content)
}

func TestPersistentDamageIsNeverRecorded(t *testing.T) {
	src, content := makeTree(t)
	root := t.TempDir()
	d := agent.Local{Options: agent.Options{BeforeInspect: func(part string) {
		if strings.Contains(part, "big.bin") {
			damage(part)
		}
	}}}
	res, err := hauler.Haul(context.Background(), d, options(root, "sha256"), []string{src}, nil)
	if err == nil || len(res.Failed) != 1 || res.Failed["videos/trip/sub/big.bin"] == nil {
		t.Fatalf("%+v %v", res, err)
	}
	if _, err := os.Stat(filepath.Join(root, "videos", "trip", "sub", "big.bin")); !errors.Is(err, fs.ErrNotExist) {
		t.Fatal("a file that failed verification was put in place")
	}
	ledger, _ := os.ReadFile(filepath.Join(root, ".manifest.sha256"))
	if strings.Contains(string(ledger), "big.bin") {
		t.Fatal("a file that failed verification was recorded")
	}
	if res.Sent != len(content)-1 {
		t.Fatalf("other files should still be committed: %+v", res)
	}
	noParts(t, root)
}

func sshServer(t *testing.T, password string) (addr string, key ssh.PublicKey) {
	t.Helper()
	_, priv, err := ed25519.GenerateKey(rand.Reader)
	if err != nil {
		t.Fatal(err)
	}
	signer, err := ssh.NewSignerFromKey(priv)
	if err != nil {
		t.Fatal(err)
	}
	cfg := &ssh.ServerConfig{PasswordCallback: func(_ ssh.ConnMetadata, p []byte) (*ssh.Permissions, error) {
		if string(p) == password {
			return nil, nil
		}
		return nil, errors.New("denied")
	}}
	cfg.AddHostKey(signer)
	ln, err := net.Listen("tcp", "127.0.0.1:0")
	if err != nil {
		t.Skip("cannot listen on localhost:", err)
	}
	t.Cleanup(func() { ln.Close() })
	go func() {
		for {
			c, err := ln.Accept()
			if err != nil {
				return
			}
			go func() {
				sc, chans, reqs, err := ssh.NewServerConn(c, cfg)
				if err != nil {
					return
				}
				defer sc.Close()
				go ssh.DiscardRequests(reqs)
				for nc := range chans {
					if nc.ChannelType() != "session" {
						nc.Reject(ssh.UnknownChannelType, "")
						continue
					}
					ch, creqs, err := nc.Accept()
					if err != nil {
						continue
					}
					go func() {
						for req := range creqs {
							if req.Type != "exec" {
								req.Reply(false, nil)
								continue
							}
							req.Reply(true, nil)
							go func() {
								agent.Serve(ch, agent.Options{})
								ch.SendRequest("exit-status", false, ssh.Marshal(struct{ Status uint32 }{0}))
								ch.Close()
							}()
						}
					}()
				}
			}()
		}
	}()
	return ln.Addr().String(), signer.PublicKey()
}

func TestSendOverSSHAsksForThePasswordOnce(t *testing.T) {
	addr, key := sshServer(t, "s3cret")
	src, content := makeTree(t)
	root := t.TempDir()
	var prompts atomic.Int32
	d := &transport.SSH{
		Addr: addr, User: "someone", HostKey: ssh.FixedHostKey(key), Command: "haulpass agent",
		Auth: transport.PasswordAuth(func() (string, error) { prompts.Add(1); return "s3cret", nil }),
	}
	if _, err := hauler.Haul(context.Background(), d, options(root, "xxh3-128"), []string{src}, nil); err != nil {
		t.Fatal(err)
	}
	if prompts.Load() != 1 {
		t.Fatalf("password asked %d times", prompts.Load())
	}
	checkTarget(t, root, "xxh3-128", content)

	bad := &transport.SSH{
		Addr: addr, User: "someone", HostKey: ssh.FixedHostKey(key), Command: "haulpass agent",
		Auth: transport.PasswordAuth(func() (string, error) { return "wrong", nil }),
	}
	if _, err := hauler.Haul(context.Background(), bad, options(t.TempDir(), "sha256"), []string{src}, nil); err == nil {
		t.Fatal("wrong password accepted")
	}
}

type dropFirst struct {
	transport.Stream
	armed  *atomic.Bool
	writes int
}

func (d *dropFirst) Write(p []byte) (int, error) {
	if d.writes++; d.writes == 4 && d.armed.CompareAndSwap(true, false) {
		d.Stream.Close()
		return 0, errors.New("connection reset")
	}
	return d.Stream.Write(p)
}

// The first stream holds the root's lock. When it drops, its replacement must hold the lock again.
func TestLockSurvivesLosingTheFirstConnection(t *testing.T) {
	src, content := makeTree(t)
	root := t.TempDir()
	var armed atomic.Bool
	armed.Store(true)
	var dials atomic.Int32
	d := faulty{agent.Local{}, func(s transport.Stream) transport.Stream {
		if dials.Add(1) == 1 {
			return &dropFirst{Stream: s, armed: &armed}
		}
		return s
	}}
	opt := options(root, "sha256")
	opt.Streams = 1
	checked := false
	_, err := hauler.Haul(context.Background(), d, opt, []string{src}, func(e hauler.Event) {
		if e.Kind == hauler.Stamped && !armed.Load() && !checked {
			checked = true
			if _, err := hauler.Haul(context.Background(), agent.Local{}, options(root, "sha256"), []string{src}, nil); err == nil || !strings.Contains(err.Error(), "another transfer") {
				t.Errorf("a second client got in after the first connection was replaced: %v", err)
			}
		}
	})
	if err != nil || armed.Load() || !checked {
		t.Fatalf("%v armed=%v checked=%v", err, armed.Load(), checked)
	}
	checkTarget(t, root, "sha256", content)
}

func TestBrowserListsBelowTheRootWithoutTakingTheLock(t *testing.T) {
	src, _ := makeTree(t)
	root := t.TempDir()
	opt := options(root, "sha256")
	if _, err := hauler.Haul(context.Background(), agent.Local{}, opt, []string{src}, nil); err != nil {
		t.Fatal(err)
	}
	os.WriteFile(filepath.Join(root, "videos", "trip", "loose.txt"), []byte("x"), 0o644)
	b, err := hauler.Browse(context.Background(), agent.Local{}, opt)
	if err != nil {
		t.Fatal(err)
	}
	defer b.Close()
	top, err := b.List("")
	if err != nil || len(top) != 1 || top[0].Name != "videos" || !top[0].Dir {
		t.Fatalf("root listing shows haulpass's own files or misses the folder: %+v %v", top, err)
	}
	ents, err := b.List("videos/trip")
	if err != nil {
		t.Fatal(err)
	}
	seen := map[string]hauler.Entry{}
	for _, e := range ents {
		seen[e.Name] = e
	}
	if !seen["sub"].Dir || !seen["tiny.txt"].Stamped || seen["loose.txt"].Stamped || seen["loose.txt"].Name == "" {
		t.Fatalf("listing wrong: %+v", ents)
	}
	if _, err := b.List("../outside"); err == nil {
		t.Fatal("a path outside the root was listed")
	}
	if _, err := os.Stat(filepath.Join(t.TempDir(), ".haulpass")); err == nil {
		t.Fatal("unexpected state folder")
	}
	// a haul still runs while the browser is open
	os.WriteFile(filepath.Join(src, "new.txt"), []byte("new"), 0o644)
	if _, err := hauler.Haul(context.Background(), agent.Local{}, opt, []string{src}, nil); err != nil {
		t.Fatal("haul beside an open browser:", err)
	}
}

func TestHaulingAFileOntoItselfIsRefused(t *testing.T) {
	root := t.TempDir()
	os.MkdirAll(filepath.Join(root, "docs"), 0o755)
	os.WriteFile(filepath.Join(root, "docs", "a.txt"), []byte("a"), 0o644)
	opt := options(root, "sha256")
	opt.Dest, opt.SameMachine = "docs", true
	_, err := hauler.Haul(context.Background(), agent.Local{}, opt, []string{filepath.Join(root, "docs")}, nil)
	if err == nil || !strings.Contains(err.Error(), "same file") {
		t.Fatalf("not refused: %v", err)
	}
	if _, err := os.Stat(filepath.Join(root, ".manifest.sha256")); err == nil {
		t.Fatal("a refused haul wrote a ledger")
	}
	opt.Dest = "copy"
	if _, err := hauler.Haul(context.Background(), agent.Local{}, opt, []string{filepath.Join(root, "docs")}, nil); err != nil {
		t.Fatal("a different folder on the same machine must work:", err)
	}
}

func TestBandwidthLimitSlowsTheHaul(t *testing.T) {
	src := t.TempDir()
	os.WriteFile(filepath.Join(src, "big.bin"), bytes.Repeat([]byte{7}, 3<<20), 0o644)
	opt := options(t.TempDir(), "sha256")
	opt.ChunkSize, opt.Compression, opt.BatchBelow, opt.Limit = 1<<20, hauler.CompressOff, -1, 2<<20
	start := time.Now()
	if _, err := hauler.Haul(context.Background(), agent.Local{}, opt, []string{src}, nil); err != nil {
		t.Fatal(err)
	}
	if took := time.Since(start); took < 900*time.Millisecond {
		t.Fatalf("3 MiB at 2 MiB/s finished in %v", took)
	}
}

func TestAConflictHoldsBackOnlyItsFileWhileTheRestTravels(t *testing.T) {
	src, content := makeTree(t)
	root := t.TempDir()
	opt := options(root, "sha256")
	if _, err := hauler.Haul(context.Background(), agent.Local{}, opt, []string{src}, nil); err != nil {
		t.Fatal(err)
	}
	old := content["tiny.txt"]
	os.WriteFile(filepath.Join(src, "tiny.txt"), []byte("different"), 0o600)
	os.WriteFile(filepath.Join(src, "fresh.txt"), []byte("fresh"), 0o600)
	res, err := hauler.Haul(context.Background(), agent.Local{}, opt, []string{src}, nil)
	var ce *hauler.ConflictError
	if !errors.As(err, &ce) || len(ce.Rels) != 1 || ce.Rels[0] != "videos/trip/tiny.txt" {
		t.Fatalf("the changed file was not held back: %v", err)
	}
	if res == nil || res.Sent != 1 || res.Skipped != len(content)-1 {
		t.Fatalf("the rest of the haul did not go through: %+v", res)
	}
	if b, _ := os.ReadFile(filepath.Join(root, "videos", "trip", "tiny.txt")); !bytes.Equal(b, old) {
		t.Fatal("the file held back was touched on the target")
	}
	// the answer to the conflict sends just that file
	opt.Overwrite, opt.Only = true, ce.Rels
	res, err = hauler.Haul(context.Background(), agent.Local{}, opt, []string{src}, nil)
	if err != nil || res.Sent != 1 || res.Skipped != 0 {
		t.Fatalf("replacing the file held back: %+v %v", res, err)
	}
	content["tiny.txt"], content["fresh.txt"] = []byte("different"), []byte("fresh")
	checkTarget(t, root, "sha256", content)
}

func TestAFileThatJoinsLateIsRefusedWhenTheSpaceIsSpokenFor(t *testing.T) {
	src, content := makeTree(t)
	root := t.TempDir()
	opt := options(root, "sha256")
	if _, err := hauler.Haul(context.Background(), agent.Local{}, opt, []string{src}, nil); err != nil {
		t.Fatal(err)
	}
	// the target lost a file its ledger lists, so the original has to travel again once it was compared
	os.Remove(filepath.Join(root, "videos", "trip", "sub", "big.bin"))
	opt.MinFree = 1 << 60
	res, err := hauler.Haul(context.Background(), agent.Local{}, opt, []string{src}, nil)
	if err == nil || res == nil || res.Failed["videos/trip/sub/big.bin"] == nil || !strings.Contains(res.Failed["videos/trip/sub/big.bin"].Error(), "not enough space") {
		t.Fatalf("no refusal for want of space: %+v %v", res, err)
	}
	if res.Skipped != len(content)-1 {
		t.Fatalf("the files already there were not skipped: %+v", res)
	}
}
