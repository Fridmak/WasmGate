package config_test

import (
	"strings"
	"testing"

	"wasmgate/internal/config"
)

// TestHoldbackBytesValid pins the accepted framed combinations: redaction with
// per-message heads and detection through an overlap window.
func TestHoldbackBytesValid(t *testing.T) {
	for _, tc := range []struct {
		name   string
		mutate func(*config.ListenerConfig)
	}{
		{"redact", func(l *config.ListenerConfig) {
			l.Plugin.BodyPolicy = config.BodyPolicyRequest
			l.Plugin.HeadPolicy = config.HeadPolicyEach
			l.Plugin.MutationPolicy = config.MutationPolicyRedact
			l.Plugin.HoldbackBytes = config.MaxHoldbackBytes
		}},
		{"overlap", func(l *config.ListenerConfig) {
			l.Plugin.BodyPolicy = config.BodyPolicyBoth
			l.Plugin.HeadPolicy = config.HeadPolicyEach
			l.Plugin.OverlapBytes = 16
			l.Plugin.HoldbackBytes = 8
		}},
	} {
		t.Run(tc.name, func(t *testing.T) {
			l := httpListener(tc.mutate)
			if err := l.Validate(); err != nil {
				t.Fatalf("validate: %v", err)
			}
		})
	}
}

// TestHoldbackBytesRules pins the C14 fail-fast rules: holdback is framed
// identity only, needs one head per message, and is pointless without a guest
// that can mask (redact) or detect (overlap) a match in the withheld tail.
func TestHoldbackBytesRules(t *testing.T) {
	tests := []struct {
		name   string
		mutate func(*config.ListenerConfig)
		want   string
	}{
		{"default", nil, ""},
		{"negative", func(l *config.ListenerConfig) {
			l.Plugin.BodyPolicy = config.BodyPolicyRequest
			l.Plugin.HeadPolicy = config.HeadPolicyEach
			l.Plugin.MutationPolicy = config.MutationPolicyRedact
			l.Plugin.HoldbackBytes = -1
		}, "must be between"},
		{"above maximum", func(l *config.ListenerConfig) {
			l.Plugin.BodyPolicy = config.BodyPolicyRequest
			l.Plugin.HeadPolicy = config.HeadPolicyEach
			l.Plugin.MutationPolicy = config.MutationPolicyRedact
			l.Plugin.HoldbackBytes = config.MaxHoldbackBytes + 1
		}, "must be between"},
		{"no body policy", func(l *config.ListenerConfig) {
			l.Plugin.HeadPolicy = config.HeadPolicyEach
			l.Plugin.HoldbackBytes = 4
		}, "requires plugin.body_policy"},
		{"head first", func(l *config.ListenerConfig) {
			l.Plugin.BodyPolicy = config.BodyPolicyRequest
			l.Plugin.HeadPolicy = config.HeadPolicyFirst
			l.Plugin.MutationPolicy = config.MutationPolicyRedact
			l.Plugin.HoldbackBytes = 4
		}, "requires plugin.head_policy each"},
		{"head empty", func(l *config.ListenerConfig) {
			l.Plugin.BodyPolicy = config.BodyPolicyRequest
			l.Plugin.MutationPolicy = config.MutationPolicyRedact
			l.Plugin.HoldbackBytes = 4
		}, "requires plugin.head_policy each"},
		{"buffered", func(l *config.ListenerConfig) {
			l.Plugin.BodyPolicy = config.BodyPolicyBoth
			l.Plugin.HeadPolicy = config.HeadPolicyEach
			l.Plugin.MutationPolicy = config.MutationPolicyRedact
			l.Plugin.BodyMode = config.BodyModeBuffered
			l.Plugin.HoldbackBytes = 4
		}, "cannot be combined with plugin.body_mode buffered"},
		{"chunked", func(l *config.ListenerConfig) {
			l.Plugin.BodyPolicy = config.BodyPolicyRequest
			l.Plugin.HeadPolicy = config.HeadPolicyEach
			l.Plugin.MutationPolicy = config.MutationPolicyRedact
			l.Plugin.Chunked = config.ChunkedDecode
			l.Plugin.HoldbackBytes = 4
		}, "cannot be combined with plugin.chunked decode"},
		{"sse events", func(l *config.ListenerConfig) {
			l.Plugin.BodyPolicy = config.BodyPolicyRequest
			l.Plugin.HeadPolicy = config.HeadPolicyEach
			l.Plugin.OverlapBytes = 16
			l.Plugin.SSE = config.SSEEvents
			l.Plugin.HoldbackBytes = 4
		}, "cannot be combined with plugin.sse events"},
		{"no mechanism", func(l *config.ListenerConfig) {
			l.Plugin.BodyPolicy = config.BodyPolicyRequest
			l.Plugin.HeadPolicy = config.HeadPolicyEach
			l.Plugin.HoldbackBytes = 4
		}, "requires plugin.mutation_policy redact or plugin.overlap_bytes > 0"},
	}
	for _, tc := range tests {
		t.Run(tc.name, func(t *testing.T) {
			l := httpListener(tc.mutate)
			err := l.Validate()
			if tc.want == "" {
				if err != nil {
					t.Fatalf("validate: %v", err)
				}
				return
			}
			if err == nil {
				t.Fatal("invalid holdback configuration was accepted")
			}
			if msg := err.Error(); !strings.Contains(msg, tc.want) {
				t.Fatalf("error %q does not contain %q", msg, tc.want)
			}
		})
	}
}
