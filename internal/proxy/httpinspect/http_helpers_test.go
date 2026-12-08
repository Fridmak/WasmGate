package httpinspect

import (
	"net"
	"testing"
	"time"

	"wasmgate/internal/tlspeek"
)

func TestReadHeaderBlockCollectsSplitHead(t *testing.T) {
	client, peer := net.Pipe()
	defer peer.Close()
	go func() {
		_, _ = peer.Write([]byte("GET / HTTP/1.1\r\nHost: x\r\n"))
		time.Sleep(10 * time.Millisecond)
		_, _ = peer.Write([]byte("X-Test: 1\r\n\r\nbody"))
	}()

	_, wrapped, err := tlspeek.PeekChunk(client, time.Second)
	if err != nil {
		t.Fatal(err)
	}
	pc, ok := wrapped.(*tlspeek.Conn)
	if !ok {
		t.Fatal("PeekChunk did not return a buffered connection")
	}
	prefix, headers, err := ReadHeaderBlock(pc, 1024, time.Second)
	if err != nil {
		t.Fatal(err)
	}
	if string(headers) != "GET / HTTP/1.1\r\nHost: x\r\nX-Test: 1\r\n\r\n" {
		t.Fatalf("headers = %q", headers)
	}
	if string(prefix) != string(headers)+"body" {
		t.Fatalf("prefix = %q", prefix)
	}
}

func TestReadHeaderBlockRejectsOversizedAndHTTP2(t *testing.T) {
	for _, tc := range []struct {
		name  string
		write string
	}{
		{"oversized", "GET / HTTP/1.1\r\nHost: example.test\r\n\r\n"},
		{"http2 preface", "PRI * HTTP/2.0\r\n\r\nSM\r\n\r\n"},
	} {
		t.Run(tc.name, func(t *testing.T) {
			client, peer := net.Pipe()
			defer peer.Close()
			go func() { _, _ = peer.Write([]byte(tc.write)) }()
			_, wrapped, err := tlspeek.PeekChunk(client, time.Second)
			if err != nil {
				t.Fatal(err)
			}
			pc := wrapped.(*tlspeek.Conn)
			if _, _, err := ReadHeaderBlock(pc, 8, time.Second); err == nil {
				t.Fatal("invalid header block accepted")
			}
		})
	}
}
