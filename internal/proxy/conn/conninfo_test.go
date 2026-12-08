package conn

import (
	"bytes"
	"net"
	"testing"

	"wasmgate/internal/plugin/abi4/envelope"
)

// addrConn overrides the addresses of an in-memory pipe so ConnInfo fields can
// be checked without a real socket.
type addrConn struct {
	net.Conn
	local, remote net.Addr
}

func (c addrConn) LocalAddr() net.Addr  { return c.local }
func (c addrConn) RemoteAddr() net.Addr { return c.remote }

func tcpConn(t *testing.T, local, remote string) addrConn {
	t.Helper()
	a, b := net.Pipe()
	t.Cleanup(func() {
		_ = a.Close()
		_ = b.Close()
	})
	la, err := net.ResolveTCPAddr("tcp", local)
	if err != nil {
		t.Fatal(err)
	}
	ra, err := net.ResolveTCPAddr("tcp", remote)
	if err != nil {
		t.Fatal(err)
	}
	return addrConn{Conn: a, local: la, remote: ra}
}

func TestBuildConnInfoPopulatesPreDialFields(t *testing.T) {
	client := tcpConn(t, "127.0.0.1:8080", "192.0.2.7:54321")
	sni := []byte("api.example.com")
	alpn := []byte{0x00, 0x03, 0x02, 'h', '2'}
	base := make([]byte, 40)

	info, payload := buildConnInfo(client, nil, base, sni, alpn, false, false)

	if info.Flags != connFlagSNI|connFlagALPN {
		t.Fatalf("flags = %#x, want SNI|ALPN", info.Flags)
	}
	if info.Family != 4 {
		t.Fatalf("family = %d, want 4", info.Family)
	}
	if info.RemotePort != 54321 || info.LocalPort != 8080 {
		t.Fatalf("ports = %d/%d, want 54321/8080", info.RemotePort, info.LocalPort)
	}
	if got := net.IP(info.RemoteIP[:]).String(); got != "192.0.2.7" {
		t.Fatalf("remote ip = %q", got)
	}
	if got := net.IP(info.LocalIP[:]).String(); got != "127.0.0.1" {
		t.Fatalf("local ip = %q", got)
	}
	if info.SNIOff != 40 || info.SNILen != uint32(len(sni)) {
		t.Fatalf("sni view = (%d, %d), want (40, %d)", info.SNIOff, info.SNILen, len(sni))
	}
	if info.ALPNOff != 40+uint32(len(sni)) || info.ALPNLen != uint32(len(alpn)) {
		t.Fatalf("alpn view = (%d, %d), want (%d, %d)", info.ALPNOff, info.ALPNLen, 40+len(sni), len(alpn))
	}
	want := append(append([]byte(nil), sni...), alpn...)
	if !bytes.Equal(payload, want) {
		t.Fatalf("payload = %q, want %q", payload, want)
	}
}

func TestBuildConnInfoIPv6AndALPNOnly(t *testing.T) {
	client := tcpConn(t, "[2001:db8::1]:8443", "[2001:db8::2]:50000")
	alpn := []byte{0x00, 0x02, 0x01, 'h'}

	info, payload := buildConnInfo(client, nil, make([]byte, 8), nil, alpn, true, false)

	if info.Flags != connFlagALPN|connFlagTLSTerminated {
		t.Fatalf("flags = %#x, want ALPN|TLSTerminated", info.Flags)
	}
	if info.Family != 6 {
		t.Fatalf("family = %d, want 6", info.Family)
	}
	if got := net.IP(info.RemoteIP[:]).String(); got != "2001:db8::2" {
		t.Fatalf("remote ip = %q", got)
	}
	if info.SNIOff != 0 || info.SNILen != 0 {
		t.Fatalf("sni view = (%d, %d), want zero", info.SNIOff, info.SNILen)
	}
	if info.ALPNOff != 8 || info.ALPNLen != uint32(len(alpn)) {
		t.Fatalf("alpn view = (%d, %d), want (8, %d)", info.ALPNOff, info.ALPNLen, len(alpn))
	}
	if !bytes.Equal(payload, alpn) {
		t.Fatalf("payload = %q, want %q", payload, alpn)
	}
}

func TestBuildConnInfoCopiesPayload(t *testing.T) {
	client := tcpConn(t, "127.0.0.1:8080", "192.0.2.7:54321")
	sni := append([]byte(nil), "api.example.com"...)
	alpn := []byte{0x00, 0x03, 0x02, 'h', '2'}
	base := make([]byte, 16)

	info, payload := buildConnInfo(client, nil, base, sni, alpn, false, false)
	want := append(append([]byte(nil), sni...), alpn...)

	// Reusing or overwriting the source buffers must not change the payload.
	clear(sni)
	clear(alpn)
	if !bytes.Equal(payload, want) {
		t.Fatalf("payload aliases its inputs: %q, want %q", payload, want)
	}
	if info.SNILen != 15 {
		t.Fatalf("sni length = %d", info.SNILen)
	}
}

func TestBuildConnInfoPreDialHasNoUpstream(t *testing.T) {
	client := tcpConn(t, "127.0.0.1:8080", "192.0.2.7:54321")

	info, _ := buildConnInfo(client, nil, nil, []byte("a"), nil, false, false)

	if info.Flags&connFlagUpstream != 0 {
		t.Fatal("pre-dial ConnInfo set the upstream bit")
	}
	if info.UpstreamPort != 0 || !bytes.Equal(info.UpstreamIP[:], make([]byte, 16)) {
		t.Fatalf("pre-dial upstream fields are populated: %d %v", info.UpstreamPort, info.UpstreamIP)
	}
}

func TestBuildConnInfoUpstreamWhenKnown(t *testing.T) {
	client := tcpConn(t, "127.0.0.1:8080", "192.0.2.7:54321")
	server := tcpConn(t, "127.0.0.1:45000", "192.0.2.99:443")

	info, _ := buildConnInfo(client, server, nil, nil, nil, false, true)

	if info.Flags&connFlagUpstream == 0 {
		t.Fatal("upstream bit is clear despite upstreamKnown")
	}
	if info.UpstreamPort != 443 {
		t.Fatalf("upstream port = %d, want 443", info.UpstreamPort)
	}
	if got := net.IP(info.UpstreamIP[:]).String(); got != "192.0.2.99" {
		t.Fatalf("upstream ip = %q", got)
	}
}

func TestConnInfoOffsetsLieInsideTheEventBlob(t *testing.T) {
	client := tcpConn(t, "127.0.0.1:8080", "192.0.2.7:54321")
	base := []byte("GET / HTTP/1.1\r\nHost: x\r\n\r\n")
	info, payload := buildConnInfo(client, nil, base, []byte("api.example.com"), []byte{0x00, 0x02, 0x01, 'h'}, false, false)
	block := append(append([]byte(nil), base...), payload...)

	dst := make([]byte, 4096)
	if _, err := envelope.Write(dst, envelope.Event{Block: block, Conn: &info}); err != nil {
		t.Fatalf("Write with an in-blob ConnInfo: %v", err)
	}
	if _, err := envelope.Write(dst, envelope.Event{Block: block[:len(block)-1], Conn: &info}); err == nil {
		t.Fatal("Write accepted an SNI/ALPN view that leaves the blob")
	}
}
