package plugin

import (
	"context"
	"errors"
	"fmt"
	"os"
	"os/exec"
	"path/filepath"
	"runtime"
	"strings"
	"sync"
	"testing"
	"time"
)

// The test binary is its own plugin: started with HAULPASS_TEST_PLUGIN set, it serves and never runs a test.
func TestMain(m *testing.M) {
	mode := os.Getenv("HAULPASS_TEST_PLUGIN")
	if mode == "" {
		os.Exit(m.Run())
	}
	real := os.Stdout
	switch mode {
	case "junk":
		fmt.Fprintln(real, "Usage: not a plugin at all")
		time.Sleep(5 * time.Second)
	case "silent":
		time.Sleep(30 * time.Second)
	case "future":
		fmt.Fprintln(real, `{"protocol":7,"name":"future"}`)
		time.Sleep(5 * time.Second)
	case "badname":
		fmt.Fprintln(real, `{"protocol":1,"name":"../x"}`)
		time.Sleep(5 * time.Second)
	case "nosocket":
		fmt.Fprintln(real, `{"protocol":1,"name":"nosocket","transport":"socket"}`)
		time.Sleep(30 * time.Second)
	case "chatty":
		fmt.Fprintln(real, `{"protocol":1,"name":"chatty","supports":["after_haul"]}`)
		fmt.Fprintln(real, `{"ok":true,"note":"nobody asked"}`)
		time.Sleep(5 * time.Second)
	case "socket":
		Serve(&fake{mode: mode}, OverSocket())
	case "early":
		for i := range 50 {
			fmt.Fprintln(os.Stderr, "starting up", i)
		}
		Serve(&fake{mode: mode})
	default:
		Serve(&fake{mode: mode})
	}
	os.Exit(0)
}

type fake struct {
	mode string
	key  string
}

func (*fake) Name() string { return "fake" }

func (f *fake) Configure(settings map[string]string, ask Asker) error {
	if settings["url"] == "" {
		return errors.New("no url")
	}
	if f.key = settings["key"]; f.key == "" {
		var err error
		if f.key, err = ask("Key for "+settings["url"], true); err != nil {
			return fmt.Errorf("no key: %w", err)
		}
	}
	return nil
}

func (f *fake) AfterHaul(_ context.Context, r Report) (string, error) {
	fmt.Println("a stray print")
	switch f.mode {
	case "crash":
		fmt.Fprintln(os.Stderr, "something broke inside")
		os.Exit(3)
	case "hang":
		time.Sleep(30 * time.Second)
	case "socket":
		fmt.Fprintln(os.Stderr, "stdout is free")
	}
	if r.Failed > 0 {
		return "", errors.New("the haul had failures")
	}
	return fmt.Sprintf("%d files to %s with key %s", len(r.Stamped), r.Dest, f.key), nil
}

func load(t *testing.T, mode string, opt Options) (*Process, error) {
	t.Helper()
	self, err := os.Executable()
	if err != nil {
		t.Fatal(err)
	}
	t.Setenv("HAULPASS_TEST_PLUGIN", mode)
	p, err := Load(self, opt)
	if p != nil {
		t.Cleanup(func() { p.Close() })
	}
	return p, err
}

type logged struct {
	mu    sync.Mutex
	lines []string
}

func (l *logged) add(line string) {
	l.mu.Lock()
	l.lines = append(l.lines, line)
	l.mu.Unlock()
}

func (l *logged) has(part string) bool {
	for range 100 {
		l.mu.Lock()
		all := strings.Join(l.lines, "\n")
		l.mu.Unlock()
		if strings.Contains(all, part) {
			return true
		}
		time.Sleep(10 * time.Millisecond)
	}
	return false
}

func TestAProgramIsConfiguredAskedAndToldAboutHauls(t *testing.T) {
	for _, mode := range []string{"stdio", "socket"} {
		t.Run(mode, func(t *testing.T) {
			var log logged
			p, err := load(t, mode, Options{Version: "test", Log: log.add})
			if err != nil {
				t.Fatal(err)
			}
			if want := "fake, protocol 1, over " + mode + ", answers: configure, after_haul"; p.Describe() != want {
				t.Fatalf("%q, want %q", p.Describe(), want)
			}
			if err := p.Configure(nil, nil); err == nil || err.Error() != "no url" {
				t.Fatal("the plugin's own refusal did not come back:", err)
			}
			asked := 0
			err = p.Configure(map[string]string{"url": "http://x"}, func(q string, secret bool) (string, error) {
				asked++
				if q != "Key for http://x" || !secret {
					t.Errorf("asked %q secret=%v", q, secret)
				}
				return "", nil
			})
			if err != nil || asked != 1 {
				t.Fatal("an empty answer is still an answer:", err, asked)
			}
			err = p.Configure(map[string]string{"url": "http://x"}, func(string, bool) (string, error) { return "", errors.New("not a terminal") })
			if err == nil || err.Error() != "no key: not a terminal" {
				t.Fatal("a question that could not be asked:", err)
			}
			if err = p.Configure(map[string]string{"url": "http://x"}, func(string, bool) (string, error) { return "s3cret", nil }); err != nil {
				t.Fatal(err)
			}
			many := make([]string, 60000)
			for i := range many {
				many[i] = fmt.Sprintf("films/a rather long folder name/file number %d \"quoted\".mkv", i)
			}
			for range 2 {
				note, err := p.AfterHaul(context.Background(), Report{Dest: "films", Stamped: many})
				if err != nil || note != "60000 files to films with key s3cret" {
					t.Fatal(note, err)
				}
			}
			if _, err := p.AfterHaul(context.Background(), Report{Failed: 1}); err == nil || err.Error() != "the haul had failures" || !p.Alive() {
				t.Fatal("a plugin's error must not end it:", err, p.Alive())
			}
			if !log.has("plugin fake: a stray print") {
				t.Fatal("a print to standard output did not reach the log:", log.lines)
			}
			if mode == "socket" && !log.has("plugin fake: stdout is free") {
				t.Fatal(log.lines)
			}
			p.Close()
			if p.Alive() {
				t.Fatal("alive after Close")
			}
			if _, err := p.AfterHaul(context.Background(), Report{}); err == nil {
				t.Fatal("a closed plugin answered")
			}
		})
	}
}

func TestTheSocketFolderIsGoneOnceThePluginConnected(t *testing.T) {
	dir, err := os.MkdirTemp("", "hp")
	if err != nil {
		t.Fatal(err)
	}
	defer os.RemoveAll(dir)
	if len(dir) > 70 {
		t.Skip("the temporary folder is too deep for a socket path")
	}
	t.Setenv("XDG_RUNTIME_DIR", dir)
	if _, err := load(t, "socket", Options{}); err != nil {
		t.Fatal(err)
	}
	if left, _ := os.ReadDir(dir); len(left) != 0 {
		t.Fatal("left behind:", left[0].Name())
	}
}

func TestPluginsThatMisbehave(t *testing.T) {
	quick := Options{HelloTimeout: 2 * time.Second, AfterHaulTimeout: time.Second}
	for mode, want := range map[string]string{
		"junk":     `not a protocol message: "Usage: not a plugin at all"`,
		"silent":   `did not answer "hello" within 2s`,
		"future":   "answered with protocol 7, this haulpass speaks 1",
		"badname":  `gave the name "../x"`,
		"nosocket": "asked for a socket and did not connect to it within 2s",
	} {
		t.Run(mode, func(t *testing.T) {
			start := time.Now()
			p, err := load(t, mode, quick)
			if err == nil || !strings.Contains(err.Error(), want) || p != nil {
				t.Fatalf("got %v, want %q", err, want)
			}
			if time.Since(start) > 4*time.Second {
				t.Fatal("it took", time.Since(start))
			}
		})
	}
	t.Run("crash", func(t *testing.T) {
		p, err := load(t, "crash", quick)
		if err != nil {
			t.Fatal(err)
		}
		_, err = p.AfterHaul(context.Background(), Report{})
		if err == nil || !strings.Contains(err.Error(), "it stopped (exit status 3)") || !strings.Contains(err.Error(), "something broke inside") {
			t.Fatal(err)
		}
		if _, err = p.AfterHaul(context.Background(), Report{}); err == nil || !strings.Contains(err.Error(), "no longer running") || p.Alive() {
			t.Fatal(err)
		}
	})
	t.Run("hang", func(t *testing.T) {
		p, err := load(t, "hang", quick)
		if err != nil {
			t.Fatal(err)
		}
		start := time.Now()
		_, err = p.AfterHaul(context.Background(), Report{})
		if err == nil || !strings.Contains(err.Error(), `did not answer "after_haul" within 1s`) || time.Since(start) > 3*time.Second || p.Alive() {
			t.Fatal(err, time.Since(start))
		}
	})
	t.Run("cancelled", func(t *testing.T) {
		p, err := load(t, "hang", Options{})
		if err != nil {
			t.Fatal(err)
		}
		ctx, cancel := context.WithTimeout(context.Background(), 200*time.Millisecond)
		defer cancel()
		start := time.Now()
		if _, err = p.AfterHaul(ctx, Report{}); !errors.Is(err, context.DeadlineExceeded) || time.Since(start) > 3*time.Second {
			t.Fatal(err, time.Since(start))
		}
	})
	t.Run("chatty", func(t *testing.T) {
		p, err := load(t, "chatty", quick)
		if err != nil {
			t.Fatal(err)
		}
		time.Sleep(200 * time.Millisecond)
		if _, err = p.AfterHaul(context.Background(), Report{}); err == nil || !strings.Contains(err.Error(), "nobody asked for") {
			t.Fatal(err)
		}
	})
}

func TestWhatIsNotAProgram(t *testing.T) {
	dir := t.TempDir()
	if _, err := Load("relative/plugin", Options{}); err == nil || !strings.Contains(err.Error(), "absolute path") {
		t.Fatal(err)
	}
	if _, err := Load(filepath.Join(dir, "missing"), Options{}); err == nil || !strings.Contains(err.Error(), "no such file") {
		t.Fatal(err)
	}
	if _, err := Load(dir, Options{}); err == nil || !strings.Contains(err.Error(), "a folder") {
		t.Fatal(err)
	}
	old := filepath.Join(dir, "jellyfin.so")
	os.WriteFile(old, []byte("\x7fELF"), 0o755)
	if _, err := Load(old, Options{}); err == nil || !strings.Contains(err.Error(), "no longer loads .so files") {
		t.Fatal(err)
	}
	if runtime.GOOS == "windows" {
		return
	}
	plain := filepath.Join(dir, "notes.txt")
	os.WriteFile(plain, []byte("hello\n"), 0o644)
	if _, err := Load(plain, Options{}); err == nil || !strings.Contains(err.Error(), "chmod +x") {
		t.Fatal(err)
	}
	os.Chmod(plain, 0o755)
	if _, err := Load(plain, Options{}); err == nil || !strings.Contains(err.Error(), "#!") {
		t.Fatal(err)
	}
}

// Plugins need not be Go: the examples are a shell script and a Python script that know only the protocol.
func TestPluginsInOtherLanguages(t *testing.T) {
	if runtime.GOOS == "windows" {
		t.Skip("the examples are scripts with a #! line")
	}
	sh, _ := filepath.Abs("examples/example.sh")
	p, err := Load(sh, Options{})
	if err != nil {
		t.Fatal(err)
	}
	defer p.Close()
	if p.Name() != "example-sh" || p.Configure(map[string]string{"a": "b"}, nil) != nil {
		t.Fatal(p.Describe())
	}
	if note, err := p.AfterHaul(context.Background(), Report{Stamped: []string{"a", "b"}, Bytes: 4096}); err != nil || note != "4096 bytes moved" {
		t.Fatal(note, err)
	}

	if _, err := exec.LookPath("python3"); err != nil {
		t.Skip("no python3 here")
	}
	var log logged
	py, _ := filepath.Abs("examples/example.py")
	q, err := Load(py, Options{Log: log.add})
	if err != nil {
		t.Fatal(err)
	}
	defer q.Close()
	if err := q.Configure(nil, func(question string, secret bool) (string, error) { return "hello", nil }); err != nil {
		t.Fatal(err)
	}
	note, err := q.AfterHaul(context.Background(), Report{Dest: "films", Stamped: []string{"a", "b", "ü \"c\""}})
	if err != nil || note != "hello, 3 files reached films" || !log.has("plugin example: this line is for the haulpass log") {
		t.Fatal(note, err, log.lines)
	}
	if err := q.Configure(nil, nil); err == nil || !strings.Contains(err.Error(), "haulpass cannot ask here") {
		t.Fatal(err)
	}
}

func TestCloseGivesUpACallThatIsUnderWay(t *testing.T) {
	p, err := load(t, "hang", Options{})
	if err != nil {
		t.Fatal(err)
	}
	failed := make(chan error, 1)
	go func() {
		_, err := p.AfterHaul(context.Background(), Report{})
		failed <- err
	}()
	time.Sleep(300 * time.Millisecond)
	start := time.Now()
	p.Close()
	select {
	case err := <-failed:
		if err == nil || !strings.Contains(err.Error(), "haulpass is closing") || time.Since(start) > 3*time.Second {
			t.Fatal(err, time.Since(start))
		}
	case <-time.After(5 * time.Second):
		t.Fatal("the call went on after Close")
	}
}

func TestCallsFromSeveralHaulsTakeTurns(t *testing.T) {
	p, err := load(t, "stdio", Options{})
	if err != nil {
		t.Fatal(err)
	}
	if err := p.Configure(map[string]string{"url": "u", "key": "k"}, nil); err != nil {
		t.Fatal(err)
	}
	var wg sync.WaitGroup
	for i := range 8 {
		wg.Add(1)
		go func() {
			defer wg.Done()
			dest := fmt.Sprint("d", i)
			if note, err := p.AfterHaul(context.Background(), Report{Dest: dest}); err != nil || note != "0 files to "+dest+" with key k" {
				t.Error(note, err)
			}
		}()
	}
	wg.Wait()
}

// What the README promises a plugin author about the messages haulpass sends.
func TestTheMessagesAPluginSees(t *testing.T) {
	if runtime.GOOS == "windows" {
		t.Skip("needs a shell script")
	}
	dir := t.TempDir()
	seen := filepath.Join(dir, "seen")
	script := filepath.Join(dir, "recorder")
	os.WriteFile(script, []byte(`#!/bin/sh
read -r line; printf '%s\n' "$line" >> '`+seen+`'; echo '{"protocol":1,"name":"recorder","supports":["configure","after_haul"],"something_new":true}'
read -r line; printf '%s\n' "$line" >> '`+seen+`'; echo '{"ask":"Colour","secret":false}'
read -r line; printf '%s\n' "$line" >> '`+seen+`'; echo '{"ok":true}'
read -r line; printf '%s\n' "$line" >> '`+seen+`'; echo '{"ok":true,"note":"fine","extra":[1,2]}'
read -r line; echo "input closed" >> '`+seen+`'
`), 0o755)
	p, err := Load(script, Options{Version: "9.9.9"})
	if err != nil {
		t.Fatal(err)
	}
	if err := p.Configure(nil, func(string, bool) (string, error) { return "", nil }); err != nil {
		t.Fatal(err)
	}
	if note, err := p.AfterHaul(context.Background(), Report{Profile: "lib", Target: "local", Root: "/r", Dest: "d", Bytes: 7}); err != nil || note != "fine" {
		t.Fatal(note, err)
	}
	p.Close()
	want := `{"call":"hello","protocols":[1],"haulpass":"9.9.9"}
{"call":"configure","settings":{}}
{"answer":""}
{"call":"after_haul","report":{"profile":"lib","target":"local","root":"/r","dest":"d","stamped":[],"skipped":0,"failed":0,"bytes":7}}
input closed
`
	if got, _ := os.ReadFile(seen); string(got) != want {
		t.Fatalf("the plugin saw\n%s\nwant\n%s", got, want)
	}
}

func TestWhatAPluginSaysBeforeTheHandshakeIsLogged(t *testing.T) {
	var log logged
	if _, err := load(t, "early", Options{Log: log.add}); err != nil {
		t.Fatal(err)
	}
	if !log.has("starting up 49") {
		t.Fatal(log.lines)
	}
}

func TestNothingIsLeftBehindByPluginsThatCameAndWent(t *testing.T) {
	fds := func() int {
		list, err := os.ReadDir("/proc/self/fd")
		if err != nil {
			return -1
		}
		return len(list)
	}
	settle := func(want func() bool) bool {
		for range 300 {
			if want() {
				return true
			}
			time.Sleep(10 * time.Millisecond)
		}
		return false
	}
	round := func(mode string, opt Options) {
		p, err := load(t, mode, opt)
		if mode == "junk" {
			if err == nil {
				t.Fatal("junk was accepted")
			}
			return
		}
		if err != nil {
			t.Fatal(err)
		}
		_ = p.Configure(map[string]string{"url": "u", "key": "k"}, nil)
		_, _ = p.AfterHaul(context.Background(), Report{})
		p.Close()
	}
	quick := Options{HelloTimeout: 2 * time.Second, AfterHaulTimeout: 300 * time.Millisecond}
	modes := []string{"stdio", "socket", "crash", "hang", "junk"}
	for _, mode := range modes {
		round(mode, quick)
	}
	goroutines, files := runtime.NumGoroutine(), fds()
	for range 3 {
		for _, mode := range modes {
			round(mode, quick)
		}
	}
	if !settle(func() bool { return runtime.NumGoroutine() <= goroutines }) {
		buf := make([]byte, 1<<16)
		t.Fatalf("%d goroutines before, %d after\n%s", goroutines, runtime.NumGoroutine(), buf[:runtime.Stack(buf, true)])
	}
	if files >= 0 && !settle(func() bool { return fds() <= files }) {
		t.Fatalf("%d open files before, %d after", files, fds())
	}
}
