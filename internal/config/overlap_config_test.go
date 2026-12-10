package config_test

import (
	"testing"

	"wasmgate/internal/config"
)

func TestOverlapBytesValid(t *testing.T) {
	for _, overlap := range []int{0, 1, config.MaxOverlapBytes} {
		l := httpListener(func(l *config.ListenerConfig) {
			l.Plugin.BodyPolicy = config.BodyPolicyBoth
			l.Plugin.OverlapBytes = overlap
		})
		if err := l.Validate(); err != nil {
			t.Fatalf("overlap %d: validate: %v", overlap, err)
		}
	}
}

func TestOverlapBytesRules(t *testing.T) {
	tests := []struct {
		name   string
		mutate func(*config.ListenerConfig)
		ok     bool
	}{
		{"default", func(l *config.ListenerConfig) { l.Plugin.BodyPolicy = config.BodyPolicyBoth }, true},
		{"request body", func(l *config.ListenerConfig) {
			l.Plugin.BodyPolicy = config.BodyPolicyRequest
			l.Plugin.OverlapBytes = 32
		}, true},
		{"no body policy", func(l *config.ListenerConfig) { l.Plugin.OverlapBytes = 8 }, false},
		{"negative", func(l *config.ListenerConfig) {
			l.Plugin.BodyPolicy = config.BodyPolicyBoth
			l.Plugin.OverlapBytes = -1
		}, false},
		{"above maximum", func(l *config.ListenerConfig) {
			l.Plugin.BodyPolicy = config.BodyPolicyBoth
			l.Plugin.OverlapBytes = config.MaxOverlapBytes + 1
		}, false},
		{"buffered", func(l *config.ListenerConfig) {
			l.Plugin.BodyPolicy = config.BodyPolicyBoth
			l.Plugin.BodyMode = config.BodyModeBuffered
			l.Plugin.OverlapBytes = 8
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
