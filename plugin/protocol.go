package plugin

import (
	"bufio"
	"encoding/json"
	"errors"
	"fmt"
	"io"
	"regexp"
)

// Protocol is the version of the message format between haulpass and a plugin that is a program.
const Protocol = 1

const (
	callHello     = "hello"
	callConnect   = "connect"
	callConfigure = "configure"
	callAfterHaul = "after_haul"

	transportStdio  = "stdio"
	transportSocket = "socket"
)

// maxLine bounds one message from a plugin. Messages to a plugin have no bound: a report lists every stamped file.
const maxLine = 1 << 20

var nameRule = regexp.MustCompile(`^[A-Za-z0-9_-]{1,64}$`)

// message is every field either side may send. Fields a side does not know are ignored.
type message struct {
	Call      string            `json:"call,omitempty"`
	Protocols []int             `json:"protocols,omitempty"`
	Haulpass  string            `json:"haulpass,omitempty"`
	Settings  map[string]string `json:"settings,omitempty"`
	Report    *Report           `json:"report,omitempty"`
	Socket    string            `json:"socket,omitempty"`
	Answer    *string           `json:"answer,omitempty"`

	Protocol  int      `json:"protocol,omitempty"`
	Name      string   `json:"name,omitempty"`
	Supports  []string `json:"supports,omitempty"`
	Transport string   `json:"transport,omitempty"`
	Ask       string   `json:"ask,omitempty"`
	Secret    bool     `json:"secret,omitempty"`
	OK        *bool    `json:"ok,omitempty"`
	Note      string   `json:"note,omitempty"`
	Error     string   `json:"error,omitempty"`
}

func writeMessage(w io.Writer, m any) error {
	b, err := json.Marshal(m)
	if err != nil {
		return err
	}
	_, err = w.Write(append(b, '\n'))
	return err
}

var errLineTooLong = errors.New("a message longer than 1 MiB")

// readLine returns the next line that is not blank, without its line ending. limit 0 means no bound.
func readLine(r *bufio.Reader, limit int) ([]byte, error) {
	for {
		var line []byte
		for {
			part, err := r.ReadSlice('\n')
			line = append(line, part...)
			if limit > 0 && len(line) > limit {
				return nil, errLineTooLong
			}
			if err == bufio.ErrBufferFull {
				continue
			}
			if err != nil && (err != io.EOF || len(line) == 0) {
				return nil, err
			}
			break
		}
		for len(line) > 0 && (line[len(line)-1] == '\n' || line[len(line)-1] == '\r') {
			line = line[:len(line)-1]
		}
		if len(line) > 0 {
			return line, nil
		}
	}
}

func parse(line []byte) (message, error) {
	var m message
	if err := json.Unmarshal(line, &m); err != nil {
		show := line
		if len(show) > 120 {
			show = append(append([]byte{}, show[:120]...), "..."...)
		}
		return m, fmt.Errorf("not a protocol message: %q", show)
	}
	return m, nil
}

func yes() *bool { t := true; return &t }
func no() *bool  { f := false; return &f }
