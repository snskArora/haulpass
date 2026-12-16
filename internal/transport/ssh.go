package transport

import (
	"context"
	"fmt"
	"io"
	"net"
	"strings"
	"sync"
	"time"

	"golang.org/x/crypto/ssh"
)

// SSH opens one SSH connection per stream and runs Command on it; the stream is that command's stdin and stdout.
type SSH struct {
	Addr    string
	User    string
	Auth    []ssh.AuthMethod
	HostKey ssh.HostKeyCallback
	// HostKeyAlgorithms limits which key types the server may present; empty leaves the library default.
	HostKeyAlgorithms []string
	Command           string
	Timeout           time.Duration
	// KeepAlive is how often an idle connection is probed; a probe unanswered for twice as long closes it,
	// so a stalled link turns into an error instead of a hang. Zero means 15 seconds.
	KeepAlive time.Duration
}

func (d *SSH) connect(ctx context.Context) (*ssh.Client, error) {
	nd := net.Dialer{Timeout: d.Timeout}
	c, err := nd.DialContext(ctx, "tcp", d.Addr)
	if err != nil {
		return nil, err
	}
	cc, chans, reqs, err := ssh.NewClientConn(c, d.Addr, &ssh.ClientConfig{
		User:              d.User,
		Auth:              d.Auth,
		HostKeyCallback:   d.HostKey,
		HostKeyAlgorithms: d.HostKeyAlgorithms,
		Timeout:           d.Timeout,
	})
	if err != nil {
		c.Close()
		return nil, err
	}
	return ssh.NewClient(cc, chans, reqs), nil
}

// Shell is one SSH connection for running plain commands on the target, as the agent install does.
type Shell struct{ client *ssh.Client }

func (d *SSH) Shell(ctx context.Context) (*Shell, error) {
	c, err := d.connect(ctx)
	if err != nil {
		return nil, err
	}
	every := d.KeepAlive
	if every <= 0 {
		every = 15 * time.Second
	}
	// a connection that stops answering is closed, so a command waiting on it fails and does not hang
	go func() {
		for {
			time.Sleep(every)
			answered := make(chan error, 1)
			go func() {
				_, _, err := c.SendRequest("keepalive@openssh.com", true, nil)
				answered <- err
			}()
			select {
			case err := <-answered:
				if err != nil {
					c.Close()
					return
				}
			case <-time.After(2 * every):
				c.Close()
				return
			}
		}
	}()
	return &Shell{c}, nil
}

// Run executes command with stdin fed to it and returns what it printed. A non-zero exit is an error carrying stderr.
func (s *Shell) Run(command string, stdin io.Reader) (string, error) {
	sess, err := s.client.NewSession()
	if err != nil {
		return "", err
	}
	defer sess.Close()
	var errOut tail
	sess.Stdin, sess.Stderr = stdin, &errOut
	out, err := sess.Output(command)
	if err != nil {
		if msg := errOut.String(); msg != "" {
			return string(out), fmt.Errorf("%w: %s", err, msg)
		}
		return string(out), err
	}
	return string(out), nil
}

// RunTo is Run with the command's output streamed to out as it arrives.
func (s *Shell) RunTo(command string, stdin io.Reader, out io.Writer) error {
	sess, err := s.client.NewSession()
	if err != nil {
		return err
	}
	defer sess.Close()
	var errOut tail
	sess.Stdin, sess.Stdout, sess.Stderr = stdin, out, &errOut
	if err := sess.Run(command); err != nil {
		if msg := errOut.String(); msg != "" {
			return fmt.Errorf("%w: %s", err, msg)
		}
		return err
	}
	return nil
}

func (s *Shell) Close() error { return s.client.Close() }

func (d *SSH) Dial(ctx context.Context) (Stream, error) {
	client, err := d.connect(ctx)
	if err != nil {
		return nil, err
	}
	sess, err := client.NewSession()
	if err != nil {
		client.Close()
		return nil, err
	}
	s := &sshStream{client: client, sess: sess, done: make(chan struct{})}
	sess.Stderr = &s.stderr
	if s.in, err = sess.StdinPipe(); err == nil {
		s.out, err = sess.StdoutPipe()
	}
	if err == nil {
		err = sess.Start(d.Command)
	}
	if err != nil {
		s.Close()
		return nil, err
	}
	every := d.KeepAlive
	if every <= 0 {
		every = 15 * time.Second
	}
	go s.keepAlive(every)
	return s, nil
}

func (s *sshStream) keepAlive(every time.Duration) {
	t := time.NewTicker(every)
	defer t.Stop()
	for {
		select {
		case <-s.done:
			return
		case <-t.C:
		}
		answered := make(chan error, 1)
		go func() {
			_, _, err := s.client.SendRequest("keepalive@openssh.com", true, nil)
			answered <- err
		}()
		select {
		case err := <-answered:
			if err != nil {
				s.Close()
				return
			}
		case <-time.After(2 * every):
			s.Close()
			return
		case <-s.done:
			return
		}
	}
}

type sshStream struct {
	client *ssh.Client
	sess   *ssh.Session
	in     io.WriteCloser
	out    io.Reader
	stderr tail
	once   sync.Once
	waited sync.Once
	done   chan struct{}
}

func (s *sshStream) Write(p []byte) (int, error) { return s.in.Write(p) }

func (s *sshStream) Read(p []byte) (int, error) {
	n, err := s.out.Read(p)
	if err == io.EOF && n == 0 {
		// Wait returns once the command has exited and its stderr has been collected
		s.waited.Do(func() { _ = s.sess.Wait() })
		if msg := s.stderr.String(); msg != "" {
			return 0, fmt.Errorf("the agent on the target exited: %s", msg)
		}
	}
	return n, err
}

func (s *sshStream) Close() error {
	var err error
	s.once.Do(func() {
		close(s.done)
		if s.in != nil {
			s.in.Close()
		}
		s.sess.Close()
		err = s.client.Close()
	})
	return err
}

type tail struct {
	mu sync.Mutex
	b  []byte
}

func (t *tail) Write(p []byte) (int, error) {
	t.mu.Lock()
	defer t.mu.Unlock()
	t.b = append(t.b, p...)
	if len(t.b) > 4096 {
		t.b = t.b[len(t.b)-4096:]
	}
	return len(p), nil
}

func (t *tail) String() string {
	t.mu.Lock()
	defer t.mu.Unlock()
	return strings.TrimSpace(string(t.b))
}

// PasswordAuth asks for the password once and reuses it, in memory only, for every connection.
func PasswordAuth(prompt func() (string, error)) []ssh.AuthMethod {
	var (
		once sync.Once
		pw   string
		perr error
	)
	get := func() (string, error) {
		once.Do(func() { pw, perr = prompt() })
		return pw, perr
	}
	return []ssh.AuthMethod{
		ssh.PasswordCallback(get),
		ssh.KeyboardInteractive(func(_, _ string, questions []string, _ []bool) ([]string, error) {
			answers := make([]string, len(questions))
			for i := range questions {
				a, err := get()
				if err != nil {
					return nil, err
				}
				answers[i] = a
			}
			return answers, nil
		}),
	}
}
