package config_test

import (
	"slices"
	"testing"
	"time"

	"wasmgate/internal/config"
)

// Tests for listener_config.go: the listener defaults and ListenerConfig.Validate.

func TestLoadAppliesDefaults(t *testing.T) {
	path := write(t, `
version: 1
listeners:
  - name: edge
    addr: "127.0.0.1:0"
    upstream_pool: web
pools:
  web:
    balance: round_robin
    servers: ["127.0.0.1:9000"]
`)
	cfg, err := config.Load(path)
	if err != nil {
		t.Fatalf("load: %v", err)
	}
	if got := cfg.Listeners[0].DialTimeout; got != config.DefaultDialTimeout {
		t.Fatalf("dial timeout = %s, want %s", got, config.DefaultDialTimeout)
	}
	if got := cfg.Listeners[0].IdleTimeout; got != config.DefaultIdleTimeout {
		t.Fatalf("idle timeout = %s, want %s", got, config.DefaultIdleTimeout)
	}
}

func TestLoadRejectsMalformedListenerAddr(t *testing.T) {
	path := write(t, `
version: 1
listeners:
  - name: edge
    addr: "not-an-address"
    upstream_pool: web
pools:
  web:
    servers: ["127.0.0.1:9000"]
`)
	if _, err := config.Load(path); err == nil {
		t.Fatal("expected error for malformed listener addr, got nil")
	}
}

func TestLoadRejectsNegativeTimeout(t *testing.T) {
	path := write(t, `
version: 1
listeners:
  - name: edge
    addr: "127.0.0.1:0"
    upstream_pool: web
    dial_timeout: -5s
pools:
  web:
    servers: ["127.0.0.1:9000"]
`)
	if _, err := config.Load(path); err == nil {
		t.Fatal("expected error for negative dial_timeout, got nil")
	}
}

func TestLoadRejectsDuplicateListenerAddr(t *testing.T) {
	path := write(t, `
version: 1
listeners:
  - name: a
    addr: "127.0.0.1:8080"
    upstream_pool: web
  - name: b
    addr: "127.0.0.1:8080"
    upstream_pool: web
pools:
  web:
    servers: ["127.0.0.1:9000"]
`)
	if _, err := config.Load(path); err == nil {
		t.Fatal("expected error for duplicate listener addr, got nil")
	}
}

func TestListenerValidateFillsDefaults(t *testing.T) {
	l := config.ListenerConfig{
		Name:         "edge",
		Addr:         "127.0.0.1:0",
		UpstreamPool: "web",
	}
	if err := l.Validate(); err != nil {
		t.Fatalf("validate: %v", err)
	}
	if l.DialTimeout != config.DefaultDialTimeout {
		t.Fatalf("dial timeout = %s, want %s", l.DialTimeout, config.DefaultDialTimeout)
	}
	if l.IdleTimeout != config.DefaultIdleTimeout {
		t.Fatalf("idle timeout = %s, want %s", l.IdleTimeout, config.DefaultIdleTimeout)
	}
	if l.Plugin.MaxBodyBytes != config.DefaultMaxBodyBytes {
		t.Fatalf("max body bytes = %d, want %d", l.Plugin.MaxBodyBytes, config.DefaultMaxBodyBytes)
	}
	if l.Plugin.MaxInstances != config.DefaultMaxInstances {
		t.Fatalf("max instances = %d, want %d", l.Plugin.MaxInstances, config.DefaultMaxInstances)
	}
}

func TestListenerValidateRejects(t *testing.T) {
	valid := config.ListenerConfig{Name: "edge", Addr: "127.0.0.1:0", UpstreamPool: "web"}

	noName := valid
	noName.Name = ""
	noAddr := valid
	noAddr.Addr = ""
	noPool := valid
	noPool.UpstreamPool = ""
	badAddr := valid
	badAddr.Addr = "not-an-address"
	negDial := valid
	negDial.DialTimeout = -time.Second
	negIdle := valid
	negIdle.IdleTimeout = -time.Second
	negConns := valid
	negConns.MaxConns = -1
	negRate := valid
	negRate.RateLimit.Max = -1
	negSubnet := valid
	negSubnet.RateLimit.SubnetMax = -1
	negBan := valid
	negBan.RateLimit.BanDuration = -time.Second
	badCIDR := valid
	badCIDR.RateLimit.AllowCIDRs = []string{"not-a-cidr"}
	shortWindow := valid
	shortWindow.RateLimit = config.RateLimit{Max: 10, Window: time.Millisecond}
	negInstances := valid
	negInstances.Plugin.MaxInstances = -1
	manyInstances := valid
	manyInstances.Plugin.MaxInstances = config.MaxInstancesLimit + 1
	negBody := valid
	negBody.Plugin.MaxBodyBytes = -1

	cases := map[string]config.ListenerConfig{
		"missing name":       noName,
		"missing addr":       noAddr,
		"missing pool":       noPool,
		"malformed addr":     badAddr,
		"negative dial":      negDial,
		"negative idle":      negIdle,
		"negative maxconn":   negConns,
		"negative rate":      negRate,
		"negative subnet":    negSubnet,
		"negative ban":       negBan,
		"bad allow cidr":     badCIDR,
		"short window":       shortWindow,
		"negative instances": negInstances,
		"too many instances": manyInstances,
		"negative body":      negBody,
	}
	for name, l := range cases {
		if err := l.Validate(); err == nil {
			t.Errorf("%s: expected error, got nil", name)
		}
	}
}

// TestListenerValidateAcceptsWildcardHost covers the address rule for listeners:
// unlike an upstream server, a listener may omit the host to bind every
// interface.
func TestListenerValidateAcceptsWildcardHost(t *testing.T) {
	l := config.ListenerConfig{Name: "edge", Addr: ":8080", UpstreamPool: "web"}
	if err := l.Validate(); err != nil {
		t.Fatalf("validate %q: %v", l.Addr, err)
	}
}

// TestListenerValidateRejectsBadAddr covers the address checks that do not need
// the whole document in view.
func TestListenerValidateRejectsBadAddr(t *testing.T) {
	cases := map[string]string{
		"missing port":      "127.0.0.1:",
		"non-numeric port":  "127.0.0.1:http",
		"port out of range": "127.0.0.1:70000",
		"not host:port":     "garbage",
	}
	for name, addr := range cases {
		l := config.ListenerConfig{Name: "edge", Addr: addr, UpstreamPool: "web"}
		if err := l.Validate(); err == nil {
			t.Errorf("%s (%q): expected error, got nil", name, addr)
		}
	}
}

// TestListenerValidateRequiresHookBudget covers invariant I1.5: every
// listener with a plugin needs a positive hook_budget_per_conn, in every data
// mode and for L4-only lifecycle listeners. There is no default.
func TestListenerValidateRequiresHookBudget(t *testing.T) {
	for _, mode := range []string{"", config.DataModeOnce, config.DataModeHeaders, config.DataModeStream} {
		l := config.ListenerConfig{
			Name:         "edge",
			Addr:         "127.0.0.1:0",
			UpstreamPool: "web",
			Plugin:       config.PluginConfig{Wasm: []byte{0}, DataMode: mode, Timeout: time.Second},
		}
		if err := l.Validate(); err == nil {
			t.Fatalf("mode %q: plugin listener without hook_budget_per_conn was accepted", mode)
		}

		l.Plugin.HookBudgetPerConn = time.Minute
		if err := l.Validate(); err != nil {
			t.Fatalf("mode %q: valid plugin listener rejected: %v", mode, err)
		}
	}
}

func TestListenerValidateRejectsNegativeLifetimeAndBudgets(t *testing.T) {
	valid := config.ListenerConfig{
		Name:         "edge",
		Addr:         "127.0.0.1:0",
		UpstreamPool: "web",
		Plugin:       config.PluginConfig{Wasm: []byte{0}, HookBudgetPerConn: time.Minute},
	}
	negLifetime := valid
	negLifetime.MaxConnLifetime = -time.Second
	negConnBudget := valid
	negConnBudget.Plugin.HookBudgetPerConn = -time.Second
	negSecondBudget := valid
	negSecondBudget.Plugin.HookBudgetPerSecond = -time.Second

	cases := map[string]config.ListenerConfig{
		"negative lifetime":      negLifetime,
		"negative conn budget":   negConnBudget,
		"negative second budget": negSecondBudget,
	}
	for name, l := range cases {
		if err := l.Validate(); err == nil {
			t.Errorf("%s: expected error, got nil", name)
		}
	}
}

func TestAcceptRateValidate(t *testing.T) {
	if err := (config.AcceptRate{}).Validate(); err != nil {
		t.Fatalf("zero accept_rate rejected: %v", err)
	}
	if err := (config.AcceptRate{PerSecond: 10, Burst: 20}).Validate(); err != nil {
		t.Fatalf("valid accept_rate rejected: %v", err)
	}
	for name, a := range map[string]config.AcceptRate{
		"negative rate":  {PerSecond: -1, Burst: 1},
		"negative burst": {PerSecond: 1, Burst: -1},
		"missing burst":  {PerSecond: 10},
		"missing rate":   {Burst: 10},
	} {
		if err := a.Validate(); err == nil {
			t.Errorf("%s: expected error, got nil", name)
		}
	}
}

func TestListenerValidateDefaultsRateWindow(t *testing.T) {
	l := config.ListenerConfig{
		Name:         "edge",
		Addr:         "127.0.0.1:0",
		UpstreamPool: "web",
		RateLimit:    config.RateLimit{Max: 50},
	}
	if err := l.Validate(); err != nil {
		t.Fatalf("validate: %v", err)
	}
	if l.RateLimit.Window != time.Second {
		t.Fatalf("rate_limit.window = %s, want 1s", l.RateLimit.Window)
	}
}

func TestLoadDecodesTLSALPN(t *testing.T) {
	path := write(t, `
version: 1
listeners:
  - name: edge
    addr: "127.0.0.1:0"
    upstream_pool: web
    tls:
      cert_file: cert.pem
      key_file: key.pem
      alpn: [h2, http/1.1]
pools:
  web:
    servers: ["127.0.0.1:9000"]
`)
	cfg, err := config.Load(path)
	if err != nil {
		t.Fatalf("load: %v", err)
	}
	if got, want := cfg.Listeners[0].TLS.ALPN, []string{config.ALPNH2, config.ALPNHTTP1}; !slices.Equal(got, want) {
		t.Fatalf("tls.alpn = %v, want %v", got, want)
	}
}

// TestListenerValidateALPN covers the tls.alpn rules: known values only, no
// duplicates, and no h2 where HTTP/1 inspection runs.
func TestListenerValidateALPN(t *testing.T) {
	plugin := func(mode string) config.PluginConfig {
		return config.PluginConfig{
			Wasm:              []byte{0},
			DataMode:          mode,
			Timeout:           time.Second,
			HookBudgetPerConn: time.Minute,
		}
	}
	listener := func(alpn []string, mode string) config.ListenerConfig {
		l := config.ListenerConfig{
			Name:         "edge",
			Addr:         "127.0.0.1:0",
			UpstreamPool: "web",
			TLS:          config.TLSConfig{CertPEM: []byte("cert"), KeyPEM: []byte("key"), ALPN: alpn},
		}
		if mode != "" {
			l.Plugin = plugin(mode)
		}
		return l
	}

	accepted := map[string]config.ListenerConfig{
		"no alpn":               listener(nil, ""),
		"h2 without inspection": listener([]string{config.ALPNH2}, ""),
		"h2 with once":          listener([]string{config.ALPNH2}, config.DataModeOnce),
		"h2 with stream":        listener([]string{config.ALPNH2}, config.DataModeStream),
		"preference order":      listener([]string{config.ALPNH2, config.ALPNHTTP1}, config.DataModeOnce),
		"http/1.1 with headers": listener([]string{config.ALPNHTTP1}, config.DataModeHeaders),
		"http/1.1 with http":    listener([]string{config.ALPNHTTP1}, config.DataModeHTTP),
	}
	for name, l := range accepted {
		if err := l.Validate(); err != nil {
			t.Errorf("%s: valid listener rejected: %v", name, err)
		}
	}

	rejected := map[string]config.ListenerConfig{
		"unknown value":         listener([]string{"spdy/3"}, ""),
		"duplicate h2":          listener([]string{config.ALPNH2, config.ALPNH2}, ""),
		"duplicate http/1.1":    listener([]string{config.ALPNHTTP1, config.ALPNHTTP1}, ""),
		"h2 with headers":       listener([]string{config.ALPNH2}, config.DataModeHeaders),
		"h2 with http":          listener([]string{config.ALPNH2}, config.DataModeHTTP),
		"h2 mixed with headers": listener([]string{config.ALPNHTTP1, config.ALPNH2}, config.DataModeHeaders),
	}
	for name, l := range rejected {
		if err := l.Validate(); err == nil {
			t.Errorf("%s: expected error, got nil", name)
		}
	}
}
