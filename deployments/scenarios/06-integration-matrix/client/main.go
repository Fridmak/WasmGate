// Command client runs the integration scenarios against the WasmGate stack.
//
// Each scenario prints PASS or FAIL with a one-line reason. The process exits
// non-zero when any scenario fails, so the compose run doubles as a gate.
package main

import (
	"bufio"
	"bytes"
	"crypto/tls"
	"fmt"
	"io"
	"net"
	"net/http"
	"os"
	"strings"
	"time"
)

const host = "data-plane"

type scenario struct {
	name string
	run  func() error
}

func main() {
	scenarios := []scenario{
		{"l4-splice", l4Splice},
		{"stream-guard-allow", streamAllow},
		{"stream-guard-deny", streamDeny},
		{"http-guard-auth", httpGuardAuth},
		{"http-guard-deny", httpGuardDeny},
		{"body-guard-mask", bodyGuardMask},
		{"keep-alive-each", keepAliveEach},
		{"buffered-redact", bufferedRedact},
		{"overlap-split-deny", overlapSplitDeny},
		{"tls-alpn-http1", tlsALPN},
		{"control-plane-release", controlPlaneRelease},
	}

	failed := 0
	for _, sc := range scenarios {
		err := sc.run()
		if err != nil {
			failed++
			fmt.Printf("FAIL %-24s %v\n", sc.name, err)
			continue
		}
		fmt.Printf("PASS %s\n", sc.name)
	}
	if failed > 0 {
		fmt.Printf("%d scenario(s) failed\n", failed)
		os.Exit(1)
	}
	fmt.Printf("%d scenarios passed\n", len(scenarios))
}

func client(timeout time.Duration) *http.Client {
	return &http.Client{
		Timeout: timeout,
		Transport: &http.Transport{
			DisableKeepAlives: true,
			TLSClientConfig:   &tls.Config{InsecureSkipVerify: true}, // #nosec G402 -- test stack with a self-signed cert
		},
	}
}

func get(addr, path string, headers map[string]string, timeout time.Duration) (int, string, error) {
	req, err := http.NewRequest(http.MethodGet, "http://"+addr+path, nil)
	if err != nil {
		return 0, "", err
	}
	for k, v := range headers {
		req.Header.Set(k, v)
	}
	resp, err := client(timeout).Do(req)
	if err != nil {
		return 0, "", err
	}
	defer func() { _ = resp.Body.Close() }()
	body, _ := io.ReadAll(resp.Body)
	return resp.StatusCode, string(body), nil
}

func post(addr, path, body string, headers map[string]string, timeout time.Duration) (int, string, error) {
	req, err := http.NewRequest(http.MethodPost, "http://"+addr+path, strings.NewReader(body))
	if err != nil {
		return 0, "", err
	}
	for k, v := range headers {
		req.Header.Set(k, v)
	}
	resp, err := client(timeout).Do(req)
	if err != nil {
		return 0, "", err
	}
	defer func() { _ = resp.Body.Close() }()
	out, _ := io.ReadAll(resp.Body)
	return resp.StatusCode, string(out), nil
}

func l4Splice() error {
	status, body, err := get(host+":8081", "/", nil, 5*time.Second)
	if err != nil {
		return err
	}
	if status != http.StatusOK || body != "web" {
		return fmt.Errorf("status=%d body=%q", status, body)
	}
	return nil
}

func streamAllow() error {
	status, body, err := post(host+":8082", "/echo", "hello", nil, 5*time.Second)
	if err != nil {
		return err
	}
	if status != http.StatusOK || body != "hello" {
		return fmt.Errorf("status=%d body=%q", status, body)
	}
	return nil
}

func streamDeny() error {
	if _, _, err := post(host+":8082", "/echo", "union select 1", nil, 5*time.Second); err == nil {
		return fmt.Errorf("request with a denied signature was answered")
	}
	return nil
}

func httpGuardAuth() error {
	status, _, err := get(host+":8083", "/echo",
		map[string]string{"Authorization": "Basic dXNlcjpwYXNz"}, 5*time.Second)
	if err != nil {
		return err
	}
	if status != http.StatusOK {
		return fmt.Errorf("status=%d", status)
	}
	return nil
}

func httpGuardDeny() error {
	if _, _, err := get(host+":8083", "/echo", nil, 5*time.Second); err == nil {
		return fmt.Errorf("request without credentials was answered")
	}
	return nil
}

func bodyGuardMask() error {
	status, body, err := get(host+":8084", "/mask", nil, 5*time.Second)
	if err != nil {
		return err
	}
	if status != http.StatusOK {
		return fmt.Errorf("status=%d", status)
	}
	if strings.Contains(body, "12345") {
		return fmt.Errorf("digits were not masked: %q", body)
	}
	if !strings.Contains(body, "*****") {
		return fmt.Errorf("masked body = %q", body)
	}
	return nil
}

// keepAliveEach sends two requests on one connection. The first carries the
// credentials the guest requires; the second does not and must be refused.
func keepAliveEach() error {
	conn, err := net.DialTimeout("tcp", host+":8083", 5*time.Second)
	if err != nil {
		return err
	}
	defer func() { _ = conn.Close() }()
	first := "GET /echo HTTP/1.1\r\nHost: example.test\r\nAuthorization: Basic dXNlcjpwYXNz\r\n\r\n"
	if _, err := io.WriteString(conn, first); err != nil {
		return err
	}
	if _, _, err := readResponse(conn); err != nil {
		return fmt.Errorf("first response: %w", err)
	}
	second := "GET /echo HTTP/1.1\r\nHost: example.test\r\n\r\n"
	if _, err := io.WriteString(conn, second); err != nil {
		return err
	}
	_ = conn.SetReadDeadline(time.Now().Add(3 * time.Second))
	if _, _, err := readResponse(conn); err == nil {
		return fmt.Errorf("second request without credentials was answered")
	}
	return nil
}

func bufferedRedact() error {
	const secret = `{"password":"hunter2","note":"ok"}`
	status, body, err := post(host+":8085", "/echo", secret, nil, 5*time.Second)
	if err != nil {
		return err
	}
	if status != http.StatusOK {
		return fmt.Errorf("status=%d", status)
	}
	if strings.Contains(body, "hunter2") {
		return fmt.Errorf("secret reached the backend: %q", body)
	}
	if !strings.Contains(body, "*******") {
		return fmt.Errorf("masked body = %q", body)
	}
	return nil
}

// overlapSplitDeny writes one chunked body in two chunks, splitting the
// "password" key. The framed listener keeps a 32-byte overlap, so the guest
// sees the key across the boundary and denies the request.
func overlapSplitDeny() error {
	conn, err := net.DialTimeout("tcp", host+":8086", 5*time.Second)
	if err != nil {
		return err
	}
	defer func() { _ = conn.Close() }()
	head := "POST /echo HTTP/1.1\r\nHost: example.test\r\nTransfer-Encoding: chunked\r\n\r\n"
	first := "7\r\n{\"pass\r\n"
	second := "f\r\nword\":\"hunter2\"}\r\n0\r\n\r\n"
	if _, err := io.WriteString(conn, head+first); err != nil {
		return err
	}
	time.Sleep(100 * time.Millisecond)
	if _, err := io.WriteString(conn, second); err != nil {
		return err
	}
	_ = conn.SetReadDeadline(time.Now().Add(3 * time.Second))
	if _, _, err := readResponse(conn); err == nil {
		return fmt.Errorf("split secret was answered instead of denied")
	}
	return nil
}

func tlsALPN() error {
	dialer := &net.Dialer{Timeout: 5 * time.Second}
	conn, err := tls.DialWithDialer(dialer, "tcp", host+":8088", &tls.Config{
		InsecureSkipVerify: true, // #nosec G402 -- test stack with a self-signed cert
		NextProtos:         []string{"http/1.1"},
		MinVersion:         tls.VersionTLS12,
	})
	if err != nil {
		return err
	}
	defer func() { _ = conn.Close() }()
	if got := conn.ConnectionState().NegotiatedProtocol; got != "http/1.1" {
		return fmt.Errorf("negotiated %q, want http/1.1", got)
	}
	if _, err := io.WriteString(conn, "GET /echo HTTP/1.1\r\nHost: example.test\r\nAuthorization: Basic dXNlcjpwYXNz\r\n\r\n"); err != nil {
		return err
	}
	status, _, err := readResponse(conn)
	if err != nil {
		return err
	}
	if !strings.Contains(status, " 200 ") {
		return fmt.Errorf("status line %q", status)
	}
	return nil
}

// controlPlaneRelease checks a listener that exists only in the release the
// control plane deployed, proving the managed config reached the data plane.
func controlPlaneRelease() error {
	deadline := time.Now().Add(30 * time.Second)
	for {
		status, body, err := get(host+":8089", "/", nil, 2*time.Second)
		if err == nil && status == http.StatusOK && body == "web" {
			return nil
		}
		if time.Now().After(deadline) {
			return fmt.Errorf("listener from the release never answered: status=%d body=%q err=%v", status, body, err)
		}
		time.Sleep(500 * time.Millisecond)
	}
}

// readResponse reads one HTTP/1 response: status line, headers, and a body
// framed by Content-Length when present. It returns the status line and body.
func readResponse(conn net.Conn) (string, string, error) {
	reader := bufio.NewReader(conn)
	status, err := reader.ReadString('\n')
	if err != nil {
		return "", "", err
	}
	length := -1
	for {
		line, err := reader.ReadString('\n')
		if err != nil {
			return "", "", err
		}
		if line == "\r\n" {
			break
		}
		if name, value, ok := strings.Cut(line, ":"); ok && strings.EqualFold(strings.TrimSpace(name), "Content-Length") {
			_, _ = fmt.Sscanf(strings.TrimSpace(value), "%d", &length)
		}
	}
	var body bytes.Buffer
	if length >= 0 {
		_, err = io.CopyN(&body, reader, int64(length))
	}
	return strings.TrimSpace(status), body.String(), err
}
