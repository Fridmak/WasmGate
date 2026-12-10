package tlspeek

import (
	"bytes"
	"encoding/binary"
	"testing"
)

// clientExt is one ClientHello extension in a test fixture.
type clientExt struct {
	typ  uint16
	data []byte
}

// buildClientHelloExts constructs a minimal TLS 1.2 ClientHello record with the
// given extensions, in order.
func buildClientHelloExts(exts ...clientExt) []byte {
	var extBlock []byte
	for _, e := range exts {
		var hdr [4]byte
		binary.BigEndian.PutUint16(hdr[0:], e.typ)
		binary.BigEndian.PutUint16(hdr[2:], uint16(len(e.data)))
		extBlock = append(extBlock, hdr[:]...)
		extBlock = append(extBlock, e.data...)
	}

	// 2B version + 32B random + 1B session id len + cipher suites +
	// compression methods + extensions.
	ch := make([]byte, 0, 64+len(extBlock))
	ch = append(ch, 0x03, 0x03)
	ch = append(ch, make([]byte, 32)...)
	ch = append(ch, 0x00)
	ch = append(ch, 0x00, 0x02, 0x00, 0x2f)
	ch = append(ch, 0x01, 0x00)
	ch = append(ch, byte(len(extBlock)>>8), byte(len(extBlock)))
	ch = append(ch, extBlock...)

	hs := make([]byte, 0, 4+len(ch))
	hs = append(hs, 0x01, byte(len(ch)>>16), byte(len(ch)>>8), byte(len(ch)))
	hs = append(hs, ch...)
	rec := make([]byte, 0, 5+len(hs))
	rec = append(rec, 0x16, 0x03, 0x01, byte(len(hs)>>8), byte(len(hs)))
	return append(rec, hs...)
}

// alpnExt builds a ProtocolNameList extension body.
func alpnExt(protos ...string) []byte {
	var list []byte
	for _, p := range protos {
		list = append(list, byte(len(p)))
		list = append(list, p...)
	}
	return append([]byte{byte(len(list) >> 8), byte(len(list))}, list...)
}

func TestParseClientHelloALPN(t *testing.T) {
	sniOnly := clientExt{typ: extServerName, data: []byte{0x00, 0x00}}
	alpnH2 := alpnExt("h2")
	alpnHTTP := alpnExt("http/1.1")

	t.Run("list order is preserved", func(t *testing.T) {
		want := alpnExt("h2", "http/1.1")
		rec := buildClientHelloExts(sniOnly, clientExt{typ: extALPN, data: want})
		got, ok := ParseClientHelloALPN(rec)
		if !ok || !bytes.Equal(got, want) {
			t.Fatalf("ParseClientHelloALPN = (%q, %v), want %q", got, ok, want)
		}
	})

	t.Run("single protocol", func(t *testing.T) {
		rec := buildClientHelloExts(clientExt{typ: extALPN, data: alpnHTTP})
		got, ok := ParseClientHelloALPN(rec)
		if !ok || !bytes.Equal(got, alpnHTTP) {
			t.Fatalf("ParseClientHelloALPN = (%q, %v), want %q", got, ok, alpnHTTP)
		}
	})

	t.Run("empty offer", func(t *testing.T) {
		empty := alpnExt()
		rec := buildClientHelloExts(clientExt{typ: extALPN, data: empty})
		got, ok := ParseClientHelloALPN(rec)
		if !ok || !bytes.Equal(got, empty) {
			t.Fatalf("ParseClientHelloALPN = (%q, %v), want the zero list", got, ok)
		}
	})

	t.Run("duplicate extension returns the first", func(t *testing.T) {
		rec := buildClientHelloExts(
			clientExt{typ: extALPN, data: alpnH2},
			clientExt{typ: extALPN, data: alpnHTTP},
		)
		got, ok := ParseClientHelloALPN(rec)
		if !ok || !bytes.Equal(got, alpnH2) {
			t.Fatalf("ParseClientHelloALPN = (%q, %v), want the first offer", got, ok)
		}
	})

	t.Run("absent extension", func(t *testing.T) {
		if got, ok := ParseClientHelloALPN(buildClientHelloExts(sniOnly)); ok || got != nil {
			t.Fatalf("ParseClientHelloALPN = (%q, %v), want no extension", got, ok)
		}
	})

	t.Run("truncated list", func(t *testing.T) {
		// The list claims five bytes but carries one.
		rec := buildClientHelloExts(clientExt{typ: extALPN, data: []byte{0x00, 0x05, 'h'}})
		if _, ok := ParseClientHelloALPN(rec); ok {
			t.Fatal("truncated ALPN list accepted")
		}
	})

	t.Run("zero-length protocol entry", func(t *testing.T) {
		rec := buildClientHelloExts(clientExt{typ: extALPN, data: []byte{0x00, 0x01, 0x00}})
		if _, ok := ParseClientHelloALPN(rec); ok {
			t.Fatal("zero-length ALPN entry accepted")
		}
	})

	t.Run("extension overruns the record", func(t *testing.T) {
		data := alpnExt("h2")
		rec := buildClientHelloExts(clientExt{typ: extALPN, data: data})
		// Bump the declared extension length by one so it exceeds the record.
		extHdr := len(rec) - (4 + len(data))
		binary.BigEndian.PutUint16(rec[extHdr+2:], uint16(len(data)+1))
		if _, ok := ParseClientHelloALPN(rec); ok {
			t.Fatal("overlong ALPN extension accepted")
		}
	})

	t.Run("truncated record", func(t *testing.T) {
		rec := buildClientHelloExts(clientExt{typ: extALPN, data: alpnExt("h2")})
		for cut := 0; cut < len(rec); cut++ {
			if _, ok := ParseClientHelloALPN(rec[:cut]); ok {
				t.Fatalf("truncated record of %d bytes accepted", cut)
			}
		}
	})

	t.Run("non-TLS input", func(t *testing.T) {
		if _, ok := ParseClientHelloALPN([]byte("GET / HTTP/1.1\r\nHost: example.com\r\n\r\n")); ok {
			t.Fatal("HTTP request parsed as a ClientHello")
		}
	})
}

func TestParseClientHelloALPNNoAllocs(t *testing.T) {
	rec := buildClientHelloExts(clientExt{typ: extALPN, data: alpnExt("h2", "http/1.1")})
	allocs := testing.AllocsPerRun(100, func() {
		if _, ok := ParseClientHelloALPN(rec); !ok {
			t.Fatal("expected a parsed offer")
		}
	})
	if allocs != 0 {
		t.Fatalf("ParseClientHelloALPN allocates %v times per call", allocs)
	}
}

func FuzzParseClientHelloALPN(f *testing.F) {
	f.Add(buildClientHelloExts(clientExt{typ: extALPN, data: alpnExt("h2")}))
	f.Add([]byte("GET / HTTP/1.1\r\nHost: example.com\r\n\r\n"))
	f.Fuzz(func(_ *testing.T, data []byte) {
		_, _ = ParseClientHelloALPN(data)
	})
}

func BenchmarkParseClientHelloALPN(b *testing.B) {
	rec := buildClientHelloExts(clientExt{typ: extALPN, data: alpnExt("h2", "http/1.1")})
	b.ReportAllocs()
	b.ResetTimer()
	for i := 0; i < b.N; i++ {
		if _, ok := ParseClientHelloALPN(rec); !ok {
			b.Fatal("expected ok")
		}
	}
}
