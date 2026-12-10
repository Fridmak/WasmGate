package runtime

import (
	"bytes"
	"context"
	"crypto/sha256"
	"errors"
	"fmt"
	"os"
	"slices"
	"sync"

	"wasmgate/internal/config"
	abi4 "wasmgate/internal/plugin/abi4/engine"
	"wasmgate/internal/proxy/backend"
	"wasmgate/internal/proxy/budget"
	"wasmgate/internal/proxy/session"
	"wasmgate/internal/ratelimit"
)

// This file holds runtime state that must OUTLIVE a configuration snapshot.
//
// Why it exists: a Snapshot is rebuilt from scratch on every reload. Anything
// whose value depends on history — how many connections a listener is currently
// serving, how many a backend is currently serving — must not live inside the
// snapshot, or a reload would silently reset it:
//
//   - max_conns would restart at zero on every reload, so N reloads would let N
//     times the limit through (a hole exactly where flood protection matters);
//   - least_conn would forget in-flight connections and briefly over-send to a
//     backend.
//
// The registry keys this state by a stable identity (listener name, upstream
// address) and hands the same object to every snapshot, so counters keep adding
// up across reloads. The data path only ever touches the atomics inside these
// objects — never the registry map — so the hot path stays lock-free.
type registry struct {
	mu         sync.Mutex
	limiters   map[string]*ConnLimiter
	rateLimits map[string]*ratelimit.Limiter
	guards     map[string]*ratelimit.Guard
	budgets    map[string]*budget.Listener
	plugins    map[string]cachedPlugin
	upstreams  map[string]*backend.Upstream
}

type cachedPlugin struct {
	cfg      config.PluginConfig
	hash     [32]byte
	pipeline PluginPipeline
	// All production plugins are ABI v4. L4 lifecycle and L7 events share the
	// same Engine type; the plan decides which hooks are required.
	v4 *abi4.Engine
}

// PluginMode is the resolved inspection mode of one listener. It is computed
// once per snapshot so the data path never parses configuration strings.
type PluginMode uint8

const (
	// PluginLifecycle runs only the L4 on_accept and on_close hooks.
	PluginLifecycle PluginMode = iota
	// PluginHeaders inspects one HTTP/1 request head before dialing.
	PluginHeaders
	// PluginOnce inspects the first opaque client read before dialing.
	PluginOnce
	// PluginStream inspects every opaque read in both directions.
	PluginStream
	// PluginHTTP inspects HTTP/1 messages per exchange on one connection.
	PluginHTTP
)

// PluginPipeline is the resolved data-path behaviour of one listener. The
// mode and body decisions are resolved once per snapshot; the data path never
// parses configuration strings.
type PluginPipeline struct {
	Mode PluginMode
	// PreDial reports that the mode dispatches an event before the upstream
	// dial, so ConnInfo and rate counters can be attached to it.
	PreDial     bool
	Body        bool
	ReplaceBody bool
	// Buffered reports that inspected bodies are accumulated whole and may be
	// replaced through OUT section 11. MaxBufferedBody is the resolved positive
	// limit (the config default is applied here as well).
	Buffered        bool
	MaxBufferedBody int64
	// Chunked accepts Transfer-Encoding: chunked and inspects the decoded
	// payload. SSE dispatches phase 6 for text/event-stream responses.
	Chunked bool
	SSE     bool
	// Overlap is the number of already-forwarded body bytes prepended to body
	// events. It is resolved from overlap_bytes and requires CapOverlap.
	Overlap int
	// Holdback is the number of trailing bytes of every framed identity unit
	// withheld from the peer until the next unit is read and the guest has
	// decided. It is resolved from holdback_bytes and requires head_policy each
	// plus a masking or detection mechanism (redact or overlap).
	Holdback int
	// HeadPolicy, StateScope and StateModel apply to PluginHTTP only.
	HeadPolicy session.HeadPolicy
	StateScope session.StateScope
	StateModel session.StateModel
	// HeaderOps permits OUT section 10 mask and drop operations on request and
	// response heads. It is resolved from header_ops and requires data_mode
	// http with head_policy each.
	HeaderOps bool
}

// Session reports whether a connection must run the per-message session loop.
// The one-head entry point dispatches a request head only, so a pipeline that
// needs the response direction - a body policy or SSE events - runs the
// session even with head_policy first. Body does not cover SSE: the event plan
// replaces the response body phase, so the body bits are clear.
func (p PluginPipeline) Session() bool {
	return p.HeadPolicy == session.HeadEach || p.Body || p.SSE
}

func resolvePluginPlan(pc config.PluginConfig) (PluginPipeline, abi4.Options, error) {
	var p PluginPipeline
	opts := abi4.Options{MaxMemoryPages: pc.MaxMemoryPages, MaxInstances: pc.MaxInstances, Timeout: pc.Timeout}
	switch pc.DataMode {
	case "":
		p.Mode, opts.Plan = PluginLifecycle, abi4.InspectLifecycle
	case config.DataModeHeaders:
		p.Mode, p.PreDial, opts.Plan = PluginHeaders, true, abi4.InspectRequestHeaders
	case config.DataModeHTTP:
		p.Mode, p.PreDial, opts.Plan = PluginHTTP, true, abi4.InspectRequestHeaders
		head, scope, model, err := resolveHTTPSession(pc)
		if err != nil {
			return p, opts, err
		}
		p.HeadPolicy, p.StateScope, p.StateModel = head, scope, model
	case config.DataModeOnce:
		p.Mode, p.PreDial, opts.Plan = PluginOnce, true, abi4.InspectOpaqueStream
	case config.DataModeStream:
		p.Mode, opts.Plan = PluginStream, abi4.InspectOpaqueStream
	default:
		return p, opts, fmt.Errorf("unsupported data_mode %q", pc.DataMode)
	}
	switch {
	case p.Mode == PluginHeaders, p.Mode == PluginOnce,
		p.Mode == PluginHTTP && p.HeadPolicy == session.HeadFirst:
		opts.RoutePools = len(pc.RoutePools)
	case len(pc.RoutePools) != 0:
		return p, opts, errors.New("route_pools requires data_mode once, headers or http with head_policy first")
	}
	if pc.HeaderOps {
		if p.Mode != PluginHTTP {
			return p, opts, errors.New("header_ops requires data_mode http")
		}
		if p.HeadPolicy != session.HeadEach {
			return p, opts, errors.New("header_ops requires head_policy each")
		}
		p.HeaderOps = true
		opts.AllowHeaderOps = true
		opts.RequiredCaps |= abi4.CapHeaderOps
	}
	switch pc.Chunked {
	case "", config.ChunkedReject:
	case config.ChunkedDecode:
		if p.Mode != PluginHTTP {
			return p, opts, errors.New("chunked decode requires data_mode http")
		}
		p.Chunked = true
	default:
		return p, opts, fmt.Errorf("unsupported chunked %q", pc.Chunked)
	}
	switch pc.SSE {
	case "", config.SSEBody:
	case config.SSEEvents:
		if p.Mode != PluginHTTP {
			return p, opts, errors.New("sse events requires data_mode http")
		}
		if pc.BodyMode == config.BodyModeBuffered {
			return p, opts, errors.New("sse events cannot be combined with body_mode buffered")
		}
		if pc.MutationPolicy == config.MutationPolicyReplace {
			return p, opts, errors.New("sse events cannot be combined with mutation_policy replace")
		}
		if pc.MutationPolicy == config.MutationPolicyRedact {
			return p, opts, errors.New("sse events cannot be combined with mutation_policy redact: spans cover fresh body bytes, not event units")
		}
		p.SSE = true
	default:
		return p, opts, fmt.Errorf("unsupported sse %q", pc.SSE)
	}
	if pc.BodyPolicy != "" && p.Mode != PluginHeaders && p.Mode != PluginHTTP {
		return p, opts, errors.New("body_policy requires data_mode headers or http")
	}
	switch pc.BodyPolicy {
	case "":
	case config.BodyPolicyRequest:
		opts.Plan |= abi4.InspectRequestBody
	case config.BodyPolicyResponse:
		opts.Plan |= abi4.InspectResponseHeaders | abi4.InspectResponseBody
	case config.BodyPolicyBoth:
		opts.Plan |= abi4.InspectRequestBody | abi4.InspectResponseHeaders | abi4.InspectResponseBody
	default:
		return p, opts, fmt.Errorf("unsupported body_policy %q", pc.BodyPolicy)
	}
	if p.SSE {
		// Phase 6 replaces the response-body phase: one event is one unit and
		// the response headers are always inspected to detect the media type.
		opts.Plan &^= abi4.InspectResponseBody
		opts.Plan |= abi4.InspectResponseHeaders | abi4.InspectSSEEvents
		opts.RequiredCaps |= abi4.CapSSEEvents
	}
	p.Body = opts.Plan&(abi4.InspectRequestBody|abi4.InspectResponseBody) != 0
	redact := false
	switch pc.MutationPolicy {
	case "", config.MutationPolicyNone:
	case config.MutationPolicyReplace:
		if !p.Body {
			return p, opts, errors.New("mutation_policy replace requires body_policy")
		}
		p.ReplaceBody = true
		opts.RequiredCaps |= abi4.CapMutation
	case config.MutationPolicyRedact:
		if !p.Body {
			return p, opts, errors.New("mutation_policy redact requires body_policy")
		}
		redact = true
		opts.AllowSpans = true
		opts.RequiredCaps |= abi4.CapSpans
	default:
		return p, opts, fmt.Errorf("unsupported mutation_policy %q", pc.MutationPolicy)
	}
	switch pc.BodyMode {
	case "", config.BodyModeFramed:
		if pc.MaxBufferedBody != 0 {
			return p, opts, errors.New("max_buffered_body requires body_mode buffered")
		}
	case config.BodyModeBuffered:
		if !p.Body {
			return p, opts, errors.New("body_mode buffered requires body_policy")
		}
		if p.ReplaceBody {
			return p, opts, errors.New("body_mode buffered cannot be combined with mutation_policy replace")
		}
		if p.Chunked {
			return p, opts, errors.New("body_mode buffered cannot be combined with chunked decode")
		}
		if p.SSE {
			return p, opts, errors.New("body_mode buffered cannot be combined with sse events")
		}
		if pc.MaxBufferedBody < 0 {
			return p, opts, errors.New("max_buffered_body cannot be negative")
		}
		limit := pc.MaxBufferedBody
		if limit == 0 {
			limit = config.DefaultMaxBufferedBody
		}
		p.Buffered = true
		p.MaxBufferedBody = limit
		// Redaction uses spans over the buffered body, not a replacement body,
		// so the plan bit (and the CapBodyReplace it implies) stays off.
		if !redact {
			opts.Plan |= abi4.InspectBodyReplace
		}
		opts.InCap, opts.OutCap = abi4.BufferedWindow(limit)
	default:
		return p, opts, fmt.Errorf("unsupported body_mode %q", pc.BodyMode)
	}
	if pc.OverlapBytes < 0 || pc.OverlapBytes > abi4.MaxOverlap {
		return p, opts, fmt.Errorf("overlap_bytes must be between 0 and %d", abi4.MaxOverlap)
	}
	if pc.OverlapBytes > 0 {
		if !p.Body {
			return p, opts, errors.New("overlap_bytes requires body_policy")
		}
		if p.Buffered {
			return p, opts, errors.New("overlap_bytes cannot be combined with body_mode buffered")
		}
		p.Overlap = pc.OverlapBytes
		opts.RequiredCaps |= abi4.CapOverlap
	}
	if pc.HoldbackBytes < 0 || pc.HoldbackBytes > abi4.MaxHoldback {
		return p, opts, fmt.Errorf("holdback_bytes must be between 0 and %d", abi4.MaxHoldback)
	}
	if pc.HoldbackBytes > 0 {
		// Holdback needs a framed body, one head per message, and a guest that
		// can mask (redact) or at least detect (overlap) a match in the tail.
		if !p.Body {
			return p, opts, errors.New("holdback_bytes requires body_policy")
		}
		if p.HeadPolicy != session.HeadEach {
			return p, opts, errors.New("holdback_bytes requires head_policy each")
		}
		if p.Buffered {
			return p, opts, errors.New("holdback_bytes cannot be combined with body_mode buffered")
		}
		if p.Chunked {
			return p, opts, errors.New("holdback_bytes cannot be combined with chunked decode")
		}
		if p.SSE {
			return p, opts, errors.New("holdback_bytes cannot be combined with sse events")
		}
		if !redact && p.Overlap == 0 {
			return p, opts, errors.New("holdback_bytes requires mutation_policy redact or overlap_bytes > 0")
		}
		p.Holdback = pc.HoldbackBytes
	}
	return p, opts, nil
}

// resolveHTTPSession maps the http-only keys. Config validation applies the
// same defaults and refusals, but a programmatic PluginConfig can reach the
// registry without Validate, so the resolution is fail-fast here too.
func resolveHTTPSession(pc config.PluginConfig) (session.HeadPolicy, session.StateScope, session.StateModel, error) {
	head := session.HeadFirst
	switch pc.HeadPolicy {
	case "", config.HeadPolicyFirst:
	case config.HeadPolicyEach:
		head = session.HeadEach
	default:
		return 0, 0, 0, fmt.Errorf("unsupported head_policy %q", pc.HeadPolicy)
	}
	scope := session.ScopeMessage
	switch pc.StateScope {
	case "", config.StateScopeMessage:
	case config.StateScopeConnection:
		scope = session.ScopeConnection
	default:
		return 0, 0, 0, fmt.Errorf("unsupported state_scope %q", pc.StateScope)
	}
	model := session.StateEnvelope
	switch pc.StateModel {
	case "", config.StateModelEnvelope:
	case config.StateModelPinned:
		model = session.StatePinned
	default:
		return 0, 0, 0, fmt.Errorf("unsupported state_model %q", pc.StateModel)
	}
	if model == session.StatePinned && scope != session.ScopeConnection {
		return 0, 0, 0, errors.New("state_model pinned requires state_scope connection")
	}
	return head, scope, model, nil
}

func newRegistry() *registry {
	return &registry{
		limiters:   make(map[string]*ConnLimiter),
		rateLimits: make(map[string]*ratelimit.Limiter),
		guards:     make(map[string]*ratelimit.Guard),
		budgets:    make(map[string]*budget.Listener),
		plugins:    make(map[string]cachedPlugin),
		upstreams:  make(map[string]*backend.Upstream),
	}
}

// preparePlugin compiles pc (or reuses the cached engine when config and
// content hash match) without mutating g.plugins, so a multi-listener reload
// can validate every listener before committing any change to the registry.
// The returned cachedPlugin owns one engine reference; the caller must either
// commit it or call release.
func (g *registry) preparePlugin(name string, pc config.PluginConfig) (cachedPlugin, error) {
	wasmBytes := pc.Wasm
	if len(wasmBytes) == 0 {
		b, err := os.ReadFile(pc.Path) // #nosec G304 -- path comes from validated config
		if err != nil {
			return cachedPlugin{}, fmt.Errorf("plugin: read %s: %w", pc.Path, err)
		}
		wasmBytes = b
	}
	hash := sha256.Sum256(wasmBytes)

	g.mu.Lock()
	cur, ok := g.plugins[name]
	if ok && samePluginConfig(cur.cfg, pc) && cur.hash == hash {
		cur.v4.Retain()
		g.mu.Unlock()
		return cur, nil
	}
	g.mu.Unlock()

	pipeline, opts, err := resolvePluginPlan(pc)
	if err != nil {
		return cachedPlugin{}, err
	}
	eng, err := abi4.New(context.Background(), wasmBytes, opts)
	if err != nil {
		return cachedPlugin{}, fmt.Errorf("ABI v4: %w", err)
	}
	return cachedPlugin{cfg: pc, hash: hash, v4: eng, pipeline: pipeline}, nil
}

// release drops the reference owned by a prepared or cached plugin.
func (cp cachedPlugin) release() {
	if cp.v4 != nil {
		cp.v4.Release()
	}
}

// releasePrepared drops references for plugins that a failed or abandoned
// build did not commit.
func releasePrepared(prepared map[string]cachedPlugin) {
	for _, cp := range prepared {
		cp.release()
	}
}

// commitPlugins transfers ownership of prepared plugins to the registry and
// releases the registry's references to the engines they replace. Retirement
// is deferred until every snapshot that still references an old engine is
// released; an in-flight connection therefore never loses its guest.
func (g *registry) commitPlugins(prepared map[string]cachedPlugin) {
	if len(prepared) == 0 {
		return
	}
	var replaced []cachedPlugin
	g.mu.Lock()
	for name, cp := range prepared {
		if old, ok := g.plugins[name]; ok {
			replaced = append(replaced, old)
		}
		g.plugins[name] = cp
	}
	g.mu.Unlock()

	for _, cp := range replaced {
		cp.release()
	}
}

// samePluginConfig reports whether two plugin configurations can share one
// compiled engine. It compares every PluginConfig key, including keys that
// affect only the listener wrapper (the hook budgets): a cached engine records
// the configuration it was built from, so a changed key must force a new cache
// entry even when the engine's own Options are unchanged.
func samePluginConfig(a, b config.PluginConfig) bool {
	return a.Path == b.Path &&
		a.MaxMemoryPages == b.MaxMemoryPages &&
		a.MaxInstances == b.MaxInstances &&
		a.Timeout == b.Timeout &&
		a.DataMode == b.DataMode &&
		a.BodyPolicy == b.BodyPolicy &&
		a.MaxBodyBytes == b.MaxBodyBytes &&
		a.MutationPolicy == b.MutationPolicy &&
		a.MaxHeaderBytes == b.MaxHeaderBytes &&
		a.InspectTimeout == b.InspectTimeout &&
		a.HeadPolicy == b.HeadPolicy &&
		a.StateScope == b.StateScope &&
		a.StateModel == b.StateModel &&
		a.BodyMode == b.BodyMode &&
		a.MaxBufferedBody == b.MaxBufferedBody &&
		a.OverlapBytes == b.OverlapBytes &&
		a.HoldbackBytes == b.HoldbackBytes &&
		a.Chunked == b.Chunked &&
		a.SSE == b.SSE &&
		a.HeaderOps == b.HeaderOps &&
		a.HookBudgetPerConn == b.HookBudgetPerConn &&
		a.HookBudgetPerSecond == b.HookBudgetPerSecond &&
		slices.Equal(a.RoutePools, b.RoutePools) &&
		bytes.Equal(a.Wasm, b.Wasm)
}
