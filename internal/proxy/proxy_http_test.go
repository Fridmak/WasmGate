package proxy

import (
	"bufio"
	"bytes"
	"errors"
	"fmt"
	"io"
	"net"
	"net/http"
	"net/http/httptest"
	"os"
	"strings"
	"testing"
	"time"
	"wasmgate/internal/config"
	"wasmgate/internal/plugin/abi4/plan"
)

func TestProxyHeadersModeRejectsV4MissingCaps(t *testing.T) {
	backend := startEcho(t)
	cfg := validated(t, edgeConfig([]string{backend}, func(lc *config.ListenerConfig) {
		lc.Plugin = config.PluginConfig{
			Wasm:           v4ModuleCaps([]byte{0x00, 0x42, 0x00, 0x0b}, 1),
			DataMode:       config.DataModeHeaders,
			Timeout:        time.Second,
			MaxHeaderBytes: 1024,
			InspectTimeout: time.Second,
		}
	}))
	if _, err := NewRuntimeChecked(cfg); err == nil {
		t.Fatal("v4 module without header caps was accepted")
	}
}

func TestProxyHeadersModeResolvesV4Engine(t *testing.T) {
	backend := startEcho(t)
	cfg := validated(t, edgeConfig([]string{backend}, func(lc *config.ListenerConfig) {
		lc.Plugin = config.PluginConfig{
			Wasm:           v4Verdict(0),
			DataMode:       config.DataModeHeaders,
			Timeout:        time.Second,
			MaxHeaderBytes: 1024,
			InspectTimeout: time.Second,
		}
	}))
	rt, err := NewRuntimeChecked(cfg)
	if err != nil {
		t.Fatalf("NewRuntimeChecked: %v", err)
	}
	rl, ok := rt.Load().Listener("edge")
	if !ok || rl.PluginV4 == nil {
		t.Fatal("headers listener did not resolve an ABI v4 engine")
	}
}

func startHeadersProxy(t *testing.T, plugin config.PluginConfig) string {
	t.Helper()
	backend := startEcho(t)
	if plugin.Timeout == 0 {
		plugin.Timeout = time.Second
	}
	if plugin.MaxHeaderBytes == 0 {
		plugin.MaxHeaderBytes = 1024
	}
	if plugin.InspectTimeout == 0 {
		plugin.InspectTimeout = time.Second
	}
	plugin.DataMode = config.DataModeHeaders
	cfg := edgeConfig([]string{backend}, func(lc *config.ListenerConfig) {
		lc.Plugin = plugin
	})
	return startServer(t, NewServer(testLogger(), NewRuntime(validated(t, cfg)), nil))
}

func writeSplit(t *testing.T, conn net.Conn, parts ...string) {
	t.Helper()
	for _, part := range parts {
		if _, err := io.WriteString(conn, part); err != nil {
			t.Fatalf("write %q: %v", part, err)
		}
	}
}

func readAllEcho(t *testing.T, conn net.Conn, want int) string {
	t.Helper()
	_ = conn.SetReadDeadline(time.Now().Add(2 * time.Second))
	buf := make([]byte, want)
	if _, err := io.ReadFull(conn, buf); err != nil {
		t.Fatalf("read echo: %v", err)
	}
	return string(buf)
}

func expectClosed(t *testing.T, conn net.Conn) {
	t.Helper()
	_ = conn.SetReadDeadline(time.Now().Add(2 * time.Second))
	var buf [1]byte
	if _, err := conn.Read(buf[:]); err == nil {
		t.Fatal("connection was not closed")
	}
}

func TestProxyHeadersModeRejectsInertHeadersPlugin(t *testing.T) {
	backend := startEcho(t)
	for _, mode := range []string{"once", "stream"} {
		cfg := validated(t, edgeConfig([]string{backend}, func(lc *config.ListenerConfig) {
			lc.Plugin = config.PluginConfig{
				Wasm:     wasmOnHeadersDenyX(),
				DataMode: mode,
				Timeout:  time.Second,
			}
		}))
		if _, err := NewRuntimeChecked(cfg); err == nil {
			t.Fatalf("headers-only plugin was inert but accepted in %s mode", mode)
		}
	}
}

func TestProxyHeadersModeLoadsBodyGuardWithReadOnlyPlan(t *testing.T) {
	backend := startEcho(t)
	cfg := validated(t, edgeConfig([]string{backend}, func(lc *config.ListenerConfig) {
		lc.Plugin = config.PluginConfig{
			Path:           "../../plugins/rust/examples/http_body_guard/http_body_guard.wasm",
			DataMode:       config.DataModeHeaders,
			Timeout:        time.Second,
			MaxHeaderBytes: 1024,
			InspectTimeout: time.Second,
		}
	}))
	rt, err := NewRuntimeChecked(cfg)
	if err != nil {
		t.Fatal(err)
	}
	if rl, ok := rt.Load().Listener("edge"); ok && rl.Pipeline.Body {
		t.Fatal("guest capabilities enabled unrequested body inspection")
	}
}

func TestProxyHeadersModeRejectsV3OnHeaders(t *testing.T) {
	backend := startEcho(t)
	cfg := validated(t, edgeConfig([]string{backend}, func(lc *config.ListenerConfig) {
		lc.Plugin = config.PluginConfig{
			Wasm:           wasmOnHeadersDenyX(),
			DataMode:       config.DataModeHeaders,
			Timeout:        time.Second,
			MaxHeaderBytes: 1024,
			InspectTimeout: time.Second,
		}
	}))
	if _, err := NewRuntimeChecked(cfg); err == nil {
		t.Fatal("ABI v3 on_headers module was accepted in headers mode")
	}
}

func TestProxyHeadersModeCollectsSplitHeaders(t *testing.T) {
	addr := startHeadersProxy(t, config.PluginConfig{
		Wasm: v4Verdict(0),
	})
	conn := dial(t, addr)
	defer conn.Close()

	// The Authorization header is in the second write. The v4 engine must see
	// the complete block, including the final empty line.
	writeSplit(t, conn,
		"GET / HTTP/1.1\r\nHost: example.test\r\n",
		"Authorization: Basic dXNlcjpwYXNz\r\n\r\n",
	)
	if got := readAllEcho(t, conn, len(validHTTPGuardRequest)); got != validHTTPGuardRequest {
		t.Fatalf("echo = %q, want %q", got, validHTTPGuardRequest)
	}
}

func TestProxyHeadersModeKeepsBodyBytes(t *testing.T) {
	addr := startHeadersProxy(t, config.PluginConfig{
		Wasm: v4Verdict(0),
	})
	conn := dial(t, addr)
	defer conn.Close()

	body := "payload-with-binary-\x00\xff"
	request := validHTTPGuardRequest + body
	writeSplit(t, conn, validHTTPGuardRequest[:20], validHTTPGuardRequest[20:], body)
	if got := readAllEcho(t, conn, len(request)); got != request {
		t.Fatalf("echo = %q, want %q", got, request)
	}
}

func TestProxyHeadersModeDeniesBeforeDial(t *testing.T) {
	addr := startHeadersProxy(t, config.PluginConfig{
		Wasm: v4Verdict(1),
	})
	conn := dial(t, addr)
	defer conn.Close()
	writeSplit(t, conn, "XET / HTTP/1.1\r\nHost: example.test\r\n\r\n")
	expectClosed(t, conn)
}

func TestProxyHeadersModeRoutesPool(t *testing.T) {
	defaultEcho := startEcho(t)
	canary := startCloseServer(t)
	cfg := validated(t, &config.Config{
		Version: 1,
		Listeners: []config.ListenerConfig{{
			Name:         "edge",
			Addr:         "127.0.0.1:0",
			UpstreamPool: "default",
			DialTimeout:  time.Second,
			Plugin: config.PluginConfig{
				Wasm:           v4Verdict(2),
				DataMode:       config.DataModeHeaders,
				Timeout:        time.Second,
				MaxHeaderBytes: 1024,
				InspectTimeout: time.Second,
				RoutePools:     []string{"canary"},
			},
		}},
		Pools: map[string]config.PoolConfig{
			"default": {Servers: []string{defaultEcho}},
			"canary":  {Servers: []string{canary}},
		},
	})
	addr := startServer(t, NewServer(testLogger(), NewRuntime(cfg), nil))
	conn := dial(t, addr)
	defer conn.Close()
	writeSplit(t, conn, validHTTPGuardRequest)
	expectClosed(t, conn)
}

func TestProxyHeadersModeRejectsMalformedHeaders(t *testing.T) {
	addr := startHeadersProxy(t, config.PluginConfig{
		Wasm: v4Verdict(0),
	})
	conn := dial(t, addr)
	defer conn.Close()
	writeSplit(t, conn, "GET / HTTP/1.1\r\nBadHeader\r\n\r\n")
	expectClosed(t, conn)
}

func TestProxyHeadersModeRejectsTooManyHeaders(t *testing.T) {
	addr := startHeadersProxy(t, config.PluginConfig{
		Wasm:           v4Verdict(0),
		MaxHeaderBytes: 16 * 1024,
	})
	conn := dial(t, addr)
	defer conn.Close()
	block := "GET / HTTP/1.1\r\n"
	for i := 0; i < 513; i++ {
		block += "X: y\r\n"
	}
	block += "\r\n"
	writeSplit(t, conn, block)
	expectClosed(t, conn)
}

func TestProxyHeadersModeTimesOut(t *testing.T) {
	addr := startHeadersProxy(t, config.PluginConfig{
		Wasm:    v4Infinite(),
		Timeout: 20 * time.Millisecond,
	})
	conn := dial(t, addr)
	defer conn.Close()
	start := time.Now()
	writeSplit(t, conn, validHTTPGuardRequest)
	expectClosed(t, conn)
	if elapsed := time.Since(start); elapsed > 2*time.Second {
		t.Fatalf("v4 header timeout took %s", elapsed)
	}
}

func TestProxyHeadersModeRejectsOversizedBlock(t *testing.T) {
	addr := startHeadersProxy(t, config.PluginConfig{
		Wasm:           v4Verdict(0),
		MaxHeaderBytes: 32,
	})
	conn := dial(t, addr)
	defer conn.Close()
	block := "GET / HTTP/1.1\r\nHost: example.test\r\nX-Pad: " + string(bytes.Repeat([]byte("a"), 64)) + "\r\n\r\n"
	// The proxy may close the connection while the oversized block is still
	// being written, so a write error is an acceptable outcome here.
	_, _ = io.WriteString(conn, block)
	expectClosed(t, conn)
}

func TestProxyHeadersModeRejectsPartialAndHTTP2(t *testing.T) {
	for _, tc := range []struct {
		name string
		data string
	}{
		{"partial", "GET / HTTP/1.1\r\nHost: example.test\r\n"},
		{"http2", "PRI * HTTP/2.0\r\n\r\nSM\r\n\r\n"},
	} {
		t.Run(tc.name, func(t *testing.T) {
			addr := startHeadersProxy(t, config.PluginConfig{
				Wasm:           v4Verdict(0),
				InspectTimeout: 100 * time.Millisecond,
			})
			conn := dial(t, addr)
			defer conn.Close()
			writeSplit(t, conn, tc.data)
			expectClosed(t, conn)
		})
	}
}

func TestProxyHeadersBodyPolicyRequestContentLength(t *testing.T) {
	backend := httptest.NewServer(http.HandlerFunc(func(w http.ResponseWriter, r *http.Request) {
		body, err := io.ReadAll(r.Body)
		if err != nil || string(body) != "hello" {
			w.WriteHeader(http.StatusBadRequest)
			return
		}
		w.WriteHeader(http.StatusNoContent)
	}))
	t.Cleanup(backend.Close)
	cfg := validated(t, edgeConfig([]string{backend.Listener.Addr().String()}, func(lc *config.ListenerConfig) {
		lc.Plugin = config.PluginConfig{Wasm: v4Verdict(0), DataMode: config.DataModeHeaders,
			BodyPolicy: config.BodyPolicyRequest, Timeout: time.Second}
	}))
	addr := startServer(t, NewServer(testLogger(), NewRuntime(cfg), nil))
	conn := dial(t, addr)
	defer conn.Close()
	request := "POST / HTTP/1.1\r\nHost: example.test\r\nContent-Length: 5\r\n\r\nhello"
	if _, err := io.WriteString(conn, request); err != nil {
		t.Fatalf("write: %v", err)
	}
	const status = "HTTP/1.1 204 No Content\r\n"
	if got := readAllEcho(t, conn, len(status)); got != status {
		t.Fatalf("status = %q, want %q", got, status)
	}
}

func TestProxyHeadersBodyPolicyResponseContentLength(t *testing.T) {
	backend := startBanner(t, "HTTP/1.1 200 OK\r\nContent-Length: 7\r\n\r\nX-body!")
	cfg := validated(t, edgeConfig([]string{backend}, func(lc *config.ListenerConfig) {
		lc.Plugin = config.PluginConfig{
			Wasm:           v4Verdict(0),
			DataMode:       config.DataModeHeaders,
			BodyPolicy:     config.BodyPolicyResponse,
			Timeout:        time.Second,
			MaxHeaderBytes: 1024,
			InspectTimeout: time.Second,
		}
	}))
	addr := startServer(t, NewServer(testLogger(), NewRuntime(cfg), nil))
	conn := dial(t, addr)
	defer conn.Close()
	if _, err := io.WriteString(conn, "GET / HTTP/1.1\r\nHost: example.test\r\n\r\n"); err != nil {
		t.Fatalf("write: %v", err)
	}
	_ = conn.SetReadDeadline(time.Now().Add(2 * time.Second))
	got := make([]byte, len("HTTP/1.1 200 OK\r\nContent-Length: 7\r\n\r\nX-body!"))
	if _, err := io.ReadFull(conn, got); err != nil {
		t.Fatalf("read response: %v", err)
	}
	if string(got) != "HTTP/1.1 200 OK\r\nContent-Length: 7\r\n\r\nX-body!" {
		t.Fatalf("response = %q", got)
	}
}

func TestProxyHeadersBodyPolicyRejectsChunkedFraming(t *testing.T) {
	backend := startEcho(t)
	cfg := validated(t, edgeConfig([]string{backend}, func(lc *config.ListenerConfig) {
		lc.Plugin = config.PluginConfig{
			Wasm:           v4Verdict(0),
			DataMode:       config.DataModeHeaders,
			BodyPolicy:     config.BodyPolicyRequest,
			Timeout:        time.Second,
			MaxHeaderBytes: 1024,
			InspectTimeout: time.Second,
		}
	}))
	addr := startServer(t, NewServer(testLogger(), NewRuntime(cfg), nil))
	conn := dial(t, addr)
	defer conn.Close()
	_, _ = io.WriteString(conn, "POST / HTTP/1.1\r\nHost: example.test\r\nTransfer-Encoding: chunked\r\n\r\n")
	expectClosed(t, conn)
}

func startCloseServer(tb testing.TB) string {
	tb.Helper()
	ln, err := net.Listen("tcp", "127.0.0.1:0")
	if err != nil {
		tb.Fatalf("listen close backend: %v", err)
	}
	tb.Cleanup(func() { _ = ln.Close() })
	go func() {
		for {
			c, err := ln.Accept()
			if err != nil {
				return
			}
			_ = c.Close()
		}
	}()
	return ln.Addr().String()
}

func TestBodyPolicySingleExchange(t *testing.T) {
	backend := httptest.NewServer(http.HandlerFunc(func(w http.ResponseWriter, r *http.Request) {
		body, err := io.ReadAll(r.Body)
		if err != nil {
			http.Error(w, err.Error(), http.StatusBadRequest)
			return
		}
		_, _ = w.Write(append([]byte("ok:"), body...))
	}))
	defer backend.Close()
	cfg := edgeConfig([]string{strings.TrimPrefix(backend.URL, "http://")}, func(lc *config.ListenerConfig) {
		lc.Plugin = config.PluginConfig{Wasm: v4Verdict(0), DataMode: config.DataModeHeaders, BodyPolicy: config.BodyPolicyRequest, Timeout: time.Second, MaxHeaderBytes: 4096, InspectTimeout: time.Second}
	})
	addr := startServer(t, NewServer(testLogger(), NewRuntime(validated(t, cfg)), nil))
	c := dial(t, addr)
	defer c.Close()
	request := "POST / HTTP/1.1\r\nHost: example.test\r\nContent-Length: 5\r\n\r\nhello"
	if _, err := io.WriteString(c, request); err != nil {
		t.Fatal(err)
	}
	_ = c.SetReadDeadline(time.Now().Add(2 * time.Second))
	response, err := io.ReadAll(c)
	if err != nil {
		t.Fatal(err)
	}
	if !strings.Contains(string(response), "ok:hello") {
		t.Fatalf("response = %q", response)
	}
}

func TestRustGuestReplacesResponseBodyAcrossChunks(t *testing.T) {
	backend := httptest.NewServer(http.HandlerFunc(func(w http.ResponseWriter, _ *http.Request) {
		flusher, ok := w.(http.Flusher)
		if !ok {
			t.Fatal("backend does not support flushing")
		}
		w.Header().Set("Content-Length", "13")
		_, _ = io.WriteString(w, "chunk-")
		flusher.Flush()
		_, _ = io.WriteString(w, "body-ok")
	}))
	defer backend.Close()
	cfg := edgeConfig([]string{strings.TrimPrefix(backend.URL, "http://")}, func(lc *config.ListenerConfig) {
		lc.Plugin = config.PluginConfig{Wasm: v4Verdict(0), DataMode: config.DataModeHeaders, BodyPolicy: config.BodyPolicyResponse, Timeout: time.Second, MaxHeaderBytes: 4096, InspectTimeout: time.Second}
	})
	addr := startServer(t, NewServer(testLogger(), NewRuntime(validated(t, cfg)), nil))
	c := dial(t, addr)
	defer c.Close()
	if _, err := io.WriteString(c, "GET / HTTP/1.1\r\nHost: example.test\r\n\r\n"); err != nil {
		t.Fatal(err)
	}
	_ = c.SetReadDeadline(time.Now().Add(2 * time.Second))
	response, err := io.ReadAll(c)
	if err != nil || !strings.Contains(string(response), "chunk-body-ok") {
		t.Fatalf("chunked response = %q, err=%v", response, err)
	}
}

func TestBodyPolicyRequiresHeaders(t *testing.T) {
	cfg := edgeConfig([]string{"127.0.0.1:9000"}, func(lc *config.ListenerConfig) {
		lc.Plugin = config.PluginConfig{Wasm: v4Verdict(0), BodyPolicy: config.BodyPolicyRequest, Timeout: time.Second}
	})
	if _, err := NewRuntimeChecked(cfg); err == nil {
		t.Fatal("body policy without headers mode was accepted")
	} else if !strings.Contains(fmt.Sprint(err), "body_policy") {
		t.Fatalf("unexpected error: %v", err)
	}
}

// benchmarkRequest is a valid request for the http_guard example: it requires
// Basic auth and a Host header. The benchmark measures the body path after the
// header decision, which is the path this feature is meant to keep fast.
const benchmarkRequest = "GET /bench HTTP/1.1\r\nHost: bench.test\r\nAuthorization: Basic dXNlcjpwYXNz\r\n\r\n"

// The read sizes that reach the stream hook are measured without touching the
// production path by BenchmarkReadSizes in internal/proxy/relay: it drives
// relay.copyInspected over a real loopback TCP connection and counts the sizes
// of its Reads (P0 A5).

// benchBodySizes are the per-operation body chunk sizes. 64 KiB matches the
// rows published in benchmarks/linux-current-results.txt; 4 KiB and 1 MiB bound
// the small and large ends.
var benchBodySizes = []struct {
	name  string
	bytes int
}{
	{"4KiB", 4 << 10},
	{"64KiB", 64 << 10},
	{"1MiB", 1 << 20},
}

// benchmarkPostHead is a request with a Content-Length body for the
// body_policy: request benchmarks. The total length is set per run from b.N.
const benchmarkPostHead = "POST /bench HTTP/1.1\r\nHost: bench.test\r\nAuthorization: Basic dXNlcjpwYXNz\r\nContent-Length: %d\r\n\r\n"

// benchmarkSinkReply is the reply of the body_policy: request backend after it
// has consumed the whole request body. It carries an explicit zero length: the
// body framer refuses Content-Length on a 204.
const benchmarkSinkReply = "HTTP/1.1 200 OK\r\nContent-Length: 0\r\n\r\n"

// BenchmarkHeadersBody measures body relay throughput per data mode, body size
// and body_policy. Without body_policy, once and headers inspect one prefix and
// then splice, and stream invokes the event hook on every chunk. With
// body_policy, headers frames one exchange through the session package. The
// rows are the cost reference for the session migration. Sub-benchmark names
// are mode/size, or headers_<policy>/size.
func BenchmarkHeadersBody(b *testing.B) {
	for _, size := range benchBodySizes {
		for _, mode := range []string{config.DataModeOnce, config.DataModeHeaders, config.DataModeStream} {
			b.Run(fmt.Sprintf("%s/%s", mode, size.name), func(b *testing.B) {
				benchBodyWithMode(b, mode, "", size.bytes)
			})
		}
		for _, policy := range []string{config.BodyPolicyRequest, config.BodyPolicyResponse} {
			b.Run(fmt.Sprintf("headers_%s/%s", policy, size.name), func(b *testing.B) {
				benchBodyWithMode(b, config.DataModeHeaders, policy, size.bytes)
			})
		}
	}
}

// BenchmarkPluginLadder measures one 32 KiB HTTP request per operation through
// the same proxy and backend at every inspection level that runs a guest over a
// long-lived connection: no plugin, one request head, every request head,
// Authorization masking by the reference secret_redact guest, and per-chunk
// stream events. The rows answer "what does each level cost" on one machine;
// BenchmarkProxyComparison answers "how fast is the relay against other
// proxies". Whole-body buffering and body span redaction are not covered here;
// the kernel side of span redaction is BenchmarkApplySpans and
// BenchmarkFramedHoldback.
func BenchmarkPluginLadder(b *testing.B) {
	const size = 32 << 10
	plain := bytes.Repeat([]byte("a"), size)
	guest, err := os.ReadFile("../../plugins/rust/examples/secret_redact/secret_redact.wasm")
	if err != nil {
		b.Fatalf("read secret_redact guest: %v", err)
	}
	verdict := func(mode string) config.PluginConfig {
		return config.PluginConfig{
			Wasm:           v4Verdict(0),
			DataMode:       mode,
			Timeout:        time.Second,
			MaxHeaderBytes: 1024,
			InspectTimeout: time.Second,
		}
	}

	cases := []struct {
		name string
		body []byte
		auth bool
		mut  func(*config.ListenerConfig)
	}{
		{"l4", plain, false, func(*config.ListenerConfig) {}},
		{"headers", plain, false, func(lc *config.ListenerConfig) {
			lc.Plugin = verdict(config.DataModeHeaders)
		}},
		{"http_each", plain, false, func(lc *config.ListenerConfig) {
			p := verdict(config.DataModeHTTP)
			p.HeadPolicy = config.HeadPolicyEach
			lc.Plugin = p
		}},
		{"http_headops", plain, true, func(lc *config.ListenerConfig) {
			lc.Plugin = config.PluginConfig{
				Wasm:           guest,
				DataMode:       config.DataModeHTTP,
				HeadPolicy:     config.HeadPolicyEach,
				HeaderOps:      true,
				Timeout:        time.Second,
				MaxHeaderBytes: 1024,
				InspectTimeout: time.Second,
			}
		}},
		{"stream", plain, false, func(lc *config.ListenerConfig) {
			lc.Plugin = verdict(config.DataModeStream)
		}},
	}

	for _, tc := range cases {
		b.Run(tc.name, func(b *testing.B) {
			backend := httptest.NewServer(http.HandlerFunc(func(w http.ResponseWriter, r *http.Request) {
				_, _ = io.Copy(io.Discard, r.Body)
				w.Header().Set("Content-Length", "0")
				w.WriteHeader(http.StatusOK)
			}))
			defer backend.Close()
			cfg := validated(b, edgeConfig([]string{backend.Listener.Addr().String()}, tc.mut))
			addr := startServer(b, NewServer(testLogger(), NewRuntime(cfg), nil))
			client := &http.Client{Transport: &http.Transport{
				DisableCompression:  true,
				MaxIdleConnsPerHost: 1,
			}}
			defer client.CloseIdleConnections()
			url := "http://" + addr + "/bench"
			b.ReportAllocs()
			b.SetBytes(int64(len(tc.body)))
			b.ResetTimer()
			for i := 0; i < b.N; i++ {
				req, err := http.NewRequest(http.MethodPost, url, bytes.NewReader(tc.body))
				if err != nil {
					b.Fatal(err)
				}
				req.ContentLength = int64(len(tc.body))
				req.Header.Set("Content-Type", "application/json")
				if tc.auth {
					req.Header.Set("Authorization", "Bearer s3cr3t")
				}
				resp, err := client.Do(req)
				if err != nil {
					b.Fatalf("do: %v", err)
				}
				_, _ = io.Copy(io.Discard, resp.Body)
				_ = resp.Body.Close()
			}
		})
	}
}

// benchBodyWithMode runs one connection that moves b.N chunks of bodyChunk bytes.// bodyPolicy "" uses the echo backend and writes the body after a GET. Policy
// request posts a Content-Length body to a sink backend. Policy response GETs
// from a source backend that streams a Content-Length body; nothing is written
// during the timed loop.
func benchBodyWithMode(b *testing.B, mode, bodyPolicy string, bodyChunk int) {
	total := int64(b.N) * int64(bodyChunk)
	var backend string
	switch bodyPolicy {
	case "":
		backend = startEcho(b)
	case config.BodyPolicyRequest:
		backend = startBodySink(b, total)
	case config.BodyPolicyResponse:
		backend = startBodySource(b, total)
	default:
		b.Fatalf("unknown body policy %q", bodyPolicy)
	}
	pluginCfg := config.PluginConfig{
		Wasm:           v4Verdict(0),
		DataMode:       mode,
		BodyPolicy:     bodyPolicy,
		Timeout:        time.Second,
		MaxHeaderBytes: 1024,
		InspectTimeout: time.Second,
	}
	if bodyPolicy != "" {
		// The benchmark declares one Content-Length body of b.N chunks in a
		// single request, so the limit must not depend on the calibrated b.N.
		pluginCfg.MaxBodyBytes = 1 << 40
	}
	cfg := validated(b, edgeConfig([]string{backend}, func(lc *config.ListenerConfig) {
		lc.Plugin = pluginCfg
	}))
	addr := startServer(b, NewServer(testLogger(), NewRuntime(cfg), nil))

	conn := dial(b, addr)
	defer conn.Close()

	head := benchmarkRequest
	if bodyPolicy == config.BodyPolicyRequest {
		head = fmt.Sprintf(benchmarkPostHead, total)
	}
	if _, err := io.WriteString(conn, head); err != nil {
		b.Fatalf("write request: %v", err)
	}

	var readTotal int64
	switch bodyPolicy {
	case "":
		_ = conn.SetReadDeadline(time.Now().Add(2 * time.Second))
		requestEcho := make([]byte, len(benchmarkRequest))
		if _, err := io.ReadFull(conn, requestEcho); err != nil {
			b.Fatalf("read request echo: %v", err)
		}
		_ = conn.SetReadDeadline(time.Time{})
		readTotal = total
	case config.BodyPolicyRequest:
		readTotal = int64(len(benchmarkSinkReply))
	case config.BodyPolicyResponse:
		readTotal = int64(len(bodySourceHead(total))) + total
	}

	done := make(chan error, 1)
	go func() {
		buf := make([]byte, 64<<10)
		var got int64
		for got < readTotal {
			n, err := conn.Read(buf)
			got += int64(n)
			if err != nil {
				done <- err
				return
			}
		}
		done <- nil
	}()

	chunk := make([]byte, bodyChunk)
	b.SetBytes(int64(bodyChunk))
	b.ReportAllocs()
	b.ResetTimer()
	if bodyPolicy != config.BodyPolicyResponse {
		for i := 0; i < b.N; i++ {
			if _, err := conn.Write(chunk); err != nil {
				b.Fatalf("write body: %v", err)
			}
		}
	}
	if err := <-done; err != nil {
		b.Fatalf("read body: %v", err)
	}
	b.StopTimer()
}

// bodySourceHead is the response head of the body_policy: response backend.
func bodySourceHead(total int64) string {
	return fmt.Sprintf("HTTP/1.1 200 OK\r\nContent-Length: %d\r\n\r\n", total)
}

// startBodySink starts a backend that reads one request with a Content-Length
// body of total bytes and replies benchmarkSinkReply.
func startBodySink(tb testing.TB, total int64) string {
	tb.Helper()
	return startBenchBackend(tb, func(c net.Conn) {
		br := bufio.NewReader(c)
		if err := discardHead(br); err != nil {
			return
		}
		if _, err := io.CopyN(io.Discard, br, total); err != nil {
			return
		}
		_, _ = io.WriteString(c, benchmarkSinkReply)
	})
}

// startBodySource starts a backend that answers one request with a
// Content-Length body of total bytes.
func startBodySource(tb testing.TB, total int64) string {
	tb.Helper()
	return startBenchBackend(tb, func(c net.Conn) {
		if discardHead(bufio.NewReader(c)) != nil {
			return
		}
		if _, err := io.WriteString(c, bodySourceHead(total)); err != nil {
			return
		}
		chunk := make([]byte, 64<<10)
		for left := total; left > 0; {
			n := min(int64(len(chunk)), left)
			if _, err := c.Write(chunk[:n]); err != nil {
				return
			}
			left -= n
		}
	})
}

func startBenchBackend(tb testing.TB, handle func(net.Conn)) string {
	tb.Helper()
	ln, err := net.Listen("tcp", "127.0.0.1:0")
	if err != nil {
		tb.Fatalf("listen bench backend: %v", err)
	}
	tb.Cleanup(func() { _ = ln.Close() })
	go func() {
		for {
			c, err := ln.Accept()
			if err != nil {
				return
			}
			go func() {
				defer c.Close()
				handle(c)
			}()
		}
	}()
	return ln.Addr().String()
}

// discardHead reads a message head up to and including the blank line.
func discardHead(br *bufio.Reader) error {
	for {
		line, err := br.ReadString('\n')
		if err != nil {
			return err
		}
		if line == "\r\n" {
			return nil
		}
	}
}

// TestSSEEventsRunSessionWithHeadFirst pins the routing rule for the one-head
// compatibility path. head_policy first without a body policy normally hands
// the connection to the opaque relay, but sse: events needs the response
// direction, so the guest must still see phase 6 events. A request head is
// allowed and every event is denied: with the session loop the client gets the
// response head and no event body, while the head-only path would forward the
// whole stream uninspected.
func TestSSEEventsRunSessionWithHeadFirst(t *testing.T) {
	const stream = "event: tick\ndata: {\"n\":1}\n\nevent: blocked\ndata: blocked marker\n\n"
	backend := httptest.NewServer(http.HandlerFunc(func(w http.ResponseWriter, _ *http.Request) {
		w.Header().Set("Content-Type", "text/event-stream")
		w.Header().Set("Content-Length", fmt.Sprint(len(stream)))
		_, _ = io.WriteString(w, stream)
	}))
	t.Cleanup(backend.Close)

	// on_event denies phase 6 (SSE) and allows everything else.
	caps := uint64((plan.InspectResponseHeaders | plan.InspectSSEEvents).RequiredCaps())
	denySSE := v4ModuleCaps(v4DenyPhaseBody(byte(plan.PhaseSSEEvent)), caps)
	cfg := edgeConfig([]string{strings.TrimPrefix(backend.URL, "http://")}, func(lc *config.ListenerConfig) {
		lc.Plugin = config.PluginConfig{
			Wasm:           denySSE,
			DataMode:       config.DataModeHTTP,
			HeadPolicy:     config.HeadPolicyFirst,
			SSE:            config.SSEEvents,
			Timeout:        time.Second,
			MaxHeaderBytes: 4096,
			InspectTimeout: time.Second,
		}
	})
	addr := startServer(t, NewServer(testLogger(), NewRuntime(validated(t, cfg)), nil))
	conn := dial(t, addr)
	defer conn.Close()
	if _, err := io.WriteString(conn, "GET /events HTTP/1.1\r\nHost: example.test\r\n\r\n"); err != nil {
		t.Fatalf("write: %v", err)
	}
	_ = conn.SetReadDeadline(time.Now().Add(2 * time.Second))
	response, err := io.ReadAll(conn)
	if err != nil {
		// A denied event closes the session; a buggy head-only path keeps the
		// relay open, so a read deadline ends the stream instead.
		var netErr net.Error
		if !errors.As(err, &netErr) || !netErr.Timeout() {
			t.Fatalf("read response: %v", err)
		}
	}
	if !strings.HasPrefix(string(response), "HTTP/1.1 200 OK\r\n") {
		t.Fatalf("response head = %q, want a 200", response)
	}
	if strings.Contains(string(response), "event: tick") || strings.Contains(string(response), "blocked marker") {
		t.Fatalf("event body reached the client with head_policy first: %q", response)
	}
}
