package httpinspect_test

import (
	"bytes"
	"context"
	"encoding/base64"
	"encoding/json"
	"fmt"
	"io"
	"log/slog"
	"net"
	"os"
	"path/filepath"
	"sort"
	"strconv"
	"strings"
	"sync"
	"testing"
	"time"

	"wasmgate/internal/config"
	"wasmgate/internal/config/configtest"
	"wasmgate/internal/proxy"
)

// goldenTranscript mirrors the corpus format produced on commit 2ff37ac by the
// untracked recorder. The corpus is the P2a byte-identity reference: the test
// replays every scenario through a fresh proxy and compares each direction.
type goldenTranscript struct {
	Name             string       `json:"name"`
	Method           string       `json:"method"`
	RequestFraming   string       `json:"request_framing"`
	ResponseStatus   int          `json:"response_status"`
	ResponseFraming  string       `json:"response_framing"`
	Plugin           goldenPlugin `json:"plugin"`
	ClientChunks     []string     `json:"client_chunks"`
	BackendChunks    []string     `json:"backend_chunks"`
	BackendConnected bool         `json:"backend_connected"`
	ClientToProxy    string       `json:"client_to_proxy"`
	ProxyToBackend   string       `json:"proxy_to_backend"`
	BackendToProxy   string       `json:"backend_to_proxy"`
	ProxyToClient    string       `json:"proxy_to_client"`
}

type goldenPlugin struct {
	BodyPolicy       string `json:"body_policy"`
	MutationPolicy   string `json:"mutation_policy"`
	MaxBodyBytes     int64  `json:"max_body_bytes"`
	MaxHeaderBytes   int    `json:"max_header_bytes"`
	InspectTimeoutMS int    `json:"inspect_timeout_ms"`
	Guest            string `json:"guest"`
}

type goldenKey struct {
	BodyPolicy       string
	MutationPolicy   string
	MaxBodyBytes     int64
	MaxHeaderBytes   int
	InspectTimeoutMS int
	Guest            string
}

func (k goldenKey) String() string {
	return fmt.Sprintf("%s|%s|%d|%d|%d|%s",
		k.BodyPolicy, k.MutationPolicy, k.MaxBodyBytes, k.MaxHeaderBytes, k.InspectTimeoutMS, k.Guest)
}

type backendResult struct {
	raw   []byte
	wrote []byte
}

func decodeGolden(t *testing.T, field, encoded string) []byte {
	t.Helper()
	data, err := base64.StdEncoding.DecodeString(encoded)
	if err != nil {
		t.Fatalf("decode %s: %v", field, err)
	}
	return data
}

func goldenChunks(t *testing.T, field string, chunks []string) [][]byte {
	t.Helper()
	out := make([][]byte, len(chunks))
	for i, chunk := range chunks {
		out[i] = decodeGolden(t, field, chunk)
	}
	return out
}

func joinGolden(chunks [][]byte) []byte {
	var out []byte
	for _, chunk := range chunks {
		out = append(out, chunk...)
	}
	return out
}

func loadGoldenCorpus(t *testing.T) map[goldenKey][]goldenTranscript {
	t.Helper()
	files, err := filepath.Glob(filepath.Join("testdata", "golden", "*.json"))
	if err != nil {
		t.Fatalf("glob corpus: %v", err)
	}
	if len(files) < 200 {
		t.Fatalf("golden corpus has %d transcripts, want at least 200", len(files))
	}
	sort.Strings(files)
	groups := make(map[goldenKey][]goldenTranscript)
	for _, file := range files {
		data, err := os.ReadFile(file) // #nosec G304 -- test fixture path
		if err != nil {
			t.Fatalf("read %s: %v", file, err)
		}
		var tr goldenTranscript
		if err := json.Unmarshal(data, &tr); err != nil {
			t.Fatalf("decode %s: %v", file, err)
		}
		key := goldenKey{
			BodyPolicy:       tr.Plugin.BodyPolicy,
			MutationPolicy:   tr.Plugin.MutationPolicy,
			MaxBodyBytes:     tr.Plugin.MaxBodyBytes,
			MaxHeaderBytes:   tr.Plugin.MaxHeaderBytes,
			InspectTimeoutMS: tr.Plugin.InspectTimeoutMS,
			Guest:            tr.Plugin.Guest,
		}
		groups[key] = append(groups[key], tr)
	}
	return groups
}

func goldenRequestID(head []byte) string {
	lineEnd := bytes.IndexByte(head, '\n')
	if lineEnd < 0 {
		return ""
	}
	fields := strings.Fields(string(head[:lineEnd]))
	if len(fields) < 2 {
		return ""
	}
	if strings.HasPrefix(fields[1], "/") {
		return strings.TrimPrefix(fields[1], "/")
	}
	if i := strings.IndexByte(fields[1], '.'); i > 0 {
		return fields[1][:i]
	}
	return ""
}

func readGoldenRequest(c net.Conn, framed bool) (raw []byte, id string, ok bool) {
	const term = "\r\n\r\n"
	buf := make([]byte, 0, 4096)
	tmp := make([]byte, 4096)
	if !framed {
		for {
			n, err := c.Read(tmp)
			if n > 0 {
				buf = append(buf, tmp[:n]...)
				if len(buf) > 1<<20 {
					return buf, "", false
				}
			}
			if err != nil {
				break
			}
		}
		if bytes.Contains(buf, []byte(term)) {
			return buf, goldenRequestID(buf), true
		}
		return buf, "", false
	}
	for {
		if idx := bytes.Index(buf, []byte(term)); idx >= 0 {
			headEnd := idx + len(term)
			id = goldenRequestID(buf[:headEnd])
			cl := 0
			for _, line := range strings.Split(string(buf[:headEnd]), "\r\n") {
				name, value, found := strings.Cut(line, ":")
				if !found || !strings.EqualFold(strings.TrimSpace(name), "Content-Length") {
					continue
				}
				cl, _ = strconv.Atoi(strings.TrimSpace(value))
			}
			if cl < 0 || cl > 1<<20 {
				return buf, id, false
			}
			body := buf[headEnd:]
			if len(body) < cl {
				rest := make([]byte, cl-len(body))
				n, err := io.ReadFull(c, rest)
				body = append(body, rest[:n]...)
				if err != nil {
					return append(buf[:headEnd], body...), id, false
				}
			}
			return append(buf[:headEnd], body[:cl]...), id, true
		}
		n, err := c.Read(tmp)
		if n > 0 {
			buf = append(buf, tmp[:n]...)
			if len(buf) > 1<<20 {
				return buf, "", false
			}
		}
		if err != nil {
			return buf, "", false
		}
	}
}

func serveGoldenBackend(c net.Conn, framed bool, scripts map[string][][]byte, results map[string]chan backendResult) {
	defer c.Close()
	_ = c.SetDeadline(time.Now().Add(10 * time.Second))
	raw, id, ok := readGoldenRequest(c, framed)
	res := backendResult{raw: raw}
	if ok {
		if chunks, found := scripts[id]; found {
			var wrote []byte
			for _, chunk := range chunks {
				n, err := c.Write(chunk)
				wrote = append(wrote, chunk[:n]...)
				if err != nil {
					break
				}
			}
			res.wrote = wrote
		}
	}
	if ch, found := results[id]; found {
		select {
		case ch <- res:
		default:
		}
	}
}

func startGoldenBackend(t *testing.T, framed bool, scripts map[string][][]byte, results map[string]chan backendResult) (string, func()) {
	t.Helper()
	ln, err := net.Listen("tcp", "127.0.0.1:0")
	if err != nil {
		t.Fatalf("listen backend: %v", err)
	}
	var wg sync.WaitGroup
	var once sync.Once
	done := make(chan struct{})
	go func() {
		defer close(done)
		for {
			c, err := ln.Accept()
			if err != nil {
				return
			}
			wg.Add(1)
			go func() {
				defer wg.Done()
				serveGoldenBackend(c, framed, scripts, results)
			}()
		}
	}()
	stop := func() {
		once.Do(func() {
			_ = ln.Close()
			<-done
			wg.Wait()
		})
	}
	return ln.Addr().String(), stop
}

func startGoldenProxy(t *testing.T, backend string, p goldenPlugin, wasm []byte) (string, func()) {
	t.Helper()
	cfg := &config.Config{
		Version: 1,
		Listeners: []config.ListenerConfig{{
			Name:         "edge",
			Addr:         "127.0.0.1:0",
			UpstreamPool: "web",
			DialTimeout:  time.Second,
			Plugin: config.PluginConfig{
				Wasm:           wasm,
				DataMode:       config.DataModeHeaders,
				BodyPolicy:     p.BodyPolicy,
				MutationPolicy: p.MutationPolicy,
				MaxBodyBytes:   p.MaxBodyBytes,
				MaxHeaderBytes: p.MaxHeaderBytes,
				InspectTimeout: time.Duration(p.InspectTimeoutMS) * time.Millisecond,
				Timeout:        5 * time.Second,
			},
		}},
		Pools: map[string]config.PoolConfig{"web": {Servers: []string{backend}}},
	}
	if err := configtest.Apply(cfg).Validate(); err != nil {
		t.Fatalf("validate config: %v", err)
	}
	logger := slog.New(slog.NewTextHandler(io.Discard, nil))
	srv := proxy.NewServer(logger, proxy.NewRuntime(cfg), nil)
	if err := srv.Start(); err != nil {
		t.Fatalf("start proxy: %v", err)
	}
	var once sync.Once
	stop := func() {
		once.Do(func() {
			ctx, cancel := context.WithTimeout(context.Background(), 2*time.Second)
			defer cancel()
			_ = srv.Shutdown(ctx)
		})
	}
	return srv.Addrs()[0].String(), stop
}

func runGoldenGroup(t *testing.T, key goldenKey, cases []goldenTranscript) {
	t.Helper()
	if len(cases) == 0 {
		return
	}
	sort.Slice(cases, func(i, j int) bool { return cases[i].Name < cases[j].Name })
	wasm, err := os.ReadFile(filepath.Join("testdata", "golden", "guest_"+key.Guest+".wasm")) // #nosec G304 -- test fixture path
	if err != nil {
		t.Fatalf("read guest %s: %v", key.Guest, err)
	}
	framed := key.BodyPolicy != ""
	scripts := make(map[string][][]byte, len(cases))
	results := make(map[string]chan backendResult, len(cases))
	for _, tr := range cases {
		req := decodeGolden(t, tr.Name+".client_to_proxy", tr.ClientToProxy)
		id := goldenRequestID(req)
		scripts[id] = goldenChunks(t, tr.Name+".backend_chunks", tr.BackendChunks)
		results[id] = make(chan backendResult, 1)
	}
	backendAddr, stopBackend := startGoldenBackend(t, framed, scripts, results)
	defer stopBackend()
	proxyAddr, stopProxy := startGoldenProxy(t, backendAddr, goldenPlugin{
		BodyPolicy:       key.BodyPolicy,
		MutationPolicy:   key.MutationPolicy,
		MaxBodyBytes:     key.MaxBodyBytes,
		MaxHeaderBytes:   key.MaxHeaderBytes,
		InspectTimeoutMS: key.InspectTimeoutMS,
		Guest:            key.Guest,
	}, wasm)
	defer stopProxy()

	unexpected := make(map[string]goldenTranscript)
	for _, tr := range cases {
		clientChunks := goldenChunks(t, tr.Name+".client_chunks", tr.ClientChunks)
		wantClient := decodeGolden(t, tr.Name+".client_to_proxy", tr.ClientToProxy)
		if got := joinGolden(clientChunks); !bytes.Equal(got, wantClient) {
			t.Fatalf("%s: client_chunks do not join to client_to_proxy", tr.Name)
		}

		conn, err := net.Dial("tcp", proxyAddr)
		if err != nil {
			t.Fatalf("%s: dial proxy: %v", tr.Name, err)
		}
		_ = conn.SetDeadline(time.Now().Add(10 * time.Second))
		for _, chunk := range clientChunks {
			if _, err := conn.Write(chunk); err != nil {
				_ = conn.Close()
				t.Fatalf("%s: client write: %v", tr.Name, err)
			}
		}
		if tc, ok := conn.(*net.TCPConn); ok {
			_ = tc.CloseWrite()
		}
		gotClient, err := io.ReadAll(conn)
		_ = conn.Close()
		if err != nil {
			t.Fatalf("%s: client read: %v", tr.Name, err)
		}

		id := goldenRequestID(wantClient)
		var gotBackend, gotBackendSent []byte
		if tr.BackendConnected {
			select {
			case res := <-results[id]:
				gotBackend = res.raw
				gotBackendSent = res.wrote
			case <-time.After(5 * time.Second):
				t.Fatalf("%s: backend did not receive request", tr.Name)
			}
		} else {
			unexpected[tr.Name] = tr
		}

		wantBackend := decodeGolden(t, tr.Name+".proxy_to_backend", tr.ProxyToBackend)
		if !bytes.Equal(gotBackend, wantBackend) {
			t.Fatalf("%s: proxy_to_backend mismatch\n got %q\nwant %q", tr.Name, gotBackend, wantBackend)
		}
		wantBackendSent := decodeGolden(t, tr.Name+".backend_to_proxy", tr.BackendToProxy)
		if !bytes.Equal(gotBackendSent, wantBackendSent) {
			t.Fatalf("%s: backend_to_proxy mismatch\n got %q\nwant %q", tr.Name, gotBackendSent, wantBackendSent)
		}
		wantClientRead := decodeGolden(t, tr.Name+".proxy_to_client", tr.ProxyToClient)
		if !bytes.Equal(gotClient, wantClientRead) {
			t.Fatalf("%s: proxy_to_client mismatch\n got %q\nwant %q", tr.Name, gotClient, wantClientRead)
		}
	}

	stopProxy()
	stopBackend()
	for name := range unexpected {
		id := goldenRequestID(decodeGolden(t, name+".client_to_proxy", unexpected[name].ClientToProxy))
		select {
		case res := <-results[id]:
			if len(res.raw) != 0 || len(res.wrote) != 0 {
				t.Fatalf("%s: backend received bytes for a rejected request: %q", name, res.raw)
			}
		default:
		}
	}
}

func TestGolden(t *testing.T) {
	groups := loadGoldenCorpus(t)
	keys := make([]goldenKey, 0, len(groups))
	for key := range groups {
		keys = append(keys, key)
	}
	sort.Slice(keys, func(i, j int) bool { return keys[i].String() < keys[j].String() })
	for _, key := range keys {
		cases := groups[key]
		t.Run(key.String(), func(t *testing.T) {
			runGoldenGroup(t, key, cases)
		})
	}
}
