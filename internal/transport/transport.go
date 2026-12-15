// Package transport opens the byte streams the protocol runs on.
package transport

import (
	"context"
	"io"
)

type Stream interface {
	io.Reader
	io.Writer
	io.Closer
}

type Dialer interface {
	Dial(ctx context.Context) (Stream, error)
}
