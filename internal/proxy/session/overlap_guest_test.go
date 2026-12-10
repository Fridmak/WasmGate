package session

import (
	"bytes"
	"context"
	"errors"
	"io"
	"net"
	"path/filepath"
	"strconv"
	"testing"

	abi4 "wasmgate/internal/plugin/abi4/engine"
)

// TestOverlapSecretRedactDeniesSplit drives the reference guest through a
// real session with a body read capped to six bytes. The secret key is split
// across the two units; the guest must deny before the value is forwarded.
func TestOverlapSecretRedactDeniesSplit(t *testing.T) {
	path := filepath.Join("..", "..", "..", "plugins", "rust", "examples", "secret_redact", "secret_redact.wasm")
	eng, err := abi4.LoadFile(context.Background(), path, abi4.Options{
		Plan:         abi4.InspectRequestHeaders | abi4.InspectRequestBody,
		RequiredCaps: abi4.CapOverlap,
	})
	if err != nil {
		t.Fatalf("load secret_redact: %v", err)
	}
	t.Cleanup(func() { _ = eng.Close(context.Background()) })

	body := []byte(`{"password":"hunter2"}`)
	head := "POST /overlap HTTP/1.1\r\nHost: example.test\r\nContent-Length: " +
		strconv.Itoa(len(body)) + "\r\n\r\n"
	h := newHarness(t, eng, Options{HeadPolicy: HeadEach, Body: BodyRequest, Overlap: 16},
		[]byte(head), []byte(head), func(c net.Conn) net.Conn {
			return &limitedReadConn{Conn: c, n: 6}
		})

	backendDone := make(chan []byte, 1)
	go func() {
		raw, _ := io.ReadAll(h.backend)
		backendDone <- raw
	}()
	if _, err := h.client.Write(body); err != nil {
		t.Fatalf("client write: %v", err)
	}
	h.closeWrite(t)
	_, _ = io.ReadAll(h.client)
	out := h.wait(t)
	if !errors.Is(out.err, errDenied) {
		t.Fatalf("session error = %v, want deny", out.err)
	}
	raw := <-backendDone
	if bytes.Contains(raw, []byte("hunter2")) {
		t.Fatalf("backend saw the secret: %q", raw)
	}
	if !bytes.Contains(raw, []byte(`{"pass`)) {
		t.Fatalf("backend did not see the allowed prefix: %q", raw)
	}
	if bytes.Contains(raw, []byte(`{"password"`)) {
		t.Fatalf("backend saw the complete key: %q", raw)
	}
}
