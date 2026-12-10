package session

import (
	"bytes"
	"context"
	"encoding/base64"
	"encoding/json"
	"io"
	"net"
	"os"
	"path/filepath"
	"strconv"
	"testing"
	"time"

	abi4 "wasmgate/internal/plugin/abi4/engine"
)

// goldenPlugin mirrors the frozen corpus metadata used by the P2a replay.
type goldenPlugin struct {
	BodyPolicy       string `json:"body_policy"`
	MutationPolicy   string `json:"mutation_policy"`
	MaxBodyBytes     int64  `json:"max_body_bytes"`
	MaxHeaderBytes   int    `json:"max_header_bytes"`
	InspectTimeoutMS int    `json:"inspect_timeout_ms"`
	Guest            string `json:"guest"`
}

type goldenTranscript struct {
	Name             string       `json:"name"`
	Plugin           goldenPlugin `json:"plugin"`
	ClientToProxy    string       `json:"client_to_proxy"`
	ProxyToBackend   string       `json:"proxy_to_backend"`
	BackendToProxy   string       `json:"backend_to_proxy"`
	ProxyToClient    string       `json:"proxy_to_client"`
	BackendConnected bool         `json:"backend_connected"`
}

func loadGoldenNoop(t *testing.T) []goldenTranscript {
	t.Helper()
	files, err := filepath.Glob(filepath.Join("..", "httpinspect", "testdata", "golden", "*.json"))
	if err != nil {
		t.Fatalf("glob golden: %v", err)
	}
	if len(files) < 200 {
		t.Fatalf("golden corpus has %d transcripts, want at least 200", len(files))
	}
	var out []goldenTranscript
	for _, file := range files {
		data, err := os.ReadFile(file) // #nosec G304 -- test fixture path
		if err != nil {
			t.Fatalf("read %s: %v", file, err)
		}
		var tr goldenTranscript
		if err := json.Unmarshal(data, &tr); err != nil {
			t.Fatalf("decode %s: %v", file, err)
		}
		// The adapters are exercised with the uninspected guest and no
		// mutation: the frozen bytes then depend only on framing. Mutation is
		// covered by the hand-written session tests.
		if tr.Plugin.Guest != "noop" || (tr.Plugin.MutationPolicy != "" && tr.Plugin.MutationPolicy != "none") {
			continue
		}
		// A listener with no body policy used the opaque relay after the first
		// head in the legacy headers path; the http mode keeps framing every
		// message, so those transcripts describe a different mechanism.
		if tr.Plugin.BodyPolicy == "" {
			continue
		}
		// The one-exchange path refused the whole exchange when the preread
		// held bytes beyond the declared body. The per-message session treats
		// those bytes as a pipelined next request (Q5), so the recorded
		// "no bytes at the backend" outcome is a different mechanism, not a
		// framing-identity case.
		if !tr.BackendConnected {
			continue
		}
		out = append(out, tr)
	}
	if len(out) == 0 {
		t.Fatal("no replayable golden transcripts")
	}
	return out
}

func goldenBytes(t *testing.T, name, field, encoded string) []byte {
	t.Helper()
	data, err := base64.StdEncoding.DecodeString(encoded)
	if err != nil {
		t.Fatalf("%s: decode %s: %v", name, field, err)
	}
	return data
}

func bodyPolicyValue(s string) BodyPolicy {
	switch s {
	case "request":
		return BodyRequest
	case "response":
		return BodyResponse
	case "both":
		return BodyBoth
	default:
		return BodyNone
	}
}

func planForBody(p BodyPolicy) abi4.Plan {
	plan := abi4.InspectRequestHeaders
	if p == BodyRequest || p == BodyBoth {
		plan |= abi4.InspectRequestBody
	}
	if p == BodyResponse || p == BodyBoth {
		plan |= abi4.InspectResponseHeaders | abi4.InspectResponseBody
	}
	return plan
}

// TestAdaptersGoldenTranscripts replays every framing-only transcript through
// both body adapters. The framed adapter runs the recorded body policy; the
// head-only adapter forwards bodies without events (I2b.10). Request bytes
// must match the frozen proxy_to_backend exactly. Response bytes are compared
// only where the legacy one-exchange path was byte-transparent: it dropped a
// response whose body was coalesced with a HEAD head and relayed coalesced
// bodies after a head, which the per-message session correctly does not do.
func TestAdaptersGoldenTranscripts(t *testing.T) {
	cases := loadGoldenNoop(t)
	for _, adapter := range []string{"framed", "head-only", "buffered"} {
		adapter := adapter
		t.Run(adapter, func(t *testing.T) {
			for _, tr := range cases {
				tr := tr
				t.Run(tr.Name, func(t *testing.T) {
					replayGolden(t, tr, adapter)
				})
			}
		})
	}
}

func replayGolden(t *testing.T, tr goldenTranscript, adapter string) {
	t.Helper()
	clientBytes := goldenBytes(t, tr.Name, "client_to_proxy", tr.ClientToProxy)
	wantBackend := goldenBytes(t, tr.Name, "proxy_to_backend", tr.ProxyToBackend)
	backendBytes := goldenBytes(t, tr.Name, "backend_to_proxy", tr.BackendToProxy)
	wantClient := goldenBytes(t, tr.Name, "proxy_to_client", tr.ProxyToClient)

	headEnd := bytes.Index(clientBytes, []byte("\r\n\r\n"))
	if headEnd < 0 {
		t.Skip("transcript has no complete request head")
	}
	headEnd += 4
	body := bodyPolicyValue(tr.Plugin.BodyPolicy)
	if adapter == "head-only" {
		body = BodyNone
	}
	plan := planForBody(body)
	if adapter == "buffered" {
		plan |= abi4.InspectBodyReplace
	}
	eng := &fakeEngine{plan: plan}
	o := Options{
		HeadPolicy:     HeadEach,
		StateScope:     ScopeMessage,
		Body:           body,
		MaxHeader:      tr.Plugin.MaxHeaderBytes,
		MaxBody:        tr.Plugin.MaxBodyBytes,
		InspectTimeout: time.Duration(tr.Plugin.InspectTimeoutMS) * time.Millisecond,
	}
	if adapter == "buffered" {
		o.BodyMode = BodyBuffered
		o.MaxBufferedBody = tr.Plugin.MaxBodyBytes
	}
	sess, err := New(context.Background(), eng, o, 1, nil)
	if err != nil {
		t.Fatalf("new session: %v", err)
	}
	verdict, err := sess.PrepareRequest(context.Background(), clientBytes[:headEnd], clientBytes[headEnd:])
	if err != nil || verdict != abi4.VerdictAllow {
		// A refused first head never reaches the backend in either path.
		if len(wantBackend) != 0 {
			t.Skipf("legacy path forwarded a refused head (%q); not a framing-identity case", wantBackend)
		}
		_ = sess.Close()
		return
	}
	if len(clientBytes) < headEnd {
		t.Fatal("short transcript")
	}
	h := startHarness(t, sess, NewPreread(clientBytes, headEnd), nil)
	h.closeWrite(t)

	backendDone := make(chan []byte, 1)
	go func() {
		// Read the request before answering. A buffered request head is
		// withheld until its body verdict, so a response written first would
		// race the request direction and close the session before the backend
		// sees the request. Real backends answer a request they received.
		var got []byte
		if len(wantBackend) > 0 {
			got, _ = readOneRequest(h.backend)
		}
		if len(backendBytes) > 0 {
			_, _ = h.backend.Write(backendBytes)
		}
		// The recorded backend closed after its scripted bytes; the session
		// must see a short body as a framing error, not wait for more.
		if tc, ok := h.backend.(*net.TCPConn); ok {
			_ = tc.CloseWrite()
		}
		raw, _ := io.ReadAll(h.backend)
		combined := make([]byte, 0, len(got)+len(raw))
		combined = append(combined, got...)
		combined = append(combined, raw...)
		backendDone <- combined
	}()
	gotClient, readErr := io.ReadAll(h.client)
	if readErr != nil {
		t.Fatalf("client read: %v", readErr)
	}
	out := h.wait(t)
	if out.result.Tx > 0 && len(wantBackend) == 0 {
		t.Fatalf("session forwarded %d request bytes for a refused transcript", out.result.Tx)
	}
	gotBackend := <-backendDone
	headReq := bytes.HasPrefix(clientBytes, []byte("HEAD "))
	inspectReq := body == BodyRequest || body == BodyBoth
	inspectResp := body == BodyResponse || body == BodyBoth
	shortReq := adapter == "buffered" && inspectReq && bodyShorterThanDeclared(clientBytes, false)
	shortResp := adapter == "buffered" && inspectResp && bodyShorterThanDeclared(backendBytes, headReq)
	if shortReq {
		// A buffered message holds every body byte until the verdict, so an
		// incomplete body is never forwarded (I2d.1). The framed legacy path
		// forwarded the partial read; that is the documented difference.
		if len(gotBackend) != 0 {
			t.Fatalf("buffered session forwarded %d bytes of a short body", len(gotBackend))
		}
	} else if !bytes.Equal(gotBackend, wantBackend) {
		t.Fatalf("proxy_to_backend mismatch\n got %q\nwant %q", gotBackend, wantBackend)
	}
	if bytes.Equal(backendBytes, wantClient) {
		if shortResp {
			if len(gotClient) != 0 {
				t.Fatalf("buffered session forwarded %d bytes of a short response body", len(gotClient))
			}
		} else if !bytes.Equal(gotClient, wantClient) {
			t.Fatalf("proxy_to_client mismatch\n got %q\nwant %q", gotClient, wantClient)
		}
	}
}

// bodyShorterThanDeclared reports whether msg carries fewer body bytes than its
// single Content-Length header announces. headReq and the response status are
// honoured: HEAD, 204, 205, 304 and 1xx never carry the announced body. It is
// used to distinguish a truncated transport read from a complete identity
// message.
func bodyShorterThanDeclared(msg []byte, headReq bool) bool {
	end := bytes.Index(msg, []byte("\r\n\r\n"))
	if end < 0 {
		return false
	}
	head := msg[:end+4]
	if headReq {
		return false
	}
	if bytes.HasPrefix(head, []byte("HTTP/1.")) {
		if len(head) < 12 {
			return false
		}
		status, err := strconv.Atoi(string(head[9:12]))
		if err != nil || (status >= 100 && status < 200) || status == 204 || status == 205 || status == 304 {
			return false
		}
	}
	for _, line := range bytes.Split(head, []byte("\r\n")) {
		name, value, ok := bytes.Cut(line, []byte(":"))
		if !ok || !bytes.EqualFold(bytes.TrimSpace(name), []byte("content-length")) {
			continue
		}
		n, err := strconv.Atoi(string(bytes.TrimSpace(value)))
		if err != nil {
			return false
		}
		return len(msg)-(end+4) < n
	}
	return false
}
