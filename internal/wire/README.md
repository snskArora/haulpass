# wire

The protocol. Every frame is a 12-byte envelope (type, header length, payload length), a protobuf header, and an optional raw payload that only chunks use.

`haulpass.proto` is the schema; `haulpass.pb.go` is generated from it and committed. After changing the schema run `go generate ./internal/wire`, which needs `protoc` and `protoc-gen-go` in `.tools/`.

Details: [wiki](../../wiki.md#protocol).
