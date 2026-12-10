package session

import (
	"bytes"
	"context"
	"io"
	"path/filepath"
	"strconv"
	"strings"
	"testing"

	abi4 "wasmgate/internal/plugin/abi4/engine"
)

// TestBufferedSecretRedact drives the reference buffered guest through two
// keep-alive exchanges. The guest returns span records, so the kernel masks the
// declared fields in place: the backend never sees the request secret, the
// client never sees the response secret, and Content-Length matches each
// unchanged-length body.
func TestBufferedSecretRedact(t *testing.T) {
	path := filepath.Join("..", "..", "..", "plugins", "rust", "examples", "secret_redact", "secret_redact.wasm")
	inCap, outCap := abi4.BufferedWindow(32 * 1024)
	eng, err := abi4.LoadFile(context.Background(), path, abi4.Options{
		Plan:         abi4.InspectRequestHeaders | abi4.InspectRequestBody | abi4.InspectResponseHeaders | abi4.InspectResponseBody,
		RequiredCaps: abi4.CapSpans,
		AllowSpans:   true,
		InCap:        inCap,
		OutCap:       outCap,
	})
	if err != nil {
		t.Fatalf("load secret_redact: %v", err)
	}
	t.Cleanup(func() { _ = eng.Close(context.Background()) })

	const secretReq = `{"user":"alice","password":"hunter2"}`
	const maskedReq = `{"user":"alice","password":"*******"}`
	const body2 = `{"user":"bob","note":"hello"}`
	req1 := "POST /one HTTP/1.1\r\nHost: example.test\r\nContent-Type: application/json\r\nContent-Length: " +
		strconv.Itoa(len(secretReq)) + "\r\n\r\n" + secretReq
	req2 := "POST /two HTTP/1.1\r\nHost: example.test\r\nContent-Type: application/json\r\nContent-Length: " +
		strconv.Itoa(len(body2)) + "\r\n\r\n" + body2
	const secretResp = `{"token":"abc123","ok":true}`
	const maskedResp = `{"token":"******","ok":true}`
	const bodyResp2 = `{"ok":true}`
	resp1 := "HTTP/1.1 200 OK\r\nContent-Type: application/json\r\nContent-Length: " +
		strconv.Itoa(len(secretResp)) + "\r\n\r\n" + secretResp
	resp2 := "HTTP/1.1 200 OK\r\nContent-Type: application/json\r\nContent-Length: " +
		strconv.Itoa(len(bodyResp2)) + "\r\n\r\n" + bodyResp2

	o := bufferedOptions(BodyBoth, 32*1024)
	o.Mutation = MutationRedact
	h := newHarness(t, eng, o, []byte(headOnly([]byte(req1))), []byte(req1), nil)
	type backendResult struct {
		reqs [2]string
		err  error
	}
	backendDone := make(chan backendResult, 1)
	go func() {
		var res backendResult
		first, err := readOneRequest(h.backend)
		if err != nil {
			res.err = err
			backendDone <- res
			return
		}
		res.reqs[0] = string(first)
		if _, err := h.backend.Write([]byte(resp1)); err != nil {
			res.err = err
			backendDone <- res
			return
		}
		second, err := readOneRequest(h.backend)
		if err != nil {
			res.err = err
			backendDone <- res
			return
		}
		res.reqs[1] = string(second)
		if _, err := h.backend.Write([]byte(resp2)); err != nil {
			res.err = err
			backendDone <- res
			return
		}
		_, res.err = io.ReadAll(h.backend)
		backendDone <- res
	}()

	got1, err := readOneRequest(h.client)
	if err != nil {
		t.Fatalf("client response 1: %v", err)
	}
	mustMasked(t, got1, secretResp, maskedResp)
	if _, err := h.client.Write([]byte(req2)); err != nil {
		t.Fatalf("client write 2: %v", err)
	}
	got2, err := readOneRequest(h.client)
	if err != nil {
		select {
		case out := <-h.out:
			t.Fatalf("client response 2: %v (session ended: %+v)", err, out)
		default:
		}
		t.Fatalf("client response 2: %v", err)
	}
	if !bytes.Contains(got2, []byte(bodyResp2)) {
		t.Fatalf("client response 2 = %q", got2)
	}
	h.closeWrite(t)
	out := h.wait(t)
	if out.err != nil {
		t.Fatalf("session: %v", out.err)
	}
	res := <-backendDone
	if res.err != nil {
		t.Fatalf("backend: %v", res.err)
	}
	mustMasked(t, []byte(res.reqs[0]), secretReq, maskedReq)
	if !strings.HasSuffix(res.reqs[1], body2) {
		t.Fatalf("backend request 2 = %q, want body %q", res.reqs[1], body2)
	}
	if strings.Contains(res.reqs[0], "hunter2") {
		t.Fatalf("backend saw the request secret: %q", res.reqs[0])
	}
}

// mustMasked checks that got carries masked instead of secret and that its
// Content-Length equals the rewritten body length.
func mustMasked(t *testing.T, got []byte, secret, masked string) {
	t.Helper()
	headEnd := bytes.Index(got, []byte("\r\n\r\n"))
	if headEnd < 0 {
		t.Fatalf("message has no head: %q", got)
	}
	body := got[headEnd+4:]
	if !bytes.Equal(body, []byte(masked)) {
		t.Fatalf("body = %q, want %q", body, masked)
	}
	if bytes.Contains(body, []byte(secret)) {
		t.Fatalf("body still contains the secret: %q", body)
	}
	cl := declaredLength(got[:headEnd+4])
	if cl != len(body) {
		t.Fatalf("Content-Length = %d, body = %d", cl, len(body))
	}
}
