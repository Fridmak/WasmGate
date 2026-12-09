package plugindev_test

import (
	"bytes"
	"context"
	"encoding/json"
	"errors"
	"os"
	"path/filepath"
	"strings"
	"testing"
	"time"

	"wasmgate/internal/plugindev"
)

func exampleWasm(t *testing.T, name string) string {
	t.Helper()
	return filepath.Join("..", "..", "plugins", "rust", "examples", name, name+".wasm")
}

func loadFixture(t *testing.T, name string) plugindev.Fixture {
	t.Helper()
	raw, err := os.ReadFile(filepath.Join("testdata", name))
	if err != nil {
		t.Fatalf("read fixture %s: %v", name, err)
	}
	var fx plugindev.Fixture
	dec := json.NewDecoder(bytes.NewReader(raw))
	dec.DisallowUnknownFields()
	if err := dec.Decode(&fx); err != nil {
		t.Fatalf("decode fixture %s: %v", name, err)
	}
	return fx
}

func TestRunReferenceGuests(t *testing.T) {
	for _, tc := range []struct {
		name      string
		guest     string
		fixture   string
		want      int32
		mutation  string
		hasMutate bool
		state     string
		hasState  bool
	}{
		{
			name: "ipguard allow", guest: "ipguard", fixture: "allow.json",
			want: 0,
		},
		{
			name: "ipguard deny", guest: "ipguard", fixture: "deny.json",
			want: 1,
		},
		{
			name: "http_guard allow with built headers", guest: "http_guard", fixture: "allow.json",
			want: 0,
		},
		{
			name: "http_guard deny", guest: "http_guard", fixture: "deny.json",
			want: 1,
		},
		{
			name: "http_body_guard request head", guest: "http_body_guard", fixture: "request_head.json",
			want: 0,
		},
		{
			name: "http_body_guard request body state", guest: "http_body_guard", fixture: "request.json",
			want: 0, state: "hello", hasState: true,
		},
		{
			name: "http_body_guard request body clears state", guest: "http_body_guard", fixture: "request_last.json",
			want: 0, state: "", hasState: true,
		},
		{
			name: "http_body_guard response head state", guest: "http_body_guard", fixture: "response_head.json",
			want: 0, state: "digits", hasState: true,
		},
		{
			name: "http_body_guard response mutation", guest: "http_body_guard", fixture: "response.json",
			want: 0, mutation: "abc***", hasMutate: true,
		},
		{
			name: "stream_guard allow", guest: "stream_guard", fixture: "allow.json",
			want: 0,
		},
		{
			name: "stream_guard deny", guest: "stream_guard", fixture: "deny.json",
			want: 1,
		},
	} {
		t.Run(tc.name, func(t *testing.T) {
			fx := loadFixture(t, filepath.Join(tc.guest, tc.fixture))
			res, err := plugindev.Run(context.Background(), exampleWasm(t, tc.guest), fx)
			if err != nil {
				t.Fatalf("Run: %v", err)
			}
			if int32(res.Verdict) != tc.want {
				t.Fatalf("verdict = %d (%s), want %d", res.Verdict, plugindev.VerdictName(res.Verdict), tc.want)
			}
			if tc.hasMutate {
				if res.Mutation == nil || string(*res.Mutation) != tc.mutation {
					t.Fatalf("mutation = %v, want %q", res.Mutation, tc.mutation)
				}
			} else if res.Mutation != nil {
				t.Fatalf("unexpected mutation %q", *res.Mutation)
			}
			if tc.hasState {
				if res.State == nil || string(*res.State) != tc.state {
					t.Fatalf("state = %v, want %q", res.State, tc.state)
				}
			}
			if tc.guest != "http_body_guard" && res.State != nil {
				t.Fatalf("unexpected state %q", *res.State)
			}
			if res.Discarded {
				t.Fatal("healthy guest instance was discarded")
			}
			if res.Spans != nil || res.HeaderOps != nil {
				t.Fatalf("unexpected spans/header ops from a guest without the enabling caps: %#v %#v", res.Spans, res.HeaderOps)
			}
		})
	}
}

func TestRunExpectMismatchNamesTheField(t *testing.T) {
	fx := loadFixture(t, "ipguard/allow.json")
	wantDeny := plugindev.ExpectVerdict{Value: 1}
	fx.Expect.Verdict = &wantDeny

	_, err := plugindev.Run(context.Background(), exampleWasm(t, "ipguard"), fx)
	if err == nil {
		t.Fatal("expected a verdict mismatch")
	}
	for _, part := range []string{"verdict", "want deny", "got allow", fx.Name} {
		if !strings.Contains(err.Error(), part) {
			t.Fatalf("error %q does not mention %q", err, part)
		}
	}
}

func TestRunRejectsUnknownPhase(t *testing.T) {
	fx := plugindev.Fixture{Phase: "request_magic"}
	_, err := plugindev.Run(context.Background(), exampleWasm(t, "http_guard"), fx)
	if err == nil || !strings.Contains(err.Error(), "unknown phase") {
		t.Fatalf("error = %v, want unknown phase", err)
	}
}

func TestRunLimitsRejectNegativeValuesBeforeLoad(t *testing.T) {
	fx := plugindev.Fixture{Phase: plugindev.PhaseOpaque, Block: []byte("hello")}
	_, err := plugindev.RunWithLimits(context.Background(), "does-not-exist.wasm", fx, plugindev.Limits{Timeout: -time.Second})
	if err == nil || !strings.Contains(err.Error(), "must not be negative") {
		t.Fatalf("error = %v, want a limits error", err)
	}
}

func TestRunRejectsHeadersOnNonHeaderPhase(t *testing.T) {
	fx := plugindev.Fixture{
		Phase:   plugindev.PhaseOpaque,
		Block:   []byte("hello"),
		Headers: []string{"Host: example.test"},
	}
	_, err := plugindev.Run(context.Background(), exampleWasm(t, "stream_guard"), fx)
	if err == nil || !strings.Contains(err.Error(), "headers is valid only") {
		t.Fatalf("error = %v, want a headers/phase error", err)
	}
}

func TestRunReportsLoadFailure(t *testing.T) {
	fx := plugindev.Fixture{Phase: plugindev.PhaseRequestHeaders}
	_, err := plugindev.Run(context.Background(), "missing.wasm", fx)
	if err == nil {
		t.Fatal("expected a load error")
	}
	if !errors.Is(err, os.ErrNotExist) {
		t.Fatalf("error = %v, want a missing-file cause", err)
	}
}

func TestFixtureDecodesSpans(t *testing.T) {
	const raw = `{"phase":"request_body","block":"aGVsbG8=","spans":true,` +
		`"expect":{"spans":[{"start":2,"end":5}]}}`
	var fx plugindev.Fixture
	dec := json.NewDecoder(strings.NewReader(raw))
	dec.DisallowUnknownFields()
	if err := dec.Decode(&fx); err != nil {
		t.Fatalf("decode fixture: %v", err)
	}
	if !fx.Spans {
		t.Fatal("spans flag was not decoded")
	}
	if fx.Expect == nil || fx.Expect.Spans == nil || len(*fx.Expect.Spans) != 1 {
		t.Fatalf("expect.spans = %v, want one span", fx.Expect)
	}
	if got := (*fx.Expect.Spans)[0]; got.Start != 2 || got.End != 5 {
		t.Fatalf("span = %+v, want start 2 end 5", got)
	}
}

func TestRunRejectsSpansWithBodyReplaceBeforeLoad(t *testing.T) {
	fx := plugindev.Fixture{
		Phase:       plugindev.PhaseRequestBody,
		Spans:       true,
		BodyReplace: true,
	}
	_, err := plugindev.Run(context.Background(), "missing-spans.wasm", fx)
	if err == nil || !strings.Contains(err.Error(), "mutually exclusive") {
		t.Fatalf("error = %v, want a mutual-exclusion error", err)
	}
	if errors.Is(err, os.ErrNotExist) {
		t.Fatalf("error = %v, module was loaded before the fixture check", err)
	}
}

func TestRunRejectsSpansOutsideBodyPhases(t *testing.T) {
	fx := plugindev.Fixture{Phase: plugindev.PhaseRequestHeaders, Spans: true}
	_, err := plugindev.Run(context.Background(), "missing-spans.wasm", fx)
	if err == nil || !strings.Contains(err.Error(), "requires request_body or response_body") {
		t.Fatalf("error = %v, want a spans/phase error", err)
	}
	if errors.Is(err, os.ErrNotExist) {
		t.Fatalf("error = %v, module was loaded before the fixture check", err)
	}
}

func TestFixtureDecodesHeaderOps(t *testing.T) {
	const raw = `{"phase":"request_headers","block":"R0VUIC8gSFRUUC8xLjENCg==","header_ops":true,` +
		`"expect":{"header_ops":[{"op":"mask","index":2}]}}`
	var fx plugindev.Fixture
	dec := json.NewDecoder(strings.NewReader(raw))
	dec.DisallowUnknownFields()
	if err := dec.Decode(&fx); err != nil {
		t.Fatalf("decode fixture: %v", err)
	}
	if !fx.HeaderOps {
		t.Fatal("header_ops flag was not decoded")
	}
	if fx.Expect == nil || fx.Expect.HeaderOps == nil || len(*fx.Expect.HeaderOps) != 1 {
		t.Fatalf("expect.header_ops = %v, want one operation", fx.Expect)
	}
	if got := (*fx.Expect.HeaderOps)[0]; got.Op != "mask" || got.Index != 2 {
		t.Fatalf("header op = %+v, want mask with index 2", got)
	}
}

func TestRunRejectsInvalidHeaderOpsBeforeLoad(t *testing.T) {
	for _, tc := range []struct {
		name    string
		fixture plugindev.Fixture
		wantErr string
	}{
		{
			name:    "body phase",
			fixture: plugindev.Fixture{Phase: plugindev.PhaseRequestBody, HeaderOps: true},
			wantErr: "header_ops requires request_headers or response_headers",
		},
		{
			name:    "response body phase",
			fixture: plugindev.Fixture{Phase: plugindev.PhaseResponseBody, HeaderOps: true},
			wantErr: "header_ops requires request_headers or response_headers",
		},
		{
			name: "body replace",
			fixture: plugindev.Fixture{
				Phase:       plugindev.PhaseRequestHeaders,
				HeaderOps:   true,
				BodyReplace: true,
			},
			wantErr: "header_ops and body_replace are mutually exclusive",
		},
		{
			name: "spans",
			fixture: plugindev.Fixture{
				Phase:     plugindev.PhaseResponseHeaders,
				HeaderOps: true,
				Spans:     true,
			},
			wantErr: "header_ops and spans are mutually exclusive",
		},
		{
			name: "overlap",
			fixture: plugindev.Fixture{
				Phase:     plugindev.PhaseRequestHeaders,
				HeaderOps: true,
				Overlap:   []byte("seen"),
			},
			wantErr: "overlap requires request_body or response_body",
		},
	} {
		t.Run(tc.name, func(t *testing.T) {
			_, err := plugindev.Run(context.Background(), "missing-headerops.wasm", tc.fixture)
			if err == nil || !strings.Contains(err.Error(), tc.wantErr) {
				t.Fatalf("error = %v, want it to contain %q", err, tc.wantErr)
			}
			if errors.Is(err, os.ErrNotExist) {
				t.Fatalf("error = %v, module was loaded before the fixture check", err)
			}
		})
	}
}
