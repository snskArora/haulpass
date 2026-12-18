package plugin

import (
	"bufio"
	"context"
	"errors"
	"fmt"
	"io"
	"net"
	"os"
	"slices"
)

// ServeOption changes how Serve talks to haulpass.
type ServeOption func(*server)

// OverSocket asks haulpass for a socket, so that after the first reply the program's standard output carries
// no messages and is free for anything else.
func OverSocket() ServeOption { return func(s *server) { s.transport = transportSocket } }

// Serve makes a Go program a haulpass plugin: it answers haulpass over standard input and output until haulpass
// closes the input, then returns. Whatever the program prints to os.Stdout while it serves goes to standard
// error, which haulpass copies to its log. A failure to talk to haulpass ends the program with status 1.
func Serve(p Plugin, opts ...ServeOption) {
	out := os.Stdout
	os.Stdout = os.Stderr
	defer func() { os.Stdout = out }()
	s := &server{plugin: p, in: bufio.NewReader(os.Stdin), out: out, transport: transportStdio,
		dial: func(path string) (net.Conn, error) { return net.Dial("unix", path) }}
	for _, o := range opts {
		o(s)
	}
	if err := s.run(); err != nil {
		fmt.Fprintln(os.Stderr, "haulpass plugin "+p.Name()+":", err)
		os.Exit(1)
	}
}

type server struct {
	plugin    Plugin
	in        *bufio.Reader
	out       io.Writer
	transport string
	dial      func(path string) (net.Conn, error)
}

func (s *server) run() error {
	for {
		line, err := readLine(s.in, 0)
		if err == io.EOF {
			return nil
		}
		if err != nil {
			return err
		}
		m, err := parse(line)
		if err != nil {
			return err
		}
		reply, err := s.answer(m)
		if err != nil {
			return err
		}
		if reply != nil {
			if err := writeMessage(s.out, reply); err != nil {
				return err
			}
		}
	}
}

func (s *server) answer(m message) (*message, error) {
	fail := func(err error) (*message, error) { return &message{OK: no(), Error: err.Error()}, nil }
	switch m.Call {
	case callHello:
		if !slices.Contains(m.Protocols, Protocol) {
			return fail(fmt.Errorf("this plugin speaks protocol %d, haulpass offered %v", Protocol, m.Protocols))
		}
		reply := &message{Protocol: Protocol, Name: s.plugin.Name(), Transport: s.transport}
		if _, ok := s.plugin.(Configurer); ok {
			reply.Supports = append(reply.Supports, callConfigure)
		}
		if _, ok := s.plugin.(AfterHauler); ok {
			reply.Supports = append(reply.Supports, callAfterHaul)
		}
		return reply, nil
	case callConnect:
		conn, err := s.dial(m.Socket)
		if err != nil {
			return nil, fmt.Errorf("the socket haulpass offered: %w", err)
		}
		s.in, s.out = bufio.NewReader(conn), conn
		return nil, nil
	case callConfigure:
		c, ok := s.plugin.(Configurer)
		if !ok {
			return fail(errors.New("this plugin has nothing to configure"))
		}
		var broken error
		err := c.Configure(m.Settings, func(question string, secret bool) (string, error) {
			if broken != nil {
				return "", broken
			}
			answer, askErr, err := s.ask(question, secret)
			if err != nil {
				broken = err
				return "", err
			}
			return answer, askErr
		})
		if broken != nil {
			return nil, broken
		}
		if err != nil {
			return fail(err)
		}
		return &message{OK: yes()}, nil
	case callAfterHaul:
		a, ok := s.plugin.(AfterHauler)
		if !ok {
			return fail(errors.New("this plugin does nothing after a haul"))
		}
		var r Report
		if m.Report != nil {
			r = *m.Report
		}
		note, err := a.AfterHaul(context.Background(), r)
		if err != nil {
			return fail(err)
		}
		return &message{OK: yes(), Note: note}, nil
	}
	return fail(fmt.Errorf("unknown call %q", m.Call))
}

// ask returns the user's answer, or the reason haulpass could not get one, or the failure of the link itself.
func (s *server) ask(question string, secret bool) (answer string, refused, broken error) {
	if question == "" {
		return "", errors.New("an empty question"), nil
	}
	if err := writeMessage(s.out, message{Ask: question, Secret: secret}); err != nil {
		return "", nil, err
	}
	line, err := readLine(s.in, 0)
	if err != nil {
		if err == io.EOF {
			err = io.ErrUnexpectedEOF
		}
		return "", nil, err
	}
	m, err := parse(line)
	if err != nil {
		return "", nil, err
	}
	if m.Answer == nil {
		if m.Error == "" {
			m.Error = "haulpass gave no answer"
		}
		return "", errors.New(m.Error), nil
	}
	return *m.Answer, nil, nil
}
