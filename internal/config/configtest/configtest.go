// Package configtest provides helpers for tests that construct configuration
// values directly instead of loading YAML. It is not used by production code
// and deliberately does not run validation.
package configtest

import (
	"time"

	"wasmgate/internal/config"
)

// HookBudgetPerConn is the positive per-connection guest budget applied by
// Apply when a test plugin configuration leaves it at zero. Production
// validation has no default: a plugin listener without an explicit positive
// value is rejected.
const HookBudgetPerConn = time.Minute

// Apply fills zero hook budgets on every plugin listener in cfg. Explicit
// values, including negative ones, are preserved so a test can still exercise
// validation failures. It does not call config.Validate.
func Apply(cfg *config.Config) *config.Config {
	if cfg == nil {
		return nil
	}
	for i := range cfg.Listeners {
		p := &cfg.Listeners[i].Plugin
		if p.Enabled() && p.HookBudgetPerConn == 0 {
			p.HookBudgetPerConn = HookBudgetPerConn
		}
	}
	return cfg
}
