// Package wire is the haulpass protocol: a fixed envelope, a protobuf header and an optional raw payload.
package wire

//go:generate ../../.tools/protoc/bin/protoc --plugin=protoc-gen-go=../../.tools/bin/protoc-gen-go --go_out=. --go_opt=paths=source_relative haulpass.proto

import (
	"encoding/binary"
	"errors"
	"fmt"
	"io"

	"google.golang.org/protobuf/proto"
)

const (
	Protocol     = 1
	MaxHeader    = 64 << 20
	MaxPayload   = 64 << 20
	envelopeSize = 12
)

const FlagCompressed = 1

// ErrNotHaulpass means the other end sent bytes that are not this protocol, typically text printed by a login script.
var ErrNotHaulpass = errors.New("the other end is not speaking the haulpass protocol")

type Type uint8

const (
	THello Type = iota + 1
	THelloReply
	TPreflight
	TPreflightReply
	TChunk
	TChunkReply
	TInspect
	TProgress
	TInspectReply
	TStamp
	TStampReply
	TAbort
	TAbortReply
	TBatch
	TBatchReply
	TBye
	TByeReply
	THave
	THaveReply
	TList
	TListReply
	TCheck
	TCheckReply
)

func typeOf(m proto.Message) (Type, error) {
	switch m.(type) {
	case *Hello:
		return THello, nil
	case *HelloReply:
		return THelloReply, nil
	case *Preflight:
		return TPreflight, nil
	case *PreflightReply:
		return TPreflightReply, nil
	case *Chunk:
		return TChunk, nil
	case *ChunkReply:
		return TChunkReply, nil
	case *Inspect:
		return TInspect, nil
	case *Progress:
		return TProgress, nil
	case *InspectReply:
		return TInspectReply, nil
	case *Stamp:
		return TStamp, nil
	case *StampReply:
		return TStampReply, nil
	case *Abort:
		return TAbort, nil
	case *AbortReply:
		return TAbortReply, nil
	case *Batch:
		return TBatch, nil
	case *BatchReply:
		return TBatchReply, nil
	case *Bye:
		return TBye, nil
	case *ByeReply:
		return TByeReply, nil
	case *Have:
		return THave, nil
	case *HaveReply:
		return THaveReply, nil
	case *List:
		return TList, nil
	case *ListReply:
		return TListReply, nil
	case *Check:
		return TCheck, nil
	case *CheckReply:
		return TCheckReply, nil
	}
	return 0, fmt.Errorf("wire: unknown message %T", m)
}

func newMessage(t Type) (proto.Message, error) {
	switch t {
	case THello:
		return &Hello{}, nil
	case THelloReply:
		return &HelloReply{}, nil
	case TPreflight:
		return &Preflight{}, nil
	case TPreflightReply:
		return &PreflightReply{}, nil
	case TChunk:
		return &Chunk{}, nil
	case TChunkReply:
		return &ChunkReply{}, nil
	case TInspect:
		return &Inspect{}, nil
	case TProgress:
		return &Progress{}, nil
	case TInspectReply:
		return &InspectReply{}, nil
	case TStamp:
		return &Stamp{}, nil
	case TStampReply:
		return &StampReply{}, nil
	case TAbort:
		return &Abort{}, nil
	case TAbortReply:
		return &AbortReply{}, nil
	case TBatch:
		return &Batch{}, nil
	case TBatchReply:
		return &BatchReply{}, nil
	case TBye:
		return &Bye{}, nil
	case TByeReply:
		return &ByeReply{}, nil
	case THave:
		return &Have{}, nil
	case THaveReply:
		return &HaveReply{}, nil
	case TList:
		return &List{}, nil
	case TListReply:
		return &ListReply{}, nil
	case TCheck:
		return &Check{}, nil
	case TCheckReply:
		return &CheckReply{}, nil
	}
	return nil, fmt.Errorf("wire: unknown frame type %d", t)
}

// Write sends one frame. The payload is written as is, without copying.
func Write(w io.Writer, m proto.Message, payload []byte) error {
	t, err := typeOf(m)
	if err != nil {
		return err
	}
	buf := make([]byte, envelopeSize, envelopeSize+128)
	buf, err = proto.MarshalOptions{}.MarshalAppend(buf, m)
	if err != nil {
		return err
	}
	hdr := len(buf) - envelopeSize
	if hdr > MaxHeader || len(payload) > MaxPayload {
		return fmt.Errorf("wire: frame too large (header %d, payload %d)", hdr, len(payload))
	}
	buf[0], buf[2], buf[3] = byte(t), 'H', 'P'
	binary.BigEndian.PutUint32(buf[4:], uint32(hdr))
	binary.BigEndian.PutUint32(buf[8:], uint32(len(payload)))
	if _, err := w.Write(buf); err != nil {
		return err
	}
	if len(payload) > 0 {
		if _, err := w.Write(payload); err != nil {
			return err
		}
	}
	return nil
}

// Read receives one frame. The payload is read into buf when it fits; the returned slice is valid until the next Read with the same buf.
func Read(r io.Reader, buf *[]byte) (proto.Message, []byte, error) {
	var env [envelopeSize]byte
	if _, err := io.ReadFull(r, env[:]); err != nil {
		return nil, nil, err
	}
	if env[2] != 'H' || env[3] != 'P' {
		return nil, nil, ErrNotHaulpass
	}
	hdrLen := binary.BigEndian.Uint32(env[4:])
	payLen := binary.BigEndian.Uint32(env[8:])
	if hdrLen > MaxHeader || payLen > MaxPayload {
		return nil, nil, fmt.Errorf("wire: frame too large (header %d, payload %d)", hdrLen, payLen)
	}
	m, err := newMessage(Type(env[0]))
	if err != nil {
		return nil, nil, err
	}
	hdr := make([]byte, hdrLen)
	if _, err := io.ReadFull(r, hdr); err != nil {
		return nil, nil, unexpected(err)
	}
	if err := proto.Unmarshal(hdr, m); err != nil {
		return nil, nil, err
	}
	if payLen == 0 {
		return m, nil, nil
	}
	var local []byte
	if buf == nil {
		buf = &local
	}
	if cap(*buf) < int(payLen) {
		*buf = make([]byte, payLen)
	}
	p := (*buf)[:payLen]
	if _, err := io.ReadFull(r, p); err != nil {
		return nil, nil, unexpected(err)
	}
	return m, p, nil
}

func unexpected(err error) error {
	if err == io.EOF {
		return io.ErrUnexpectedEOF
	}
	return err
}
