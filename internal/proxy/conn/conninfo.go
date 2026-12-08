package conn

import (
	"net"
	"strconv"
	"time"

	abi4 "wasmgate/internal/plugin/abi4/engine"
	"wasmgate/internal/plugin/abi4/envelope"
	pruntime "wasmgate/internal/proxy/runtime"
)

// ConnInfo flag bits defined by ABI v4 section 4.
const (
	connFlagSNI uint32 = 1 << iota
	connFlagALPN
	connFlagTLSTerminated
	connFlagUpstream
)

// buildConnInfo fills the fixed connection fields of a ConnInfo and appends
// owned copies of sni and alpn to a new payload slice. The returned offsets are
// relative to base, so a caller that builds the event blob as
// append(base, payload...) gets SNI and ALPN views that lie inside it.
//
// It copies sni and alpn: the payload never aliases the caller's buffers, which
// is what lets the handler pass slices borrowed from the reusable TLS peek
// buffer. Both arguments are attacker-controlled and are stored verbatim.
//
// Pre-dial callers pass server nil and upstreamKnown false; the upstream
// address fields then stay zero and flag bit 3 stays clear. remoteIP is
// IPv4-mapped, matching the lifecycle hook encoding.
func buildConnInfo(client, server net.Conn, base, sni, alpn []byte, tlsTerminated, upstreamKnown bool) (envelope.ConnInfo, []byte) {
	var info envelope.ConnInfo
	var flags uint32
	if len(sni) > 0 {
		flags |= connFlagSNI
	}
	if len(alpn) > 0 {
		flags |= connFlagALPN
	}
	if tlsTerminated {
		flags |= connFlagTLSTerminated
	}

	remoteIP, remotePort := endpointAddr(client.RemoteAddr())
	localIP, localPort := endpointAddr(client.LocalAddr())
	switch {
	case remoteIP.To4() != nil:
		info.Family = 4
	case remoteIP.To16() != nil:
		info.Family = 6
	}
	copyMappedIP(info.RemoteIP[:], remoteIP)
	copyMappedIP(info.LocalIP[:], localIP)
	info.RemotePort = portUint16(remotePort)
	info.LocalPort = portUint16(localPort)

	payload := make([]byte, 0, len(sni)+len(alpn))
	if len(sni) > 0 {
		info.SNIOff = uint32(len(base)) // #nosec G115 -- the envelope bounds the block at wire.MaxPayload
		info.SNILen = uint32(len(sni))  // #nosec G115 -- the envelope bounds the block at wire.MaxPayload
	}
	payload = append(payload, sni...)
	if len(alpn) > 0 {
		info.ALPNOff = uint32(len(base) + len(sni)) // #nosec G115 -- the envelope bounds the block at wire.MaxPayload
		info.ALPNLen = uint32(len(alpn))            // #nosec G115 -- the envelope bounds the block at wire.MaxPayload
	}
	payload = append(payload, alpn...)

	if upstreamKnown && server != nil {
		upstreamIP, upstreamPort := endpointAddr(server.RemoteAddr())
		copyMappedIP(info.UpstreamIP[:], upstreamIP)
		info.UpstreamPort = portUint16(upstreamPort)
		flags |= connFlagUpstream
	}
	info.Flags = flags
	return info, payload
}

// preDialMode reports whether the resolved pipeline dispatches an event before
// the upstream dial. Stream chunks are post-dial and must not allocate metadata.
func preDialMode(mode pruntime.PluginMode) bool {
	return mode == pruntime.PluginHeaders || mode == pruntime.PluginOnce || mode == pruntime.PluginHTTP
}

// preDialMeta assembles the optional metadata for the first pre-dial event.
// base is the event block before the SNI/ALPN payload; counters is nil unless
// the guest declared CapRateCounters. withConn gates ConnInfo so the copy of
// the peeked bytes happens only for guests that can receive it.
func preDialMeta(client net.Conn, base, sni, alpn []byte, counters *abi4.Counters, tlsTerminated, withConn bool) abi4.PreDialMeta {
	var meta abi4.PreDialMeta
	if withConn {
		info, payload := buildConnInfo(client, nil, base, sni, alpn, tlsTerminated, false)
		meta.Conn = &info
		meta.Payload = payload
	}
	meta.Counters = counters
	return meta
}

// rateCounters snapshots the limiter and guard after the kernel admitted the
// connection. A nil component contributes zeroes.
func rateCounters(rl pruntime.ResolvedListener, ip net.IP, now time.Time) abi4.Counters {
	var c abi4.Counters
	if rl.RateLimiter != nil {
		c.IPWindow = counterUint32(rl.RateLimiter.Count(ip, now))
		c.SubnetWindow = counterUint32(rl.RateLimiter.SubnetCount(ip, now))
		c.BanStrikes = counterUint32(rl.RateLimiter.BanStrikes(ip))
		c.WindowMillis = counterUint32(int(rl.RateLimiter.Window() / time.Millisecond))
	}
	if rl.ConnGuard != nil {
		c.IPConcurrent = counterUint32(rl.ConnGuard.Concurrent(ip))
		c.SubnetConcurrent = counterUint32(rl.ConnGuard.SubnetConcurrent(ip))
	}
	return c
}

// counterUint32 clamps a host counter to the wire field.
func counterUint32(n int) uint32 {
	if n <= 0 {
		return 0
	}
	if int64(n) > 1<<32-1 {
		return 1<<32 - 1
	}
	return uint32(n) // #nosec G115 -- bounded above by 1<<32-1
}

// endpointAddr splits a net.Addr into an IP and a port. Addresses that do not
// expose a host and port, including a nil address, yield (nil, 0).
func endpointAddr(addr net.Addr) (net.IP, int) {
	if addr == nil {
		return nil, 0
	}
	if ta, ok := addr.(*net.TCPAddr); ok {
		return ta.IP, ta.Port
	}
	host, portStr, err := net.SplitHostPort(addr.String())
	if err != nil {
		return nil, 0
	}
	port, _ := strconv.Atoi(portStr)
	return net.ParseIP(host), port
}

// copyMappedIP stores ip as a 16-byte IPv4-mapped address in dst, matching the
// lifecycle hook encoding. A nil or unusable IP leaves dst zeroed.
func copyMappedIP(dst []byte, ip net.IP) {
	if v4 := ip.To4(); v4 != nil {
		dst[10], dst[11] = 0xff, 0xff
		copy(dst[12:], v4)
		return
	}
	if v6 := ip.To16(); v6 != nil {
		copy(dst, v6)
	}
}

// portUint16 narrows a TCP port, which is always 0..65535.
func portUint16(port int) uint16 {
	if port < 0 {
		return 0
	}
	if port > 0xffff {
		return 0xffff
	}
	return uint16(port)
}
