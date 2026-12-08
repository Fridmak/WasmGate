// Package config defines the on-disk configuration schema and loading.
//
// It is intentionally pure data + validation, with no runtime state. The
// runtime view (compiled objects, live counters) lives in the proxy package.
package config

import (
	"bytes"
	"errors"
	"fmt"
	"net"
	"os"
	"path/filepath"
	"strconv"
	"strings"

	"gopkg.in/yaml.v3"
)

// ConfigVersion is the only schema version this build understands.
const ConfigVersion = 1

// Config is the root of the configuration file.
type Config struct {
	Version   int    `yaml:"version"`    // schema version (must be 1)
	AdminAddr string `yaml:"admin_addr"` // optional: /metrics, /healthz, pprof listener; empty = disabled
	// AdminTokenFile optionally points at a bearer token for every admin
	// endpoint. WASMGATE_ADMIN_TOKEN takes precedence when set.
	AdminTokenFile string `yaml:"admin_token_file"`
	// AdminPprof enables the pprof handlers. Off by default: profiling can
	// amplify memory and stop the world.
	AdminPprof bool `yaml:"admin_pprof"`
	// AdminAllowRemote permits binding admin to a non-loopback address. A token
	// is then required by the CLI before serving.
	AdminAllowRemote bool `yaml:"admin_allow_remote"`
	// AcceptRate caps the rate at which the process accepts new connections
	// across all listeners. An omitted block leaves the limiter disabled.
	AcceptRate AcceptRate            `yaml:"accept_rate"`
	Listeners  []ListenerConfig      `yaml:"listeners"` // front-facing TCP listeners
	Pools      map[string]PoolConfig `yaml:"pools"`     // backend groups, keyed by pool name

	// Dir is the absolute directory of the file the configuration was loaded
	// from (yaml:"-" keeps it out of the document). Relative plugin and TLS
	// paths are resolved against it, so a configuration delivered by the
	// control plane can reference artifacts that sit next to it instead of next
	// to the process working directory. Programmatic configurations may leave it
	// empty, which keeps paths relative to the working directory.
	Dir string `yaml:"-"`
}

// Load reads, parses and validates the configuration file at path.
func Load(path string) (*Config, error) {
	data, err := os.ReadFile(path) // #nosec G304 -- operator-configured path
	if err != nil {
		return nil, fmt.Errorf("open config: %w", err)
	}

	cfg, err := Parse(data)
	if err != nil {
		return nil, err
	}

	abs, err := filepath.Abs(path)
	if err != nil {
		return nil, fmt.Errorf("config path: %w", err)
	}
	cfg.Dir = filepath.Dir(abs)
	return cfg, nil
}

// Parse decodes and validates a configuration document. Dir is left empty;
// callers that resolve relative paths (plugins, TLS certificates) must set it to
// the directory those paths are relative to.
func Parse(data []byte) (*Config, error) {
	dec := yaml.NewDecoder(bytes.NewReader(data))
	dec.KnownFields(true) // reject unknown keys instead of silently ignoring typos

	var cfg Config
	if err := dec.Decode(&cfg); err != nil {
		return nil, fmt.Errorf("parse config: %w", err)
	}
	if err := cfg.Validate(); err != nil {
		return nil, err
	}
	return &cfg, nil
}

// Resolve anchors a relative plugin or certificate path at the configuration
// directory. An empty Dir or an already absolute path is returned unchanged.
func (c *Config) Resolve(path string) string {
	if path == "" || filepath.IsAbs(path) || c.Dir == "" {
		return path
	}
	return filepath.Join(c.Dir, path)
}

// Validate applies defaults and rejects invalid configurations in place. It is
// the single entry point for validating a Config: Load calls it, and a control
// plane must call it before handing a configuration to Runtime.Reload, which
// trusts its input.
//
// Each listener and pool validates itself; Validate only adds the rules that
// need the whole document in view: unique listener names, unique listen
// addresses and listener-to-pool references.
func (c *Config) Validate() error {
	if c.Version != ConfigVersion {
		return fmt.Errorf("config: unsupported version %d (want %d)", c.Version, ConfigVersion)
	}
	if len(c.Listeners) == 0 {
		return errors.New("config: no listeners defined")
	}
	if c.AdminAddr != "" {
		// Same shape as a listener address: host optional (binding it to
		// loopback is the operator's choice), numeric port; port 0 is allowed
		// so tests can take an ephemeral one.
		if err := validateAddr(c.AdminAddr, false); err != nil {
			return fmt.Errorf("config: admin_addr: %w", err)
		}
		host, _, _ := net.SplitHostPort(c.AdminAddr)
		if !isLoopbackHost(host) && !c.AdminAllowRemote {
			return fmt.Errorf("config: admin_addr %q is not loopback; set admin_allow_remote: true and configure admin_token_file", c.AdminAddr)
		}
	}
	if err := c.AcceptRate.Validate(); err != nil {
		return fmt.Errorf("config: %w", err)
	}
	if err := c.validateListeners(); err != nil {
		return err
	}
	return c.validatePools()
}

// AcceptRate is the global new-connection admission limit. The limiter is a
// token bucket: PerSecond is the sustained admission rate and Burst is the
// number of admissions allowed back to back after an idle interval.
type AcceptRate struct {
	PerSecond int `yaml:"per_second"` // sustained admissions per second
	Burst     int `yaml:"burst"`      // maximum instantaneous admissions
}

// Enabled reports whether the accept limiter is configured. A zero PerSecond
// and a zero Burst both mean "disabled".
func (a AcceptRate) Enabled() bool {
	return a.PerSecond > 0 || a.Burst > 0
}

// Validate rejects a partially specified or negative accept-rate block. When
// the block is enabled, both PerSecond and Burst must be positive; there is no
// implicit burst and no default rate.
func (a AcceptRate) Validate() error {
	if a.PerSecond < 0 {
		return errors.New("accept_rate.per_second cannot be negative")
	}
	if a.Burst < 0 {
		return errors.New("accept_rate.burst cannot be negative")
	}
	if !a.Enabled() {
		return nil
	}
	if a.PerSecond == 0 {
		return errors.New("accept_rate.per_second must be greater than zero when accept_rate is set")
	}
	if a.Burst == 0 {
		return errors.New("accept_rate.burst must be greater than zero when accept_rate is set")
	}
	return nil
}

// validateListeners validates every listener, then enforces the rules that span
// listeners: unique names, unique (non-ephemeral) addresses and an
// upstream_pool that actually exists.
func (c *Config) validateListeners() error {
	seenName := make(map[string]bool, len(c.Listeners))
	seenAddr := make(map[string]bool, len(c.Listeners))
	for i := range c.Listeners {
		l := &c.Listeners[i]
		label := listenerLabel(i, l.Name)
		if err := l.Validate(); err != nil {
			return fmt.Errorf("%s: %w", label, err)
		}
		if seenName[l.Name] {
			return fmt.Errorf("%s: duplicate name", label)
		}
		seenName[l.Name] = true
		// Two listeners on one address would fight over the same socket. Port 0
		// means "any free port", so it is exempt from the check.
		if !hasZeroPort(l.Addr) {
			if seenAddr[l.Addr] {
				return fmt.Errorf("%s: duplicate addr %q", label, l.Addr)
			}
			seenAddr[l.Addr] = true
		}
		if _, ok := c.Pools[l.UpstreamPool]; !ok {
			return fmt.Errorf("%s: unknown upstream_pool %q", label, l.UpstreamPool)
		}
		for host, poolName := range l.SNIRoutes {
			if host == "" {
				return fmt.Errorf("%s: sni_routes contains an empty host pattern", label)
			}
			if _, ok := c.Pools[poolName]; !ok {
				return fmt.Errorf("%s: sni_routes[%q] references unknown pool %q", label, host, poolName)
			}
		}
		for _, poolName := range l.Plugin.RoutePools {
			if _, ok := c.Pools[poolName]; !ok {
				return fmt.Errorf("%s: plugin.route_pools references unknown pool %q", label, poolName)
			}
		}
	}
	return nil
}

// validatePools validates every pool, naming the offending pool in the error.
func (c *Config) validatePools() error {
	for name := range c.Pools {
		p := c.Pools[name]
		if err := p.Validate(); err != nil {
			return fmt.Errorf("pool %q: %w", name, err)
		}
		c.Pools[name] = p
	}
	return nil
}

// listenerLabel identifies a listener in error messages, falling back to its
// index when the name is missing.
func listenerLabel(i int, name string) string {
	if name == "" {
		return fmt.Sprintf("listener[%d]", i)
	}
	return fmt.Sprintf("listener %q", name)
}

// hasZeroPort reports whether addr uses port 0, the "any free port" marker. The
// address is assumed to be already validated, so SplitHostPort cannot fail.
func hasZeroPort(addr string) bool {
	_, port, err := net.SplitHostPort(addr)
	return err == nil && port == "0"
}

func isLoopbackHost(host string) bool {
	if strings.EqualFold(host, "localhost") {
		return true
	}
	ip := net.ParseIP(host)
	return ip != nil && ip.IsLoopback()
}

// validateAddr checks that addr is a well-formed "host:port".
//
// When requireHost is true the host part must be present (used for upstream
// servers); listeners may omit it to bind all interfaces (":8080"). Port 0 is
// allowed for listeners (ephemeral port, handy in tests) but not for servers.
// The port must be numeric; service names are rejected to keep behaviour
// predictable.
func validateAddr(addr string, requireHost bool) error {
	host, port, err := net.SplitHostPort(addr)
	if err != nil {
		return fmt.Errorf("invalid address %q: %w", addr, err)
	}
	if requireHost && host == "" {
		return fmt.Errorf("invalid address %q: host is required", addr)
	}
	if port == "" {
		return fmt.Errorf("invalid address %q: port is required", addr)
	}
	n, err := strconv.Atoi(port)
	if err != nil {
		return fmt.Errorf("invalid address %q: port %q is not numeric", addr, port)
	}
	if n < 0 || n > 65535 {
		return fmt.Errorf("invalid address %q: port %d out of range 0..65535", addr, n)
	}
	if requireHost && n == 0 {
		return fmt.Errorf("invalid address %q: port 0 is not allowed for servers", addr)
	}
	return nil
}
