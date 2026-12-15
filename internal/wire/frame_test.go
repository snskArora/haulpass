package wire

import (
	"bytes"
	"encoding/binary"
	"testing"
)

func TestRoundTrip(t *testing.T) {
	var b bytes.Buffer
	payload := []byte("chunk bytes")
	if err := Write(&b, &Chunk{Path: "a/b.mkv", Offset: 42, Checksum: 7, FileSize: 99}, payload); err != nil {
		t.Fatal(err)
	}
	if err := Write(&b, &Stamp{Path: "a/b.mkv"}, nil); err != nil {
		t.Fatal(err)
	}
	var buf []byte
	m, p, err := Read(&b, &buf)
	if err != nil {
		t.Fatal(err)
	}
	c, ok := m.(*Chunk)
	if !ok || c.Path != "a/b.mkv" || c.Offset != 42 || c.Checksum != 7 || !bytes.Equal(p, payload) {
		t.Fatalf("got %T %v %q", m, m, p)
	}
	m, p, err = Read(&b, &buf)
	if err != nil || p != nil {
		t.Fatal(err, p)
	}
	if _, ok := m.(*Stamp); !ok {
		t.Fatalf("got %T", m)
	}
}

func TestRejectsOversizedAndUnknown(t *testing.T) {
	env := make([]byte, envelopeSize)
	env[0], env[2], env[3] = byte(TChunk), 'H', 'P'
	binary.BigEndian.PutUint32(env[8:], MaxPayload+1)
	if _, _, err := Read(bytes.NewReader(env), nil); err == nil {
		t.Fatal("oversized payload accepted")
	}
	env = make([]byte, envelopeSize)
	env[0], env[2], env[3] = 200, 'H', 'P'
	if _, _, err := Read(bytes.NewReader(env), nil); err == nil {
		t.Fatal("unknown type accepted")
	}
	if _, _, err := Read(bytes.NewReader([]byte("Welcome to the server!\n")), nil); err != ErrNotHaulpass {
		t.Fatalf("login banner text: %v", err)
	}
}
