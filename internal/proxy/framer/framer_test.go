package framer

import (
	"errors"
	"io"
	"strings"
	"testing"

	"wasmgate/internal/plugin/abi4/envelope"
	"wasmgate/internal/plugin/abi4/plan"
)

func requestFraming(t *testing.T, head string, maxBody int64) (Framing, error) {
	t.Helper()
	var index [8]envelope.Ent
	n, _, err := envelope.SplitHeaders([]byte(head), index[:])
	if err != nil {
		t.Fatalf("split head: %v", err)
	}
	return RequestFraming([]byte(head), index[:n], Limits{MaxBody: maxBody})
}

func responseFraming(t *testing.T, head string, headReq bool, maxBody int64) (Framing, error) {
	t.Helper()
	var index [8]envelope.Ent
	n, line, err := envelope.SplitResponseHeaders([]byte(head), index[:])
	if err != nil {
		t.Fatalf("split head: %v", err)
	}
	status := 0
	for _, c := range head[line.PathOff : line.PathOff+uint32(line.PathLen)] {
		status = status*10 + int(c-'0')
	}
	return ResponseFraming([]byte(head), index[:n], status, headReq, Limits{MaxBody: maxBody})
}

func TestContentLength(t *testing.T) {
	for _, tc := range []struct {
		name    string
		fields  string
		length  int64
		present bool
		wantErr error
	}{
		{name: "absent"},
		{name: "zero", fields: "Content-Length: 0\r\n", present: true},
		{name: "positive", fields: "cOnTeNt-LeNgTh:\t 12\t\r\n", length: 12, present: true},
		{name: "transfer encoding", fields: "Transfer-Encoding: chunked\r\n", wantErr: ErrFraming},
		{name: "upgrade", fields: "Upgrade: websocket\r\n", wantErr: ErrFraming},
		{name: "expect", fields: "Expect: 100-continue\r\n", wantErr: ErrFraming},
		{name: "duplicate", fields: "Content-Length: 1\r\nContent-Length: 1\r\n", wantErr: ErrFraming},
		{name: "negative", fields: "Content-Length: -1\r\n", wantErr: ErrFraming},
		{name: "plus", fields: "Content-Length: +1\r\n", wantErr: ErrFraming},
		{name: "empty", fields: "Content-Length:\r\n", wantErr: ErrFraming},
		{name: "overflow", fields: "Content-Length: 9223372036854775808\r\n", wantErr: ErrFraming},
	} {
		t.Run(tc.name, func(t *testing.T) {
			head := []byte("POST / HTTP/1.1\r\n" + tc.fields + "\r\n")
			var index [4]envelope.Ent
			n, _, err := envelope.SplitHeaders(head, index[:])
			if err != nil {
				t.Fatal(err)
			}
			got, present, err := contentLength(head, index[:n])
			if !errors.Is(err, tc.wantErr) || (tc.wantErr == nil && (got != tc.length || present != tc.present)) {
				t.Fatalf("ContentLength = (%d, %v, %v), want (%d, %v, %v)",
					got, present, err, tc.length, tc.present, tc.wantErr)
			}
		})
	}
}

func TestRequestFraming(t *testing.T) {
	for _, tc := range []struct {
		name    string
		fields  string
		maxBody int64
		length  int64
		wantErr error
	}{
		{name: "absent", maxBody: 10},
		{name: "zero", fields: "Content-Length: 0\r\n", maxBody: 10},
		{name: "small", fields: "Content-Length: 5\r\n", maxBody: 10, length: 5},
		{name: "at limit", fields: "Content-Length: 10\r\n", maxBody: 10, length: 10},
		{name: "above limit", fields: "Content-Length: 11\r\n", maxBody: 10, wantErr: ErrTooLarge},
		{name: "transfer encoding", fields: "Transfer-Encoding: chunked\r\n", maxBody: 10, wantErr: ErrFraming},
		{name: "invalid", fields: "Content-Length: 1x\r\n", maxBody: 10, wantErr: ErrFraming},
	} {
		t.Run(tc.name, func(t *testing.T) {
			f, err := requestFraming(t, "POST / HTTP/1.1\r\nHost: example.test\r\n"+tc.fields+"\r\n", tc.maxBody)
			if !errors.Is(err, tc.wantErr) {
				t.Fatalf("RequestFraming error = %v, want %v", err, tc.wantErr)
			}
			if err == nil && (f.Kind != Identity || f.Length != tc.length || f.HeadReq) {
				t.Fatalf("framing = %+v, want Identity/%d", f, tc.length)
			}
		})
	}
}

func TestResponseFraming(t *testing.T) {
	for _, tc := range []struct {
		name     string
		head     string
		headReq  bool
		maxBody  int64
		length   int64
		wantErr  error
		headFlag bool
	}{
		{name: "explicit zero", head: "200 OK\r\nContent-Length: 0\r\n", maxBody: 10},
		{name: "has length", head: "200 Everything Fine\r\nContent-Length: 8\r\n", maxBody: 10, length: 8},
		{name: "at limit", head: "200 OK\r\nContent-Length: 10\r\n", maxBody: 10, length: 10},
		{name: "above limit", head: "200 OK\r\nContent-Length: 11\r\n", maxBody: 10, wantErr: ErrTooLarge},
		{name: "HEAD", head: "200 OK\r\nContent-Length: 99\r\n", headReq: true, maxBody: 10, headFlag: true},
		{name: "no content", head: "204 No Content\r\n", maxBody: 10},
		{name: "reset content", head: "205 Reset Content\r\n", maxBody: 10},
		{name: "reset content zero", head: "205 Reset Content\r\nContent-Length: 0\r\n", maxBody: 10},
		{name: "reset content body", head: "205 Reset Content\r\nContent-Length: 1\r\n", maxBody: 10, wantErr: ErrFraming},
		{name: "not modified", head: "304 Not Modified\r\nContent-Length: 99\r\n", maxBody: 10},
		{name: "not found", head: "404 Not Found\r\nContent-Length: 3\r\n", maxBody: 10, length: 3},
		{name: "missing length", head: "200 OK\r\n", maxBody: 10, wantErr: ErrFraming},
		{name: "informational", head: "103 Early Hints\r\n", maxBody: 10, wantErr: ErrFraming},
		{name: "no content with length", head: "204 No Content\r\nContent-Length: 0\r\n", maxBody: 10, wantErr: ErrFraming},
		{name: "transfer encoding", head: "200 OK\r\nTransfer-Encoding: chunked\r\n", maxBody: 10, wantErr: ErrFraming},
	} {
		t.Run(tc.name, func(t *testing.T) {
			f, err := responseFraming(t, "HTTP/1.1 "+tc.head+"X-Test: yes\r\n\r\n", tc.headReq, tc.maxBody)
			if !errors.Is(err, tc.wantErr) {
				t.Fatalf("ResponseFraming error = %v, want %v", err, tc.wantErr)
			}
			if err == nil && (f.Kind != Identity || f.Length != tc.length || f.HeadReq != tc.headFlag) {
				t.Fatalf("framing = %+v, want Identity/%d HEAD=%v", f, tc.length, tc.headFlag)
			}
		})
	}
}

type unitWant struct {
	wire  string
	flags plan.Flags
}

func collect(t *testing.T, data string, remaining int64, started bool, readErr error, maxUnit int) (units []unitWant, left int64, wasStarted bool, truncated bool) {
	t.Helper()
	c, err := NewCursor([]byte(data), remaining, started, readErr, Limits{MaxUnit: maxUnit})
	if err != nil {
		t.Fatalf("NewCursor: %v", err)
	}
	defer c.Close()
	for {
		u, err := c.Next()
		if errors.Is(err, io.EOF) {
			break
		}
		if err != nil {
			t.Fatalf("Next: %v", err)
		}
		if len(u.Wire) > maxUnit && maxUnit > 0 {
			t.Fatalf("unit %d bytes exceeds max unit %d", len(u.Wire), maxUnit)
		}
		if string(u.Wire) != string(u.Payload) {
			t.Fatalf("identity payload %q differs from wire %q", u.Payload, u.Wire)
		}
		units = append(units, unitWant{wire: string(u.Wire), flags: u.Flags})
	}
	return units, c.Remaining(), c.Started(), c.Truncated()
}

func TestCursor(t *testing.T) {
	for _, tc := range []struct {
		name      string
		data      string
		remaining int64
		started   bool
		readErr   error
		maxUnit   int
		want      []unitWant
		wantLeft  int64
		wantStart bool
		truncated bool
	}{
		{
			name: "empty body", remaining: 0, maxUnit: 8,
		},
		{
			name: "single unit", data: "ab", remaining: 2, maxUnit: 8,
			want:     []unitWant{{"ab", plan.FlagFirst | plan.FlagLast}},
			wantLeft: 0, wantStart: true,
		},
		{
			name: "split units", data: "abcd", remaining: 4, maxUnit: 2,
			want: []unitWant{
				{"ab", plan.FlagFirst},
				{"cd", plan.FlagLast},
			},
			wantLeft: 0, wantStart: true,
		},
		{
			name: "partial read", data: "ab", remaining: 4, maxUnit: 8,
			want:     []unitWant{{"ab", plan.FlagFirst}},
			wantLeft: 2, wantStart: true,
		},
		{
			name: "continuation", data: "cd", remaining: 2, started: true, maxUnit: 8,
			want:     []unitWant{{"cd", plan.FlagLast}},
			wantLeft: 0, wantStart: true,
		},
		{
			name: "no split disabled", data: "abcdef", remaining: 6, maxUnit: 0,
			want:     []unitWant{{"abcdef", plan.FlagFirst | plan.FlagLast}},
			wantLeft: 0, wantStart: true,
		},
		{
			name: "truncated read", data: "ab", remaining: 4, readErr: io.EOF, maxUnit: 8,
			want:      []unitWant{{"ab", plan.FlagFirst | plan.FlagLast | plan.FlagTruncated}},
			wantLeft:  2,
			wantStart: true, truncated: true,
		},
		{
			name: "truncated split read", data: "abc", remaining: 5, readErr: io.ErrUnexpectedEOF, maxUnit: 1,
			want: []unitWant{
				{"a", plan.FlagFirst},
				{"b", 0},
				{"c", plan.FlagLast | plan.FlagTruncated},
			},
			wantLeft: 2, wantStart: true, truncated: true,
		},
		{
			name: "empty truncated read", remaining: 2, started: true, readErr: io.EOF, maxUnit: 8,
			want:      []unitWant{{"", plan.FlagLast | plan.FlagTruncated}},
			wantLeft:  2,
			wantStart: true, truncated: true,
		},
		{
			name: "empty truncated first read", remaining: 2, readErr: io.EOF, maxUnit: 8,
			want:      []unitWant{{"", plan.FlagFirst | plan.FlagLast | plan.FlagTruncated}},
			wantLeft:  2,
			truncated: true,
		},
	} {
		t.Run(tc.name, func(t *testing.T) {
			units, left, started, truncated := collect(t, tc.data, tc.remaining, tc.started, tc.readErr, tc.maxUnit)
			if len(units) != len(tc.want) {
				t.Fatalf("units = %+v, want %+v", units, tc.want)
			}
			for i := range units {
				if units[i] != tc.want[i] {
					t.Fatalf("unit %d = %+v, want %+v", i, units[i], tc.want[i])
				}
			}
			if left != tc.wantLeft || started != tc.wantStart || truncated != tc.truncated {
				t.Fatalf("state = (%d, %v, %v), want (%d, %v, %v)",
					left, started, truncated, tc.wantLeft, tc.wantStart, tc.truncated)
			}
		})
	}
}

func TestCursorRejectsSurplus(t *testing.T) {
	for _, tc := range []struct {
		name      string
		data      string
		remaining int64
		maxUnit   int
	}{
		{name: "over declared length", data: "abc", remaining: 2, maxUnit: 8},
		{name: "negative remaining", data: "", remaining: -1, maxUnit: 8},
		{name: "negative max unit", data: "a", remaining: 1, maxUnit: -1},
	} {
		t.Run(tc.name, func(t *testing.T) {
			if _, err := NewCursor([]byte(tc.data), tc.remaining, false, nil, Limits{MaxUnit: tc.maxUnit}); !errors.Is(err, ErrFraming) {
				t.Fatalf("NewCursor error = %v, want %v", err, ErrFraming)
			}
		})
	}
}

func TestCursorAliasesCallerBytes(t *testing.T) {
	data := []byte("abc")
	c, err := NewCursor(data, 3, false, nil, Limits{MaxUnit: 8})
	if err != nil {
		t.Fatal(err)
	}
	u, err := c.Next()
	if err != nil {
		t.Fatal(err)
	}
	u.Payload[0] = 'Z'
	if string(data) != "Zbc" {
		t.Fatalf("mutation did not reach the caller buffer: %q", data)
	}
}

// TestCursorOneByteReads feeds the same body one byte per transport read. It
// asserts that the joined wire bytes and the First/Last/Truncated positions do
// not depend on how the transport segmented the message.
func TestCursorOneByteReads(t *testing.T) {
	for _, tc := range []struct {
		name    string
		data    string
		readErr error
	}{
		{name: "complete", data: "abcdef"},
		{name: "truncated", data: "abcdef", readErr: io.EOF},
	} {
		t.Run(tc.name, func(t *testing.T) {
			remaining := int64(len(tc.data))
			if tc.readErr != nil {
				remaining += 2
			}
			started := false
			var joined strings.Builder
			var first, last, truncated int
			for i := 0; i < len(tc.data); i++ {
				var readErr error
				if i == len(tc.data)-1 {
					readErr = tc.readErr
				}
				c, err := NewCursor([]byte(tc.data[i:i+1]), remaining, started, readErr, Limits{MaxUnit: 2})
				if err != nil {
					t.Fatalf("read %d: %v", i, err)
				}
				for {
					u, err := c.Next()
					if errors.Is(err, io.EOF) {
						break
					}
					if err != nil {
						t.Fatalf("read %d: %v", i, err)
					}
					before := joined.Len()
					joined.WriteString(string(u.Wire))
					if u.Flags&plan.FlagFirst != 0 {
						first++
						if before != 0 {
							t.Fatalf("First on unit after %d bytes", before)
						}
					}
					if u.Flags&plan.FlagLast != 0 {
						last++
					}
					if u.Flags&plan.FlagTruncated != 0 {
						truncated++
					}
				}
				if !c.Truncated() {
					remaining, started = c.Remaining(), c.Started()
				}
			}
			if joined.String() != tc.data {
				t.Fatalf("joined = %q, want %q", joined.String(), tc.data)
			}
			if first != 1 || last != 1 {
				t.Fatalf("First=%d Last=%d, want 1 and 1", first, last)
			}
			wantTruncated := 0
			if tc.readErr != nil {
				wantTruncated = 1
			}
			if truncated != wantTruncated {
				t.Fatalf("Truncated=%d, want %d", truncated, wantTruncated)
			}
		})
	}
}
