package plugin

import (
	"bufio"
	"context"
	"errors"
	"fmt"
	"io"
	"net"
	"os"
	"os/exec"
	"path/filepath"
	"slices"
	"strings"
	"sync"
	"time"
)

// Options is what haulpass tells Load about itself.
type Options struct {
	// Version is the haulpass version, sent to the plugin for its information.
	Version string
	// Log receives what the plugin writes to its standard error, a line at a time.
	Log func(line string)

	// Zero means the default: 10 s for the handshake, 1 min for Configure not counting the time a question
	// waits for its answer, 5 min for AfterHaul.
	HelloTimeout, ConfigureTimeout, AfterHaulTimeout time.Duration
}

// Process is a plugin that runs as a program of its own. It lives from Load to Close.
type Process struct {
	path      string
	name      string
	protocol  int
	supports  []string
	transport string
	opt       Options

	cmd     *exec.Cmd
	exited  chan struct{}
	said    chan struct{}
	tail    *tail
	sources []io.Closer

	out   io.WriteCloser
	lines chan read

	// mu is held for the length of one call, so calls take turns.
	mu      sync.Mutex
	closing chan struct{}
	once    sync.Once
	state   sync.Mutex
	dead    error
}

type read struct {
	line []byte
	err  error
}

// Load starts the program at path and shakes hands with it. The caller owns the process and must Close it.
func Load(path string, opt Options) (*Process, error) {
	if !filepath.IsAbs(path) {
		return nil, fmt.Errorf("plugin %s: give the absolute path of the program", path)
	}
	if strings.HasSuffix(path, ".so") {
		return nil, fmt.Errorf("plugin %s: haulpass no longer loads .so files; a plugin is a program now, so build this one as a program and name that", path)
	}
	if fi, err := os.Stat(path); err != nil {
		return nil, fmt.Errorf("plugin %s: %w", path, bare(err))
	} else if fi.IsDir() {
		return nil, fmt.Errorf("plugin %s: it is a folder, not a program", path)
	}
	if opt.HelloTimeout == 0 {
		opt.HelloTimeout = 10 * time.Second
	}
	if opt.ConfigureTimeout == 0 {
		opt.ConfigureTimeout = time.Minute
	}
	if opt.AfterHaulTimeout == 0 {
		opt.AfterHaulTimeout = 5 * time.Minute
	}
	p := &Process{path: path, name: filepath.Base(path), opt: opt, exited: make(chan struct{}), said: make(chan struct{}), closing: make(chan struct{}), tail: &tail{}}
	if err := p.start(); err != nil {
		return nil, fmt.Errorf("plugin %s: %w", path, hint(err))
	}
	if err := p.hello(); err != nil {
		p.Close()
		return nil, fmt.Errorf("plugin %s: %w", path, err)
	}
	return p, nil
}

// bare drops the file name from an error that the message already carries.
func bare(err error) error {
	var pe *os.PathError
	if errors.As(err, &pe) {
		return pe.Err
	}
	return err
}

func hint(err error) error {
	switch {
	case errors.Is(err, os.ErrPermission):
		return fmt.Errorf("%w: it cannot be executed; it needs the executable bit (chmod +x) and a filesystem that is not mounted noexec", err)
	case strings.Contains(err.Error(), "exec format error"):
		return fmt.Errorf("%w: it is not a program this machine can run; a script needs a first line such as #!/usr/bin/env python3, and an old .so plugin has to be rebuilt as a program", err)
	}
	return err
}

func (p *Process) start() error {
	inR, inW, err := os.Pipe()
	if err != nil {
		return err
	}
	outR, outW, err := os.Pipe()
	if err != nil {
		inR.Close()
		inW.Close()
		return err
	}
	errR, errW, err := os.Pipe()
	if err != nil {
		for _, f := range []*os.File{inR, inW, outR, outW} {
			f.Close()
		}
		return err
	}
	cmd := exec.Command(p.path)
	cmd.Stdin, cmd.Stdout, cmd.Stderr = inR, outW, errW
	own(cmd)
	err = cmd.Start()
	inR.Close()
	outW.Close()
	errW.Close()
	if err != nil {
		inW.Close()
		outR.Close()
		errR.Close()
		return bare(err)
	}
	p.cmd, p.out, p.sources = cmd, inW, []io.Closer{outR, errR}
	p.lines = make(chan read)
	go p.pump(outR, p.lines)
	go func() {
		defer close(p.said)
		defer errR.Close()
		r := bufio.NewReader(errR)
		for {
			line, err := readLine(r, maxLine)
			if err == errLineTooLong {
				continue
			}
			if err != nil {
				return
			}
			p.note(string(line))
		}
	}()
	go func() {
		_ = cmd.Wait()
		close(p.exited)
	}()
	return nil
}

func (p *Process) note(line string) {
	p.tail.add(line)
	if p.opt.Log != nil {
		p.state.Lock()
		name := p.name
		p.state.Unlock()
		p.opt.Log("plugin " + name + ": " + line)
	}
}

// pump feeds lines to whoever waits for the plugin's next message, and gives up when the process is gone and
// nobody listens.
func (p *Process) pump(src io.ReadCloser, to chan<- read) {
	defer src.Close()
	r := bufio.NewReader(src)
	for {
		line, err := readLine(r, maxLine)
		select {
		case to <- read{line, err}:
		case <-p.exited:
			select {
			case to <- read{line, err}:
			case <-time.After(time.Second):
			}
		}
		if err != nil {
			return
		}
	}
}

func (p *Process) hello() error {
	m, err := p.exchange(context.Background(), p.opt.HelloTimeout, callHello, message{Call: callHello, Protocols: []int{Protocol}, Haulpass: p.opt.Version}, nil)
	if err != nil {
		return err
	}
	if m.OK != nil && !*m.OK {
		return p.fail(errors.New("it refused the handshake: " + m.Error))
	}
	if m.Protocol != Protocol {
		return p.fail(fmt.Errorf("it answered with protocol %d, this haulpass speaks %d", m.Protocol, Protocol))
	}
	if !nameRule.MatchString(m.Name) {
		return p.fail(fmt.Errorf("it gave the name %q; a name is letters, digits, - and _, at most 64", m.Name))
	}
	p.state.Lock()
	p.name = m.Name
	p.state.Unlock()
	p.protocol, p.supports = m.Protocol, m.Supports
	switch m.Transport {
	case "", transportStdio:
		p.transport = transportStdio
		return nil
	case transportSocket:
		p.transport = transportSocket
		return p.toSocket()
	}
	return p.fail(fmt.Errorf("it asked for the transport %q; this haulpass knows stdio and socket", m.Transport))
}

// toSocket moves the conversation to a socket that only this user can reach. The socket's folder is gone
// again as soon as the plugin has connected.
func (p *Process) toSocket() error {
	base := os.Getenv("XDG_RUNTIME_DIR")
	if fi, err := os.Stat(base); base == "" || err != nil || !fi.IsDir() {
		base = os.TempDir()
	}
	dir, err := os.MkdirTemp(base, "haulpass-")
	if err != nil && base != os.TempDir() {
		dir, err = os.MkdirTemp("", "haulpass-")
	}
	if err != nil {
		return p.fail(fmt.Errorf("no folder for its socket: %w", err))
	}
	defer os.RemoveAll(dir)
	path := filepath.Join(dir, "s")
	l, err := net.Listen("unix", path)
	if err != nil {
		return p.fail(fmt.Errorf("no socket at %s (a socket path has to be short; XDG_RUNTIME_DIR or the temporary folder decides it): %w", path, err))
	}
	defer l.Close()
	_ = os.Chmod(path, 0o600)
	if err := p.send(message{Call: callConnect, Socket: path}, p.opt.HelloTimeout); err != nil {
		return p.fail(err)
	}
	type accepted struct {
		conn net.Conn
		err  error
	}
	got := make(chan accepted, 1)
	go func() {
		c, err := l.Accept()
		got <- accepted{c, err}
	}()
	timer := time.NewTimer(p.opt.HelloTimeout)
	defer timer.Stop()
	select {
	case a := <-got:
		if a.err != nil {
			return p.fail(fmt.Errorf("its socket: %w", a.err))
		}
		stdout := p.lines
		go func() {
			for r := range stdout {
				if r.err != nil {
					return
				}
				p.note(string(r.line))
			}
		}()
		p.out = struct {
			io.Writer
			io.Closer
		}{a.conn, closers{p.out, a.conn}}
		p.sources = append(p.sources, a.conn)
		p.lines = make(chan read)
		go p.pump(a.conn, p.lines)
		return nil
	case <-timer.C:
		err = fmt.Errorf("it asked for a socket and did not connect to it within %s", p.opt.HelloTimeout)
	case <-p.exited:
		err = errors.New("it stopped before it connected to its socket")
	}
	l.Close()
	if a := <-got; a.conn != nil {
		a.conn.Close()
	}
	return p.fail(err)
}

type closers []io.Closer

func (c closers) Close() error {
	for _, x := range c {
		_ = x.Close()
	}
	return nil
}

func (p *Process) send(m any, within time.Duration) error {
	done := make(chan error, 1)
	out := p.out
	go func() { done <- writeMessage(out, m) }()
	timer := time.NewTimer(within)
	defer timer.Stop()
	select {
	case err := <-done:
		if err != nil {
			return p.gone()
		}
		return nil
	case <-timer.C:
		return fmt.Errorf("it did not read a message within %s", within)
	case <-p.exited:
		// it may have read the message and answered before it ended: the reply is then still to be read
		select {
		case err := <-done:
			if err == nil {
				return nil
			}
		default:
		}
		return p.gone()
	}
}

// gone describes a plugin that ended on its own, with the last thing it said.
func (p *Process) gone() error {
	select {
	case <-p.exited:
	case <-time.After(2 * time.Second):
		return errors.New("it closed the connection")
	}
	state := "it stopped"
	if p.cmd.ProcessState != nil && !p.cmd.ProcessState.Success() {
		state += " (" + p.cmd.ProcessState.String() + ")"
	}
	select {
	case <-p.said:
	case <-time.After(500 * time.Millisecond):
	}
	if last := p.tail.last(); last != "" {
		state += ": " + last
	}
	return errors.New(state)
}

// fail ends the process: after a timeout or a message that makes no sense, the conversation cannot go on.
func (p *Process) fail(err error) error {
	p.state.Lock()
	first := p.dead == nil
	if first {
		p.dead = err
	}
	p.state.Unlock()
	if first {
		p.stop(0)
	}
	return err
}

func (p *Process) ended() error {
	p.state.Lock()
	defer p.state.Unlock()
	return p.dead
}

// exchange sends one call and returns the plugin's reply, answering its questions on the way. One exchange
// runs at a time.
func (p *Process) exchange(ctx context.Context, within time.Duration, call string, body any, ask Asker) (message, error) {
	hello := call == callHello
	if err := p.ended(); err != nil {
		return message{}, fmt.Errorf("it is no longer running (%w)", err)
	}
	select {
	case <-p.closing:
		return message{}, p.fail(errors.New("haulpass is closing"))
	case <-p.exited:
		return message{}, p.fail(p.gone())
	case r := <-p.lines:
		if r.err != nil {
			return message{}, p.fail(p.gone())
		}
		return message{}, p.fail(fmt.Errorf("it sent a message nobody asked for: %.120s", r.line))
	default:
	}
	if err := p.send(body, within); err != nil {
		return message{}, p.fail(err)
	}
	timer := time.NewTimer(within)
	defer timer.Stop()
	exited, left := p.exited, false
	for {
		select {
		case <-exited:
			// what it wrote just before it ended may still be on its way
			exited, left = nil, true
			timer.Reset(time.Second)
		case r := <-p.lines:
			if r.err == errLineTooLong {
				return message{}, p.fail(errors.New("it sent " + r.err.Error()))
			}
			if r.err != nil {
				return message{}, p.fail(p.gone())
			}
			m, err := parse(r.line)
			if err != nil {
				return message{}, p.fail(fmt.Errorf("it sent what is %w", err))
			}
			switch {
			case m.Ask != "" && !hello:
				timer.Stop()
				var reply struct {
					Answer *string `json:"answer,omitempty"`
					Error  string  `json:"error,omitempty"`
				}
				answer, err := "", errors.New("haulpass cannot ask here")
				if ask != nil {
					answer, err = ask(m.Ask, m.Secret)
				}
				if err != nil {
					reply.Error = text(err.Error(), "no answer")
				} else {
					reply.Answer = &answer
				}
				if err := p.send(reply, within); err != nil {
					return message{}, p.fail(err)
				}
				timer.Reset(within)
			case hello && (m.Protocol != 0 || m.OK != nil), !hello && m.OK != nil:
				return m, nil
			default:
				return message{}, p.fail(fmt.Errorf("it sent a message that is neither a question nor a reply: %.120s", r.line))
			}
		case <-timer.C:
			if left {
				return message{}, p.fail(p.gone())
			}
			return message{}, p.fail(fmt.Errorf("it did not answer %q within %s", call, within))
		case <-ctx.Done():
			return message{}, p.fail(fmt.Errorf("given up: %w", ctx.Err()))
		case <-p.closing:
			return message{}, p.fail(errors.New("haulpass is closing"))
		}
	}
}

func (p *Process) Name() string { return p.name }

// Path is the program's file.
func (p *Process) Path() string { return p.path }

// Describe is the handshake in words.
func (p *Process) Describe() string {
	does := "nothing"
	if len(p.supports) > 0 {
		does = strings.Join(p.supports, ", ")
	}
	return fmt.Sprintf("%s, protocol %d, over %s, answers: %s", p.name, p.protocol, p.transport, does)
}

// Alive reports whether the process can still be called.
func (p *Process) Alive() bool {
	if p.ended() != nil {
		return false
	}
	select {
	case <-p.exited:
		return false
	case <-p.closing:
		return false
	default:
		return true
	}
}

func (p *Process) Configure(settings map[string]string, ask Asker) error {
	p.mu.Lock()
	defer p.mu.Unlock()
	if !slices.Contains(p.supports, callConfigure) {
		return nil
	}
	if settings == nil {
		settings = map[string]string{}
	}
	m, err := p.exchange(context.Background(), p.opt.ConfigureTimeout, callConfigure, struct {
		Call     string            `json:"call"`
		Settings map[string]string `json:"settings"`
	}{callConfigure, settings}, ask)
	if err != nil {
		return err
	}
	if !*m.OK {
		return errors.New(text(m.Error, "it refused its settings and gave no reason"))
	}
	return nil
}

func (p *Process) AfterHaul(ctx context.Context, r Report) (string, error) {
	p.mu.Lock()
	defer p.mu.Unlock()
	if !slices.Contains(p.supports, callAfterHaul) {
		return "", nil
	}
	if r.Stamped == nil {
		r.Stamped = []string{}
	}
	m, err := p.exchange(ctx, p.opt.AfterHaulTimeout, callAfterHaul, struct {
		Call   string `json:"call"`
		Report Report `json:"report"`
	}{callAfterHaul, r}, nil)
	if err != nil {
		return "", err
	}
	if !*m.OK {
		return "", errors.New(text(m.Error, "it failed and gave no reason"))
	}
	return m.Note, nil
}

func text(s, otherwise string) string {
	if s == "" {
		return otherwise
	}
	return s
}

// Close ends the program: its input is closed, and if it has not exited two seconds later it is killed. A call
// that is under way is given up.
func (p *Process) Close() error {
	p.once.Do(func() { close(p.closing) })
	p.stop(2 * time.Second)
	return nil
}

func (p *Process) stop(grace time.Duration) {
	if p.cmd == nil {
		return
	}
	_ = p.out.Close()
	if grace > 0 {
		select {
		case <-p.exited:
		case <-time.After(grace):
		}
	}
	select {
	case <-p.exited:
	default:
		kill(p.cmd)
		<-p.exited
	}
	// something the plugin started may still hold its output open
	for _, c := range p.sources {
		_ = c.Close()
	}
}

// tail remembers the last lines a plugin wrote to its standard error.
type tail struct {
	mu    sync.Mutex
	lines []string
}

func (t *tail) add(line string) {
	if line = strings.TrimSpace(line); line == "" {
		return
	}
	if len(line) > 300 {
		line = line[:300] + "..."
	}
	t.mu.Lock()
	t.lines = append(t.lines, line)
	if len(t.lines) > 3 {
		t.lines = t.lines[len(t.lines)-3:]
	}
	t.mu.Unlock()
}

func (t *tail) last() string {
	t.mu.Lock()
	defer t.mu.Unlock()
	return strings.Join(t.lines, " | ")
}
