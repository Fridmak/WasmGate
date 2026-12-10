package plugindev

import (
	"strings"
	"testing"
)

// TestCheckSpans covers the span comparison without loading a module: the
// engine owns span decoding, so check is tested directly against Result.Spans.
func TestCheckSpans(t *testing.T) {
	tests := []struct {
		name    string
		want    []Span
		got     []Span
		wantErr string
	}{
		{
			name: "exact match",
			want: []Span{{Start: 2, End: 5}},
			got:  []Span{{Start: 2, End: 5}},
		},
		{
			name: "empty expectation matches no spans",
			want: []Span{},
			got:  nil,
		},
		{
			name:    "order matters",
			want:    []Span{{Start: 2, End: 5}, {Start: 7, End: 8}},
			got:     []Span{{Start: 7, End: 8}, {Start: 2, End: 5}},
			wantErr: "spans: want [2..5, 7..8], got [7..8, 2..5]",
		},
		{
			name:    "missing span",
			want:    []Span{{Start: 2, End: 5}},
			got:     nil,
			wantErr: "spans: want [2..5], got none",
		},
		{
			name:    "unexpected span",
			want:    nil,
			got:     []Span{{Start: 2, End: 5}},
			wantErr: "spans: want none, got [2..5]",
		},
		{
			name:    "different range",
			want:    []Span{{Start: 2, End: 5}},
			got:     []Span{{Start: 2, End: 6}},
			wantErr: "spans: want [2..5], got [2..6]",
		},
	}
	for _, tc := range tests {
		t.Run(tc.name, func(t *testing.T) {
			want := tc.want
			fx := Fixture{
				Name:   "spans fixture",
				Phase:  PhaseRequestBody,
				Expect: &Expect{Spans: &want},
			}
			err := fx.check(Result{Spans: tc.got})
			if tc.wantErr == "" {
				if err != nil {
					t.Fatalf("check: %v", err)
				}
				return
			}
			if err == nil || !strings.Contains(err.Error(), tc.wantErr) {
				t.Fatalf("error = %v, want it to contain %q", err, tc.wantErr)
			}
			if !strings.Contains(err.Error(), "spans fixture") {
				t.Fatalf("error = %v, want the fixture name", err)
			}
		})
	}
}

// TestCheckIgnoresAbsentSpans proves an omitted expectation never compares
// spans, so existing fixtures keep their behaviour.
func TestCheckIgnoresAbsentSpans(t *testing.T) {
	fx := Fixture{Phase: PhaseRequestBody, Expect: &Expect{}}
	if err := fx.check(Result{Spans: []Span{{Start: 0, End: 1}}}); err != nil {
		t.Fatalf("check: %v", err)
	}
}
