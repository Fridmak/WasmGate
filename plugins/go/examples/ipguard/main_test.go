package main

import (
	"testing"

	wg "wasmgate/plugins/go/sdk"
)

func mappedIPv4(last byte) [16]byte {
	ip := [16]byte{10: 0xff, 11: 0xff, 12: 127}
	ip[15] = last
	return ip
}

func TestGuardDeniesLastOctet99(t *testing.T) {
	info := wg.AcceptInfo{IP: mappedIPv4(99), Port: 1234}
	if got := guard(info); got != wg.VerdictDeny {
		t.Fatalf("verdict = %v", got)
	}
}

func TestGuardAllowsOtherIPv4(t *testing.T) {
	info := wg.AcceptInfo{IP: mappedIPv4(98), Port: 1234}
	if got := guard(info); got != wg.VerdictAllow {
		t.Fatalf("verdict = %v", got)
	}
}

func TestGuardAllowsIPv6(t *testing.T) {
	ip := [16]byte{15: 1} // ::1
	if got := guard(wg.AcceptInfo{IP: ip, Port: 443}); got != wg.VerdictAllow {
		t.Fatalf("verdict = %v", got)
	}
}
