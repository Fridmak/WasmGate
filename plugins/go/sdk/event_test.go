package wg

import "testing"

func testPutU16(raw []byte, off int, value uint16) {
	raw[off] = byte(value)
	raw[off+1] = byte(value >> 8)
}

func testPutU32(raw []byte, off int, value uint32) {
	raw[off] = byte(value)
	raw[off+1] = byte(value >> 8)
	raw[off+2] = byte(value >> 16)
	raw[off+3] = byte(value >> 24)
}

func testPutHeader(raw []byte, magic uint32, total, count, base, arena int) {
	testPutU32(raw, 0, magic)
	testPutU16(raw, 4, 1)
	testPutU16(raw, 6, headerLen)
	testPutU32(raw, 8, uint32(total))
	testPutU16(raw, 12, uint16(count))
	testPutU16(raw, 14, sectionStride)
	testPutU32(raw, 16, uint32(base))
	testPutU32(raw, 20, uint32(arena))
}

func testPutSection(raw []byte, index int, kind uint16, off, length, count int) {
	base := headerLen + index*sectionStride
	testPutU16(raw, base, kind)
	testPutU32(raw, base+4, uint32(off))
	testPutU32(raw, base+8, uint32(length))
	testPutU32(raw, base+12, uint32(count))
}

func headerEnvelope() []byte {
	blob := []byte("GET /hi HTTP/1.1\r\nHost: example\r\n\r\n")
	raw := make([]byte, 160)
	base := 72
	testPutHeader(raw, magicIn, 152, 3, base, len(blob))
	testPutSection(raw, 0, secBlob, base, len(blob), 0)
	testPutSection(raw, 1, secIndex, 136, entryLen, 1)
	testPutSection(raw, 2, secStart, 112, startLineLen, 0)
	copy(raw[base:], blob)
	testPutU32(raw, 112, uint32(base))
	testPutU32(raw, 116, uint32(base+4))
	testPutU32(raw, 120, uint32(base+8))
	testPutU16(raw, 124, 3)
	testPutU16(raw, 126, 3)
	testPutU16(raw, 128, 8)
	testPutU32(raw, 136, uint32(base+18))
	testPutU32(raw, 140, uint32(base+24))
	testPutU16(raw, 144, 4)
	testPutU16(raw, 146, 7)
	return raw
}

func TestParseEventReadsIndexAndStartLine(t *testing.T) {
	event, ok := ParseEvent(headerEnvelope())
	if !ok {
		t.Fatal("ParseEvent rejected a valid envelope")
	}
	if len(event.Block) != 35 {
		t.Fatalf("blob length = %d", len(event.Block))
	}
	if !event.HasStart {
		t.Fatal("start line is absent")
	}
	line := event.Start.Request()
	if string(line.Method) != "GET" || string(line.Target) != "/hi" || string(line.Version) != "HTTP/1.1" {
		t.Fatalf("request line = %+v", line)
	}
	value, ok := event.Headers.First([]byte("host"))
	if !ok || string(value) != "example" {
		t.Fatalf("host = %q (%v)", value, ok)
	}
	if event.Headers.Count([]byte("HOST")) != 1 {
		t.Fatalf("host count = %d", event.Headers.Count([]byte("HOST")))
	}
	if _, ok := event.Headers.Get(0); !ok {
		t.Fatal("header 0 is invalid")
	}
}

func TestParseEventRejectsBadLayouts(t *testing.T) {
	for _, tc := range []struct {
		name   string
		mutate func([]byte)
	}{
		{"version", func(raw []byte) { testPutU16(raw, 4, 2) }},
		{"stride", func(raw []byte) { testPutU16(raw, 14, 12) }},
		{"reserved", func(raw []byte) { testPutU16(raw, headerLen+2, 1) }},
		{"section order", func(raw []byte) { testPutU16(raw, headerLen+sectionStride, secBlob) }},
		{"blob offset", func(raw []byte) { testPutSection(raw, 0, secBlob, 68, 35, 0) }},
		{"total alignment", func(raw []byte) { testPutU32(raw, 8, 153) }},
		{"table past arena", func(raw []byte) { testPutU32(raw, 16, 48) }},
	} {
		t.Run(tc.name, func(t *testing.T) {
			raw := headerEnvelope()
			tc.mutate(raw)
			if _, ok := ParseEvent(raw); ok {
				t.Fatal("accepted a malformed envelope")
			}
		})
	}
	if _, ok := ParseEvent(headerEnvelope()[:151]); ok {
		t.Fatal("accepted a truncated envelope")
	}
}

func overlapEnvelope() []byte {
	raw := make([]byte, 96)
	testPutHeader(raw, magicIn, 88, 2, 56, 28)
	testPutSection(raw, 0, secBlob, 56, 14, 0)
	testPutSection(raw, 1, secOverlap, 72, 12, 0)
	copy(raw[56:], []byte("01234567abcdef"))
	testPutU32(raw, 72, 8)
	copy(raw[76:84], []byte("01234567"))
	return raw
}

func TestParseEventReadsOverlap(t *testing.T) {
	event, ok := ParseEvent(overlapEnvelope())
	if !ok {
		t.Fatal("ParseEvent rejected a valid overlap")
	}
	if event.OverlapLen != 8 {
		t.Fatalf("overlap length = %d", event.OverlapLen)
	}
	if string(event.Overlap()) != "01234567" || string(event.Fresh()) != "abcdef" {
		t.Fatalf("overlap = %q fresh = %q", event.Overlap(), event.Fresh())
	}
}

func TestParseEventRejectsMalformedOverlap(t *testing.T) {
	for _, mutate := range []func([]byte){
		func(raw []byte) { testPutU32(raw, 72, 9) },
		func(raw []byte) { testPutU32(raw, 72, 65) },
		func(raw []byte) { testPutU32(raw, 72+8, 11) },
		func(raw []byte) { raw[76] ^= 0xff },
	} {
		raw := overlapEnvelope()
		mutate(raw)
		if _, ok := ParseEvent(raw); ok {
			t.Fatal("accepted a malformed overlap")
		}
	}
}

func TestParseEventDistinguishesAbsentAndEmptyState(t *testing.T) {
	empty := make([]byte, 96)
	testPutHeader(empty, magicIn, 88, 2, 56, 4)
	testPutSection(empty, 0, secBlob, 56, 4, 0)
	testPutSection(empty, 1, secState, 60, 0, 0)
	copy(empty[56:], []byte("body"))
	event, ok := ParseEvent(empty)
	if !ok {
		t.Fatal("ParseEvent rejected an empty state")
	}
	state, present := event.State, event.StatePresent
	if !present || state == nil || len(state) != 0 {
		t.Fatalf("state = %v, present = %v", state, present)
	}

	absent := empty[:72]
	testPutHeader(absent, magicIn, 72, 1, 56, 4)
	event, ok = ParseEvent(absent)
	if !ok {
		t.Fatal("ParseEvent rejected an absent state")
	}
	if event.StatePresent || event.State != nil {
		t.Fatalf("state = %v, present = %v", event.State, event.StatePresent)
	}
}

func TestParseEventReadsConnAndCounters(t *testing.T) {
	raw := make([]byte, 184)
	testPutHeader(raw, magicIn, 184, 3, 72, 4)
	testPutSection(raw, 0, secBlob, 72, 4, 0)
	testPutSection(raw, 1, secConn, 80, connInfoLen, 0)
	testPutSection(raw, 2, secCounters, 160, countersLen, 0)
	copy(raw[72:], []byte("exh2"))
	testPutU32(raw, 80, 3) // SNI | ALPN
	raw[84] = 4
	testPutU16(raw, 120, 1234)
	testPutU16(raw, 122, 8080)
	testPutU32(raw, 128, 72)
	testPutU32(raw, 132, 2)
	testPutU32(raw, 136, 74)
	testPutU32(raw, 140, 2)
	testPutU32(raw, 160, 7)
	testPutU32(raw, 164, 9)
	testPutU32(raw, 168, 1)
	testPutU32(raw, 172, 2)
	testPutU32(raw, 176, 5)
	testPutU32(raw, 180, 60000)

	event, ok := ParseEvent(raw)
	if !ok {
		t.Fatal("ParseEvent rejected conn metadata")
	}
	conn, present := event.Conn, event.HasConn
	if !present {
		t.Fatal("conn metadata is absent")
	}
	if !conn.SNIPresent() || !conn.ALPNPresent() || conn.UpstreamKnown() {
		t.Fatalf("conn flags = %#x", conn.Flags)
	}
	if string(conn.SNI) != "ex" || string(conn.ALPN) != "h2" {
		t.Fatalf("sni = %q alpn = %q", conn.SNI, conn.ALPN)
	}
	if conn.RemotePort != 1234 || conn.LocalPort != 8080 {
		t.Fatalf("ports = %d/%d", conn.RemotePort, conn.LocalPort)
	}
	if event.PayloadLen() != 0 || len(event.WholeBody()) != 0 {
		t.Fatalf("payload length = %d", event.PayloadLen())
	}
	counters, present := event.Counters, event.HasCounters
	if !present || counters.IPWindow != 7 || counters.BanStrikes != 5 || counters.WindowMillis != 60000 {
		t.Fatalf("counters = %+v (%v)", counters, present)
	}
}

func TestHeadersFromPairs(t *testing.T) {
	headers := PairsHeaders([]Header{
		{Name: []byte("Host"), Value: []byte("example.test")},
		{Name: []byte("host"), Value: []byte("second.test")},
	})
	if headers.Len() != 2 {
		t.Fatalf("len = %d", headers.Len())
	}
	if value, ok := headers.First([]byte("HOST")); !ok || string(value) != "example.test" {
		t.Fatalf("first = %q (%v)", value, ok)
	}
	if headers.Count([]byte("host")) != 2 {
		t.Fatalf("count = %d", headers.Count([]byte("host")))
	}
	if _, ok := headers.Get(2); ok {
		t.Fatal("out-of-range header is valid")
	}
}
