package conn

import (
	"bytes"
	"crypto/tls"
	"net"
	"testing"
	"time"

	abi4 "wasmgate/internal/plugin/abi4/engine"
	"wasmgate/internal/plugin/abi4/envelope"
	pruntime "wasmgate/internal/proxy/runtime"
	"wasmgate/internal/ratelimit"
	"wasmgate/internal/tlspeek"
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

func TestRateCountersMatchTheLimiter(t *testing.T) {
	now := time.Unix(1_000_000, 0)
	ip := net.ParseIP("192.0.2.10")
	limiter := ratelimit.NewWithOptions(ratelimit.Options{Max: 4, SubnetMax: 8, Window: time.Minute})
	for i := 0; i < 2; i++ {
		if !limiter.Allow(ip, now) {
			t.Fatalf("connection %d refused", i+1)
		}
	}
	guard := ratelimit.NewGuard(4, 8, 0, 0)
	if !guard.Acquire(ip) {
		t.Fatal("guard refused the first connection")
	}
	defer guard.Release(ip)

	got := rateCounters(pruntime.ResolvedListener{RateLimiter: limiter, ConnGuard: guard}, ip, now)
	want := abi4.Counters{
		IPWindow:         uint32(limiter.Count(ip, now)),
		SubnetWindow:     uint32(limiter.SubnetCount(ip, now)),
		IPConcurrent:     uint32(guard.Concurrent(ip)),
		SubnetConcurrent: uint32(guard.SubnetConcurrent(ip)),
		BanStrikes:       uint32(limiter.BanStrikes(ip)),
		WindowMillis:     60000,
	}
	if got != want {
		t.Fatalf("rateCounters = %+v, want %+v", got, want)
	}
	if got.IPWindow != 2 || got.SubnetWindow != 2 || got.IPConcurrent != 1 {
		t.Fatalf("counter values = %+v", got)
	}
}

func TestRateCountersWithoutLimits(t *testing.T) {
	got := rateCounters(pruntime.ResolvedListener{}, net.ParseIP("192.0.2.10"), time.Now())
	if got != (abi4.Counters{}) {
		t.Fatalf("rateCounters without limits = %+v, want zeroes", got)
	}
}

func TestPreDialMetaAppendsConnPayload(t *testing.T) {
	client := tcpConn(t, "127.0.0.1:8080", "192.0.2.7:54321")
	base := []byte("hello")
	counters := &abi4.Counters{IPWindow: 3}

	meta := preDialMeta(client, base, []byte("api.example.com"), nil, counters, false, true)
	if meta.Conn == nil || meta.Counters != counters {
		t.Fatalf("meta = %+v", meta)
	}
	if got, want := meta.Payload, []byte("api.example.com"); !bytes.Equal(got, want) {
		t.Fatalf("payload = %q, want %q", got, want)
	}
	block := meta.Block(base)
	if !bytes.Equal(block[:len(base)], base) || len(block) != len(base)+len(meta.Payload) {
		t.Fatalf("block = %q", block)
	}

	withoutConn := preDialMeta(client, base, []byte("api.example.com"), nil, counters, false, false)
	if withoutConn.Conn != nil || len(withoutConn.Payload) != 0 {
		t.Fatalf("ConnInfo built without the capability: %+v", withoutConn)
	}
}

func TestPreDialMetaCopiesRealClientHelloBeforeDrain(t *testing.T) {
	client, peer := net.Pipe()
	defer client.Close()
	defer peer.Close()

	go func() {
		conn := tls.Client(client, &tls.Config{
			ServerName:         "api.example.com",
			NextProtos:         []string{"h2", "http/1.1"},
			InsecureSkipVerify: true, //nolint:gosec // test fixture
		})
		_ = conn.SetDeadline(time.Now().Add(time.Second))
		_ = conn.Handshake()
	}()

	_, wrapped, err := tlspeek.Peek(peer, time.Second)
	if err != nil {
		t.Fatalf("Peek: %v", err)
	}
	pc, ok := wrapped.(*tlspeek.Conn)
	if !ok {
		t.Fatal("Peek did not return a buffered connection")
	}
	raw := pc.Bytes()
	sni, ok := tlspeek.ParseClientHelloSNI(raw)
	if !ok {
		t.Fatal("client hello carries no SNI")
	}
	alpn, ok := tlspeek.ParseClientHelloALPN(raw)
	if !ok {
		t.Fatal("client hello carries no ALPN offer")
	}

	base := []byte("HEAD")
	meta := preDialMeta(pc, base, sni, alpn, nil, false, true)

	// Simulate DrainTo returning the peek buffer to the pool and the next
	// connection overwriting it.
	clear(raw)

	block := meta.Block(base)
	if meta.Conn == nil {
		t.Fatal("ConnInfo is missing")
	}
	gotSNI := block[meta.Conn.SNIOff : meta.Conn.SNIOff+meta.Conn.SNILen]
	if string(gotSNI) != "api.example.com" {
		t.Fatalf("SNI = %q after buffer reuse", gotSNI)
	}
	wantALPN := []byte{0x00, 0x0c, 0x02, 'h', '2', 0x08, 'h', 't', 't', 'p', '/', '1', '.', '1'}
	gotALPN := block[meta.Conn.ALPNOff : meta.Conn.ALPNOff+meta.Conn.ALPNLen]
	if !bytes.Equal(gotALPN, wantALPN) {
		t.Fatalf("ALPN = %x, want %x", gotALPN, wantALPN)
	}
}
