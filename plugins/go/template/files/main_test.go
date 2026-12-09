package main

import (
	"testing"

	wg "wasmgate/plugins/go/sdk"
)

func TestInspectAllowsARequestHead(t *testing.T) {
	event := wg.Event{
		Block:    []byte("GET / HTTP/1.1\r\nHost: example.test\r\n\r\n"),
		Start:    wg.StartLine{MethodOrReason: []byte("GET"), PathOrStatus: []byte("/"), Version: []byte("HTTP/1.1")},
		HasStart: true,
		Headers:  wg.PairsHeaders([]wg.Header{{Name: []byte("Host"), Value: []byte("example.test")}}),
	}
	if got := wg.Run(inspect, event, wg.PhaseRequestHeaders, wg.FlagFirst|wg.FlagLast, 1, make([]byte, wg.OutCap), wg.CapHTTPHeaders); got != wg.VerdictAllow {
		t.Fatalf("request headers = %v", got)
	}
}

func TestInspectDeniesOtherPhases(t *testing.T) {
	event := wg.Event{Block: []byte("x")}
	if got := wg.Run(inspect, event, wg.PhaseOpaqueStream, wg.FlagFirst, 1, nil, wg.CapOpaque); got != wg.VerdictDeny {
		t.Fatalf("opaque = %v", got)
	}
}
