package config_test

import (
	"strings"
	"testing"

	"wasmgate/internal/config"
)

// TestHeaderOpsValid pins the accepted combination and the default. Header ops
// need one head per message, so the default head_policy first is refused; no
// body policy is required.
func TestHeaderOpsValid(t *testing.T) {
	l := httpListener(nil)
	if err := l.Validate(); err != nil {
		t.Fatalf("validate: %v", err)
	}
	if l.Plugin.HeaderOps {
		t.Fatal("plugin.header_ops is enabled by default")
	}

	for _, body := range []string{"", config.BodyPolicyBoth} {
		l := httpListener(func(l *config.ListenerConfig) {
			l.Plugin.HeadPolicy = config.HeadPolicyEach
			l.Plugin.BodyPolicy = body
			l.Plugin.HeaderOps = true
		})
		if err := l.Validate(); err != nil {
			t.Fatalf("body policy %q: validate: %v", body, err)
		}
		if !l.Plugin.HeaderOps {
			t.Fatal("plugin.header_ops was cleared by Validate")
		}
	}
}

// TestHeaderOpsRules pins the fail-fast rules: header_ops is http-only and
// requires head_policy each.
func TestHeaderOpsRules(t *testing.T) {
	tests := []struct {
		name string
		mode string
		head string
		want string
	}{
		{"headers mode", config.DataModeHeaders, "", "requires plugin.data_mode http"},
		{"once mode", config.DataModeOnce, "", "requires plugin.data_mode http"},
		{"stream mode", config.DataModeStream, "", "requires plugin.data_mode http"},
		{"lifecycle mode", "", "", "requires plugin.data_mode http"},
		{"head first", config.DataModeHTTP, config.HeadPolicyFirst, "requires plugin.head_policy each"},
		{"head default", config.DataModeHTTP, "", "requires plugin.head_policy each"},
	}
	for _, tc := range tests {
		t.Run(tc.name, func(t *testing.T) {
			l := httpListener(func(l *config.ListenerConfig) {
				l.Plugin.DataMode = tc.mode
				l.Plugin.HeadPolicy = tc.head
				l.Plugin.HeaderOps = true
			})
			err := l.Validate()
			if err == nil {
				t.Fatal("invalid header_ops configuration was accepted")
			}
			if msg := err.Error(); !strings.Contains(msg, tc.want) {
				t.Fatalf("error %q does not contain %q", msg, tc.want)
			}
		})
	}
}
