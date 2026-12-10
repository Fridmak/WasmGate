package config

import (
	"errors"
	"fmt"
	"net"
	"time"

	"wasmgate/internal/plugin/abi4/plan"
)

// Listener defaults, applied by Validate when the field keeps its zero value.
const (
	// DefaultDialTimeout is the upstream dial timeout used when a listener
	// omits dial_timeout.
	DefaultDialTimeout = 5 * time.Second

	// DefaultIdleTimeout is the connection idle timeout used when a listener
	// omits idle_timeout.
	//
	// NOTE: an idle timeout is enforced on a buffered copy path, which disables
	// the zero-copy splice(2) fast path. Keep the default at 0 (disabled) to
	// preserve zero-copy by default; set idle_timeout explicitly in production
	// to reap half-open connections.
	DefaultIdleTimeout = 0 * time.Second

	// DefaultTLSHandshakeTimeout bounds the TLS handshake when tls is enabled.
	// It costs one deadline on the accepted socket and does not affect plain TCP.
	DefaultTLSHandshakeTimeout = 10 * time.Second

	// DefaultMaxHeaderBytes bounds the HTTP/1 request header block inspected by
	// data_mode: headers. The underlying peek buffer is 5 + 16 KiB, so a larger
	// block cannot be replayed without a different buffer policy.
	DefaultMaxHeaderBytes = 16 * 1024

	// MaxHeaderBytesLimit is the hard ceiling imposed by the peek buffer.
	MaxHeaderBytesLimit = 5 + 16*1024

	// DefaultInspectTimeout bounds all reads that make up one header block.
	// It is a total deadline, not a per-read deadline.
	DefaultInspectTimeout = 3 * time.Second

	// DefaultMaxBodyBytes bounds a Content-Length body inspected through
	// body_policy. It prevents a declared length from parking a connection
	// indefinitely and caps the memory/work attributable to one exchange.
	DefaultMaxBodyBytes int64 = 1 << 20

	// DefaultMaxBufferedBody bounds one whole buffered message body when
	// body_mode is buffered and the key is omitted. It is deliberately small:
	// a buffered listener trades request latency and memory for a complete
	// rewrite, so the mode is opt-in per listener.
	DefaultMaxBufferedBody int64 = 32 * 1024

	// DefaultMaxMemoryPages mirrors the engine's default linear-memory cap. It
	// is repeated here because config validation is pure data and must be able
	// to reject a buffered window that cannot fit the guest.
	DefaultMaxMemoryPages = 17

	// pageSize is the Wasm linear-memory page size.
	pageSize = 64 * 1024

	// DefaultMaxInstances bounds concurrent ABI v4 guest instances per plugin.
	DefaultMaxInstances = 64

	// MaxOverlapBytes is the hard ceiling of the cross-unit overlap window. It
	// matches the ABI section 7 bound.
	MaxOverlapBytes = plan.MaxOverlap

	// MaxHoldbackBytes is the hard ceiling of holdback_bytes. It is the kernel
	// withholding limit for framed identity bodies, not an ABI capability.
	MaxHoldbackBytes = plan.MaxHoldback

	// MaxInstancesLimit is a configuration sanity ceiling. Each active
	// instance may reserve max_memory_pages of linear memory, so allowing an
	// unbounded value would recreate the exhaustion problem this limit exists
	// to prevent.
	MaxInstancesLimit = 1024
)

const (
	// DataModeOnce inspects the first client chunk before dialing. It is ABI v4
	// and may use route_pools.
	DataModeOnce = "once"
	// DataModeHeaders inspects one complete HTTP/1 request header block before
	// dialing. It is ABI v4 and may use route_pools.
	DataModeHeaders = "headers"
	// DataModeHTTP inspects every HTTP/1 message of a keep-alive connection.
	// It is ABI v4, frames both bodies and may use route_pools only with
	// head_policy: first.
	DataModeHTTP = "http"
	// DataModeStream inspects every chunk in both directions. It is ABI v4,
	// disables splice(2) and cannot route.
	DataModeStream = "stream"
	// BodyPolicyRequest inspects a Content-Length request body after headers.
	BodyPolicyRequest = "request"
	// BodyPolicyResponse inspects response headers and a Content-Length response body.
	BodyPolicyResponse = "response"
	// BodyPolicyBoth inspects both Content-Length request and response bodies.
	BodyPolicyBoth = "both"
	// MutationPolicyNone rejects every body replacement (the default).
	MutationPolicyNone = "none"
	// MutationPolicyReplace allows same-length replacements in inspected body events.
	MutationPolicyReplace = "replace"
	// MutationPolicyRedact allows a guest to name fresh body ranges that the
	// kernel masks in place. The body length is preserved.
	MutationPolicyRedact = "redact"
	// HeadPolicyFirst inspects only the first request head (default).
	HeadPolicyFirst = "first"
	// HeadPolicyEach inspects every request head of a keep-alive connection.
	HeadPolicyEach = "each"
	// StateScopeMessage resets a direction's state at each message (default).
	StateScopeMessage = "message"
	// StateScopeConnection keeps state until the connection closes.
	StateScopeConnection = "connection"
	// StateModelEnvelope carries state in the ABI envelope (default).
	StateModelEnvelope = "envelope"
	// StateModelPinned keeps one guest instance and its memory per connection.
	StateModelPinned = "pinned"
	// BodyModeFramed streams bounded body units and forwards each one after
	// its own verdict (default).
	BodyModeFramed = "framed"
	// BodyModeBuffered accumulates one whole message body and dispatches one
	// body event before forwarding anything.
	BodyModeBuffered = "buffered"
	// ALPNH2 is the HTTP/2 over TLS application protocol identifier. It is
	// valid only on listeners that do not inspect HTTP/1.
	ALPNH2 = "h2"
	// ALPNHTTP1 is the HTTP/1.1 application protocol identifier.
	ALPNHTTP1 = "http/1.1"
	// ChunkedReject refuses Transfer-Encoding: chunked (the default).
	ChunkedReject = "reject"
	// ChunkedDecode accepts chunked bodies and inspects their decoded payload.
	ChunkedDecode = "decode"
	// SSEBody treats a text/event-stream body as ordinary body bytes (the
	// default).
	SSEBody = "body"
	// SSEEvents dispatches one phase-6 event per text/event-stream event.
	SSEEvents = "events"
)

// ListenerConfig describes a single front-facing TCP listener.
type ListenerConfig struct {
	Name         string        `yaml:"name"`          // unique name (used for logs and lookup)
	Addr         string        `yaml:"addr"`          // listen address, e.g. "127.0.0.1:8080"
	UpstreamPool string        `yaml:"upstream_pool"` // name of the target pool in Config.Pools
	MaxConns     int           `yaml:"max_conns"`     // max concurrent connections; 0 = unlimited
	DialTimeout  time.Duration `yaml:"dial_timeout"`  // upstream dial timeout (default 5s)
	IdleTimeout  time.Duration `yaml:"idle_timeout"`  // connection idle timeout; 0 disables (default 0)
	// MaxConnLifetime closes an established connection after this duration.
	// The timer starts after on_accept allows the connection; 0 = unlimited
	// (default). Closing uses the same context path as shutdown, so the
	// relay's splice fast path is not changed.
	MaxConnLifetime time.Duration     `yaml:"max_conn_lifetime"`
	RateLimit       RateLimit         `yaml:"rate_limit"` // per-IP connection rate; max 0 disables
	Plugin          PluginConfig      `yaml:"plugin"`     // optional WASM plugin sandbox for this listener
	SNIRoutes       map[string]string `yaml:"sni_routes"` // optional TLS SNI host (exact or "*.domain") -> pool name
	TLS             TLSConfig         `yaml:"tls"`        // optional TLS termination for this listener
}

// TLSConfig configures optional TLS termination on a listener. When CertFile
// and KeyFile are empty, the listener operates in raw TCP / TLS passthrough mode.
type TLSConfig struct {
	CertFile         string        `yaml:"cert_file"`         // path to PEM certificate chain
	KeyFile          string        `yaml:"key_file"`          // path to PEM private key
	MinVersion       string        `yaml:"min_version"`       // "1.2" (default) or "1.3"
	HandshakeTimeout time.Duration `yaml:"handshake_timeout"` // TLS handshake deadline (default 10s)
	// ALPN lists the application protocols advertised during the handshake in
	// order of preference. Accepted values are "h2" and "http/1.1"; an empty
	// list leaves NextProtos unset, so the ServerHello carries no ALPN
	// extension. "h2" is refused with the HTTP/1 inspection modes headers and
	// http.
	ALPN    []string `yaml:"alpn"`
	CertPEM []byte   `yaml:"-"` // inline PEM cert for programmatic/test use
	KeyPEM  []byte   `yaml:"-"` // inline PEM key for programmatic/test use
}

// Enabled reports whether TLS termination is configured.
func (t TLSConfig) Enabled() bool {
	return t.CertFile != "" || t.KeyFile != "" || len(t.CertPEM) > 0 || len(t.KeyPEM) > 0
}

// PluginConfig configures an optional WebAssembly plugin attached to a listener.
type PluginConfig struct {
	Path           string        `yaml:"path"`             // path to .wasm binary; empty = disabled
	MaxMemoryPages uint32        `yaml:"max_memory_pages"` // cap in 64 KiB pages (0 = default 17 pages = 1.06 MiB)
	MaxInstances   int           `yaml:"max_instances"`    // max concurrent guest instances per listener (0 = default 64)
	Timeout        time.Duration `yaml:"timeout"`          // per-hook timeout; 0 = safe 1s default
	DataMode       string        `yaml:"data_mode"`        // "once" (first packet, splice), "headers" (one HTTP/1 request head, splice) or "http" (every message of a keep-alive connection); all are ABI v4
	BodyPolicy     string        `yaml:"body_policy"`      // "request", "response" or "both"; requires data_mode headers or http
	MaxBodyBytes   int64         `yaml:"max_body_bytes"`   // max Content-Length body inspected by body_policy, per message in http mode (0 = default 1 MiB)
	MutationPolicy string        `yaml:"mutation_policy"`  // "none" (default), "replace" or "redact"; replace and redact require body_policy
	MaxHeaderBytes int           `yaml:"max_header_bytes"` // max bytes per HTTP head (default 16 KiB, max 16389)
	InspectTimeout time.Duration `yaml:"inspect_timeout"`  // headers/http: total deadline for one header block (default 3s)
	RoutePools     []string      `yaml:"route_pools"`      // optional pools selectable by on_event return value (2 -> index 0, 3 -> index 1, ...)
	// HeadPolicy selects how many request heads of one connection are
	// inspected: "first" (default) or "each". http only.
	HeadPolicy string `yaml:"head_policy"`
	// StateScope selects the state lifetime: "message" (default) or
	// "connection". http only.
	StateScope string `yaml:"state_scope"`
	// StateModel selects state ownership: "envelope" (default) or "pinned".
	// Pinned requires state_scope: connection. http only.
	StateModel string `yaml:"state_model"`
	// BodyMode selects how inspected bodies are delivered: "framed" (default)
	// streams bounded units; "buffered" holds the whole message and allows a
	// complete replacement. Buffered requires body_policy.
	BodyMode string `yaml:"body_mode"`
	// MaxBufferedBody bounds one whole buffered message body in bytes. It is
	// valid only with body_mode buffered and defaults to 32 KiB.
	MaxBufferedBody int64 `yaml:"max_buffered_body"`
	// OverlapBytes retains this many already-forwarded body bytes and prepends
	// them to the next body event, so a guest can match a pattern across a unit
	// boundary. 0 disables it; the maximum is 64. It requires body_policy and
	// is refused with body_mode buffered.
	OverlapBytes int `yaml:"overlap_bytes"`
	// HoldbackBytes withholds this many trailing bytes of every framed identity
	// unit from the peer until the next unit is read and the guest has decided.
	// 0 disables it; the range is 0..256. It requires body_policy,
	// head_policy each, a framed body, and a masking or detection mechanism:
	// mutation_policy redact or overlap_bytes > 0.
	HoldbackBytes int `yaml:"holdback_bytes"`
	// Chunked selects chunked body handling: "reject" (default) or "decode".
	// decode accepts Transfer-Encoding: chunked and inspects the decoded
	// payload while forwarding the original wire bytes. http only.
	Chunked string `yaml:"chunked"`
	// HeaderOps permits a guest to return OUT section 10 mask and drop
	// operations on request and response heads. It requires data_mode http and
	// head_policy each; the one-head compatibility path has no per-message
	// rebuild. The kernel refuses mask and drop of the framing and hop-by-hop
	// names. false (the default) disables the section.
	HeaderOps bool `yaml:"header_ops"`
	// SSE selects text/event-stream handling: "body" (default) or "events".
	// events dispatches one phase 6 event per event and requires a guest with
	// CapSSEEvents. http only; excludes body_mode buffered and
	// mutation_policy replace or redact.
	SSE string `yaml:"sse"`
	// HookBudgetPerConn bounds the total guest execution time of all hook
	// calls on one connection. It is required and must be positive for every
	// listener with a plugin; there is no default.
	HookBudgetPerConn time.Duration `yaml:"hook_budget_per_conn"`
	// HookBudgetPerSecond bounds guest execution time for the listener as a
	// token bucket refilled at this rate. 0 disables the listener budget.
	HookBudgetPerSecond time.Duration `yaml:"hook_budget_per_second"`
	Wasm                []byte        `yaml:"-"` // inline .wasm bytes for programmatic/test use
}

// Enabled reports whether a WASM plugin is configured.
func (p PluginConfig) Enabled() bool {
	return p.Path != "" || len(p.Wasm) > 0
}

// RateLimit caps how many new connections a client IP (and optionally its /24
// or /64 subnet) may open within a sliding window, with an optional CIDR
// allow-list and exponential-backoff ban. Setting both Max and SubnetMax to 0
// disables the limiter; Window defaults to 1s when enabled.
type RateLimit struct {
	Max         int           `yaml:"max"`          // connections per IP per window; 0 = disabled
	SubnetMax   int           `yaml:"subnet_max"`   // connections per subnet per window; 0 = disabled
	Window      time.Duration `yaml:"window"`       // sliding window length (default 1s)
	BanDuration time.Duration `yaml:"ban_duration"` // base ban TTL on violation (exponentially backed off up to 16x); 0 = no ban
	AllowCIDRs  []string      `yaml:"allow_cidrs"`  // CIDRs bypassed before counting

	// Concurrent connection limits, independent of the sliding window. 0 means
	// "no per-IP/subnet concurrent limit"; the global listener max_conns still
	// applies. These counters survive reloads and window changes.
	MaxConcurrent       int `yaml:"max_concurrent"`        // concurrent connections per IP; 0 = disabled
	SubnetMaxConcurrent int `yaml:"subnet_max_concurrent"` // concurrent connections per subnet; 0 = disabled

	// IPv6 aggregation prefixes in bits. Host prefix defaults to 64 (a typical
	// provider allocation), subnet prefix to 56. IPv4 always uses the exact
	// address for hosts and /24 for subnets.
	IPv6HostPrefix   int `yaml:"ipv6_host_prefix"`   // 1..128; default 64
	IPv6SubnetPrefix int `yaml:"ipv6_subnet_prefix"` // 1..128; default 56
}

// MinRateWindow is the shortest accepted rate-limit window. The limiter splits
// the window into ten slots, so anything shorter than this would give slots
// finer than the clock resolution a counter can reliably use.
const MinRateWindow = 10 * time.Millisecond

// Validate fills in the timeouts a listener may omit and rejects invalid values
// in place. It inspects one listener in isolation: pool references and
// uniqueness across listeners are enforced by Config.Validate.
func (l *ListenerConfig) Validate() error {
	switch {
	case l.Name == "":
		return errors.New("name is required")
	case l.Addr == "":
		return errors.New("addr is required")
	case l.UpstreamPool == "":
		return errors.New("upstream_pool is required")
	}
	if err := validateAddr(l.Addr, false); err != nil {
		return err
	}
	if l.DialTimeout == 0 {
		l.DialTimeout = DefaultDialTimeout
	} else if l.DialTimeout < 0 {
		return errors.New("dial_timeout cannot be negative")
	}
	if l.IdleTimeout == 0 {
		l.IdleTimeout = DefaultIdleTimeout
	} else if l.IdleTimeout < 0 {
		return errors.New("idle_timeout cannot be negative")
	}
	if l.MaxConnLifetime < 0 {
		return errors.New("max_conn_lifetime cannot be negative")
	}
	if l.MaxConns < 0 {
		return errors.New("max_conns cannot be negative")
	}
	if l.RateLimit.Max < 0 {
		return errors.New("rate_limit.max cannot be negative")
	}
	if l.RateLimit.SubnetMax < 0 {
		return errors.New("rate_limit.subnet_max cannot be negative")
	}
	if l.RateLimit.MaxConcurrent < 0 {
		return errors.New("rate_limit.max_concurrent cannot be negative")
	}
	if l.RateLimit.SubnetMaxConcurrent < 0 {
		return errors.New("rate_limit.subnet_max_concurrent cannot be negative")
	}
	if l.RateLimit.BanDuration < 0 {
		return errors.New("rate_limit.ban_duration cannot be negative")
	}
	if l.RateLimit.IPv6HostPrefix < 0 || l.RateLimit.IPv6HostPrefix > 128 {
		return errors.New("rate_limit.ipv6_host_prefix must be between 1 and 128")
	}
	if l.RateLimit.IPv6SubnetPrefix < 0 || l.RateLimit.IPv6SubnetPrefix > 128 {
		return errors.New("rate_limit.ipv6_subnet_prefix must be between 1 and 128")
	}
	if l.RateLimit.Enabled() {
		if l.RateLimit.IPv6HostPrefix == 0 {
			l.RateLimit.IPv6HostPrefix = 64
		}
		if l.RateLimit.IPv6SubnetPrefix == 0 {
			l.RateLimit.IPv6SubnetPrefix = 56
		}
		if l.RateLimit.IPv6HostPrefix < l.RateLimit.IPv6SubnetPrefix {
			return errors.New("rate_limit.ipv6_host_prefix must be >= ipv6_subnet_prefix")
		}
	}
	for _, cidr := range l.RateLimit.AllowCIDRs {
		if _, _, err := net.ParseCIDR(cidr); err != nil {
			return fmt.Errorf("rate_limit.allow_cidrs: invalid CIDR %q: %w", cidr, err)
		}
	}
	if l.RateLimit.WindowEnabled() {
		if l.RateLimit.Window == 0 {
			l.RateLimit.Window = time.Second
		}
		if l.RateLimit.Window < MinRateWindow {
			return fmt.Errorf("rate_limit.window must be at least %s", MinRateWindow)
		}
	}
	if l.Plugin.Timeout < 0 {
		return errors.New("plugin.timeout cannot be negative")
	}
	if l.Plugin.HookBudgetPerConn < 0 {
		return errors.New("plugin.hook_budget_per_conn cannot be negative")
	}
	if l.Plugin.HookBudgetPerSecond < 0 {
		return errors.New("plugin.hook_budget_per_second cannot be negative")
	}
	if l.Plugin.Enabled() && l.Plugin.HookBudgetPerConn <= 0 {
		return errors.New("plugin.hook_budget_per_conn is required and must be greater than zero for every listener with a plugin")
	}
	if l.Plugin.MaxMemoryPages > 65536 {
		return errors.New("plugin.max_memory_pages cannot exceed 65536")
	}
	if l.Plugin.MaxInstances < 0 {
		return errors.New("plugin.max_instances cannot be negative")
	}
	if l.Plugin.MaxInstances > MaxInstancesLimit {
		return fmt.Errorf("plugin.max_instances cannot exceed %d", MaxInstancesLimit)
	}
	if l.Plugin.MaxInstances == 0 {
		l.Plugin.MaxInstances = DefaultMaxInstances
	}
	if l.Plugin.MaxBodyBytes < 0 {
		return errors.New("plugin.max_body_bytes cannot be negative")
	}
	if l.Plugin.MaxBodyBytes == 0 {
		l.Plugin.MaxBodyBytes = DefaultMaxBodyBytes
	}
	if l.Plugin.HeadPolicy != "" && l.Plugin.DataMode != DataModeHTTP {
		return errors.New("plugin.head_policy requires plugin.data_mode http")
	}
	if l.Plugin.StateScope != "" && l.Plugin.DataMode != DataModeHTTP {
		return errors.New("plugin.state_scope requires plugin.data_mode http")
	}
	if l.Plugin.StateModel != "" && l.Plugin.DataMode != DataModeHTTP {
		return errors.New("plugin.state_model requires plugin.data_mode http")
	}
	switch l.Plugin.DataMode {
	case "", DataModeOnce, DataModeStream:
	case DataModeHeaders, DataModeHTTP:
		if !l.Plugin.Enabled() {
			return fmt.Errorf("plugin.data_mode %s requires a plugin", l.Plugin.DataMode)
		}
		if l.Plugin.Timeout <= 0 {
			return fmt.Errorf("plugin.timeout must be greater than zero when plugin.data_mode is %s", l.Plugin.DataMode)
		}
		if len(l.SNIRoutes) > 0 && !l.TLS.Enabled() {
			return fmt.Errorf("plugin.data_mode %s cannot inspect TLS passthrough traffic; remove sni_routes or enable TLS termination", l.Plugin.DataMode)
		}
		if l.Plugin.DataMode == DataModeHTTP {
			switch l.Plugin.HeadPolicy {
			case "":
				l.Plugin.HeadPolicy = HeadPolicyFirst
			case HeadPolicyFirst, HeadPolicyEach:
			default:
				return fmt.Errorf("unknown plugin.head_policy %q (want first or each)", l.Plugin.HeadPolicy)
			}
			switch l.Plugin.StateScope {
			case "":
				l.Plugin.StateScope = StateScopeMessage
			case StateScopeMessage, StateScopeConnection:
			default:
				return fmt.Errorf("unknown plugin.state_scope %q (want message or connection)", l.Plugin.StateScope)
			}
			switch l.Plugin.StateModel {
			case "":
				l.Plugin.StateModel = StateModelEnvelope
			case StateModelEnvelope, StateModelPinned:
			default:
				return fmt.Errorf("unknown plugin.state_model %q (want envelope or pinned)", l.Plugin.StateModel)
			}
			if l.Plugin.StateModel == StateModelPinned && l.Plugin.StateScope != StateScopeConnection {
				return errors.New("plugin.state_model pinned requires plugin.state_scope connection: guest memory cannot be reset per message")
			}
		}
	default:
		return fmt.Errorf("unknown plugin.data_mode %q (want once, headers, stream or http)", l.Plugin.DataMode)
	}
	if len(l.Plugin.RoutePools) > 0 {
		switch l.Plugin.DataMode {
		case DataModeOnce, DataModeHeaders:
		case DataModeHTTP:
			if l.Plugin.HeadPolicy == HeadPolicyEach {
				return errors.New("plugin.route_pools cannot be combined with head_policy each: per-message routing is not supported")
			}
		default:
			return errors.New("plugin.route_pools requires data_mode once, headers or http with head_policy first")
		}
	}
	if l.Plugin.HeaderOps {
		if l.Plugin.DataMode != DataModeHTTP {
			return errors.New("plugin.header_ops requires plugin.data_mode http")
		}
		if l.Plugin.HeadPolicy != HeadPolicyEach {
			return errors.New("plugin.header_ops requires plugin.head_policy each: the one-head path has no per-message rebuild")
		}
	}
	switch l.Plugin.BodyPolicy {
	case "":
	case BodyPolicyRequest, BodyPolicyResponse, BodyPolicyBoth:
		if l.Plugin.DataMode != DataModeHeaders && l.Plugin.DataMode != DataModeHTTP {
			return errors.New("plugin.body_policy requires plugin.data_mode headers or http")
		}
	default:
		return fmt.Errorf("unknown plugin.body_policy %q (want request, response or both)", l.Plugin.BodyPolicy)
	}
	switch l.Plugin.MutationPolicy {
	case "", MutationPolicyNone:
	case MutationPolicyReplace:
		if l.Plugin.BodyPolicy == "" {
			return errors.New("plugin.mutation_policy replace requires plugin.body_policy")
		}
	case MutationPolicyRedact:
		if l.Plugin.BodyPolicy == "" {
			return errors.New("plugin.mutation_policy redact requires plugin.body_policy")
		}
	default:
		return fmt.Errorf("unknown plugin.mutation_policy %q (want none, replace or redact)", l.Plugin.MutationPolicy)
	}
	switch l.Plugin.BodyMode {
	case "":
		l.Plugin.BodyMode = BodyModeFramed
	case BodyModeFramed, BodyModeBuffered:
	default:
		return fmt.Errorf("unknown plugin.body_mode %q (want framed or buffered)", l.Plugin.BodyMode)
	}
	if l.Plugin.MaxBufferedBody < 0 {
		return errors.New("plugin.max_buffered_body cannot be negative")
	}
	if l.Plugin.BodyMode != BodyModeBuffered {
		if l.Plugin.MaxBufferedBody != 0 {
			return errors.New("plugin.max_buffered_body requires plugin.body_mode buffered")
		}
	} else {
		// One body mechanism per listener: buffered replaces framed streaming,
		// chunked decoding, overlap detection, holdback and SSE events. The
		// three keys that exist are refused here.
		if l.Plugin.BodyPolicy == "" {
			return errors.New("plugin.body_mode buffered requires plugin.body_policy")
		}
		if l.Plugin.MutationPolicy == MutationPolicyReplace {
			return errors.New("plugin.body_mode buffered cannot be combined with plugin.mutation_policy replace")
		}
		if l.Plugin.Chunked == ChunkedDecode {
			return errors.New("plugin.body_mode buffered cannot be combined with plugin.chunked decode")
		}
		if l.Plugin.SSE == SSEEvents {
			return errors.New("plugin.body_mode buffered cannot be combined with plugin.sse events")
		}
		if l.Plugin.MaxBufferedBody == 0 {
			l.Plugin.MaxBufferedBody = DefaultMaxBufferedBody
		}
		pages := l.Plugin.MaxMemoryPages
		if pages == 0 {
			pages = DefaultMaxMemoryPages
		}
		// Both windows hold one complete envelope: the IN window carries the
		// body and the default state slot, the OUT window returns a replacement.
		inCap, outCap := plan.BufferedWindow(l.Plugin.MaxBufferedBody)
		need := int64(inCap) + int64(outCap)
		available := int64(pages) * pageSize
		if need > available {
			return fmt.Errorf("plugin.max_buffered_body %d does not fit plugin.max_memory_pages %d: buffered IN+OUT windows need %d bytes but the guest is limited to %d",
				l.Plugin.MaxBufferedBody, pages, need, available)
		}
	}
	if l.Plugin.OverlapBytes < 0 || l.Plugin.OverlapBytes > MaxOverlapBytes {
		return fmt.Errorf("plugin.overlap_bytes must be between 0 and %d", MaxOverlapBytes)
	}
	if l.Plugin.OverlapBytes > 0 {
		if l.Plugin.BodyPolicy == "" {
			return errors.New("plugin.overlap_bytes requires plugin.body_policy")
		}
		if l.Plugin.BodyMode == BodyModeBuffered {
			return errors.New("plugin.overlap_bytes cannot be combined with plugin.body_mode buffered")
		}
	}
	switch l.Plugin.Chunked {
	case "":
		l.Plugin.Chunked = ChunkedReject
	case ChunkedReject:
	case ChunkedDecode:
		if l.Plugin.DataMode != DataModeHTTP {
			return errors.New("plugin.chunked decode requires plugin.data_mode http")
		}
	default:
		return fmt.Errorf("unknown plugin.chunked %q (want reject or decode)", l.Plugin.Chunked)
	}
	switch l.Plugin.SSE {
	case "":
		l.Plugin.SSE = SSEBody
	case SSEBody:
	case SSEEvents:
		if l.Plugin.DataMode != DataModeHTTP {
			return errors.New("plugin.sse events requires plugin.data_mode http")
		}
		if l.Plugin.MutationPolicy == MutationPolicyReplace {
			return errors.New("plugin.sse events cannot be combined with plugin.mutation_policy replace")
		}
		if l.Plugin.MutationPolicy == MutationPolicyRedact {
			return errors.New("plugin.sse events cannot be combined with plugin.mutation_policy redact: spans cover fresh body bytes, not event units")
		}
	default:
		return fmt.Errorf("unknown plugin.sse %q (want body or events)", l.Plugin.SSE)
	}
	if l.Plugin.HoldbackBytes < 0 || l.Plugin.HoldbackBytes > MaxHoldbackBytes {
		return fmt.Errorf("plugin.holdback_bytes must be between 0 and %d", MaxHoldbackBytes)
	}
	if l.Plugin.HoldbackBytes > 0 {
		// Holdback is a framed identity mechanism: it needs a body to withhold,
		// one head per message to release the tail, and a guest that can either
		// mask a match (redact) or at least detect one (overlap).
		if l.Plugin.BodyPolicy == "" {
			return errors.New("plugin.holdback_bytes requires plugin.body_policy")
		}
		if l.Plugin.HeadPolicy != HeadPolicyEach {
			return errors.New("plugin.holdback_bytes requires plugin.head_policy each")
		}
		if l.Plugin.BodyMode == BodyModeBuffered {
			return errors.New("plugin.holdback_bytes cannot be combined with plugin.body_mode buffered")
		}
		if l.Plugin.Chunked == ChunkedDecode {
			return errors.New("plugin.holdback_bytes cannot be combined with plugin.chunked decode")
		}
		if l.Plugin.SSE == SSEEvents {
			return errors.New("plugin.holdback_bytes cannot be combined with plugin.sse events")
		}
		if l.Plugin.MutationPolicy != MutationPolicyRedact && l.Plugin.OverlapBytes <= 0 {
			return errors.New("plugin.holdback_bytes requires plugin.mutation_policy redact or plugin.overlap_bytes > 0: holdback without masking or detection has no effect")
		}
	}
	if l.Plugin.MaxHeaderBytes == 0 {
		l.Plugin.MaxHeaderBytes = DefaultMaxHeaderBytes
	}
	if l.Plugin.MaxHeaderBytes < 1 || l.Plugin.MaxHeaderBytes > MaxHeaderBytesLimit {
		return fmt.Errorf("plugin.max_header_bytes must be between 1 and %d", MaxHeaderBytesLimit)
	}
	if l.Plugin.InspectTimeout == 0 {
		l.Plugin.InspectTimeout = DefaultInspectTimeout
	}
	if l.Plugin.InspectTimeout < 0 {
		return errors.New("plugin.inspect_timeout cannot be negative")
	}
	if len(l.TLS.ALPN) > 0 {
		seen := make(map[string]struct{}, len(l.TLS.ALPN))
		for _, proto := range l.TLS.ALPN {
			switch proto {
			case ALPNH2, ALPNHTTP1:
			default:
				return fmt.Errorf("unknown tls.alpn %q (want h2 or http/1.1)", proto)
			}
			if _, dup := seen[proto]; dup {
				return fmt.Errorf("duplicate tls.alpn %q", proto)
			}
			seen[proto] = struct{}{}
			if proto == ALPNH2 && (l.Plugin.DataMode == DataModeHeaders || l.Plugin.DataMode == DataModeHTTP) {
				return fmt.Errorf("tls.alpn h2 cannot be combined with plugin.data_mode %s: HTTP/1 inspection cannot parse HTTP/2", l.Plugin.DataMode)
			}
		}
	}
	if l.TLS.Enabled() {
		hasFiles := l.TLS.CertFile != "" && l.TLS.KeyFile != ""
		hasInline := len(l.TLS.CertPEM) > 0 && len(l.TLS.KeyPEM) > 0
		if !hasFiles && !hasInline {
			return errors.New("tls requires both cert_file and key_file")
		}
		switch l.TLS.MinVersion {
		case "", "1.2", "1.3":
		default:
			return fmt.Errorf("unknown tls.min_version %q (want 1.2 or 1.3)", l.TLS.MinVersion)
		}
		if l.TLS.HandshakeTimeout == 0 {
			l.TLS.HandshakeTimeout = DefaultTLSHandshakeTimeout
		} else if l.TLS.HandshakeTimeout < 0 {
			return errors.New("tls.handshake_timeout cannot be negative")
		}
	}
	return nil
}

// WindowEnabled reports whether a sliding-window limit is configured.
func (r RateLimit) WindowEnabled() bool {
	return r.Max > 0 || r.SubnetMax > 0
}

// ConcurrencyEnabled reports whether a concurrent-connection limit is configured.
func (r RateLimit) ConcurrencyEnabled() bool {
	return r.MaxConcurrent > 0 || r.SubnetMaxConcurrent > 0
}

// Enabled reports whether any rate or concurrency limit is active.
func (r RateLimit) Enabled() bool {
	return r.WindowEnabled() || r.ConcurrencyEnabled()
}
