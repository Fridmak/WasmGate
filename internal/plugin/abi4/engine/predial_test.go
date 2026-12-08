package engine

import (
	"bytes"
	"testing"
)

func TestPreDialMetaBlock(t *testing.T) {
	base := []byte("GET / HTTP/1.1\r\n\r\n")

	if got := (PreDialMeta{}).Block(base); &got[0] != &base[0] {
		t.Fatal("an empty payload did not return the original block")
	}

	meta := PreDialMeta{Payload: []byte("sni-alpn")}
	block := meta.Block(base)
	if !bytes.HasPrefix(block, base) || !bytes.HasSuffix(block, []byte("sni-alpn")) {
		t.Fatalf("block = %q, want the head followed by the payload", block)
	}
	clear(meta.Payload)
	if !bytes.HasSuffix(block, []byte("sni-alpn")) {
		t.Fatal("the event block aliases the metadata payload")
	}
	if !bytes.Equal(base, []byte("GET / HTTP/1.1\r\n\r\n")) {
		t.Fatal("Block modified the source head")
	}
}

func TestDropUndeclared(t *testing.T) {
	conn := &ConnInfo{}
	counters := &Counters{IPWindow: 1}

	for _, tc := range []struct {
		name         string
		caps         Caps
		wantConn     bool
		wantCounters bool
	}{
		{name: "neither cap", caps: CapBlob},
		{name: "conn only", caps: CapBlob | CapConnInfo, wantConn: true},
		{name: "counters only", caps: CapBlob | CapRateCounters, wantCounters: true},
		{name: "both", caps: CapBlob | CapConnInfo | CapRateCounters, wantConn: true, wantCounters: true},
	} {
		t.Run(tc.name, func(t *testing.T) {
			ev := Event{Conn: conn, Counters: counters}
			e := &Engine{caps: tc.caps}
			e.dropUndeclared(&ev)
			if (ev.Conn != nil) != tc.wantConn {
				t.Fatalf("conn kept = %v, want %v", ev.Conn != nil, tc.wantConn)
			}
			if (ev.Counters != nil) != tc.wantCounters {
				t.Fatalf("counters kept = %v, want %v", ev.Counters != nil, tc.wantCounters)
			}
		})
	}
}
