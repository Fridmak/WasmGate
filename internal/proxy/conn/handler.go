package conn

import (
	"context"
	"crypto/tls"
	"errors"
	"io"
	"log/slog"
	"net"
	"sync/atomic"
	"time"

	"wasmgate/internal/config"
	"wasmgate/internal/observe"
	abi4 "wasmgate/internal/plugin/abi4/engine"
	"wasmgate/internal/proxy/budget"
	"wasmgate/internal/proxy/httpinspect"
	"wasmgate/internal/proxy/relay"
	pruntime "wasmgate/internal/proxy/runtime"
	"wasmgate/internal/proxy/session"
	"wasmgate/internal/tlspeek"
)

// logWindow and logBurst bound how often per-connection "expected under load"
// events are logged, so a flood cannot turn the log into a denial of service.
const (
	logWindow = time.Second
	logBurst  = 2
)

// Handler is the data-path handler: it turns an accepted client connection into a
// proxied session against an upstream, enforcing the listener's max_conns and
// per-IP sliding-window rate_limit before dialing the backend.
type Handler struct {
	log     *slog.Logger      // structured logger
	rt      *pruntime.Runtime // source of the current snapshot
	sampler *observe.Limiter  // rate-limits per-connection log events
	metrics *observe.Metrics  // per-connection counters; nil = disabled
	nextID  atomic.Uint64     // connection id exposed to ABI v4 plugin hooks
}

// New returns a Handler that reads configuration from rt on every connection.
// metrics may be nil, which disables the per-connection counters (every Metrics
// method is nil-safe).
func New(log *slog.Logger, rt *pruntime.Runtime, metrics *observe.Metrics) *Handler {
	return &Handler{log: log, rt: rt, sampler: observe.NewLimiter(logWindow, logBurst), metrics: metrics}
}

// Handle proxies a single accepted client connection. It always closes client.
//
// ctx parents the whole session and is cancelled only on a hard stop (or after
// the shutdown grace expires); it is what force-closes the connection. The
// snapshot is captured once and used for the lifetime of the connection, so a
// configuration reload mid-connection cannot affect it.
func (p *Handler) Handle(ctx context.Context, listenerName string, client net.Conn) {
	defer func() { _ = client.Close() }()

	// Pin the snapshot for the whole connection. A reload may retire it while
	// the connection is still running, but its engines stay alive until this
	// release.
	snap := p.rt.Acquire()
	if snap == nil {
		return
	}
	defer snap.Release()

	rl, ok := snap.Listener(listenerName)
	if !ok {
		p.log.Error("listener missing from snapshot", "listener", listenerName)
		return
	}
	if rl.Pool == nil {
		p.log.Error("pool missing from snapshot", "listener", listenerName, "pool", rl.Cfg.UpstreamPool)
		return
	}

	// Enforce the per-listener connection limit (nil limiter means unlimited).
	if rl.Limiter != nil {
		if !rl.Limiter.Acquire() {
			p.metrics.RejectLimit()
			if ok, dropped := p.sampler.Allow("limit:" + listenerName); ok {
				p.log.Warn("connection limit reached",
					"listener", listenerName,
					"max_conns", rl.Limiter.Limit(),
					"suppressed", dropped,
				)
			}
			return
		}
		defer rl.Limiter.Release()
	}

	var peerIP net.IP
	var peerPort int
	if rl.RateLimiter != nil || rl.ConnGuard != nil || rl.PluginV4 != nil {
		peerIP, peerPort = clientEndpoint(client)
	}

	var caps abi4.Caps
	if rl.PluginV4 != nil {
		caps = rl.PluginV4.Caps()
	}
	// ConnInfo and counters are pre-dial metadata: only once and headers modes
	// dispatch an event before the dial. Stream chunks are post-dial.
	preDial := rl.PluginV4 != nil && preDialMode(rl.Pipeline.Mode)
	wantConnInfo := preDial && caps.Has(abi4.CapConnInfo)
	wantCounters := preDial && caps.Has(abi4.CapRateCounters)
	now := time.Now()

	if rl.RateLimiter != nil {
		if !rl.RateLimiter.Allow(peerIP, now) {
			p.metrics.RejectRate()
			if ok, dropped := p.sampler.Allow("rate:" + listenerName); ok {
				p.log.Warn("per-IP connection rate exceeded",
					"listener", listenerName,
					"max", rl.RateLimiter.Max(),
					"window", rl.RateLimiter.Window(),
					"suppressed", dropped,
				)
			}
			return
		}
	}

	if rl.ConnGuard != nil {
		if !rl.ConnGuard.Acquire(peerIP) {
			p.metrics.RejectRate()
			if ok, dropped := p.sampler.Allow("concurrent:" + listenerName); ok {
				p.log.Warn("per-IP concurrent connection limit reached",
					"listener", listenerName,
					"suppressed", dropped,
				)
			}
			return
		}
		defer rl.ConnGuard.Release(peerIP)
	}

	// The snapshot is taken after the kernel admitted this connection, so a
	// guest sees the post-increment window and concurrency values. The kernel
	// limit checks above have already run and cannot be raised by a verdict.
	var counterSnapshot *abi4.Counters
	if wantCounters {
		c := rateCounters(rl, peerIP, now)
		counterSnapshot = &c
	}

	var connID uint64
	var plugin *budget.Engine
	if rl.PluginV4 != nil {
		connID = p.nextID.Add(1)
		plugin = &budget.Engine{
			Engine:   rl.PluginV4,
			Budget:   budget.NewConnBudget(rl.Cfg.Plugin.HookBudgetPerConn),
			Listen:   rl.Budget,
			Metrics:  p.metrics,
			Listener: listenerName,
		}
	}
	var pluginAccepted bool
	var closeRx, closeTx int64
	defer func() {
		if !pluginAccepted || plugin == nil {
			return
		}
		// Pair on_close with an accepted connection even if TLS, inspection, or
		// the upstream dial fails before the relay starts. The decorator never
		// gates lifecycle hooks, so this runs even when the budget is spent.
		if _, err := plugin.OnCloseConn(context.Background(), connID, peerIP, closeRx, closeTx); err != nil {
			p.metrics.PluginDiscard()
		}
	}()
	if plugin != nil {
		verdict, _, err := plugin.OnAccept(ctx, peerIP, peerPort)
		if err != nil {
			p.metrics.PluginDiscard()
		}
		if err != nil || verdict != abi4.VerdictAllow {
			p.metrics.RejectPlugin()
			if ok, dropped := p.sampler.Allow("plugin:" + listenerName); ok {
				p.log.Warn("connection rejected by wasm plugin",
					"listener", listenerName,
					"err", err,
					"suppressed", dropped,
				)
			}
			return
		}
		pluginAccepted = true
	}

	// Bound the rest of the connection when max_conn_lifetime is set. The
	// deadline cancels the same context path as shutdown, so relay.Join closes
	// both sockets. on_accept above and the on_close defer are deliberately
	// outside this deadline.
	connCtx := ctx
	if lifetime := rl.Cfg.MaxConnLifetime; lifetime > 0 {
		var cancel context.CancelFunc
		connCtx, cancel = context.WithTimeout(ctx, lifetime)
		defer cancel()
		stop := context.AfterFunc(connCtx, func() {
			if errors.Is(connCtx.Err(), context.DeadlineExceeded) && ctx.Err() == nil {
				p.metrics.LifetimeClose()
			}
		})
		defer stop()
	}

	var sniBytes, alpnBytes []byte
	if rl.TLSConfig != nil {
		tlsConn := tls.Server(client, rl.TLSConfig)
		hsTimeout := rl.Cfg.TLS.HandshakeTimeout
		if hsTimeout <= 0 {
			hsTimeout = 10 * time.Second
		}
		hsCtx, cancel := context.WithTimeout(connCtx, hsTimeout)
		err := tlsConn.HandshakeContext(hsCtx)
		cancel()
		if err != nil {
			p.log.Debug("tls handshake failed", "listener", listenerName, "err", err)
			return
		}
		client = tlsConn
		if wantConnInfo {
			// NegotiatedProtocol is the single protocol this listener chose;
			// in passthrough mode the guest instead sees the client's offer.
			state := tlsConn.ConnectionState()
			sniBytes = []byte(state.ServerName)
			alpnBytes = []byte(state.NegotiatedProtocol)
		}
	}

	targetPool := rl.Pool
	if rl.TLSConfig == nil && (len(rl.SNIRoutes) > 0 || wantConnInfo) {
		sni, wrapped, err := tlspeek.Peek(client, rl.Cfg.DialTimeout)
		if err != nil {
			return
		}
		client = wrapped
		if sni != "" {
			if matched, ok := tlspeek.MatchRoute(rl.SNIRoutes, sni); ok && matched != nil {
				targetPool = matched
			}
		}
		if wantConnInfo {
			// These views alias the peek buffer; preDialMeta copies them into
			// the event payload before DrainTo releases that buffer.
			if pc, ok := wrapped.(*tlspeek.Conn); ok {
				raw := pc.Bytes()
				if host, ok := tlspeek.ParseClientHelloSNI(raw); ok {
					sniBytes = host
				}
				if proto, ok := tlspeek.ParseClientHelloALPN(raw); ok {
					alpnBytes = proto
				}
			}
		}
	}

	// L7 inspection before dialing. The HTTP exchange path is opt-in and does
	// not participate in the opaque relay or the header-only splice path.
	var streamHook relay.Inspector
	var exchange *httpinspect.Exchange
	var httpSession *session.Session
	var httpPreread session.Preread
	if plugin != nil {
		switch rl.Pipeline.Mode {
		case pruntime.PluginHeaders:
			_, wrapped, err := tlspeek.PeekChunk(client, rl.Cfg.DialTimeout)
			if err != nil {
				return
			}
			pc, ok := wrapped.(*tlspeek.Conn)
			if !ok {
				p.log.Error("headers mode: peek did not return a buffered connection", "listener", listenerName)
				return
			}
			client = pc
			prefix, headers, err := httpinspect.ReadHeaderBlock(pc, rl.Cfg.Plugin.MaxHeaderBytes, rl.Cfg.Plugin.InspectTimeout)
			if err != nil {
				p.metrics.HeaderIncomplete()
				if ok, dropped := p.sampler.Allow("headers:" + listenerName); ok {
					p.log.Warn("request header block rejected",
						"listener", listenerName,
						"err", err,
						"suppressed", dropped,
					)
				}
				return
			}
			var verdict abi4.Verdict
			meta := preDialMeta(client, headers, sniBytes, alpnBytes, counterSnapshot, rl.TLSConfig != nil, wantConnInfo)
			if rl.Pipeline.Body {
				exchange = httpinspect.NewExchange(plugin, connID, rl.Cfg.Plugin, rl.Pipeline.ReplaceBody, p.metrics)
				exchange.SetPreDialMeta(meta)
				verdict, err = exchange.PrepareRequest(connCtx, headers, prefix[len(headers):])
			} else {
				verdict, err = plugin.OnRequestHeadersMeta(connCtx, connID, headers, meta)
				if err != nil {
					p.metrics.PluginDiscard()
				}
			}
			if err != nil || verdict == abi4.VerdictDeny {
				p.metrics.RejectPlugin()
				if ok, dropped := p.sampler.Allow("headers_plugin:" + listenerName); ok {
					p.log.Warn("request rejected during HTTP inspection",
						"listener", listenerName,
						"err", err,
						"suppressed", dropped,
					)
				}
				return
			}
			if routed, ok := selectRoutePool(rl, int32(verdict)); !ok {
				p.metrics.RejectPlugin()
				p.log.Warn("wasm on_event selected an unknown route pool", "listener", listenerName, "verdict", verdict)
				return
			} else if routed != nil {
				targetPool = routed
			}

		case pruntime.PluginHTTP:
			// One read of the first head decides the route; the session then
			// owns every subsequent message of this connection.
			_, wrapped, err := tlspeek.PeekChunk(client, rl.Cfg.DialTimeout)
			if err != nil {
				return
			}
			pc, ok := wrapped.(*tlspeek.Conn)
			if !ok {
				p.log.Error("http mode: peek did not return a buffered connection", "listener", listenerName)
				return
			}
			client = pc
			prefix, headers, err := httpinspect.ReadHeaderBlock(pc, rl.Cfg.Plugin.MaxHeaderBytes, rl.Cfg.Plugin.InspectTimeout)
			if err != nil {
				p.metrics.HeaderIncomplete()
				if ok, dropped := p.sampler.Allow("http:" + listenerName); ok {
					p.log.Warn("request header block rejected",
						"listener", listenerName,
						"err", err,
						"suppressed", dropped,
					)
				}
				return
			}
			meta := preDialMeta(client, headers, sniBytes, alpnBytes, counterSnapshot, rl.TLSConfig != nil, wantConnInfo)
			var verdict abi4.Verdict
			if rl.Pipeline.HeadPolicy == session.HeadEach || rl.Pipeline.Body {
				httpSession, err = session.New(connCtx, plugin, sessionOptions(rl), connID, p.metrics)
				if err != nil {
					p.metrics.RejectPlugin()
					p.log.Warn("http session rejected", "listener", listenerName, "err", err)
					return
				}
				defer httpSession.Close()
				httpSession.SetPreDialMeta(meta)
				verdict, err = httpSession.PrepareRequest(connCtx, headers)
				httpPreread = session.NewPreread(prefix, len(headers))
			} else {
				// head_policy: first without a body policy inspects one head and
				// then hands the connection to relay.Join, keeping splice.
				verdict, err = plugin.OnRequestHeadersMeta(connCtx, connID, headers, meta)
				if err != nil {
					p.metrics.PluginDiscard()
				}
			}
			if err != nil || verdict == abi4.VerdictDeny {
				p.metrics.RejectPlugin()
				if ok, dropped := p.sampler.Allow("http_plugin:" + listenerName); ok {
					p.log.Warn("request rejected during HTTP inspection",
						"listener", listenerName,
						"err", err,
						"suppressed", dropped,
					)
				}
				return
			}
			if routed, ok := selectRoutePool(rl, int32(verdict)); !ok {
				p.metrics.RejectPlugin()
				p.log.Warn("wasm on_event selected an unknown route pool", "listener", listenerName, "verdict", verdict)
				return
			} else if routed != nil {
				targetPool = routed
			}

		case pruntime.PluginOnce:
			chunk, wrapped, err := tlspeek.PeekChunk(client, rl.Cfg.DialTimeout)
			if err != nil {
				return
			}
			client = wrapped
			meta := preDialMeta(client, chunk, sniBytes, alpnBytes, counterSnapshot, rl.TLSConfig != nil, wantConnInfo)
			verdict, err := plugin.OnOpaqueFirstMeta(connCtx, connID, chunk, meta)
			if err != nil {
				p.metrics.PluginDiscard()
			}
			if err != nil || verdict == abi4.VerdictDeny {
				p.metrics.RejectPlugin()
				if ok, dropped := p.sampler.Allow("plugin_data:" + listenerName); ok {
					p.log.Warn("payload rejected by wasm on_event hook",
						"listener", listenerName,
						"err", err,
						"suppressed", dropped,
					)
				}
				return
			}
			if routed, ok := selectRoutePool(rl, int32(verdict)); !ok {
				p.metrics.RejectPlugin()
				p.log.Warn("wasm on_event selected an unknown route pool", "listener", listenerName, "verdict", verdict)
				return
			} else if routed != nil {
				targetPool = routed
			}

		case pruntime.PluginStream:
			streamHook = func(ctx context.Context, connID uint64, dir int32, chunk []byte) (int32, error) {
				verdict, err := plugin.OnOpaqueChunk(ctx, connID, dir, 0, chunk)
				return int32(verdict), err
			}

		case pruntime.PluginLifecycle:
			// L4-only lifecycle listener: on_accept already ran, no L7 phase.

		default:
			p.log.Error("unsupported resolved plugin mode", "listener", listenerName, "mode", rl.Pipeline.Mode)
			return
		}
	}

	up, server, ok := p.dialWithRetry(connCtx, listenerName, targetPool, rl.Cfg.DialTimeout)
	if !ok {
		return
	}
	defer targetPool.Release(up)
	defer server.Close()

	// A session owns the preread copy; release the peek buffer without the
	// shared replay so it cannot write the same bytes twice.
	if httpSession != nil {
		pc, ok := client.(*tlspeek.Conn)
		if !ok {
			p.log.Error("http mode: buffered client missing after dial", "listener", listenerName)
			return
		}
		raw, _, err := pc.DrainTo(io.Discard)
		if err != nil {
			return
		}
		client = raw
	}

	// Replay the peeked prefix synchronously, before join starts. This removes
	// the only shared *tlspeek.Conn between the two copy goroutines: after this
	// point both directions use raw net.Conns, so splice(2) is preserved and no
	// Close/Read race is possible.
	var prefix int64
	if pc, ok := client.(*tlspeek.Conn); ok {
		if streamHook != nil && len(pc.Bytes()) > 0 {
			verdict, err := streamHook(connCtx, connID, 0, pc.Bytes())
			if err != nil {
				p.metrics.PluginDiscard()
			}
			if err != nil || verdict != 0 {
				p.metrics.RejectPlugin()
				return
			}
		}
		if rl.Cfg.DialTimeout > 0 {
			_ = server.SetWriteDeadline(time.Now().Add(rl.Cfg.DialTimeout))
		}
		raw, n, err := pc.DrainTo(server)
		if rl.Cfg.DialTimeout > 0 {
			_ = server.SetWriteDeadline(time.Time{})
		}
		if err != nil {
			return
		}
		client = raw
		prefix = n
	}

	p.log.Debug("proxying", "listener", listenerName, "pool", targetPool.Name(), "upstream", up.Address())

	var rx, tx int64
	switch {
	case httpSession != nil:
		result, _ := httpSession.Run(connCtx, httpPreread, client, server)
		rx, tx = result.Rx, result.Tx
	case exchange != nil:
		rx, tx = exchange.Join(connCtx, client, server, rl.Cfg.IdleTimeout)
	default:
		rx, tx = relay.Join(connCtx, client, server, rl.Cfg.IdleTimeout, streamHook, p.metrics, connID)
	}
	tx += prefix
	closeRx, closeTx = rx, tx
	p.metrics.AddBytes(rx + tx)
}

// sessionOptions maps the resolved listener pipeline to the immutable session
// policy. It never reads a configuration string in the data path.
func sessionOptions(rl pruntime.ResolvedListener) session.Options {
	pc := rl.Cfg.Plugin
	o := session.Options{
		HeadPolicy:     rl.Pipeline.HeadPolicy,
		StateScope:     rl.Pipeline.StateScope,
		StateModel:     rl.Pipeline.StateModel,
		Body:           session.BodyNone,
		Mutation:       session.MutationNone,
		MaxHeader:      pc.MaxHeaderBytes,
		MaxBody:        pc.MaxBodyBytes,
		InspectTimeout: pc.InspectTimeout,
		IdleTimeout:    rl.Cfg.IdleTimeout,
	}
	if o.MaxHeader <= 0 {
		o.MaxHeader = config.DefaultMaxHeaderBytes
	}
	if o.MaxBody <= 0 {
		o.MaxBody = config.DefaultMaxBodyBytes
	}
	if o.InspectTimeout <= 0 {
		o.InspectTimeout = config.DefaultInspectTimeout
	}
	switch pc.BodyPolicy {
	case config.BodyPolicyRequest:
		o.Body = session.BodyRequest
	case config.BodyPolicyResponse:
		o.Body = session.BodyResponse
	case config.BodyPolicyBoth:
		o.Body = session.BodyBoth
	}
	if pc.MutationPolicy == config.MutationPolicyReplace {
		o.Mutation = session.MutationReplace
	}
	return o
}
