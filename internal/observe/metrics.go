package observe

import (
	"fmt"
	"io"
	"runtime"
	"sort"
	"sync"
	"sync/atomic"
	"time"
)

// PluginVerdict classifies the result of one guest hook call for the per-phase
// verdict counters. PluginAllow also means a completed on_close call, because
// that hook has no verdict.
type PluginVerdict uint8

const (
	// PluginAllow is an allowing verdict or a completed on_close hook.
	PluginAllow PluginVerdict = iota
	// PluginDeny is a denying verdict.
	PluginDeny
	// PluginError is a failed call: trap, timeout, invalid output or cancel.
	PluginError
)

// UpstreamStat is a read-only view of one backend's live in-flight connection
// count. The proxy package produces it from its registry (which survives
// reloads); the metrics endpoint consumes it.
type UpstreamStat struct {
	Server  string
	Active  int64
	Healthy bool
}

// Metrics is the proxy's own set of counters and gauges.
//
// Design constraint: the data path must not slow down. Every method here is a
// handful of atomic adds called ONCE PER CONNECTION (never per chunk), lock-free
// and allocation-free, so the cost is a few nanoseconds against a connection
// setup measured in microseconds. Bytes are not counted per chunk: each relay
// direction returns the total from io.Copy and adds it once when it finishes.
//
// All methods are safe on a nil *Metrics (they become no-ops), so callers that
// do not need metrics — tests, embeddings — pass nil and pay nothing. Rendering
// (WritePrometheus, Snapshot) is a cold path used by the admin endpoint and may
// allocate.
type Metrics struct {
	startedAt    time.Time
	buildVersion atomic.Pointer[string]

	accepted         atomic.Int64 // total client connections accepted
	closed           atomic.Int64 // total connection handlers finished
	active           atomic.Int64 // connections currently being proxied
	rejectedLimit    atomic.Int64 // connections refused by max_conns
	rejectedRate     atomic.Int64 // connections refused by per-IP rate_limit
	rejectedPlugin   atomic.Int64 // connections refused by a WASM on_accept/on_event plugin
	pluginDiscarded  atomic.Int64 // WASM instances destroyed after a trap or timeout
	headerIncomplete atomic.Int64 // headers mode: incomplete/oversized/HTTP-2 header blocks
	dialFailed       atomic.Int64 // upstream dials that failed
	upstreamRetries  atomic.Int64 // upstream dial retries onto another server in the pool
	bytes            atomic.Int64 // bytes relayed, both directions combined
	lifetimeClosed   atomic.Int64 // connections closed by max_conn_lifetime
	acceptRejected   atomic.Int64 // sockets refused by the global accept-rate limiter

	// Per-phase verdict counters. The set of phases and verdicts is fixed in
	// code; no value here comes from a guest.
	pluginAcceptAllow atomic.Int64
	pluginAcceptDeny  atomic.Int64
	pluginAcceptError atomic.Int64
	pluginEventAllow  atomic.Int64
	pluginEventDeny   atomic.Int64
	pluginEventError  atomic.Int64
	pluginCloseOK     atomic.Int64
	pluginCloseError  atomic.Int64

	// budgetDenied is keyed by listener name (a configuration value, never
	// guest output) and is pruned to the current listener set on reload.
	budgetDenied sync.Map // map[string]*atomic.Int64

	reloads       atomic.Uint64 // successful configuration reloads
	configVersion atomic.Uint64 // version of the current configuration snapshot
}

// NewMetrics returns an empty Metrics with its uptime clock started.
func NewMetrics() *Metrics {
	m := &Metrics{startedAt: time.Now()}
	m.SetBuildVersion("dev")
	return m
}

// SetBuildVersion records the build version shown in wasmgate_build_info.
// It is optional: NewMetrics defaults to "dev", and a nil Metrics ignores it.
// The value is stored atomically so a late or repeated call is race-free.
func (m *Metrics) SetBuildVersion(version string) {
	if m == nil {
		return
	}
	if version == "" {
		version = "dev"
	}
	m.buildVersion.Store(&version)
}

// Accept records an accepted client connection.
func (m *Metrics) Accept() {
	if m == nil {
		return
	}
	m.accepted.Add(1)
	m.active.Add(1)
}

// Close records a finished connection handler. Every accepted connection is
// eventually closed (rejected ones too), so active returns to zero.
func (m *Metrics) Close() {
	if m == nil {
		return
	}
	m.closed.Add(1)
	m.active.Add(-1)
}

// RejectLimit records a connection refused because max_conns was reached.
func (m *Metrics) RejectLimit() {
	if m == nil {
		return
	}
	m.rejectedLimit.Add(1)
}

// RejectRate records a connection refused by the per-IP rate limiter.
func (m *Metrics) RejectRate() {
	if m == nil {
		return
	}
	m.rejectedRate.Add(1)
}

// RejectPlugin records a connection refused by a WASM plugin's on_accept or on_event hook.
func (m *Metrics) RejectPlugin() {
	if m == nil {
		return
	}
	m.rejectedPlugin.Add(1)
}

// PluginAcceptVerdict records the outcome of one on_accept call.
func (m *Metrics) PluginAcceptVerdict(v PluginVerdict) {
	if m == nil {
		return
	}
	switch v {
	case PluginAllow:
		m.pluginAcceptAllow.Add(1)
	case PluginDeny:
		m.pluginAcceptDeny.Add(1)
	case PluginError:
		m.pluginAcceptError.Add(1)
	}
}

// PluginEventVerdict records the outcome of one on_event call.
func (m *Metrics) PluginEventVerdict(v PluginVerdict) {
	if m == nil {
		return
	}
	switch v {
	case PluginAllow:
		m.pluginEventAllow.Add(1)
	case PluginDeny:
		m.pluginEventDeny.Add(1)
	case PluginError:
		m.pluginEventError.Add(1)
	}
}

// PluginCloseVerdict records one on_close or on_close_ex attempt. PluginAllow
// means the hook completed; any other value means it returned an error.
func (m *Metrics) PluginCloseVerdict(v PluginVerdict) {
	if m == nil {
		return
	}
	if v == PluginAllow {
		m.pluginCloseOK.Add(1)
		return
	}
	m.pluginCloseError.Add(1)
}

// BudgetDenied records one on_event call refused because the per-connection or
// per-listener guest time budget was exhausted. listener is a configured
// listener name; it never comes from a guest.
func (m *Metrics) BudgetDenied(listener string) {
	if m == nil || listener == "" {
		return
	}
	counter, ok := m.budgetDenied.Load(listener)
	if !ok {
		counter, _ = m.budgetDenied.LoadOrStore(listener, new(atomic.Int64))
	}
	counter.(*atomic.Int64).Add(1)
}

// LifetimeClose records one connection closed at its max_conn_lifetime.
func (m *Metrics) LifetimeClose() {
	if m == nil {
		return
	}
	m.lifetimeClosed.Add(1)
}

// RejectAccept records one socket refused by the global accept-rate limiter
// before a connection handler was started.
func (m *Metrics) RejectAccept() {
	if m == nil {
		return
	}
	m.acceptRejected.Add(1)
}

// RetainListeners drops budget-denial counters for listener names that are no
// longer configured. It bounds the label set of
// wasmgate_plugin_budget_denied_total across reloads. names is the current
// listener set.
func (m *Metrics) RetainListeners(names []string) {
	if m == nil {
		return
	}
	keep := make(map[string]struct{}, len(names))
	for _, name := range names {
		keep[name] = struct{}{}
	}
	m.budgetDenied.Range(func(key, _ any) bool {
		if _, ok := keep[key.(string)]; !ok {
			m.budgetDenied.Delete(key)
		}
		return true
	})
}

// PluginDiscard records a WASM instance that was destroyed after a trap or timeout.
func (m *Metrics) PluginDiscard() {
	if m == nil {
		return
	}
	m.pluginDiscarded.Add(1)
}

// HeaderIncomplete records one headers-mode request whose header block could
// not be read completely: timeout, EOF, size limit or HTTP/2 preface.
func (m *Metrics) HeaderIncomplete() {
	if m == nil {
		return
	}
	m.headerIncomplete.Add(1)
}

// DialFail records a failed dial to an upstream.
func (m *Metrics) DialFail() {
	if m == nil {
		return
	}
	m.dialFailed.Add(1)
}

// UpstreamRetry records a transparent dial retry onto another server in the pool.
func (m *Metrics) UpstreamRetry() {
	if m == nil {
		return
	}
	m.upstreamRetries.Add(1)
}

// AddBytes adds relayed bytes to the total. Called once per finished relay
// direction with that direction's io.Copy total, not per chunk.
func (m *Metrics) AddBytes(n int64) {
	if m == nil || n <= 0 {
		return
	}
	m.bytes.Add(n)
}

// SetVersion records the configuration version without counting a reload (used
// at startup).
func (m *Metrics) SetVersion(v uint64) {
	if m == nil {
		return
	}
	m.configVersion.Store(v)
}

// Reload records a successful configuration reload and its new version.
func (m *Metrics) Reload(v uint64) {
	if m == nil {
		return
	}
	m.reloads.Add(1)
	m.configVersion.Store(v)
}

// MetricsSnapshot is a consistent-ish read of every metric at one point in
// time ("consistent-ish": the counters are read one by one, so a concurrent
// update can land between reads — fine for reporting, never used for control
// flow).
type MetricsSnapshot struct {
	ConnectionsAccepted       int64
	ConnectionsClosed         int64
	ConnectionsActive         int64
	ConnectionsLimitRejected  int64
	ConnectionsRateRejected   int64
	ConnectionsPluginRejected int64
	ConnectionsLifetimeClosed int64
	ConnectionsAcceptRejected int64
	PluginInstancesDiscarded  int64
	HeaderIncomplete          int64
	UpstreamDialFailures      int64
	UpstreamRetries           int64
	RelayedBytes              int64
	PluginAcceptAllow         int64
	PluginAcceptDeny          int64
	PluginAcceptError         int64
	PluginEventAllow          int64
	PluginEventDeny           int64
	PluginEventError          int64
	PluginCloseOK             int64
	PluginCloseError          int64
	BudgetDenied              map[string]int64
	Reloads                   uint64
	ConfigVersion             uint64
	Uptime                    time.Duration
}

// Snapshot returns the current metric values. Zero value for a nil Metrics.
func (m *Metrics) Snapshot() MetricsSnapshot {
	if m == nil {
		return MetricsSnapshot{}
	}
	s := MetricsSnapshot{
		ConnectionsAccepted:       m.accepted.Load(),
		ConnectionsClosed:         m.closed.Load(),
		ConnectionsActive:         m.active.Load(),
		ConnectionsLimitRejected:  m.rejectedLimit.Load(),
		ConnectionsRateRejected:   m.rejectedRate.Load(),
		ConnectionsPluginRejected: m.rejectedPlugin.Load(),
		ConnectionsLifetimeClosed: m.lifetimeClosed.Load(),
		ConnectionsAcceptRejected: m.acceptRejected.Load(),
		PluginInstancesDiscarded:  m.pluginDiscarded.Load(),
		HeaderIncomplete:          m.headerIncomplete.Load(),
		UpstreamDialFailures:      m.dialFailed.Load(),
		UpstreamRetries:           m.upstreamRetries.Load(),
		RelayedBytes:              m.bytes.Load(),
		PluginAcceptAllow:         m.pluginAcceptAllow.Load(),
		PluginAcceptDeny:          m.pluginAcceptDeny.Load(),
		PluginAcceptError:         m.pluginAcceptError.Load(),
		PluginEventAllow:          m.pluginEventAllow.Load(),
		PluginEventDeny:           m.pluginEventDeny.Load(),
		PluginEventError:          m.pluginEventError.Load(),
		PluginCloseOK:             m.pluginCloseOK.Load(),
		PluginCloseError:          m.pluginCloseError.Load(),
		Reloads:                   m.reloads.Load(),
		ConfigVersion:             m.configVersion.Load(),
		Uptime:                    time.Since(m.startedAt),
	}
	m.budgetDenied.Range(func(key, value any) bool {
		if s.BudgetDenied == nil {
			s.BudgetDenied = make(map[string]int64)
		}
		s.BudgetDenied[key.(string)] = value.(*atomic.Int64).Load()
		return true
	})
	return s
}

// WritePrometheus renders the metrics in the Prometheus text exposition format
// (version 0.0.4), so any scraper or Grafana can consume the endpoint as-is.
// Cold path; allocates freely. A nil Metrics renders all zeros.
func (m *Metrics) WritePrometheus(w io.Writer, upstreams []UpstreamStat) {
	s := m.Snapshot()
	buildVersion := "dev"
	if m != nil {
		if stored := m.buildVersion.Load(); stored != nil && *stored != "" {
			buildVersion = *stored
		}
	}

	// The helpers take the value as `any` so counters (int64) and gauges built
	// from uint64 fields render without a narrowing conversion gosec would
	// flag; the values here cannot approach the overflow boundary.
	counter := func(name, help string, v any) {
		fmt.Fprintf(w, "# HELP %s %s\n# TYPE %s counter\n%s %v\n", name, help, name, name, v)
	}
	gauge := func(name, help string, v any) {
		fmt.Fprintf(w, "# HELP %s %s\n# TYPE %s gauge\n%s %v\n", name, help, name, name, v)
	}

	fmt.Fprintf(w, "# HELP wasmgate_build_info Build information.\n# TYPE wasmgate_build_info gauge\nwasmgate_build_info{version=\"%s\",go_version=\"%s\"} 1\n",
		escapeLabel(buildVersion), escapeLabel(runtime.Version()))
	counter("wasmgate_connections_accepted_total", "Client connections accepted.", s.ConnectionsAccepted)
	counter("wasmgate_connections_closed_total", "Connection handlers finished.", s.ConnectionsClosed)
	gauge("wasmgate_connections_active", "Connections currently being proxied.", s.ConnectionsActive)
	counter("wasmgate_connections_limit_rejected_total", "Connections refused because max_conns was reached.", s.ConnectionsLimitRejected)
	counter("wasmgate_connections_rate_rejected_total", "Connections refused by the per-IP rate or concurrency limiter.", s.ConnectionsRateRejected)
	counter("wasmgate_connections_plugin_rejected_total", "Connections refused by a WASM plugin hook.", s.ConnectionsPluginRejected)
	counter("wasmgate_connections_lifetime_closed_total", "Connections closed at max_conn_lifetime.", s.ConnectionsLifetimeClosed)
	counter("wasmgate_connections_accept_rejected_total", "Sockets refused by the global accept_rate limiter.", s.ConnectionsAcceptRejected)
	counter("wasmgate_plugin_instances_discarded_total", "WASM instances destroyed after a trap or timeout.", s.PluginInstancesDiscarded)
	counter("wasmgate_plugin_header_incomplete_total", "Headers-mode requests rejected before dial (incomplete, oversized or HTTP/2).", s.HeaderIncomplete)
	fmt.Fprintf(w, "# HELP wasmgate_plugin_verdicts_total Guest hook calls by phase and verdict.\n# TYPE wasmgate_plugin_verdicts_total counter\n")
	for _, line := range []struct {
		phase   string
		verdict string
		value   int64
	}{
		{"on_accept", "allow", s.PluginAcceptAllow},
		{"on_accept", "deny", s.PluginAcceptDeny},
		{"on_accept", "error", s.PluginAcceptError},
		{"on_event", "allow", s.PluginEventAllow},
		{"on_event", "deny", s.PluginEventDeny},
		{"on_event", "error", s.PluginEventError},
		{"on_close", "ok", s.PluginCloseOK},
		{"on_close", "error", s.PluginCloseError},
	} {
		fmt.Fprintf(w, "wasmgate_plugin_verdicts_total{phase=%q,verdict=%q} %d\n", line.phase, line.verdict, line.value)
	}
	if len(s.BudgetDenied) > 0 {
		names := make([]string, 0, len(s.BudgetDenied))
		for name := range s.BudgetDenied {
			names = append(names, name)
		}
		sort.Strings(names)
		fmt.Fprintf(w, "# HELP wasmgate_plugin_budget_denied_total on_event calls refused because the guest time budget was exhausted.\n# TYPE wasmgate_plugin_budget_denied_total counter\n")
		for _, name := range names {
			fmt.Fprintf(w, "wasmgate_plugin_budget_denied_total{listener=\"%s\"} %d\n", escapeLabel(name), s.BudgetDenied[name])
		}
	}
	counter("wasmgate_upstream_dial_failures_total", "Upstream dials that failed.", s.UpstreamDialFailures)
	counter("wasmgate_upstream_retries_total", "Transparent upstream dial retries across pool servers.", s.UpstreamRetries)
	counter("wasmgate_relayed_bytes_total", "Bytes relayed in both directions.", s.RelayedBytes)
	counter("wasmgate_reloads_total", "Successful configuration reloads.", s.Reloads)
	gauge("wasmgate_config_version", "Version of the current configuration snapshot.", s.ConfigVersion)
	fmt.Fprintf(w, "# HELP wasmgate_uptime_seconds %s\n# TYPE wasmgate_uptime_seconds gauge\nwasmgate_uptime_seconds %.3f\n", "Seconds since process start.", s.Uptime.Seconds())

	if len(upstreams) > 0 {
		fmt.Fprintf(w, "# HELP wasmgate_upstream_active %s\n# TYPE wasmgate_upstream_active gauge\n", "In-flight connections per upstream server.")
		for _, u := range upstreams {
			fmt.Fprintf(w, "wasmgate_upstream_active{server=\"%s\"} %d\n", escapeLabel(u.Server), u.Active)
		}
		fmt.Fprintf(w, "# HELP wasmgate_upstream_healthy %s\n# TYPE wasmgate_upstream_healthy gauge\n", "Upstream health status (1 = healthy, 0 = unhealthy/circuit-open).")
		for _, u := range upstreams {
			h := 0
			if u.Healthy {
				h = 1
			}
			fmt.Fprintf(w, "wasmgate_upstream_healthy{server=\"%s\"} %d\n", escapeLabel(u.Server), h)
		}
	}

	// A minimal set of runtime gauges — enough to spot goroutine leaks and
	// memory growth from a dashboard without a full client_golang dependency.
	// ReadMemStats stops the world briefly; acceptable at scrape cadence.
	var ms runtime.MemStats
	runtime.ReadMemStats(&ms)
	gauge("go_goroutines", "Number of goroutines.", int64(runtime.NumGoroutine()))
	gauge("go_mem_heap_alloc_bytes", "Bytes of allocated heap objects.", ms.HeapAlloc)
}

// escapeLabel makes s safe inside a Prometheus label value: only the quote,
// backslash and newline characters need escaping in the text format.
func escapeLabel(s string) string {
	r := make([]byte, 0, len(s))
	for i := 0; i < len(s); i++ {
		switch s[i] {
		case '"', '\\':
			r = append(r, '\\', s[i])
		case '\n':
			r = append(r, '\\', 'n')
		default:
			r = append(r, s[i])
		}
	}
	return string(r)
}
