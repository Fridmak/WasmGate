package config_test

import (
	"testing"
	"time"

	"wasmgate/internal/config"
)

func httpListener(mutate func(*config.ListenerConfig)) config.ListenerConfig {
	l := config.ListenerConfig{
		Name: "edge", Addr: "127.0.0.1:0", UpstreamPool: "web",
		Plugin: config.PluginConfig{
			Wasm:              []byte{0x00},
			DataMode:          config.DataModeHTTP,
			Timeout:           time.Second,
			HookBudgetPerConn: time.Minute,
		},
	}
	if mutate != nil {
		mutate(&l)
	}
	return l
}

func TestHTTPModeDefaults(t *testing.T) {
	l := httpListener(nil)
	if err := l.Validate(); err != nil {
		t.Fatalf("validate: %v", err)
	}
	if l.Plugin.HeadPolicy != config.HeadPolicyFirst {
		t.Fatalf("head policy = %q, want first", l.Plugin.HeadPolicy)
	}
	if l.Plugin.StateScope != config.StateScopeMessage {
		t.Fatalf("state scope = %q, want message", l.Plugin.StateScope)
	}
	if l.Plugin.StateModel != config.StateModelEnvelope {
		t.Fatalf("state model = %q, want envelope", l.Plugin.StateModel)
	}
}

func TestHTTPModeRules(t *testing.T) {
	tests := []struct {
		name   string
		mutate func(*config.ListenerConfig)
		ok     bool
	}{
		{"head each", func(l *config.ListenerConfig) { l.Plugin.HeadPolicy = config.HeadPolicyEach }, true},
		{"body both", func(l *config.ListenerConfig) { l.Plugin.BodyPolicy = config.BodyPolicyBoth }, true},
		{"connection state", func(l *config.ListenerConfig) { l.Plugin.StateScope = config.StateScopeConnection }, true},
		{"pinned connection", func(l *config.ListenerConfig) {
			l.Plugin.StateScope = config.StateScopeConnection
			l.Plugin.StateModel = config.StateModelPinned
		}, true},
		{"route pools first", func(l *config.ListenerConfig) { l.Plugin.RoutePools = []string{"web"} }, true},
		{"route pools each", func(l *config.ListenerConfig) {
			l.Plugin.HeadPolicy = config.HeadPolicyEach
			l.Plugin.RoutePools = []string{"web"}
		}, false},
		{"unknown head policy", func(l *config.ListenerConfig) { l.Plugin.HeadPolicy = "some" }, false},
		{"unknown state scope", func(l *config.ListenerConfig) { l.Plugin.StateScope = "forever" }, false},
		{"unknown state model", func(l *config.ListenerConfig) { l.Plugin.StateModel = "shared" }, false},
		{"pinned message scope", func(l *config.ListenerConfig) { l.Plugin.StateModel = config.StateModelPinned }, false},
		{"no plugin", func(l *config.ListenerConfig) { l.Plugin.Wasm = nil }, false},
		{"no timeout", func(l *config.ListenerConfig) { l.Plugin.Timeout = 0 }, false},
		{"sni passthrough", func(l *config.ListenerConfig) {
			l.SNIRoutes = map[string]string{"example.test": "web"}
		}, false},
		{"mutation without body", func(l *config.ListenerConfig) { l.Plugin.MutationPolicy = config.MutationPolicyReplace }, false},
		{"body policy both with mutation", func(l *config.ListenerConfig) {
			l.Plugin.BodyPolicy = config.BodyPolicyBoth
			l.Plugin.MutationPolicy = config.MutationPolicyReplace
		}, true},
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

func TestHTTPKeysRefusedOutsideHTTPMode(t *testing.T) {
	for _, mode := range []string{config.DataModeOnce, config.DataModeHeaders, config.DataModeStream, ""} {
		for _, key := range []string{"head_policy", "state_scope", "state_model"} {
			l := config.ListenerConfig{
				Name: "edge", Addr: "127.0.0.1:0", UpstreamPool: "web",
				Plugin: config.PluginConfig{
					Wasm: []byte{0x00}, DataMode: mode, Timeout: time.Second, HookBudgetPerConn: time.Minute,
				},
			}
			switch key {
			case "head_policy":
				l.Plugin.HeadPolicy = config.HeadPolicyEach
			case "state_scope":
				l.Plugin.StateScope = config.StateScopeConnection
			case "state_model":
				l.Plugin.StateModel = config.StateModelPinned
			}
			if err := l.Validate(); err == nil {
				t.Errorf("mode %q accepted %s", mode, key)
			}
		}
	}
}

func TestHTTPModeAllowsSNIRoutesWithTLS(t *testing.T) {
	l := httpListener(func(l *config.ListenerConfig) {
		l.SNIRoutes = map[string]string{"example.test": "web"}
		l.TLS = config.TLSConfig{CertFile: "server.crt", KeyFile: "server.key"}
	})
	if err := l.Validate(); err != nil {
		t.Fatalf("validate: %v", err)
	}
}
