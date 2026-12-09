package config_test

import (
	"testing"

	"wasmgate/internal/config"
)

func TestChunkedAndSSEDefaults(t *testing.T) {
	l := httpListener(func(l *config.ListenerConfig) {})
	if err := l.Validate(); err != nil {
		t.Fatalf("validate: %v", err)
	}
	if l.Plugin.Chunked != config.ChunkedReject {
		t.Fatalf("chunked = %q, want reject", l.Plugin.Chunked)
	}
	if l.Plugin.SSE != config.SSEBody {
		t.Fatalf("sse = %q, want body", l.Plugin.SSE)
	}
}

func TestChunkedAndSSERules(t *testing.T) {
	tests := []struct {
		name   string
		mutate func(*config.ListenerConfig)
		ok     bool
	}{
		{"chunked reject", func(l *config.ListenerConfig) {
			l.Plugin.Chunked = config.ChunkedReject
		}, true},
		{"chunked decode", func(l *config.ListenerConfig) {
			l.Plugin.Chunked = config.ChunkedDecode
		}, true},
		{"chunked decode with body policy", func(l *config.ListenerConfig) {
			l.Plugin.Chunked = config.ChunkedDecode
			l.Plugin.BodyPolicy = config.BodyPolicyBoth
		}, true},
		{"chunked decode on headers", func(l *config.ListenerConfig) {
			l.Plugin.DataMode = config.DataModeHeaders
			l.Plugin.Chunked = config.ChunkedDecode
		}, false},
		{"chunked decode on once", func(l *config.ListenerConfig) {
			l.Plugin.DataMode = config.DataModeOnce
			l.Plugin.Chunked = config.ChunkedDecode
		}, false},
		{"unknown chunked", func(l *config.ListenerConfig) {
			l.Plugin.Chunked = "accept"
		}, false},
		{"chunked decode buffered", func(l *config.ListenerConfig) {
			l.Plugin.BodyPolicy = config.BodyPolicyBoth
			l.Plugin.BodyMode = config.BodyModeBuffered
			l.Plugin.Chunked = config.ChunkedDecode
		}, false},
		{"sse events", func(l *config.ListenerConfig) {
			l.Plugin.SSE = config.SSEEvents
		}, true},
		{"sse events with response body", func(l *config.ListenerConfig) {
			l.Plugin.SSE = config.SSEEvents
			l.Plugin.BodyPolicy = config.BodyPolicyResponse
		}, true},
		{"sse events on headers", func(l *config.ListenerConfig) {
			l.Plugin.DataMode = config.DataModeHeaders
			l.Plugin.SSE = config.SSEEvents
		}, false},
		{"unknown sse", func(l *config.ListenerConfig) {
			l.Plugin.SSE = "stream"
		}, false},
		{"sse events buffered", func(l *config.ListenerConfig) {
			l.Plugin.BodyPolicy = config.BodyPolicyBoth
			l.Plugin.BodyMode = config.BodyModeBuffered
			l.Plugin.SSE = config.SSEEvents
		}, false},
		{"sse events replace", func(l *config.ListenerConfig) {
			l.Plugin.BodyPolicy = config.BodyPolicyBoth
			l.Plugin.MutationPolicy = config.MutationPolicyReplace
			l.Plugin.SSE = config.SSEEvents
		}, false},
	}
	for _, tc := range tests {
		t.Run(tc.name, func(t *testing.T) {
			l := httpListener(tc.mutate)
			if err := l.Validate(); (err == nil) != tc.ok {
				t.Fatalf("Validate error = %v, want ok=%v", err, tc.ok)
			}
		})
	}
}
