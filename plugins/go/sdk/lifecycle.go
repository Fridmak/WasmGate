package wg

// AcceptInfo is one L4 accept decision. IP is the canonical 16-byte address;
// IPv4 is encoded as ::ffff:a.b.c.d, the same form the host uses everywhere.
type AcceptInfo struct {
	// IP is the remote address in 16-byte form.
	IP [16]byte
	// Port is the remote TCP port.
	Port uint16
}

// CloseInfo is one closed connection.
type CloseInfo struct {
	// ConnID is the connection identifier. It is zero when the guest exports
	// on_close instead of on_close_ex.
	ConnID uint64
	// IP is the remote address in 16-byte form.
	IP [16]byte
	// RxBytes is the number of bytes received from the client.
	RxBytes int64
	// TxBytes is the number of bytes sent to the client.
	TxBytes int64
}

// IPv4 returns the IPv4 address when IP is an IPv4-mapped IPv6 address.
func (a AcceptInfo) IPv4() ([4]byte, bool) { return ipv4Mapped(a.IP) }

// IPv4 returns the IPv4 address when IP is an IPv4-mapped IPv6 address.
func (c CloseInfo) IPv4() ([4]byte, bool) { return ipv4Mapped(c.IP) }

// Accept implements the on_accept export. The guest forwards its three
// arguments and returns the int32 result unchanged. A zero result allows; any
// nonzero result denies, including a route verdict.
func Accept(ipHi int64, ipLo int64, port int32) int32 {
	if acceptHandler == nil {
		return 0
	}
	info := AcceptInfo{
		IP:   decodeIP(ipHi, ipLo),
		Port: uint16(uint32(port)),
	}
	return int32(acceptHandler(info).Code())
}

// Close implements the on_close export. The guest forwards its four arguments.
// ConnID in the handler is zero because on_close carries no connection id.
func Close(ipHi int64, ipLo int64, rxBytes int64, txBytes int64) {
	if closeHandler == nil {
		return
	}
	closeHandler(CloseInfo{
		IP:      decodeIP(ipHi, ipLo),
		RxBytes: rxBytes,
		TxBytes: txBytes,
	})
}

// CloseEx implements the on_close_ex export. The guest forwards its five
// arguments; the handler sees the connection id.
func CloseEx(connID int64, ipHi int64, ipLo int64, rxBytes int64, txBytes int64) {
	if closeHandler == nil {
		return
	}
	closeHandler(CloseInfo{
		ConnID:  uint64(connID),
		IP:      decodeIP(ipHi, ipLo),
		RxBytes: rxBytes,
		TxBytes: txBytes,
	})
}

// decodeIP unpacks two big-endian words into a 16-byte address.
func decodeIP(hi, lo int64) [16]byte {
	var ip [16]byte
	high := uint64(hi)
	low := uint64(lo)
	for i := 0; i < 8; i++ {
		ip[i] = byte(high >> (56 - 8*i))
		ip[8+i] = byte(low >> (56 - 8*i))
	}
	return ip
}

// ipv4Mapped returns the four IPv4 bytes of an IPv4-mapped IPv6 address.
func ipv4Mapped(ip [16]byte) ([4]byte, bool) {
	var zero [4]byte
	if ip[10] != 0xff || ip[11] != 0xff {
		return zero, false
	}
	for i := 0; i < 10; i++ {
		if ip[i] != 0 {
			return zero, false
		}
	}
	var out [4]byte
	copy(out[:], ip[12:16])
	return out, true
}
