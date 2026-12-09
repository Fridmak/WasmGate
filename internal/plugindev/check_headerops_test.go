package plugindev

import (
	"strings"
	"testing"

	"wasmgate/internal/proxy/redact"
)

// TestCheckHeaderOps covers the header operation comparison without loading a
// module: runEvent decodes OUT section 10, so check is tested directly against
// Result.HeaderOps.
func TestCheckHeaderOps(t *testing.T) {
	tests := []struct {
		name    string
		want    []HeaderOp
		got     []HeaderOp
		wantErr string
	}{
		{
			name: "exact match",
			want: []HeaderOp{{Op: "mask", Index: 2}},
			got:  []HeaderOp{{Op: "mask", Index: 2}},
		},
		{
			name: "empty expectation matches no operations",
			want: []HeaderOp{},
			got:  nil,
		},
		{
			name:    "order matters",
			want:    []HeaderOp{{Op: "mask", Index: 2}, {Op: "drop", Index: 0}},
			got:     []HeaderOp{{Op: "drop", Index: 0}, {Op: "mask", Index: 2}},
			wantErr: "header_ops: want [mask 2, drop 0], got [drop 0, mask 2]",
		},
		{
			name:    "missing operation",
			want:    []HeaderOp{{Op: "mask", Index: 2}},
			got:     nil,
			wantErr: "header_ops: want [mask 2], got none",
		},
		{
			name:    "unexpected operation",
			want:    nil,
			got:     []HeaderOp{{Op: "drop", Index: 1}},
			wantErr: "header_ops: want none, got [drop 1]",
		},
		{
			name:    "different operation",
			want:    []HeaderOp{{Op: "mask", Index: 2}},
			got:     []HeaderOp{{Op: "drop", Index: 2}},
			wantErr: "header_ops: want [mask 2], got [drop 2]",
		},
		{
			name:    "different index",
			want:    []HeaderOp{{Op: "mask", Index: 2}},
			got:     []HeaderOp{{Op: "mask", Index: 3}},
			wantErr: "header_ops: want [mask 2], got [mask 3]",
		},
	}
	for _, tc := range tests {
		t.Run(tc.name, func(t *testing.T) {
			want := tc.want
			fx := Fixture{
				Name:   "header ops fixture",
				Phase:  PhaseRequestHeaders,
				Expect: &Expect{HeaderOps: &want},
			}
			err := fx.check(Result{HeaderOps: tc.got})
			if tc.wantErr == "" {
				if err != nil {
					t.Fatalf("check: %v", err)
				}
				return
			}
			if err == nil || !strings.Contains(err.Error(), tc.wantErr) {
				t.Fatalf("error = %v, want it to contain %q", err, tc.wantErr)
			}
			if !strings.Contains(err.Error(), "header ops fixture") {
				t.Fatalf("error = %v, want the fixture name", err)
			}
		})
	}
}

// TestCheckIgnoresAbsentHeaderOps proves an omitted expectation never compares
// header operations, so existing fixtures keep their behaviour.
func TestCheckIgnoresAbsentHeaderOps(t *testing.T) {
	fx := Fixture{Phase: PhaseRequestHeaders, Expect: &Expect{}}
	if err := fx.check(Result{HeaderOps: []HeaderOp{{Op: "drop", Index: 0}}}); err != nil {
		t.Fatalf("check: %v", err)
	}
}

// TestHeaderOpName maps every operation ParseHeaderOps can return and rejects
// any other code, so an unknown ABI code never reaches Result silently.
func TestHeaderOpName(t *testing.T) {
	if name, err := headerOpName(redact.OpMask); err != nil || name != "mask" {
		t.Fatalf("headerOpName(OpMask) = %q, %v, want mask", name, err)
	}
	if name, err := headerOpName(redact.OpDrop); err != nil || name != "drop" {
		t.Fatalf("headerOpName(OpDrop) = %q, %v, want drop", name, err)
	}
	if _, err := headerOpName(redact.Op(0)); err == nil {
		t.Fatal("headerOpName(Op(0)) = nil error, want an unknown-op error")
	}
}
