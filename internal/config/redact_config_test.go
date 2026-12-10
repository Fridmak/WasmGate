package config_test

import (
	"strings"
	"testing"

	"wasmgate/internal/config"
)

func TestRedactPolicyValid(t *testing.T) {
	for _, body := range []string{config.BodyPolicyRequest, config.BodyPolicyBoth} {
		l := httpListener(func(l *config.ListenerConfig) {
			l.Plugin.BodyPolicy = body
			l.Plugin.MutationPolicy = config.MutationPolicyRedact
		})
		if err := l.Validate(); err != nil {
			t.Fatalf("body_policy %q: validate: %v", body, err)
		}
	}
}

func TestRedactPolicyBufferedValid(t *testing.T) {
	l := httpListener(func(l *config.ListenerConfig) {
		l.Plugin.BodyPolicy = config.BodyPolicyBoth
		l.Plugin.BodyMode = config.BodyModeBuffered
		l.Plugin.MutationPolicy = config.MutationPolicyRedact
	})
	if err := l.Validate(); err != nil {
		t.Fatalf("validate: %v", err)
	}
}

func TestRedactPolicyRules(t *testing.T) {
	tests := []struct {
		name   string
		mutate func(*config.ListenerConfig)
		ok     bool
	}{
		{"framed", func(l *config.ListenerConfig) {
			l.Plugin.BodyPolicy = config.BodyPolicyBoth
			l.Plugin.MutationPolicy = config.MutationPolicyRedact
		}, true},
		{"buffered", func(l *config.ListenerConfig) {
			l.Plugin.BodyPolicy = config.BodyPolicyBoth
			l.Plugin.BodyMode = config.BodyModeBuffered
			l.Plugin.MutationPolicy = config.MutationPolicyRedact
		}, true},
		{"no body policy", func(l *config.ListenerConfig) {
			l.Plugin.MutationPolicy = config.MutationPolicyRedact
		}, false},
		{"sse events", func(l *config.ListenerConfig) {
			l.Plugin.BodyPolicy = config.BodyPolicyBoth
			l.Plugin.MutationPolicy = config.MutationPolicyRedact
			l.Plugin.SSE = config.SSEEvents
		}, false},
		{"replace buffered", func(l *config.ListenerConfig) {
			l.Plugin.BodyPolicy = config.BodyPolicyBoth
			l.Plugin.BodyMode = config.BodyModeBuffered
			l.Plugin.MutationPolicy = config.MutationPolicyReplace
		}, false},
		{"unknown policy", func(l *config.ListenerConfig) {
			l.Plugin.BodyPolicy = config.BodyPolicyBoth
			l.Plugin.MutationPolicy = "append"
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

func TestRedactPolicyUnknownListsValues(t *testing.T) {
	l := httpListener(func(l *config.ListenerConfig) {
		l.Plugin.BodyPolicy = config.BodyPolicyBoth
		l.Plugin.MutationPolicy = "append"
	})
	err := l.Validate()
	if err == nil {
		t.Fatal("unknown mutation_policy was accepted")
	}
	if msg := err.Error(); !strings.Contains(msg, "none, replace or redact") {
		t.Fatalf("error %q does not list none, replace and redact", msg)
	}
}
