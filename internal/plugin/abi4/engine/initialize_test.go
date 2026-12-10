package engine

import (
	"context"
	"testing"
)

// reactor modes for initModule.
const (
	// reactorInit exports _initialize, which sets the ready flag; wg_abi traps
	// unless the flag is set. A load that does not call _initialize traps.
	reactorInit = iota
	// plainModule exports no _initialize and answers wg_abi directly, like a
	// Rust guest.
	plainModule
	// brokenInit exports _initialize that traps. The load must fail.
	brokenInit
)

// initModule assembles an event module with an optional _initialize export.
func initModule(mode int) []byte {
	types := []byte{
		0x04,
		0x60, 0x05, 0x7e, 0x7f, 0x7f, 0x7f, 0x7f, 0x01, 0x7e, // on_event
		0x60, 0x00, 0x01, 0x7f, // wg_abi, wg_buf_ptr, wg_buf_len
		0x60, 0x00, 0x01, 0x7e, // wg_caps
		0x60, 0x00, 0x00, // _initialize
	}
	funcCount := byte(5)
	if mode != plainModule {
		funcCount = 6
	}
	funcs := []byte{funcCount, 0x00, 0x01, 0x02, 0x01, 0x01}
	if mode != plainModule {
		funcs = append(funcs, 0x03)
	}
	memory := []byte{0x01, 0x00, 0x01}

	exportCount := byte(6)
	if mode != plainModule {
		exportCount = 7
	}
	exports := []byte{exportCount}
	addExport := func(name string, idx uint32) {
		exports = append(exports, uleb(uint32(len(name)))...)
		exports = append(exports, name...)
		exports = append(exports, 0x00)
		exports = append(exports, uleb(idx)...)
	}
	exports = append(exports, 6, 'm', 'e', 'm', 'o', 'r', 'y', 0x02, 0x00)
	addExport("on_event", 0)
	addExport("wg_abi", 1)
	addExport("wg_caps", 2)
	addExport("wg_buf_ptr", 3)
	addExport("wg_buf_len", 4)
	if mode != plainModule {
		addExport("_initialize", 5)
	}

	// on_event returns allow.
	onEvent := []byte{0x00, 0x42, 0x00, 0x0b}
	// wg_abi returns 0x0400; the reactor variant traps while the flag is unset.
	abi := []byte{0x00, 0x41, 0x80, 0x08, 0x0b}
	if mode == reactorInit {
		abi = []byte{
			0x00,
			0x41, 0x00, // i32.const 0
			0x2d, 0x00, 0x00, // i32.load8_u
			0x45,       // i32.eqz
			0x04, 0x40, // if
			0x00,             // unreachable
			0x0b,             // end
			0x41, 0x80, 0x08, // i32.const 0x0400
			0x0b,
		}
	}
	caps := make([]byte, 0, 8)
	caps = append(caps, 0x00, 0x42)
	caps = append(caps, sleb(int32(headerCaps))...)
	caps = append(caps, 0x0b)
	bufPtr := []byte{0x00, 0x41, 0x80, 0x20, 0x0b}       // 4096
	bufLen := []byte{0x00, 0x41, 0x80, 0x80, 0x03, 0x0b} // 49152
	initialize := []byte{0x00, 0x41, 0x00, 0x41, 0x01, 0x3a, 0x00, 0x00, 0x0b}
	if mode == brokenInit {
		initialize = []byte{0x00, 0x00, 0x0b} // unreachable
	}

	code := make([]byte, 1, 96)
	code[0] = funcCount
	code = append(code, entry(onEvent)...)
	code = append(code, entry(abi)...)
	code = append(code, entry(caps)...)
	code = append(code, entry(bufPtr)...)
	code = append(code, entry(bufLen)...)
	if mode != plainModule {
		code = append(code, entry(initialize)...)
	}

	out := make([]byte, 0, len(code)+len(exports)+64)
	out = append(out, 0x00, 0x61, 0x73, 0x6d, 0x01, 0x00, 0x00, 0x00)
	out = append(out, section(0x01, types)...)
	out = append(out, section(0x03, funcs)...)
	out = append(out, section(0x05, memory)...)
	out = append(out, section(0x07, exports)...)
	out = append(out, section(0x0a, code)...)
	return out
}

func TestEngineCallsInitialize(t *testing.T) {
	ctx := context.Background()
	e, err := New(ctx, initModule(reactorInit), Options{Plan: InspectRequestHeaders, InCap: 4096, OutCap: 1024})
	if err != nil {
		t.Fatalf("New: %v", err)
	}
	defer e.Close(ctx)
	if v, err := e.OnRequestHeaders(ctx, 1, testEngineEvent().Block); err != nil || v != VerdictAllow {
		t.Fatalf("event after _initialize = (%v, %v), want (allow, nil)", v, err)
	}
}

func TestEngineLoadsModuleWithoutInitialize(t *testing.T) {
	ctx := context.Background()
	e, err := New(ctx, initModule(plainModule), Options{Plan: InspectRequestHeaders, InCap: 4096, OutCap: 1024})
	if err != nil {
		t.Fatalf("New: %v", err)
	}
	defer e.Close(ctx)
	if v, err := e.OnRequestHeaders(ctx, 1, testEngineEvent().Block); err != nil || v != VerdictAllow {
		t.Fatalf("event = (%v, %v), want (allow, nil)", v, err)
	}
}

func TestEngineRejectsFailingInitialize(t *testing.T) {
	ctx := context.Background()
	if _, err := New(ctx, initModule(brokenInit), Options{Plan: InspectRequestHeaders, InCap: 4096, OutCap: 1024}); err == nil {
		t.Fatal("New accepted a module whose _initialize traps")
	}
}
