package config_test

import (
	"strings"
	"testing"

	"wasmgate/internal/config"
)

func TestBufferedBodyValid(t *testing.T) {
	l := httpListener(func(l *config.ListenerConfig) {
		l.Plugin.BodyPolicy = config.BodyPolicyBoth
		l.Plugin.BodyMode = config.BodyModeBuffered
	})
	if err := l.Validate(); err != nil {
		t.Fatalf("validate: %v", err)
	}
	if l.Plugin.MaxBufferedBody != config.DefaultMaxBufferedBody {
		t.Fatalf("max buffered body = %d, want default %d", l.Plugin.MaxBufferedBody, config.DefaultMaxBufferedBody)
	}
}

func TestBufferedBodyExplicitLimit(t *testing.T) {
	l := httpListener(func(l *config.ListenerConfig) {
		l.Plugin.BodyPolicy = config.BodyPolicyRequest
		l.Plugin.BodyMode = config.BodyModeBuffered
		l.Plugin.MaxBufferedBody = 4096
	})
	if err := l.Validate(); err != nil {
		t.Fatalf("validate: %v", err)
	}
	if l.Plugin.MaxBufferedBody != 4096 {
		t.Fatalf("max buffered body = %d, want 4096", l.Plugin.MaxBufferedBody)
	}
}

func TestBufferedBodyRules(t *testing.T) {
	tests := []struct {
		name   string
		mutate func(*config.ListenerConfig)
		ok     bool
	}{
		{"framed default", func(l *config.ListenerConfig) {}, true},
		{"explicit framed", func(l *config.ListenerConfig) { l.Plugin.BodyMode = config.BodyModeFramed }, true},
		{"no body policy", func(l *config.ListenerConfig) {
			l.Plugin.BodyMode = config.BodyModeBuffered
		}, false},
		{"mutation replace", func(l *config.ListenerConfig) {
			l.Plugin.BodyPolicy = config.BodyPolicyBoth
			l.Plugin.BodyMode = config.BodyModeBuffered
			l.Plugin.MutationPolicy = config.MutationPolicyReplace
		}, false},
		{"max without buffered", func(l *config.ListenerConfig) {
			l.Plugin.MaxBufferedBody = 4096
		}, false},
		{"negative max", func(l *config.ListenerConfig) {
			l.Plugin.BodyPolicy = config.BodyPolicyBoth
			l.Plugin.BodyMode = config.BodyModeBuffered
			l.Plugin.MaxBufferedBody = -1
		}, false},
		{"unknown mode", func(l *config.ListenerConfig) {
			l.Plugin.BodyPolicy = config.BodyPolicyBoth
			l.Plugin.BodyMode = "whole"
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

func TestBufferedBodyMustFitMemoryPages(t *testing.T) {
	l := httpListener(func(l *config.ListenerConfig) {
		l.Plugin.BodyPolicy = config.BodyPolicyBoth
		l.Plugin.BodyMode = config.BodyModeBuffered
		l.Plugin.MaxBufferedBody = 200 * 1024
		l.Plugin.MaxMemoryPages = 2
	})
	err := l.Validate()
	if err == nil {
		t.Fatal("buffered body accepted above the guest memory cap")
	}
	msg := err.Error()
	if !strings.Contains(msg, "max_buffered_body 204800") || !strings.Contains(msg, "max_memory_pages 2") {
		t.Fatalf("error %q does not name max_buffered_body and max_memory_pages", msg)
	}
}
