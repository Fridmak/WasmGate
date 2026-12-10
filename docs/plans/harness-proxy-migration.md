# Harness Proxy Migration Plan

> **Temporary tracking (2026-12-09, revised 2026-12-10).** This plan is committed on feature branches only, so that
> every agent and reviewer reads the same revision. It is not part of the product documentation: before the migration
> merges to `main`, move this file to the gitignored `local/` directory as `local/harness-proxy-migration.md` and
> remove `docs/plans/` from the tree. The durable record stays in
> `docs/adr/0001-harness-proxy-migration.md`.

Status: draft for review, revision 4.

Performance policy of this plan (applies to every phase):

- The L4 fast path (no-plugin splice) must stay within measurement noise of its own pre-change baseline,
  measured on the same stand in the same session. A regression is a sustained, measured drop, never a
  hardcoded number (section 8.4).
- Each new capability states its cost as a ratio against the baseline it builds on (section 8.5).
  The plan contains no absolute throughput or latency target.
- Directional sanity check against reference proxies on the same stand and load. Not a gate (section 8.6).
- All measured numbers live in `benchmarks/measurement-log.md` (created in P0) and in the docs.
  The plan states what to measure and how to compare, not the values.

Scope: data plane (`cmd/wasmgate`, `internal/...`) and the ABI v4 surface. Control plane is out of scope
except artifact signing.

Baseline commit: `2ff37ac`. HEAD at writing: `040d98b`. The data path (`internal/proxy`,
`internal/plugin`, `internal/tlspeek`, `internal/ratelimit`, `cmd`) is byte-identical between the two
(`git diff --stat` is empty), so the published benchmark results describe the current code.

Line references are `path:line` at HEAD.

---

## 1. Executive summary

- The kernel owns transport, framing, accounting and the sandbox. Plugins return policy decisions
  (allow, deny, route) and bounded effects (spans, header ops, state, mutation).
- Capabilities are added only as new event phases, cap-gated IN or OUT sections, and kernel operations.
  The sandbox, the zero-import guarantee and the L4 splice path are not weakened.
- Fifteen capabilities (C1-C15) are listed in section 3.6. Each has an owner, a mechanism, a cap bit or an
  existing phase, a bound, a fail-closed rule, a test and a cost ratio (section 8.5). Items without an
  enforcement point are out of scope.
- Routing ladder: rung 1 (connection-level `route_pools`, `sni_routes`) and rung 2 (SNI/ALPN via ConnInfo,
  P5) are in this release. Rung 3 (per-exchange routing) is **not in this release**.
- Decisions applied: `route_pools` with `head_policy: each` is refused at load; overlap is detection-only by
  default (`holdback_bytes: 0`), and holdback (C14) plus whole-message buffering (C15) are opt-in ways to turn
  cross-boundary detection into a guarantee; `httpinspect.Exchange` is deleted in one change-set once Session
  passes the ported tests; `hook_budget_per_conn` is required and greater than zero for every listener with a
  plugin; backward compatibility is not a goal (the product has no users yet); rollback is "redeploy the
  previous config+binary pair" and `KnownFields(true)` stays.
- Two body mechanisms, one per listener: `framed` streams units and pays `holdback_bytes` for its guarantee;
  `buffered` holds one message and allows an arbitrary rewrite with a kernel-recomputed `Content-Length`.
- Performance: no absolute targets. L4 no-regression is noise-bounded and measured against the pre-change
  build on the same stand. Capability costs are reported as ratios.
- Phases: P0 measure, P1 harness contract, P2a framer, P2b session, P2c delete Exchange, P2d buffered body,
  P3 chunked and SSE, P4a-d cross-chunk detection, redaction, header ops and holdback, P5 ConnInfo and
  counters, P6 ALPN. P7 (SDK, local runner, template) runs in parallel from P2b.
- Critical path: P0 -> P2a -> P2b -> P2c -> P3 -> P4a -> P4b -> P4c. P1, P2a and P5 can start in parallel after P0.

---

## 2. Current-state map

### 2.1 Discrepancies found

| ID | Brief says | Ground truth | Evidence |
|---|---|---|---|
| D1 | Absolute baselines: throughput in Gbit/s for splice, once, headers, stream, copy; p50 echo latency; RSS; binary and image size | None of these figures is in the repo. The repo publishes MB/s and ns/op results from a Docker Desktop/WSL2 Linux container. This plan does not use the brief's absolute figures; baselines are re-measured in P0 | `benchmarks/linux-current-results.txt`; `docs/en/benchmarks.md:46-52, 109-119` |
| D2 | `headers` at 1 MiB must reach a fixed fraction of splice | No header-mode benchmark at 1 MiB exists. `benchBodyWithMode` fixes the chunk at 64 KiB. Replaced by a ratio measurement (section 8.5) | `internal/proxy/proxy_http_test.go:483` |
| D3 | `RequiredCaps()` gives CapBlob\|CapHeaderIndex\|CapStartLine "for HTTP phases" | CapBlob for every event phase. CapHeaderIndex and CapStartLine only for the two header phases | `internal/plugin/abi4/plan/plan.go:100-115` |
| D4 | `headers`: later keep-alive messages relayed uninspected | True only without `body_policy`. With any `body_policy` the connection closes after the first final response | `internal/proxy/conn/handler.go:218-226, 331-335`; `internal/proxy/httpinspect/exchange.go:49-52`; `docs/en/plugins.md:40-44` |
| D5 | Global accept-rate limiter (implied as existing) | Does not exist. The accept loop has only an error backoff | `internal/proxy/server/accept.go:43-82` |
| D6 | ConnInfo fields exist but are never populated | Confirmed. Only envelope tests build ConnInfo | `internal/plugin/abi4/envelope/envelope_test.go:24, 276`; `envelope/parse.go:65-81` |
| D7 | TLS termination does not advertise h2 | Confirmed. `buildTLSConfig` never sets `NextProtos` | `internal/proxy/runtime/build.go:39-42` |
| D8 | SNI for passthrough is parsed | Confirmed, SNI only. No ALPN parser exists | `internal/tlspeek/sni.go:201-273, 275-300` |
| D9 | `plugin.timeout` "omitted or 0 selects the safe 1s default" (docs) | Wrong for `headers`: validation rejects timeout <= 0. The default is applied in the engine | `docs/en/configuration.md:67`; `internal/config/listener_config.go:258-260`; `internal/plugin/abi4/engine/engine.go:157-158` |
| D10 | "One call at a time per instance" | Accurate. The engine also refuses mutation and state without a policy | `docs/en/plugin-abi-v4.md:3`; `internal/plugin/abi4/engine/dispatch.go:24-30` |
| D11 | `cmd/wasmgate` is "the data plane" | `main.go` also wires `internal/controlplane` (`-cp*` flags) | `cmd/wasmgate/main.go:17, 44-62` |
| D12 | Absolute throughput gates for splice, once, headers, stream | Removed from this plan by stakeholder decision. Replaced by the noise-bounded L4 rule and per-capability ratios (section 8) | section 8 |
| D13 | Sanity check against Envoy and HAProxy | The repo's comparison harness covers nginx stream and HAProxy TCP (`benchmarks/linux-current-results.txt`, proxy-comparison rows). Envoy is not in the harness. Add it only if requested | `internal/proxy/proxy_l4_test.go:396` (`BenchmarkProxyComparison`) |

Two more notes:

- The stream guard documents its own gap: a signature split across reads is not detected
  (`plugins/rust/examples/stream_guard/src/lib.rs:2-3`). `http_body_guard` hand-rolls a rolling tail for the same
  purpose (`plugins/rust/examples/http_body_guard/src/lib.rs:14, 81-100`). This is the evidence for C13.
- `AGENTS.md` forbids a second fallback. P2b adds `data_mode: http` beside `headers` for a bounded time;
  P2c removes `httpinspect.Exchange` in the same change-set that moves `headers` onto Session. No runtime
  switch between the two stays in the tree.

### 2.2 Module map

Interfaces are exported signatures. "Owns" lists state or invariants that only that module writes.

**cmd/wasmgate** (`main.go`)
- Role: flags, config load, process wiring, signals.
- Interface: `run() error`; flags `-config`, `-validate`, `-shutdown-grace`, `-cp*` (`main.go:36-64`).
- Owns: process lifecycle. `config.Load` runs before any listener starts (`main.go:78`).

**internal/config**
- Role: YAML schema, defaults, fail-fast validation. Pure data.
- Interface: `Load(path) (*Config, error)`, `Parse([]byte)`, `(*Config).Validate() error`, `(*Config).Resolve(path)` (`config.go:49-92, 102-125`).
- Owns: `KnownFields(true)` rejects unknown keys (`config.go:73`). Cross-field rules (`listener_config.go:161-318`). Pool rules (`pool_config.go:48-98`). `config.go:95-96`: `Runtime.Reload` trusts its input.

**internal/proxy/server**
- Role: listeners, accept loops, panic containment.
- Interface: `New(*slog.Logger, *pruntime.Runtime, *observe.Metrics) *Server` (`server.go:67`); `Start() error` (`server.go:83`).
- Owns: `connWG`, `acceptWG`, `connCtx`. Per-connection goroutine with recover (`accept.go:63-80`). Accept error backoff (`accept.go:56-59`).

**internal/proxy/conn**
- Role: the per-connection pipeline and the only place plugin modes are dispatched.
- Interface: `New(*slog.Logger, *pruntime.Runtime, *observe.Metrics) *Handler` (`handler.go:40`); `(*Handler).Handle(ctx, listenerName string, client net.Conn)` (`handler.go:50`).
- Owns the order: max_conns (`:73-86`), per-IP rate (`:94-107`), concurrent guard (`:109-121`), on_accept (`:139-156`), TLS (`:158-172`), SNI peek (`:175-186`), mode switch (`:193-288`), dial (`:291`), prefix replay (`:302-326`), join (`:331-335`). `selectRoutePool` and `dialWithRetry` are in `dial.go:18-59`.

**internal/proxy/runtime**
- Role: immutable snapshot plus state that outlives a snapshot.
- Interface: `(*Runtime).Acquire() *Snapshot`; `(*Snapshot).Listener(name) (ResolvedListener, bool)` (`snapshot.go:69`); `Acquire/Release` (`snapshot.go:77-99`); `NewRuntimeChecked(cfg)` (test use, `facade.go:29`).
- Owns: `ResolvedListener` (`snapshot.go:16-40`); engine retain and release (`build.go:137-150`); plugin cache and mode resolution (`registry.go:53-115`); connection limiter that survives reloads (`limits.go:170-203`). `PluginMode` is `Lifecycle|Headers|Once|Stream` (`registry.go:55-60`), resolved once per snapshot.

**internal/proxy/backend**
- Role: pools, balancing, breaker, health.
- Interface: `NewPool(name, servers []string, balance string, source Source) *Pool` (`pool.go:28`); `Next() *Upstream` (`:41`); `Release(*Upstream)` (`:52`); `SetDialRetries`; `ConfigureBreaker`.
- Owns: balancer and breaker state. `Upstream` objects come from the registry (`limits.go:100-109`).

**internal/proxy/relay**
- Role: L4 relay. Two copy goroutines per connection, half-close, idle watchdog, pooled buffers.
- Interface: `Join(ctx, a, b net.Conn, idle time.Duration, inspect Inspector, m *observe.Metrics, connID uint64) (int64, int64)` (`relay.go:71`); `type Inspector func(ctx, connID uint64, dir int32, chunk []byte) (int32, error)` (`relay.go:22`); `GetBuffer/PutBuffer` (`relay.go:40-42`); `HalfCloseWrite` (`relay.go:235`).
- Owns the splice decision. The Linux plain path calls `io.Copy`, which reaches `TCPConn.ReadFrom` and splice (`relay.go:188-190`). With `idle > 0` the path is `activityReader` (`:202-207, 219-232`), which disables splice. With an inspector, chunks are pooled buffers of `IdleBufferSize` (`relay.go:26, 125-163`). Context cancel closes both sides (`relay.go:74-77`).

**internal/proxy/httpinspect** (removed in P2c)
- Role: one HTTP/1 exchange with plugin inspection, Content-Length framing only.
- Interface: `ReadHeaderBlock(c *tlspeek.Conn, maxBytes int, timeout time.Duration) (prefix, headers []byte, err error)` (`headers.go:32`); `NewExchange(...) *Exchange` (`body.go:73`); `PrepareRequest` (`body.go:118`); `PrepareResponse` (`body.go:146`); `Join(ctx, client, server, idle) (rx, tx int64)` (`exchange.go:18`).
- Owns the framing rules: `Transfer-Encoding`, `Upgrade`, `Expect` refused (`body.go:92-95`); CONNECT refused (`:125-126`); informational responses refused (`:158-159`); responses without Content-Length unless HEAD/204/205/304 (`:162-166`); duplicate or non-digit Content-Length refused (`:97-109`). Body chunk size is `relay.IdleBufferSize` without mutation and `httpMutationChunk` with it (`flow.go:25-28`). Header mutation refused (`body.go:192-194`). Truncated bodies never forwarded (`flow.go:43-48`). HTTP/2 preface refused (`headers.go:52-55`). Header index cap 512 (`envelope/headers.go:60-62`).

**internal/tlspeek**
- Role: pre-read buffering, SNI parse, replay of the peeked prefix.
- Interface: `Peek(conn, timeout) (sni string, wrapped net.Conn, err error)` (`sni.go:135`); `PeekChunk(conn, timeout) (chunk []byte, wrapped net.Conn, err error)` (`sni.go:176`); `(*Conn).Fill/Bytes/DrainTo/Close` (`sni.go:56, 45, 87, 117`); `ParseClientHelloSNI(rec) (host []byte, ok bool)` (`sni.go:201`); `MatchRoute` (`sni.go:321`).
- Owns: one pooled buffer of record-header plus maximum-record size (`sni.go:15-32`). `DrainTo` returns it to the pool (`sni.go:94`). Any slice into it is invalid after `DrainTo`.

**internal/ratelimit**
- Role: per-IP and per-/24 (IPv4) or per-prefix (IPv6) sliding window, bans, concurrency guard.
- Interface: `New/NewWithOptions`, `Allow(ip net.IP, now time.Time) bool` (`window.go:209-235`); `NewGuard`, `Acquire(ip) bool`, `Release(ip)` (`guard.go:37-95`).
- Owns: 10 slots per window, 64 shards, 4096 keys per shard, capped ban backoff (`window.go:19-22`). /24 key (`window.go:349-355`).

**internal/observe**
- Role: slog, Prometheus counters, admin HTTP.
- Interface: nil-safe `*Metrics` methods used by the pipeline (`handler.go:75, 96, 111, 136, 142, 207, 224, 254, 338`); `NewLimiter(window, burst)` with `Allow(key) (bool, dropped int)` (`handler.go:41, 76`).
- Naming: `wasmgate_connections_*`, `wasmgate_plugin_*` (`docs/en/metrics.md:47-63`).

**internal/plugin/abi4/engine**
- Role: wazero runtime, instance pool, deadlines, OUT and verdict validation.
- Interface: `New(ctx, wasm []byte, Options) (*Engine, error)` (`engine.go:124`); `OnEventResult(ctx, connID, phase, flags, Event) (EventResult, error)` (`dispatch.go:35`); `OnEvent` (`:24`); `OnRequestHeaders` (`adapters.go:13`); `OnOpaqueFirst` (`:33`); `OnOpaqueChunk` (`:40`); `OnAccept` (`lifecycle.go:12`); `OnCloseConn` (`:42`); `Retain/Release/Close`, `Plan()`, `Caps()`, `Discarded()` (`pool.go:57-65`).
- Owns the defaults (`engine.go:24-46`), instance discard on trap or timeout (`dispatch.go:93-96`), OUT cleared before each call (`dispatch.go:76-83`), OUT effects returned only on allow (`dispatch.go:125-132`), capability gates for mutation and state (`dispatch.go:117-123`), wazero memory limit and close-on-context-done (`engine.go:167-168`). No host modules are registered.

**internal/plugin/abi4/plan**
- Role: phase, flag, plan bit, capability bit, verdict definitions.
- Interface: `Plan.Validate()`, `Plan.RequiredCaps()`, `Plan.Has(Phase)`, `Caps.Has`, `ValidateVerdict(v, routePools)` (`plan.go:76-162`).

**internal/plugin/abi4/wire**
- Role: shared section-table codec.
- Interface: constants (`codec.go:7-21`); `ReadSectionTable(win, magic)` (`:46`); `WriteEnvelopeHeader`, `WriteSection` (`:84, 97`).
- Owns: header length, stride, section count bound, 8-byte total alignment, strictly ascending kinds, no overlap (`:46-81`).

**internal/plugin/abi4/envelope**
- Role: IN encoding; header and start-line parsing.
- Interface: `Write(dst []byte, ev Event) (int, error)` (`envelope.go:139`); `Parse(win) (*Parsed, error)` (`parse.go:12`); `SplitHeaders(block, idx)` (`headers.go:24`); `SplitResponseHeaders` (`:30`).
- Owns: layout (`envelope.go:79-122`), validation before the first store (`:252-275`), unknown IN sections skipped (`parse.go:82-84`).

**internal/plugin/abi4/output**
- Role: OUT envelope.
- Interface: `WriteOutput(dst, Output) (int, error)` (`output.go:32`); `ParseOutput(win) (Output, error)` (`:71`).
- Owns: unknown OUT section kinds rejected (`output.go:88-89`).

**internal/plugin/abi4/state**
- Role: host-owned bounded state per connection and direction.
- Interface: `NewStateSlot(capacity) (*Slot, error)`, `Bytes()`, `Commit([]byte) error`, `Reset()` (`state.go:20-67`).
- Owns: the capacity ceiling (`state.go:8`). Not thread-safe; the owner serializes access.

**plugins/rust/examples/common** (Rust SDK, `wg-common`)
- Role: no_std guest side of the envelope and export macros.
- Interface: `wg_v4_metadata!`, `wg_v4_plugin!` (`v4.rs:525-578`); `Event::parse` (`:207`); `Output::write` (`:387`); `encode_output` (`:424`).
- Owns: IN and OUT window sizes (`v4.rs:466-469`). `invoke` refuses flag bits outside 0x1f (`v4.rs:493`). Unknown IN sections skipped (`v4.rs:271`).

---

## 3. Target architecture

### 3.1 Invariant on capability growth

Every new capability is one of:

1. a new event phase (only C5, phase 6), or
2. a cap-gated IN or OUT section, or
3. a kernel operation with no new wire surface (C3, C9, C11).

Forbidden for any capability: weakening the sandbox (no host imports, sockets, filesystem, clocks,
randomness or WASI); changing the zero-import guarantee; adding a branch or an allocation to the no-plugin
splice path. A change that needs one of these is rejected, not negotiated per phase.

### 3.2 Seam 1: Framer (`internal/proxy/framer`)

Pure framing over an `io.Reader`. The framer owns its pooled buffer and returns it through `Close`. It does
not touch deadlines, sockets or plugins. Head parsing is a separate function; the rules that refuse a
connection (Expect, Upgrade, CONNECT, informational responses, `headers.go:52-55`) belong to the head parser,
not to the framer.

```go
package framer

type Kind uint8

const (
	Identity Kind = iota + 1 // Content-Length framing, decoded length known
	Chunked                  // Transfer-Encoding: chunked (P3)
	SSE                      // text/event-stream events (P3)
)

// Framing is derived from the parsed head, once per direction.
type Framing struct {
	Kind    Kind
	Length  int64 // Identity only; <= Limits.MaxBody
	HeadReq bool  // HEAD request: the response has no body
}

type Unit struct {
	Wire    []byte     // bytes to forward; valid until the next call
	Payload []byte     // payload inside Wire; equals Wire for Identity; one payload part per Unit
	Flags   plan.Flags // First, Last, Truncated (same bits as ABI v4)
}

type Limits struct {
	MaxHead int   // <= MaxHeaderBytesLimit (listener_config.go:35)
	MaxUnit int   // body unit size: relay.IdleBufferSize, or httpMutationChunk with replace
	MaxBody int64 // max_body_bytes, on declared and decoded length
}

// NewBody binds a reader and a framing decision to a pooled buffer. It fails fast
// when MaxUnit exceeds the buffer capacity. The pipelined remainder of a read
// stays inside the framer until the session asks for it.
func NewBody(r io.Reader, f Framing, lim Limits, buf *[]byte) (Framer, error)

type Framer interface {
	Next() (Unit, error) // payload units only; Last is set on the last non-empty unit (lookahead)
	Close()              // returns the buffer to the pool; safe to call twice
}
```

A Unit is never empty and never spans two chunks of the wire (one chunk per Unit), so `Payload` is enough for
in-place mutation without re-encoding chunk framing. The `Segment` type of revision 3 is dropped.

Adapters: `http1` (identity, P2a); `chunked` and `sse` (P3). `Next` never returns bytes of the next message.

### 3.3 Seam 2: Session (`internal/proxy/session`)

One Session per connection. It drives the request and response directions over two Framers, calls the
engine, applies verdicts, owns state slots, and hands the connection to `relay.Join` when framing is no
longer needed. The per-connection guest budget is NOT owned by Session: it is a `budget.Engine` decorator
around `Engine` (P1), so Session tests never need a budget.

```go
package session

type HeadPolicy uint8  // HeadFirst | HeadEach
type StateScope uint8  // ScopeMessage | ScopeConnection

type Options struct {
	HeadPolicy     HeadPolicy
	StateScope     StateScope
	Body           BodyPolicy   // none | request | response | both
	Mutation       MutationMode // none | replace | redact
	Overlap        int          // 0..64 (P4a)
	HeaderOps      bool         // P4c
	MaxHeader      int
	MaxBody        int64        // per-message limit; no cumulative limit (SSE: per event only)
	InspectTimeout time.Duration
	IdleTimeout    time.Duration
}

// Preread owns the bytes already read before dial. It is a copy, never a slice of
// the tlspeek pooled buffer (sni.go:94 returns that buffer to the pool).
type Preread struct{ /* owning bytes */ }

type CloseReason uint8 // EOF | Reset | Denied | FramingError | BudgetExhausted | IdleTimeout

type Result struct {
	Rx, Tx int64
	Close  CloseReason
}

type Engine interface {
	OnEventResult(ctx context.Context, connID uint64, phase abi4.Phase, flags abi4.Flags, ev abi4.Event) (abi4.EventResult, error)
	Plan() abi4.Plan
	Caps() abi4.Caps
}

// Serve runs until the connection ends. The request-side Framer starts from pre
// (copied into its buffer). The http mode must NOT run the shared DrainTo replay
// of handler.go:302-326; ownership of the peeked bytes passes to Serve.
func Serve(ctx context.Context, eng Engine, o Options, pre Preread,
	client, server net.Conn, m *observe.Metrics) (Result, error)
```

`*abi4.Engine` already has `Plan()` and `Caps()` (`pool.go:57-61`), so it satisfies `Engine`. Tests use a fake.
Chunked/SSE selection lives in `Framing.Kind`; `listener_config.go` decides what is allowed. Pipelined bytes
are held inside the request Framer for `HeadEach` (bounded by MaxHead + MaxUnit); `HeadFirst` with a body
policy keeps today's deny-on-extra-bytes behaviour (`flow.go:20-22`).

### 3.4 Plugin-facing seam

Unchanged in shape:

- Exports: `wg_abi`, `wg_caps`, `wg_buf_ptr`, `wg_buf_len`, `wg_out_ptr`, `wg_out_len`, `on_event(i64, i32, i32, i32, i32) -> i64`, `on_accept(i64, i64, i32) -> i32`, `on_close`, `on_close_ex`.
- Verdict: low 32 bits; 0 allow, 1 deny, 2+n route (`plan.go:138-162`).
- Envelope: IN magic `0x57473445`, OUT magic `0x5747344F`, 24-byte header, 16-byte table entries.
- Compatibility rules, unchanged: guests skip unknown IN sections (`parse.go:82-84`, `v4.rs:271`); the kernel rejects unknown OUT sections (`output.go:88-89`).

A guest that does not declare a capability bit never receives the matching IN section, and the kernel refuses
the matching OUT section from it.

### 3.5 ABI delta (complete)

| Item | Direction | Kind or phase | Cap bit | Phases | Old guest on new kernel | New guest on old kernel |
|---|---|---|---|---|---|---|
| ConnInfo (format unchanged) | IN | section 4 | 3 `CapConnInfo` (existing) | pre-dial events only | Not sent | Old kernel never sends it |
| Overlap | IN | section 7 | 11 `CapOverlap` = 1<<11 | body events | Not sent | Never seen |
| Counters | IN | section 8 | 12 `CapRateCounters` = 1<<12 | pre-dial events only | Not sent | Never seen |
| Spans | OUT | section 9 | 9 `CapSpans` = 1<<9 | body events | n/a | Old kernel rejects kind 9 and denies the event (fail-closed) |
| HeaderOps | OUT | section 10 | 10 `CapHeaderOps` = 1<<10 | head phases, `http` mode | n/a | Old kernel rejects kind 10 and denies (fail-closed) |
| BodyReplace | OUT | section 11 | 14 `CapBodyReplace` = 1<<14 | body events, `body_mode: buffered` | n/a | Old kernel rejects kind 11 and denies (fail-closed) |
| SSEEvent | phase | 6 | 13 `CapSSEEvents` = 1<<13 | response direction | Not sent; plan refused at load if the guest lacks the cap | Old kernel does not know phase 6 and denies |
| InspectSSEEvents | plan bit | 64 | n/a | n/a | n/a | n/a |

Rules:

- Known-kind rules unchanged. `count` stays 0 on new kinds. Spans and HeaderOps record counts are derived from
  section size (8-byte and 4-byte records).
- OUT sections strictly ascending: state (5), mutation (6), spans (9), header ops (10), body replace (11). Mutation and body replace are mutually exclusive per event.
- IN sections strictly ascending: blob (1), index (2), start (3), conn (4), state (5), overlap (7), counters (8).
- `Plan` stays `uint8`: bit 64 (P3) is 1<<6 and bit 128 (P2d, `InspectBodyReplace`) is 1<<7. After P2d the
  `uint8` is full: any further plan bit requires widening `Plan` to `uint16`, which is an ABI change with its own
  PR. P3 extends `Validate`, the `known` mask, `Has`, `HasEventPhases` and `RequiredCaps`
  (`plan.go:37-133`) for bit 64; P2d does the same for bit 128. `plugins/rust/examples/http_body_guard/src/lib.rs` has
  an exhaustive `match call.phase` that must gain every new variant.
- Plan bit 128 (`InspectBodyReplace`) requires `InspectRequestBody` or `InspectResponseBody` and excludes
  `InspectSSEEvents`.
- Plan bit 64 excludes `InspectResponseBody` and requires `InspectResponseHeaders`. `Plan.Validate`
  (`plan.go:76-96`) is extended accordingly.
- Unknown capability bits in `wg_caps` are rejected at load (fail-fast): a guest declaring `CapSpans` must not
  load on an old kernel and deny at runtime. Checked in `load.go` beside the required-caps check.
- ConnInfo (C6) is sent only on pre-dial events. SNI and ALPN are appended into the blob: the SDK exposes
  `payload_len = min(SNIOff, ALPNOff)` so guests that scan the blob skip metadata (`envelope.go:19, 269-273`).
- `invoke` still refuses flag bits outside 0x1f (`v4.rs:493`). No flag is added.
- No new export. The ABI version constant does not change.

Counters section (kind 8, outside the arena, fixed size, six little-endian `u32`):
`ip_window_count, subnet_window_count, ip_concurrent, subnet_concurrent, ban_strikes, window_ms`.

### 3.6 Capability matrix

Owner: K = kernel, P = plugin. Phase numbers follow the existing numbering plus phase 6 (C5).

| ID | Capability | Owner | Mechanism | Cap bit | Bound enforced | Fail-closed | Test | Phase |
|---|---|---|---|---|---|---|---|---|
| C1 | Secret masking (spans, fresh bytes only) | P: which fresh ranges. K: validate, mask in place, keep length | OUT kind 9, body phases | 9 CapSpans | <= 128 records; 1 <= len <= 1024; off+len <= fresh length; never in overlap; exclusive with OUT mutation; length preserved | Event denied, connection closed, no bytes forwarded. Without holdback (C14) or buffering (C15) a secret split across chunks is only detected via C13 and the connection is denied; with either mechanism it is masked | property test; exhaustive detection with C13; exhaustive masking with C14 and C15 | P4b |
| C2 | Header ops (mask, drop) | P: which header index and op. K: rebuild head, re-parse | OUT kind 10, 4-byte records `{op u8, reserved u8, index u16}`, head phases, `http` mode only | 10 CapHeaderOps | <= 128 records; index < header count; nine framing and hop-by-hop names cannot be dropped, and two of them cannot be masked; rebuilt head re-parsed (`envelope.SplitHeaders`) | Event denied | forbidden-name table, every name, mask and drop | P4c |
| C3 | Per-request policy (`head_policy: each`) | P: verdict per message. K: framing, one request in flight, handoff | Existing phases 1 and 3 on every message; no new cap | existing CapHeaderIndex, CapStartLine | MaxHeader <= 16389; <= 512 fields; `inspect_timeout` per head; body framed fully before the next head | Deny or framing error closes both sides | keep-alive session test with mixed verdicts; denied bytes reaching backend = 0 | P2b |
| C4 | Chunked decode | P: decoded payload units. K: decode, forward wire bytes, map payload to wire | Existing body phases 2 and 4 with First/Last flags; no new cap | existing CapBlob | hex size <= 16 digits; decoded total <= max_body_bytes; unit bound; no chunk extensions; no trailers; TE with CL refused | Framing error -> deny | differential against `net/http`; identity round trip | P3 |
| C5 | SSE events | P: event-aligned units. K: split at event boundary, flush per event | New event phase 6 `SSEEvent`, response direction, plan bit 64 | 13 CapSSEEvents | event <= unit bound, else framing error; excludes response body mode; no buffering beyond the current event | Deny or oversize event closes | handshake test: event N+1 is not sent before the client reads event N | P3 |
| C6 | Routing ladder | P: verdict `2+n`. K: validate index, dial the pool | Rung 1 config only (`route_pools`, `sni_routes`); rung 2 verdict on pre-dial events with ConnInfo | rung 2: 3 CapConnInfo | `ValidateVerdict` (`plan.go:150-162`); index < len(route_pools); `route_pools` with `head_policy: each` refused at load | Invalid index -> deny (`dispatch.go:98-101`) | rung 2 SNI route test; rung 1 existing tests | P5 (rung 1 exists) |
| C7 | Same-length body mutation | P: replacement bytes. K: length check, chunking, commit on allow | Existing OUT kind 6, body phases, `mutation_policy: replace` | 7 CapMutation | replacement length == chunk length (`flow.go:78-80`); chunk size (`flow.go:25-28`); state capacity reduced when mutating (`body.go:26-29`) | Deny closes (`flow.go:75-81`) | existing body tests; `http_body_guard` conformance | exists |
| C8 | State across chunks and messages | P: state content. K: storage, bounds, reset, commit on allow | Existing IN and OUT kind 5; new `state_scope` (`message` default, `connection`) in `http` mode | 4 CapStateIn, 5 CapStateOut | slot <= `state.go:8` ceiling; per direction; `message`: reset at each head of that direction; `connection`: reset only at connection close | Commit only on allow (`state_dispatch.go:17-21`); deny keeps prior state | cross-chunk accumulation test; reset tests for both scopes | P2b |
| C9 | Connection lifecycle | P: accept or deny, observe. K: exactly-once pairing, budget, lifetime cap | Existing `on_accept`, `on_close`, `on_close_ex` | 8 CapLifecycle | hook budget applies to these calls (section 3.8); lifetime cap is kernel-only | `on_accept` error or trap -> deny (`handler.go:140-146`) | `lifecycle_test.go`; handler pairing tests | P1 (budget) |
| C10 | Rate-limit decisions | K: counters and hard limits (run before the plugin, `handler.go:94-121`). P: stricter thresholds via verdict | New IN section 8 `Counters`, pre-dial events only | 12 CapRateCounters | fixed-size struct; snapshot values at accept; a plugin can deny but cannot raise a kernel limit | Deny closes | counter equality against `ratelimit` through a new read-only accessor | P5 |
| C11 | Per-phase metrics | K only. The plugin has no channel for labels | none (kernel `observe`) | none | label sets bounded: listener (config), phase enum, verdict enum; no plugin-supplied strings | n/a | label cardinality test | P1 (budget), P2b (verdicts) |
| C12 | Opaque mode for non-HTTP | P: allow or deny per chunk. K: bounded chunks, direction flags, no mutation | Phase 5 via `once` and `stream` | 6 CapOpaque | chunk <= `relay.IdleBufferSize`; direction bits exclusive; no OUT mutation (`docs/en/plugins.md:90-91`) | Deny closes | existing relay and `proxy_l4_test` tests; `stream_guard` conformance | exists |
| C13 | Cross-chunk detection (overlap) | P: matches across overlap plus fresh. K: keeps the last N inspected body bytes per direction | IN kind 7 `Overlap` (u32 length in arena), body phases | 11 CapOverlap | `overlap_bytes` <= 64; overlap_len <= blob length; overlap never forwarded twice | A match touching overlap -> the guest denies (detection-only, decided) | exhaustive split test: secrets 8-32 bytes, 2- and 3-way splits | P4a |
| C14 | Holdback for redaction | K: withholds the last `holdback_bytes` of each unit instead of forwarding it, prepends it to the next unit, and forwards only the confirmed prefix | Config `holdback_bytes`, framed body mode, requires C1 or C13 | none new (kernel-only); reuses CapSpans or CapOverlap semantics | `holdback_bytes` <= `max_holdback_bytes` (256); a unit shorter than the holdback is not forwarded at all; the tail is released at message end | Framing error or timeout closes; nothing is forwarded from an unconfirmed tail | exhaustive split test: zero leaks for every split position with `holdback_bytes >= L-1`; latency of the tail measured | P4d |
| C15 | Whole-message body replace | P: complete replacement body. K: buffers the message, validates, rewrites `Content-Length`, forwards | OUT kind 11 `BodyReplace`, `body_mode: buffered`, body phases | 14 CapBodyReplace | `max_buffered_body` (message memory cap); replacement length <= `max_buffered_body`; framed body only, no chunked in v1; no body mutation records in the same event | Deny, oversize or invalid replacement closes; the message is not forwarded | golden replay of rewritten messages; length rewrite tests; oversize refusal | P2d |

Out of scope (no enforcement point in this release):

- Rung 3, per-exchange routing (section 3.7).
- Spans, mutation or holdback on opaque `stream`. Opaque mode forbids mutation (`docs/en/plugins.md:90-91`).
- Counters on `on_accept`. Lifecycle hooks have no envelope; adding one changes an export signature.
- HTTP/2 parsing (future Framer adapter).
- Guest clocks, randomness, sockets, filesystem.

Enforcement points for the new OUT sections are engine `Options` flags (`AllowSpans`, `AllowHeaderOps`,
`PreDialCounters`), not `dispatch.go`: dispatch cannot see listener policy (`registry.go:110`), and the
pre-dial property is a call-site property, not a phase property (`adapters.go:33-50`).

Unsupported framing (upgrade, close-delimited bodies, unknown transfer encodings) denies the connection in
this release. The `unsupported_framing: opaque` fallback of revision 3 is removed (Q6 rejected): it
contradicts invariant 6.2 and the no-second-fallback rule. A bounded opaque fallback is a separate future
issue.

### 3.7 Routing ladder

| Rung | Mechanism | Owner | Status |
|---|---|---|---|
| 1 | Connection-level `route_pools` (verdict on the first head or first opaque chunk) and `sni_routes` (config only) | P: verdict. K: dial | In this release (existing) |
| 2 | SNI and ALPN routing: pre-dial verdict reads ConnInfo SNI and ALPN (C6) | P: verdict. K: populate ConnInfo, dial | In this release (P5) |
| 3 | Per-exchange routing: each request on a connection may select a different pool | P: verdict per request. K: re-dial per request, no keep-alive reuse across pools, one upstream per exchange | **Not in this release.** Follow-up after P6, with its own invariants and an issue |

Rung 3 is not a partial feature. Until it exists, `route_pools` with `head_policy: each` is refused at load.

### 3.8 Target configuration

```yaml
accept_rate:                        # optional, global, off by default
  per_second: <set by operator>
  burst: <set by operator>

listeners:
  - name: api
    addr: ":8443"
    upstream_pool: api
    max_conn_lifetime: <operator>   # optional, 0 = unlimited (default)
    tls:
      cert_file: cert.pem
      key_file: key.pem
      alpn: [http/1.1]              # optional, empty = no NextProtos (default); P6
    plugin:
      path: ../plugins/rust/examples/http_body_guard/http_body_guard.wasm
      data_mode: http               # once | headers | stream | http
      head_policy: each             # first (default) | each  (http only)
      chunked: reject               # reject (default) | decode  (http; decode from P3)
      sse: body                     # body (default) | events  (http; needs CapSSEEvents)
      state_scope: message          # message (default) | connection  (http)
      body_policy: both
      body_mode: framed             # framed (default) | buffered  (P2d)
      max_buffered_body: 262144     # buffered only; per message, both directions (P2d)
      mutation_policy: none         # none (default) | replace | redact (redact: P4b)
      overlap_bytes: 0              # 0 (default) .. 64  (needs CapOverlap; P4a)
      holdback_bytes: 0             # 0 (default) .. 256; framed only (P4d)
      header_ops: false             # default false (needs CapHeaderOps; P4c; http only)
      rate_counters: false          # default false (needs CapRateCounters; P5)
      timeout: 1s
      inspect_timeout: 3s
      max_header_bytes: 16384
      max_body_bytes: 1048576
      hook_budget_per_conn: <required, > 0; recommended example value from the P0 log>
      hook_budget_per_second: 0s    # optional, 0 = off (P1)
      route_pools: []               # http: only with head_policy: first
```

Rules, all fail-fast in `listener_config.go`:

- `hook_budget_per_conn` is required and greater than zero for every listener with a plugin, whatever the
  mode (once, stream, headers, http, lifecycle). A plugin listener without a positive value fails validation.
  There is no default and no startup warning for it. Backward compatibility is not a goal (no users yet): an
  old config without the key is rejected on a new binary, and rollback is "redeploy the previous config+binary
  pair" (section 7.4).
- Mode-specific keys are accepted only where listed. `chunked: decode` is refused before P3. `mutation_policy:
  redact` is refused before P4b. `overlap_bytes`, `rate_counters` and `header_ops` require the matching cap in
  the guest (checked at load against `Plan.RequiredCaps`, as `CapMutation` is at `registry.go:110`).
- Unsupported framing (upgrade, close-delimited, unknown transfer encodings) denies the connection. There is
  no `opaque` fallback in this release (section 3.6, Q6 rejected).
- `max_body_bytes` is a per-message limit in `http` mode: every message re-frames and re-checks it. SSE applies
  no cumulative limit, only the per-event bound (I3.4).
- `mutation_policy: replace` and `redact` require `body_policy` (`listener_config.go:282-284`).
- `body_mode: buffered` requires `body_policy` and is mutually exclusive with `overlap_bytes > 0`, `holdback_bytes
  > 0`, `chunked: decode` and `sse: events` in this release. It is refused before P2d. `max_buffered_body` is
  accepted only with `buffered`. A buffered listener cannot also be a framed one: one body adapter per listener.
- `holdback_bytes` requires `body_mode: framed`, `body_policy`, and a guest with `CapSpans` or `CapOverlap`. It is
  refused before P4d. A guest whose plan declares neither capability is refused at load.
- `holdback_bytes >= 1` is the only configuration that provides the redaction guarantee for framed bodies; `0`
  means detection-only, which is the current behaviour and stays the default.
- `route_pools` with `head_policy: each` is refused (Q1). `route_pools` requires `once`, `headers`, or `http`
  with `head_policy: first`.
- SNI passthrough routes are refused for `headers` and `http` (`listener_config.go:261-263`).
- `tls.alpn` containing `h2` is refused with `headers` or `http` (P6).
- All new keys are optional except `hook_budget_per_conn`. A config without the other new keys loads with the
  behaviour of the current release.

---

## 4. Phased plan

Each phase lists goal, non-goals, files, interface changes, invariants with the enforcer, risks, tests and
acceptance. Files are repo-relative. A phase that changes behaviour documented in `docs/en/*.md` updates the
`docs/ru/*.md` pair in the same commit (AGENTS.md). Tests sit beside sources and use no `time.Sleep`.

Every phase PR includes two things: the L4 no-regression run (section 8.4) on the same stand against the
pre-phase build, and the cost ratios of the capabilities it adds (section 8.5). Numbers go to
`benchmarks/measurement-log.md`.

### P0. Measurement and per-event cost

**Goal.** Make the L4 comparison and the per-capability ratios measurable before any data-path change.
Record the noise band of every benchmark row on the stand.

**Non-goals.** No production code change. No config key.

**Files.**
- `internal/plugin/abi4/engine/engine_bench_test.go`: add `BenchmarkOnEventNoop` (opaque phase, noop guest).
- `internal/proxy/proxy_http_test.go:473-483`: `benchBodyWithMode` takes the chunk size; add sub-benchmarks at a small and a large body size for `once`, `headers`, `stream`, and for `headers` WITH `body_policy: request|response` at several sizes. The Exchange path that P2c replaces is otherwise unmeasured (Б12).
- `scripts/bench-ab.sh` (new): interleaved A/B runner (section 8.2).
- `benchmarks/measurement-log.md` (new): stand description, baseline medians transcribed from `benchmarks/linux-current-results.txt`, noise bands from A/A runs.
- Optional, on request only (D13): an Envoy target in the proxy-comparison harness.

**Interface changes.** None.

**Invariants.** Records the existing invariant: no allocations on the no-plugin relay path (`benchmarks/linux-current-results.txt`, zero-copy rows).

**Risks.**
- Container noise is large relative to small effects. Mitigation: dedicated stand, interleaved rounds, noise bands measured, not assumed (section 8.3).
- The read size on loopback is not measured, so the per-event cost model is unverified. Mitigation: record a read-size histogram in a test-only counter.

**Test plan.**
- Benchmarks: new ones above plus existing `BenchmarkThroughput`, `BenchmarkHeadersBody`, `BenchmarkRelayLatency`, `BenchmarkConnHotPath`.
- Conformance: `stream_guard` and `http_body_guard` run under the stream and headers benchmarks, recording per-event cost and allocation counts.

**Acceptance.**
- A1: A/A run (baseline against itself, 10 interleaved rounds) produces a noise band for every L4 row, recorded in the log.
- A2: `BenchmarkOnEventNoop` cost and allocations recorded. Per-event kernel overhead is reported as a share of the stream-path cost; if it dominates, the call-context allocations (`pool.go:21`, `dispatch.go:90`) are addressed before P2, and the change is measured as a ratio.
- A3: header-mode cost at the large body size recorded against splice at the same size, both with and without
  `body_policy` (resolves D2 and covers the Exchange path).
- A4: per-event allocations in stream mode recorded and attributed.
- A5: read-size histogram recorded; it sizes the budget default (P1) and the per-event model.
- A6: the stand description and the log schema are committed. No threshold is set in P0.

---

### P1. Harness contract: guest time budget, lifetime, accept rate, metrics

**Goal.** Bound guest execution per connection (all plugin listeners) and per listener. Bound connection
lifetime and the global accept rate. Add kernel-owned budget and verdict metrics (C9, C11).

**Non-goals.** No plugin-visible change. No CPU-clock measurement (guests have no clock; the kernel times the
guest call). No per-request budget (P2b).

**Files.**
- `internal/config/config.go:24-46`: `AcceptRate` (`yaml:"accept_rate"`); validated in `Validate` (`:102-125`).
- `internal/config/listener_config.go:79-90`: `MaxConnLifetime` (`yaml:"max_conn_lifetime"`).
- `internal/config/listener_config.go:109-122`: `HookBudgetPerConn` (required, > 0), `HookBudgetPerSecond`
  (optional, 0 = off); rules in section 3.8.
- `internal/config/listener_config.go:161-318`: validation for every plugin listener.
- `internal/config/config_test.go`, `listener_config_test.go`: rule tables.
- `internal/plugin/abi4/engine/dispatch.go:90-96`: `EventResult.Elapsed` measured around `CallWithStack` only, not around `borrow` (`pool.go:17-43`).
- `internal/plugin/abi4/engine/lifecycle.go`: `OnAccept` and `OnCloseConn` return elapsed time.
- `internal/proxy/budget/budget.go`, `budget_test.go` (new): `ConnBudget`, `Listener`, and the `Engine`
  decorator that wraps an `abi4.Engine` and gates `OnEventResult`.
- `internal/proxy/runtime/snapshot.go:16-40`: `ResolvedListener.Budget *budget.Listener`.
- `internal/proxy/runtime/registry.go:35-42`: `budgets map[string]*budget.Listener`, keyed by name like `limiters` (`limits.go:83-93`), so it survives reloads.
- `internal/proxy/runtime/build.go:100-118`: attach the listener budget.
- `internal/proxy/conn/handler.go:129-156, 222-226, 252-255, 277-279, 330-336`: wrap the engine in the budget
  decorator for the connection; the `on_close` defer (`:129-138`) stays outside the budget gate; lifetime
  context around join.
- `internal/proxy/server/server.go:67`, `accept.go:46-64`: accept limiter lives in `Server` beside the listener
  map, is checked before `connWG.Add` (`:64`), is updated in place on reload (like
  `ratelimit.Limiter.Update`), and has a reload test.
- `internal/ratelimit/accept.go`, `accept_test.go` (new): token bucket with injected clock.
- `internal/observe/metrics.go`: `wasmgate_plugin_budget_denied_total{listener}`, per-phase verdict counters
  (fixed fields; `observe` has no dynamic labels, `metrics.go:73-129`), `wasmgate_connections_lifetime_closed_total`,
  `wasmgate_connections_accept_rejected_total`. The `hook_seconds` histogram is deferred out of P1.
- `internal/proxy/runtime/registry.go:201-213`: `samePluginConfig` compares every key that affects
  `resolvePluginPlan` or `Options` (including the new ones); a table test asserts that changing any one key
  flips equality.
- Example configs and fixtures (N4 in section 9): `configs/showcase.yaml` (9 plugin listeners), `docs/en/plugins.md`, `docs/ru/plugins.md`, `docs/en/configuration.md`, `docs/ru/configuration.md`, and the Go `PluginConfig` literals.

**Interface changes.**

```go
// internal/proxy/budget
type ConnBudget struct{ /* limit; used (atomic) */ }
func NewConnBudget(limit time.Duration) *ConnBudget
func (b *ConnBudget) Exhausted() bool        // checked before each on_event call
func (b *ConnBudget) Charge(d time.Duration) // after each call; atomic (two copy goroutines in stream mode)

type Listener struct{ /* token bucket; atomic */ }
func NewListener(perSecond, burst time.Duration) *Listener
func (l *Listener) Allow(now time.Time) bool
func (l *Listener) Charge(now time.Time, d time.Duration)

// Engine decorates an abi4.Engine with the per-connection budget. It satisfies
// the session.Engine interface, so Session never knows about budgets.
type Engine struct {
	abi4.Engine
	Budget *ConnBudget
	Listen *Listener
}

func (e Engine) OnEventResult(ctx context.Context, connID uint64, phase abi4.Phase,
	flags abi4.Flags, ev abi4.Event) (abi4.EventResult, error) // gates, then charges the call span

// internal/ratelimit
type Accept struct{ /* GCRA; atomic */ }
func NewAccept(perSecond, burst int) *Accept
func (a *Accept) Allow(now time.Time) bool
```

**Invariants and enforcers.**
- I1.1: no `on_event` call starts for a connection whose budget is exhausted. Enforced by the decorator before
  each call. Overshoot is at most one call.
- I1.2: the listener bucket gates `on_event` calls only. It does not gate `on_accept`: a single exhausted
  bucket must not reject every new connection of the listener.
- I1.3: a socket rejected by the accept limiter creates no goroutine. Enforced by `server/accept.go`.
- I1.4: lifetime closes both sides through the same context path as shutdown (`relay.go:74-77`). No second close path.
- I1.5: a plugin listener without a positive `hook_budget_per_conn` fails validation (required key; no default).
- I1.6: metric label sets are enumerated in code. No label comes from plugin output.
- I1.7: `on_accept` and `on_close` always run, even when the budget is exhausted; their time is charged but
  they are never gated. `on_close` runs exactly once per accepted connection (pairing,
  `handler_test.go:247`). Enforced by keeping the defer call outside the budget gate.

**Risks.**
- Wall time includes GC and scheduler delay. Mitigation: charge only the call span; choose the recommended
  example value from the P0 log.
- Silent deny to the client. Mitigation: metric plus rate-limited log through `observe.Limiter` (`handler.go:76`).
- Lifetime cuts SSE streams. Mitigation: off by default; the docs say that SSE needs a lifetime longer than the stream.
- Accept limiter mis-sized behind a bursty balancer. Mitigation: off by default; the reject metric is published before enabling.

**Test plan.**
- Unit: `budget_test.go` concurrent `Charge` and `Exhausted` under `-race`; bucket table with a fake clock. `accept_test.go`: exactly `burst` admissions at one instant; after an elapsed interval, exactly `rate * elapsed` more, with a fake clock.
- Unit: `dispatch_test.go`: `Elapsed` is set for a call and excludes the `borrow` wait (pattern of `TestEngineMaxInstances`, `dispatch_test.go:179`).
- Integration: `conn/handler_test.go`: fake engine with a fixed per-call cost; after exhaustion the next event is denied and the fake records no call.
- Integration: the budget decorator gates `on_event` but never `on_close`: a fake engine counts calls; after
  exhaustion `on_close` still reaches the fake exactly once (I1.7).
- Registry: table test — changing any one plugin key flips `samePluginConfig` (`registry.go:201-213`).
- Integration: lifetime test with a deadline channel, not a sleep.
- Config: every plugin listener without a positive `hook_budget_per_conn` is refused; example configs carry an
  explicit value and validate with `wasmgate -config <file> -validate`.

**Acceptance.**
- A7: overshoot test: after exhaustion, no further guest call is made; overshoot is at most one call.
- A8: accept limiter admission counts match the bucket arithmetic under a fake clock.
- A9: lifetime close happens at the deadline within the test's own timing tolerance.
- A10: all example configs and fixtures validate; no plugin listener remains without a budget.
- A11: L4 no-regression run passes (section 8.4). Cost ratios of the budget accounting are reported (section 8.5).

---

### P2a. Framer seam (pure refactor)

**Goal.** Move Content-Length framing out of `httpinspect` into `internal/proxy/framer` with no change to bytes on the wire or to any decision.

**Non-goals.** No new key. No Session. No behaviour change.

**Files.**
- `internal/proxy/framer/framer.go`, `http1.go` (new): section 3.2 types; identity and Content-Length adapter. Framing decisions move from `httpinspect/body.go:86-114, 146-183` without plugin calls.
- `internal/proxy/framer/framer_test.go` (new): table tests; one-byte-at-a-time reader for every case.
- `internal/proxy/httpinspect/body.go`, `flow.go`: consume `framer.Unit` (`flow.go:16-93`).
- `internal/proxy/httpinspect/testdata/golden/` (new): transcripts (section 7.3).

**Interface changes.** `framer` package only.

**Invariants.**
- I2a.1: bytes forwarded are identical before and after (golden replay).
- I2a.2: error classes unchanged (`errBodyFraming`, `errBodyTooLarge`, `errBodyMutationPolicy`), so metrics and logs do not move.

**Risks.** Drift in response framing for HEAD, 204, 205, 304. Mitigation: golden corpus recorded on `2ff37ac`, not on the refactor branch.

**Test plan.**
- Golden corpus of at least 200 transcripts. Matrix: methods GET, HEAD, POST, PUT; request Content-Length absent, zero, small, large, and above `max_body_bytes`; `Transfer-Encoding` present or absent; response statuses 200, 204, 205, 304, 404, and the refused 1xx range; body with and without Content-Length; policies none, request, response, both; mutation none and replace.
- Conformance: `http_body_guard` through the matrix.

**Acceptance.**
- A12: zero byte differences over the golden corpus.
- A13: existing test assertions unchanged (the diff adds tests and does not edit assertions).
- A14: L4 no-regression run passes; `HeadersBody/headers` and `/once` at each body size are within their noise band against P0.

---

### P2b. Session, `head_policy: each`, state scopes

**Goal.** Keep-alive HTTP/1 inspection per message on one connection (C3), with message- or connection-scoped state (C8). Add `data_mode: http` beside `headers`.

**Non-goals.** No chunked decode (P3). No SSE (P3). No redaction, header ops or overlap (P4). No rung 3.

**Files.**
- `internal/proxy/session/session.go`, `loop.go` (new): `Config`, `Engine`, `Run`; request loop and response loop; per-message handoff channel.
- `internal/proxy/session/state.go` (new): slot ownership per scope (C8).
- `internal/proxy/session/session_test.go` (new): fake engine over in-memory connections.
- `internal/proxy/runtime/registry.go:53-60`: `PluginHTTP` added to `PluginMode`. `resolvePluginPlan` (`:68-115`) maps `data_mode: http`. Plan bits: request headers always; response headers and response body when `body_policy` asks.
- `internal/proxy/runtime/plan_test.go:118-132`: rows for `http`.
- `internal/proxy/conn/handler.go:193-288`: one new `case pruntime.PluginHTTP:` that performs the pre-dial head read (`ReadHeaderBlock`, `headers.go:32`), routing, dial, and then `session.Run` with `preread`. One more branch in `:331-335`.
- `internal/config/listener_config.go:56-65, 252-287`: `DataModeHTTP`; keys `head_policy`, `unsupported_framing`, `state_scope` (all optional, defaults in section 3.8); rules.
- `internal/config/listener_config_test.go`: rule table.
- Docs (en and ru): `configuration.md`, `plugins.md`.

**Body adapter seam.** Session owns the connection, the per-message handoff and the engine calls; the body
adapter owns framing and unit production. P2b defines the interface, so P2d adds an adapter instead of editing
Session:

```go
// internal/proxy/session
type BodyAdapter interface {
    // Next returns the next unit of one message, or io.EOF at the message end.
    // fresh aliases an adapter-owned buffer and is valid until the next call.
    Next(dst []byte) (unit Unit, err error)
    // Confirmed reports how many prefix bytes of the last unit the kernel may forward.
    Confirmed() int
    // Replace rewrites the message body from the guest's decision.
    Replace(decision Decision) error
}
```

Two implementations in P2b: `framed` (current behaviour, chunks with the 2 KiB mutation rule) and `head-only`
(no body inspection). P3 adds `chunked`, P2d adds `buffered`. Session never switches on `body_mode`; the factory
in `runtime` does. A listener resolves exactly one adapter, which is why `framed` and `buffered` are mutually
exclusive at load.

**State ownership.** Two models are implemented and tested side by side in P2b, because they trade isolation
against reuse:

- `pinned`: the instance belongs to the connection for its lifetime; the guest keeps state in its own memory.
  No round trip, no copy, but the pool cannot reuse the instance and resident memory grows with connections.
- `envelope`: the instance returns to the pool after every call; state travels in the OUT/IN state section.
  Isolation holds by construction, and the cost is a copy plus the slot limit (`state.go:8`).

`state_scope` selects the lifetime (`message` or `connection`); `state_model` selects the ownership. The default
is `envelope`, because it is the model whose isolation does not depend on the pool being correct. The isolation
claim is proven by a test, not by documentation: connection A must never observe a byte written by B, including
after a forced instance swap. `docs/en/plugins.md:66-68` stops being a warning and becomes a stated invariant.

**Interface changes.** Section 3.3. `PluginMode` gains `PluginHTTP`. `state_model` is a new optional key with
values `envelope` (default) and `pinned`.

**Invariants and enforcers.**
- I2b.1: at most one request in flight per connection. The request loop does not read head N+1 until the response loop has forwarded the final unit of response N. Enforced in `session/loop.go` by a per-message channel.
- I2b.2: a unit is forwarded only after its verdict is allow. Enforced in `session` before write (same rule as `flow.go:52-93`).
- I2b.3: deny, framing error, or unsupported framing (with `deny`) closes both sides; nothing after the failing unit is forwarded.
- I2b.4: no per-request goroutine. Two goroutines per connection, as in `exchange.go:30` and `relay.go:83-84`.
- I2b.5: `head_policy: first` with no `body_policy` hands the connection to `relay.Join` after the first head, so splice stays available (`relay.go:188-190`).
- I2b.6: a final response that completes while the request body is incomplete aborts the upload, but only the part that still needs a client read. Bytes already received into the preread or the connection buffer are forwarded to the backend before both sides close. The response direction arms an immediate client read deadline and waits, bounded, for the request direction to drain its buffer; the outcome does not depend on which goroutine runs first. The same drain runs when the response direction ends before a final response (backend EOF, response framing error, or a client write failure).
- I2b.7: removed with `unsupported_framing: opaque` (Q6 rejected). Unsupported framing closes the connection; there is no fallback path.
- I2b.8: `state_scope: message` resets a direction's slot at each head of that direction; `connection` resets only at close. Commit only on allow (`state_dispatch.go:17-21`).
- I2b.9: state of one connection is never readable by another, in both ownership models. Enforced by `session/state.go` and proven by the forced-swap test; a violated assertion is a load-time failure, not a logged warning.
- I2b.10: Session calls the adapter, never the wire. The adapter is the only place that knows about Content-Length, chunked or buffering; a unit is forwarded only after the adapter confirms it.

**Risks.**
- Sequential processing could break early final responses. Mitigation: two goroutines; the response direction proceeds once head N is forwarded, as today.
- Pipelined requests. Mitigation: framer buffer bounded by `MaxHead` plus the unit bound; bytes past the boundary wait until I2b.1 allows them (Q5).
- Name collision with `internal/controlplane/session` (Q9).

**Test plan.**
- Unit: `session_test.go`: verdict per message; second message denied with zero bytes at the backend; early response with unfinished upload closes; pipelined bytes held; HEAD, 204, 304 framing; state reset tests for both scopes; cross-chunk accumulation.
- Integration: keep-alive connection with many sequential requests and mixed verdicts.
- Conformance: `http_guard` in `http` mode; first-message verdicts equal `headers` verdicts.
- Isolation: two concurrent connections with a guest that writes its own id into state; connection A reads only its own id, including after a forced pool swap (`max_instances: 1`, three connections).
- Adapter: `framed` and `head-only` adapters pass the same golden transcripts as the current path.
- Fuzz: `FuzzHeadFraming`, corpus checked in.
- Benchmark: `BenchmarkHTTPEach` for `http` with `head_policy: each` and for `headers` one request per connection (section 8.5, row 1).

**Acceptance.**
- A15: the keep-alive mixed-verdict suite behaves as specified; zero bytes of denied messages reach the backend.
- A16: per-request cost ratio (`http`/`each` against `headers` per request) reported; connection-setup difference reported separately.
- A17: golden transcripts for `headers` unchanged.
- A18: L4 no-regression run passes.
- A18b: the isolation test fails when the model is deliberately broken (a shared slot across connections), proving the test detects the condition it claims to detect.

---

### P2c. Move `headers` onto Session and delete `httpinspect.Exchange`

**Goal.** One code path for HTTP/1 inspection. Delete `httpinspect.Exchange` in the same change-set (Q3).

**Non-goals.** No change to `headers` semantics (section 7.1).

**Gate before the PR opens.** Session passes every test that exercises the Exchange today (`internal/proxy/httpinspect/body_test.go`, `internal/proxy/proxy_http_test.go`, `internal/proxy/conn/handler_test.go`) and the golden corpus replays with zero differences.

**Files.**
- Delete: `internal/proxy/httpinspect/exchange.go`, `flow.go`, `relay_flow.go`, `body.go` (or the framer-facing pieces left after P2a).
- Port: every Exchange test becomes a Session test in the same PR (`httpinspect/body_test.go` to `session/session_test.go`). Translated, not dropped.
- `internal/proxy/conn/handler.go:218-226, 331-335`: `headers` with `body_policy` uses `session.Run`; `headers` without `body_policy` uses `session` with `head_policy: first`, which hands off to the relay (I2b.5).
- Docs (en and ru): `plugins.md` (the one-exchange rule is stated as an invariant of `body_policy`, not as a Session limit).

**Invariants.** C1-C7 and C9 of section 7.1 hold unchanged. I2b.1-I2b.8 hold for `headers` too.

**Acceptance.**
- A19: golden transcripts: zero differences.
- A20: every former Exchange test has a Session counterpart; no test removed without a replacement (checked in review).
- A21: L4 no-regression run passes; `HeadersBody/headers` within its noise band.

---

### P2d. Whole-message body (`body_mode: buffered`)

**Goal.** Let a guest see and replace a complete message body (C15) without cross-unit state in the guest. This is
the mode that makes an accurate rewrite possible: no split positions, no tail bookkeeping, an arbitrary
replacement length, and a kernel-recomputed `Content-Length`.

**Non-goals.** No chunked bodies (refused in v1; P3 decides later). No streaming responses in this mode: a
buffered response waits for the whole body, so SSE and long streams stay on `framed`. No header mutation (P4c).
No holdback (P4d): buffering is the alternative to holdback, not an addition.

**Files.**
- `internal/proxy/session/buffered.go`, `buffered_test.go` (new): the adapter implementing the P2b `BodyAdapter`
  interface: accumulate to `max_buffered_body`, dispatch one body event, apply the replacement, recompute
  `Content-Length`, forward.
- `internal/plugin/abi4/wire/codec.go`: `SectionBodyReplace = 11` (OUT).
- `internal/plugin/abi4/plan/plan.go`: plan bit `InspectBodyReplace = 128` (the last bit in `uint8`);
  `CapBodyReplace = 1 << 14` in `RequiredCaps`, `Validate`, `known`, `Has`, `HasEventPhases`.
- `internal/plugin/abi4/output/output.go`: `BodyReplace`, `BodyReplacePresent`; at most one per event, exclusive
  with `Mutation`.
- `internal/plugin/abi4/engine/engine.go`: `Options.InCap` is derived from `max_buffered_body` plus envelope
  overhead when buffered; `validateExports` accepts the new plan bit.
- `internal/proxy/runtime/registry.go`, `plan_test.go`: `body_mode: buffered` mapping and cap check.
- `internal/config/listener_config.go:56-65, 246-300`: `body_mode`, `max_buffered_body`; rules from section 3.8.
- `plugins/rust/examples/common/src/v4.rs`: `Event::whole_body()` and `Output::body_replace(body)`.
- `plugins/rust/examples/secret_redact/` (new guest): masks a set of declared patterns in a whole JSON body, plus a
  `cargo test` suite. This guest is the conformance target for C15 and the reference for the SDK track (P7).
- Docs (en and ru): `plugins.md`, `configuration.md`, `plugin-abi-v4.md`.

**Interface changes.**

```go
// internal/config
BodyMode          string `yaml:"body_mode"`            // "framed" (default) | "buffered"
MaxBufferedBody   int64  `yaml:"max_buffered_body"`    // bytes per message, both directions (default 32 KiB)
```

**Invariants and enforcers.**
- I2d.1: in buffered mode no byte of the message body is forwarded before the guest decision returns. A deny or an
  oversize message closes the connection with zero body bytes at the peer. Enforced by the adapter's accumulate
  step and a test that reads the backend socket.
- I2d.2: the kernel rewrites `Content-Length` to the replacement length; every other header is forwarded
  unchanged; the replacement length is bounded by `max_buffered_body`. Enforced in `buffered.go`.
- I2d.3: a listener has exactly one body mechanism. `buffered` is refused together with `overlap_bytes > 0`,
  `holdback_bytes > 0`, `chunked: decode`, `sse: events` and `mutation_policy: replace`. Enforced at load.
- I2d.4: memory is bounded by `max_buffered_body` per direction per connection, plus one replacement buffer; both
  are released at message end. Enforced by buffer reuse and a memory test.
- I2d.5: the IN window must fit the message plus envelope overhead. Validation refuses a listener whose
  `max_buffered_body` does not fit `max_memory_pages`, and the error names both numbers. Enforced at load.
- I2d.6: `on_close` still runs once and the connection still closes after the final response, as in `framed`.

**Risks.**
- Request latency: the request is forwarded only after its body arrives. Mitigation: this is the documented trade
  and it is measured (A46); default `max_buffered_body` is small, and the mode is opt-in per listener.
- A buffered response defeats streaming. Mitigation: per-direction selection is a documented follow-up; in this
  release `body_mode` applies to both directions, so SSE listeners stay `framed`.
- Guest memory limits: a larger IN window needs more pages. Mitigation: I2d.5 with an explicit error, and the
  example configuration carries both numbers together.

**Test plan.**
- Unit: `buffered_test.go`: message of 1 byte, exactly `max_buffered_body`, one byte above (refused before any
  forward), empty body, HEAD/204/205/304 responses, replacement shorter, equal and longer than the original,
  `Content-Length` recomputation, both directions.
- Unit: engine: `BodyReplace` accepted with the cap, rejected without it; exclusive with `Mutation`; two records
  rejected.
- Integration: `secret_redact` through a keep-alive session: a secret at every offset of the body is masked, the
  client receives the rewritten body and a correct length, and the backend never sees the secret.
- Golden: rewritten messages replay byte-for-byte.
- Benchmark: `BenchmarkBufferedBody` at 4 KiB, 32 KiB and 256 KiB against `framed` at the same sizes; added
  latency from accumulation reported separately from per-event cost.

**Acceptance.**
- A45: zero body bytes of a denied or oversize buffered message reach the backend.
- A46: added latency (first body byte to first upstream byte) reported at three body sizes; memory per connection
  reported as bytes and as pages.
- A47: `secret_redact` masks every occurrence across the exhaustive offset matrix, and the `Content-Length`
  matches the rewritten body in every case.
- A48: L4 no-regression run passes; a `framed` listener's cost is unchanged.

---

### P3. Chunked decode and SSE events

**Goal.** Decode `Transfer-Encoding: chunked` in the kernel and forward wire bytes (C4). Add SSE event framing as phase 6 (C5).

**Non-goals.** No chunk extensions and no trailers (refused in v1, Q12). No close-delimited bodies (they stay under `unsupported_framing`). No compression.

**Files.**
- `internal/proxy/framer/chunked.go`, `chunked_test.go`, `chunked_fuzz_test.go`, `diff_test.go` (new).
- `internal/proxy/framer/sse.go`, `sse_test.go` (new).
- `internal/proxy/framer/testdata/chunked/` (new corpus).
- `internal/proxy/session/loop.go`: chunked and SSE adapters; payload-to-wire mapping.
- `internal/plugin/abi4/plan/plan.go:14-20, 37-96, 120-133`: `PhaseSSEEvent = 6`; plan bit `InspectSSEEvents = 64`; `CapSSEEvents = 1<<13`; `Validate` rules.
- `internal/plugin/abi4/engine/load.go:12-95`: `validateExports` accepts the phase; `RequiredCaps` includes `CapSSEEvents` when the plan has the bit.
- `internal/config/listener_config.go`: `chunked: decode`, `sse: events`.
- `plugins/rust/examples/common/src/v4.rs`: `Phase::SseEvent = 6`.
- Docs (en and ru): `plugin-abi-v4.md` (phase and cap tables), `plugins.md`, `configuration.md`.

**Interface changes.**

```go
// internal/proxy/framer
type Segment struct{ WireOff, PayloadOff, Len int } // filled only when mutation is enabled
```

**Invariants and enforcers.**
- I3.1: forwarded bytes equal input except same-length payload replacement. No chunk-size re-encoding. Enforced by `session/loop.go` (only `Payload` is written, through `Segment`).
- I3.2: the decoder refuses more than 16 hex digits, a size above `MaxBody`, missing CRLF, bare LF, chunk extensions and trailers. Enforced by `framer/chunked.go`.
- I3.3: `Transfer-Encoding` with `Content-Length` is a framing error in both directions. Enforced by `framer/http1.go`.
- I3.4: an SSE event above the unit bound is a framing error (no split events). Enforced by `framer/sse.go`.
- I3.5: decoded cumulative size <= `MaxBody`. Enforced by `framer/chunked.go`.
- I3.6: plan bit 64 requires `CapSSEEvents` in the guest and excludes response body mode. Enforced at load (`plan.go`, `load.go`).

**Risks.**
- Request smuggling through parser differences. Mitigation: strict grammar; differential test against `net/http` (accept only when both accept, refuse extensions and trailers); fuzzing.
- SSE latency. Mitigation: no buffering beyond the current event; handshake test.
- Mapping errors on in-place mutation. Mitigation: property test that the mapping covers each payload byte exactly once.
- Phase 6 on an old guest. Mitigation: plan refused at load without the cap.

**Test plan.**
- Unit: chunked grammar table (valid, each malformed class of I3.2); mapping property test; SSE splitter table.
- Differential: a corpus of at least 500 cases; zero accept/reject mismatches on the strict subset.
- Fuzz: `FuzzChunked`, run before merge; corpus checked in.
- Integration: chunked upload and download with `body_policy: both` and `mutation_policy: replace`; output equals input except replaced payload bytes.
- SSE handshake: the backend sends event 1, then waits on a channel that the client closes after reading event 1, then sends event 2. Passes only if the proxy does not buffer event 1. No sleep.
- Conformance: `http_body_guard` with chunked bodies; a test guest with `CapSSEEvents` that denies on a marker event.

**Acceptance.**
- A22: differential mismatches on the strict subset: zero.
- A23: identity round trip: byte-identical output for random chunkings, no mutation.
- A24: SSE handshake passes. Time to first event is reported as a ratio against `sse: body` (section 8.5).
- A25: L4 no-regression run passes. Cost ratios for chunked decode and SSE events reported (section 8.5).

---

### P4a. Cross-chunk detection (overlap, C13)

**Goal.** Let a guest match a pattern across a chunk boundary without hand-rolled state.

**Non-goals.** No holdback in this phase (P4d). No retroactive masking. Overlap is detection-only here; P4d adds holdback as a separate, opt-in mechanism on top of the same section.

**Files.**
- `internal/plugin/abi4/wire/codec.go`: `SectionOverlap = 7` (IN).
- `internal/plugin/abi4/plan/plan.go:120-133`: `CapOverlap = 1<<11`.
- `internal/plugin/abi4/envelope/envelope.go:79-223`: `Event.OverlapLen int`; a `u32` payload in the arena after the state payload; section 7 written only when `OverlapLen > 0`.
- `internal/plugin/abi4/envelope/parse.go:22-84`: parse section 7; `overlap_len <= blob_len`.
- `internal/plugin/abi4/engine/api.go:13-63`: aliases.
- `internal/proxy/session/loop.go`: keeps the last `overlap_bytes` fresh bytes per direction (fixed array sized to the maximum).
- `plugins/rust/examples/common/src/v4.rs`: `Event::overlap_len()`, `Event::fresh()`.
- `plugins/rust/examples/secret_redact/` (new crate, `#![no_std]`); `plugins/rust/examples/Cargo.toml` (workspace member); `plugins/rust/examples/README.md` (count of reference guests).
- Docs (en and ru).

**Invariants and enforcers.**
- I13.1: overlap bytes are never forwarded a second time. Enforced by `session/loop.go` (`Wire` excludes overlap).
- I13.2: `overlap_len <= min(maximum, blob_len)`. Enforced by `envelope/parse.go` and `envelope.go`.
- I13.3: a match touching overlap is a deny decided by the guest; the kernel does not mask it. Documented in `plugin-abi-v4.md`.

**Risks.** Secrets longer than the overlap maximum. Mitigation: the maximum is documented; the test matrix covers the boundary.

**Test plan.**
- Unit: envelope round trip with overlap (`envelope_test.go`); parse rejects `overlap_len > blob_len`.
- Exhaustive: secrets of 8 to 32 bytes; every 2-way and 3-way split across two and three chunks. `secret_redact` denies in every case.
- Rust: `v4.rs` tests for overlap parse.

**Acceptance.**
- A26: split-secret detection is complete over the exhaustive matrix.
- A27: zero overlap bytes forwarded (the test compares forwarded bytes with wire bytes).
- A28: L4 no-regression run passes. Cost ratio of overlap on (`overlap_bytes` at its maximum against 0) reported (section 8.5).

---

### P4b. Span redaction (C1) and mutation exclusivity

**Goal.** Let a plugin name fresh byte ranges to mask. The kernel masks them in place, length preserved.

**Non-goals.** No spans on opaque `stream`. No holdback here: P4d adds it on top of spans.

**Files.**
- `internal/plugin/abi4/wire/codec.go`: `SectionSpans = 9` (OUT).
- `internal/plugin/abi4/plan/plan.go`: `CapSpans = 1<<9`.
- `internal/plugin/abi4/output/output.go:12-93`: `Output.Spans`, `SpansPresent`; `WriteOutput` and `ParseOutput` accept kind 9 in order.
- `internal/plugin/abi4/engine/dispatch.go:35-137`: `EventResult.Spans`, `SpansPresent`; cap gate as in `:117-124`; spans together with mutation in one event are refused.
- `internal/proxy/redact/spans.go`, `spans_test.go` (new): `ApplySpans(wire []byte, fresh Segments, spans []Span) error`. Validates all records, then writes.
- `internal/proxy/session/loop.go`: applies spans for allow only, on body phases only.
- `internal/proxy/runtime/registry.go:68-115`: `mutation_policy: redact` contributes `CapSpans` to `RequiredCaps`.
- `internal/config/listener_config.go`: `redact` value and rules.
- `plugins/rust/examples/common/src/v4.rs`: `Output::spans(&[(u32, u32)])`; `encode_output_ex` with a parts struct; `encode_output` (`v4.rs:424`) stays as a wrapper.
- `plugins/rust/examples/secret_redact/`: uses spans.
- Docs (en and ru).

**Invariants and enforcers.**
- I1b.1: span application never changes a length. Enforced by `redact/spans.go` (only byte stores inside `Wire`).
- I1b.2: spans lie in the fresh region, inside the unit, never in overlap. Enforced before the first write.
- I1b.3: records bounded by the span count and length limits in C1. Enforced by `redact/spans.go` and `output.go`.
- I1b.4: OUT kind 9 is accepted only with `CapSpans` and `mutation_policy: redact`; otherwise the event is denied. Enforced by `dispatch.go`.
- I1b.5: mutation and spans together are refused. Enforced by `dispatch.go`.

**Risks.** Old kernel with new guest: the old kernel denies (fail-closed). Mitigation: guests are not deployed ahead of kernels (section 7.4).

**Test plan.**
- Unit: span validation table (overlap, out of bounds, zero length, too many, too long, mutation together with spans); property test over random cases: output length equals input length; bytes outside spans unchanged.
- Old-kernel simulation: a parser that knows kinds 5 and 6 denies kind 9 (`output_test.go`).
- Conformance: `secret_redact` through the golden matrix.

**Acceptance.**
- A29: length preservation and masking exactness are complete over the property test.
- A30: cost ratio of span redaction against the non-mutating body path (section 8.5) reported; cost ratio of mutation (`replace`) against the same path reported.
- A31: L4 no-regression run passes.

---

### P4c. Header ops (C2)

**Goal.** Let a plugin drop or mask named headers on the head. The kernel rebuilds the head.

**Non-goals.** No header mutation beyond mask and drop. No header ops in `headers` mode (compatibility).

**Files.**
- `internal/plugin/abi4/wire/codec.go`: `SectionHeaderOps = 10` (OUT).
- `internal/plugin/abi4/plan/plan.go`: `CapHeaderOps = 1<<10`.
- `internal/plugin/abi4/output/output.go`: `HeaderOps`, `HeaderOpsPresent`.
- `internal/plugin/abi4/engine/dispatch.go`: cap gate; head phases only.
- `internal/proxy/redact/headerops.go`, `headerops_test.go` (new): `ApplyHeaderOps(head []byte, idx []envelope.Ent, ops []Op) ([]byte, error)`; re-parses the rebuilt head with `envelope.SplitHeaders`.
- `internal/proxy/session/loop.go`: rebuilt head replaces the head unit before forwarding.
- `internal/config/listener_config.go`: `header_ops` (`http` only).
- `plugins/rust/examples/common/src/v4.rs`: `Output::header_ops(&[HeaderOp])`.
- Docs (en and ru).

**Invariants and enforcers.**
- I2c.1: the framing and hop-by-hop names (`Content-Length`, `Transfer-Encoding`, `Connection`, `Upgrade`, `Expect`, `Keep-Alive`, `TE`, `Trailer`, `Proxy-Connection`) cannot be dropped; `Content-Length` and `Transfer-Encoding` cannot be masked. Enforced by `redact/headerops.go`.
- I2c.2: the rebuilt head is valid HTTP. Enforced by re-parsing before forwarding.
- I2c.3: records bounded by the C2 limit; index below the header count. Enforced by `headerops.go`.

**Risks.** Head length changes. Mitigation: framing headers are protected; `Content-Length` is never dropped, so body framing is unchanged.

**Test plan.**
- Unit: forbidden-name table (every name, mask and drop); index out of range; re-parse failure.
- Conformance: `secret_redact` with a header-op vector.

**Acceptance.**
- A32: every forbidden name is refused for both operations.
- A33: cost ratio of header ops against the pass-through head (section 8.5) reported.
- A34: L4 no-regression run passes.

---

### P4d. Holdback for framed redaction

**Goal.** Give framed mode the same guarantee as buffering without buffering the whole body: withhold the last
`holdback_bytes` of every unit, prepend it to the next unit, and forward only the prefix the guest has confirmed
(C14). Guarantee: for a declared pattern of length `L`, no occurrence is forwarded unmasked when
`holdback_bytes >= L - 1`.

**Non-goals.** No holdback on opaque `stream`. No retroactive masking: bytes already forwarded stay forwarded, and
that is why the holdback exists. No change to detection-only overlap (C13): a listener with `holdback_bytes: 0`
keeps exactly the current behaviour.

**Rationale.** The rejection of holdback in Q2 was based on a wrong cost model: holdback delays only the tail of
each unit until the next read, not every byte of the body. For a body that arrives in one read the next read is
EOF, so the added latency is zero. The cost is `holdback_bytes` per direction per connection. Without holdback the
framed redaction guarantee is probabilistic (`~L/B`), which is not a guarantee.

**Files.**
- `internal/proxy/session/framed.go`: holdback buffer per direction; `fresh` becomes `tail + read`; the adapter
  forwards `confirmed` bytes and keeps the new tail.
- `internal/proxy/session/framed_test.go`: exhaustive split matrix; tail released at message end.
- `internal/config/listener_config.go`: `holdback_bytes`; rules from section 3.8; ceiling `max_holdback_bytes = 256`.
- `internal/proxy/runtime/registry.go`: require `CapSpans` or `CapOverlap` in the guest plan.
- `docs/en/plugin-abi-v4.md`, `docs/ru/plugin-abi-v4.md`: the overlap section states that the same bytes are
  prepended on the next unit and that a span over them is applied before forwarding.
- Docs (en and ru): `plugins.md`, `configuration.md`.

**Interface changes.** `holdback_bytes int` (0..256, default 0). No ABI change: the guest sees `overlap` bytes plus
fresh bytes, exactly as in C13.

**Invariants and enforcers.**
- I4d.1: with `holdback_bytes = N`, the last `N` bytes of each unit are not written to the peer before the next
  unit is read and the guest has decided. Enforced in `framed.go`; proven by a test that inspects the peer socket
  after the first unit.
- I4d.2: the tail is prepended exactly once; overlap bytes are never forwarded twice. Enforced by the adapter and
  the exhaustive matrix.
- I4d.3: at message end the tail is released only after the guest has seen it with the `Last` flag. A deny on the
  final unit forwards nothing from the tail.
- I4d.4: `holdback_bytes: 0` is byte-for-byte identical to the current path (golden replay).
- I4d.5: memory is one tail per direction per connection, `<= 256` bytes; nothing grows with body size.

**Risks.**
- A guest that ignores the overlap section sees a duplicated prefix and may double-count. Mitigation: the cap bit
  and the plan check; the section is only sent to guests that declare `CapOverlap`, as in P4a.
- A short final unit is held until EOF. Mitigation: measured (A50); documented as tail latency, not per-byte
  latency.
- Interaction with `max_body_bytes` and pipelining. Mitigation: the tail is part of the current message and is
  released before the next head is forwarded (I2b.1).

**Test plan.**
- Unit: exhaustive matrix — patterns of length 8, 16, 24, 32, 64; unit sizes 2 KiB and 32 KiB; every split
  position for the small sizes and a strided subset for the large ones; `holdback_bytes` 0, `L-1`, `L`, 256.
  Assertion: unmasked occurrences forwarded = 0 for `holdback_bytes >= L-1`, and equal to the model's prediction
  for smaller values.
- Unit: tail released at message end; deny on the final unit forwards no tail bytes.
- Race: two directions hold separate tails.
- Benchmark: `BenchmarkFramedHoldback` against `framed` without holdback at 4 KiB and 64 KiB; added latency of the
  tail measured against body size.

**Acceptance.**
- A49: zero leaked occurrences for every pattern with `holdback_bytes >= L - 1`; the measured leak count for
  smaller values matches `~L/B` within the test's tolerance.
- A50: added latency and memory reported for three body sizes; the tail latency is independent of body size.
- A51: `holdback_bytes: 0` replays the golden corpus with zero differences.
- A52: L4 no-regression run passes.

---

### P5. ConnInfo, pre-dial counters, routing rung 2

**Goal.** Fill the existing ConnInfo section (C6 rung 2). Add the rate-counter section (C10). Both are pre-dial metadata, sent only to guests that declare the matching cap.

**Non-goals.** No new config key for ConnInfo. No counters on `on_accept`. No change to the ConnInfo layout.

**Files.**
- `internal/tlspeek/sni.go`: `ParseClientHelloALPN(rec []byte) (proto []byte, ok bool)`; no allocations;
  extension type 0x0010. Returns the raw extension contents: the client's full list, not a negotiated
  protocol.
- `internal/tlspeek/alpn_test.go` (new): fixtures (lists, duplicate extension, truncated extension, empty list); fuzz.
- `internal/proxy/conn/conninfo.go`, `conninfo_test.go` (new): `buildConnInfo(...)`; owned copies of SNI and
  ALPN appended to the event block (section 4 offsets must lie inside the blob, `envelope.go:269-273`).
- `internal/proxy/conn/handler.go:158-186`: read `ConnectionState().ServerName` and `NegotiatedProtocol` after the handshake; in passthrough use `tlspeek` values; copy before `DrainTo` (`handler.go:317`, `sni.go:87-103`). When the guest declares `CapConnInfo`, run the full ClientHello `Peek` in passthrough even without `sni_routes` (today SNI is read only when `len(rl.SNIRoutes) > 0`, `handler.go:175`).
- `internal/ratelimit/window.go`: read-only accessors `Count(ip, now)` and `Concurrent(ip)` (no behaviour change).
- `internal/plugin/abi4/envelope/envelope.go`: `Event.Counters` written as section 8 (outside the arena); `parse.go` parses it.
- `internal/plugin/abi4/engine/dispatch.go`: drop `Event.Conn` when the guest lacks `CapConnInfo`, and drop `Event.Counters` when it lacks `CapRateCounters` (I5.1, I10.1).
- `plugins/rust/examples/common/src/v4.rs`: `Event::conn()`, `Event::counters()`, and `payload_len()` (min of
  SNIOff and ALPNOff) so guests that scan the blob skip metadata.
- Docs (en and ru): `plugin-abi-v4.md` (the "not emitted by the current proxy" line is removed; counters documented).

**Interface changes.**

```go
// internal/proxy/conn
func buildConnInfo(client, server net.Conn, sni, alpn []byte, tlsTerminated, upstreamKnown bool) envelope.ConnInfo
```

ConnInfo flags: bit 0 SNI present, bit 1 ALPN present, bit 2 TLS terminated, bit 3 upstream known. Family 4 or 6. IP fields IPv4-mapped, as `encodeIP` (`lifecycle.go:78-87`).

**Invariants and enforcers.**
- I5.1: ConnInfo is sent only with `CapConnInfo`. Enforced by `dispatch.go`.
- I5.2: SNI and ALPN offsets lie inside the blob. Enforced by `envelope.go:270-273`, `parse.go:77-80`.
- I5.3: SNI and ALPN bytes are owned copies and never alias the peek buffer returned at `DrainTo` (`sni.go:94`). Enforced by `conn/conninfo.go`; race test.
- I5.4: upstream fields are zero and bit 3 is clear on pre-dial events. Enforced by `conn/conninfo.go`.
- I5.5: SNI and ALPN are attacker-controlled; documented as untrusted in `plugin-abi-v4.md`.
- I5.6: ConnInfo is emitted only on pre-dial events; post-dial events carry no section 4 (no per-chunk
  allocation on `stream`). Enforced at the handler call sites.
- I10.1: counters are sent only with `CapRateCounters` and only on pre-dial events. Enforced by `dispatch.go` and `handler.go`.
- I10.2: counters are kernel snapshots, and the kernel limit check runs before the plugin (`handler.go:94-121`), so a plugin verdict can only tighten. Enforced by ordering in `handler.go`.

**Risks.**
- Guests that scan the whole blob see SNI and ALPN text. Mitigation: cap-gated (I5.1); reference guests do not declare the cap.
- Pre-dial events cannot carry upstream data (I5.4).
- ALPN parser on untrusted input. Mitigation: bounds check at each length; fuzz.
- Counter accessor drifting from the limiter's own logic. Mitigation: equality test against the limiter's internal counts.

**Test plan.**
- Unit: `alpn_test.go` table and fuzz; `conninfo_test.go`.
- Integration: `crypto/tls` handshakes with random SNI and ALPN lists, passthrough and termination; server-side ConnInfo equals client values.
- Race: peek buffer reused after `DrainTo`; guest reads ConnInfo under `-race`.
- Routing: test guest with `CapConnInfo` returns route 2 for a given SNI; a guest without the cap never receives section 4.
- Counters: test guest with `CapRateCounters` denies above a threshold it reads; values equal the limiter's internal values.
- Benchmark: `ParseClientHelloSNI` (existing) and `ParseClientHelloALPN` (new), allocation count checked.

**Acceptance.**
- A35: SNI and ALPN equal the client values across the handshake matrix.
- A36: `ParseClientHelloALPN` performs no allocations.
- A37: rung 2 route test passes; counter values equal limiter values in every case.
- A38: cost ratio of rung 2 against rung 1 and of counters against no counters reported (section 8.5). L4 no-regression run passes.

---

### P6. Configurable ALPN and transparent h2 relay

**Goal.** Let operators advertise ALPN in TLS termination. Relay h2 bytes without inspection when no HTTP/1 inspection is configured. Refuse h2 for HTTP/1 inspection modes.

**Non-goals.** No HTTP/2 parsing.

**Files.**
- `internal/config/listener_config.go:94-101`: `TLSConfig.ALPN []string` (`yaml:"alpn"`); validation `:300-316`. Values: `h2`, `http/1.1`.
- `internal/proxy/runtime/build.go:39-42`: `NextProtos: tc.ALPN` (nil when unset).
- `internal/proxy/conn/handler.go:158-172`: after the handshake, if `NegotiatedProtocol == "h2"` and the mode is `headers` or `http`, close (defence in depth).
- `internal/config/listener_config_test.go`, `internal/proxy/conn/handler_test.go`.
- Docs (en and ru): `configuration.md` (TLS section), `plugins.md` (h2 note).

**Invariants and enforcers.**
- I6.1: NextProtos is advertised only when configured. Enforced by `build.go`.
- I6.2: `headers` and `http` listeners never negotiate h2. Enforced by config and by `handler.go`.
- I6.3: the HTTP/2 preface is still refused (`headers.go:52-55`).

**Risks.** `once` and `stream` see binary h2 frames. Mitigation: documented as opaque bytes. The loss of splice on TLS termination is pre-existing (`docs/en/configuration.md:44`).

**Test plan.**
- Config table: h2 with headers, with http, with once; unknown ALPN value; duplicates.
- Integration: client offers `h2` and `http/1.1`; server with `alpn: [h2, http/1.1]` negotiates `h2`; preface bytes relayed unchanged.
- Integration: no `alpn` set; ServerHello carries no ALPN; negotiated protocol is empty.

**Acceptance.**
- A39: negotiated protocol equals configured preference in every handshake of the matrix.
- A40: every invalid combination is refused at load.
- A41: default configuration: no ALPN in ServerHello. Cost ratio of transparent h2 against http/1.1 relay reported (section 8.5).

---

### P7. Author toolchain: SDK and local execution

**Delivery split (2026-12-08).** P7 ships in two parts because the development environment has no Rust
toolchain (`cargo` and `rustc` are absent), and unverified Rust must not enter a branch:
- **P7a, Go only:** `internal/plugindev`, the `wasmgate plugin run|test|new` subcommands and
  `plugins/rust/template/`. Tested end to end against the committed `.wasm` guests.
- **P7b, Rust SDK:** `plugins/rust/sdk/` (`wg-sdk`) and the rewritten `secret_redact` example. Requires a toolchain
  run on Linux or CI; accepted only when `cargo test` and the import-section check pass there.

**Goal.** Make a plugin writable without reading the ABI document: a `no_std` SDK that provides policy primitives,
a local runner that executes a `.wasm` against fixtures, and a template. This track runs in parallel with every
phase and never touches the hot path.

**Non-goals.** No new ABI. No host calls, no WASI, no logging from the guest: the SDK is a parsing library, not a
bridge to the host. Every primitive it offers must be expressible with the existing IN/OUT sections.

**Files.**
- `plugins/rust/sdk/` (new Go module-free Rust workspace member `wg-sdk`): `Ctx`, `Out`, `Verdict`, `Phase`,
  `plugin!` macro generating the exports and the panic handler, typed state wrapper, `matcher` (multi-pattern,
  allocation-free), `json::strings` (string literal iteration with escape handling), `Body` view for buffered
  mode, and a native test harness so the same policy function runs under `cargo test` without wasm.
- `cmd/wasmgate/plugin.go` (new subcommand): `wasmgate plugin run --wasm X --phase request_body --input file
  [--trace]`, `wasmgate plugin test --wasm X --fixtures dir`, `wasmgate plugin new NAME`.
- `plugins/rust/template/` (new): a minimal guest, its `Cargo.toml`, `.cargo/config.toml`, a fixture and a test.
- `plugins/rust/examples/secret_redact/` (from P2d) is rewritten on the SDK; `plugins/rust/examples/http_body_guard/` keeps
  the raw-`wg-common` implementation as the low-level reference, so both levels stay documented.
- Docs (en and ru): `plugins.md` gains a "write a plugin" walkthrough; `plugin-abi-v4.md` stays the wire contract.

**Interface changes.** None in the proxy. The SDK version is pinned to the ABI major (`wg-sdk 4.x`); a mismatch is
refused by the loader, not at runtime.

**Invariants and enforcers.**
- I7.1: the SDK adds no import to the produced module. Enforced by a test that builds the template and asserts the
  import section is empty.
- I7.2: each ABI capability has an SDK primitive, and each primitive maps to an existing section. Enforced by a
  table test over the capability matrix.
- I7.3: `plugin run` uses the same engine as production (`abi4.Engine`), not a second interpreter. Enforced by
  construction: the command wires the real loader and dispatcher.
- I7.4: fixture tests are deterministic: no clocks, no randomness, no network in the runner.

**Risks.**
- SDK drift from the ABI. Mitigation: I7.2 table test; each phase that adds a kind adds a primitive in the same PR.
- The SDK becomes a second contract. Mitigation: review rule — an SDK feature that cannot be expressed with the
  current sections is an ABI change, not an SDK change.
- `no_std` ergonomics. Mitigation: the native test harness, so policy logic is tested on the host with `std`.

**Test plan.**
- `cargo test` for the SDK primitives: matcher across boundaries, JSON escape handling, state wrapper bounds.
- Go test: `plugin run` on `secret_redact.wasm` with fixtures; verdict, replacement and state equal the
  in-process engine result.
- Template: builds with the pinned toolchain, imports section empty, validates under `-config -validate`.

**Acceptance.**
- A42: `wasmgate plugin new` → `cargo test` → `wasmgate plugin test` works from a clean checkout following only
  `plugins.md`.
- A43: `secret_redact` is at most 60 lines of policy code on the SDK, and its fixtures pass at both levels.
- A44: the produced module has zero imports (I7.1).

---

### P7c. Lifecycle hooks in the author SDK

**Goal.** Remove the second API. Today a lifecycle guest (`ipguard`) is written against raw `wg-common`, while
event policies use `wg-sdk`. The SDK must cover `on_accept` and `on_close`.

**Non-goals.** No ABI change. No new host capability. `on_close` exactly-once pairing stays a kernel property.

**Files.**
- `plugins/rust/sdk/src/lifecycle.rs` (new): `lifecycle!` macro, `LifecycleCtx`, `PeerAddr`, `Hook`.
- `plugins/rust/sdk/src/lib.rs`: re-exports.
- `plugins/rust/examples/ipguard/src/lib.rs`: rewritten on the SDK; same behaviour.
- `plugins/rust/examples/ipguard/ipguard.wasm`: rebuilt.
- `plugins/rust/template/`: lifecycle variant.
- Docs (en and ru): `plugins.md`, `plugin-abi-v4.md`.

**Invariants and enforcers.**
- I7c.1: the macro exports `wg_abi`, `wg_caps` with `CapLifecycle`, `on_accept` and `on_close`; no `on_event`.
- I7c.2: `PeerAddr` decodes the IPv4-mapped form the kernel sends and a native IPv6 pair; the guest never does
  128-bit arithmetic by hand.
- I7c.3: the produced module still has zero imports (existing `imports_test.go`).
- I7c.4: `on_close` runs exactly once per accepted connection; the SDK only provides the body, the kernel keeps the
  pairing.

**Risks.** `on_close_ex` exists in the ABI; the SDK exports one close symbol and documents which one the kernel
prefers. A guest that needs the extended counters uses `CloseCtx`, not a second export.

**Test plan.**
- Native: IPv4-mapped and IPv6 decoding, boundary octets 0 and 255, allow/deny table.
- Import section: `ipguard.wasm` still has none.
- Behaviour: the Rust `ipguard` and the Go `ipguard` (P8) agree on the shared conformance fixtures.

**Acceptance.**
- A53: `ipguard` compiles against `wg-sdk` only; no direct `wg-common` call remains in the guest.
- A54: IPv4-mapped and IPv6 peers decode to the same address the kernel encoded, covered by a table test.
- A55: `ipguard.wasm` has zero imports and the same allow/deny matrix as before the rewrite.

---

### P8. Second language: Go through TinyGo

**Goal.** Prove the ABI is language-independent and give Go authors the same primitives as Rust authors, without
WASI and without a host runtime.

**Split.**
- **P8a (done):** `plugins/` is grouped by language: `plugins/rust/{examples,sdk,template}` and `plugins/go/`.
  A pure move; `.wasm` blobs are bit-identical and the golden corpus is unchanged.
- **P8b:** the Go SDK, the reactor entry point and cross-language conformance.

**Measured facts (2026-12-09).** TinyGo 0.45.0, `-target=wasm-unknown`, produces an 890-byte `ipguard` with zero
imports. It traps until the kernel calls the exported `_initialize`; with that call `wg_abi` returns 1024. The
kernel therefore calls `_initialize` once per instance when the module exports it.

**Files.**
- `internal/plugin/abi4/engine/load.go`: optional `_initialize` call after instantiation, bounded by the load
  deadline; an error fails the load.
- `plugins/go/sdk/` (new module): package `wg` with `Ctx`, `Out`, `Verdict`, `Matcher`, `JSONStrings`, static
  event and output buffers, lifecycle helpers.
- `plugins/go/examples/ipguard/`: lifecycle guest on the SDK, built with TinyGo, `.wasm` committed.
- `plugins/go/template/`: starting point for `wasmgate plugin new --lang go`.
- `plugins/conformance/<case>/`: language-neutral fixtures, run against the Rust and the Go build of the same
  policy.
- `internal/plugindev/imports_test.go`: the Go artifact joins the zero-import table.
- `cmd/wasmgate/plugin.go`: `--lang rust|go`, default `rust`.
- Docs (en and ru).

**Invariants and enforcers.**
- I8.1: the kernel calls `_initialize` only when exported, once per instance, inside the load deadline. Enforced by
  `load.go` and a test module that records the call.
- I8.2: a Go guest has zero imports. Enforced by the import-section parser, not by a build flag.
- I8.3: the Go SDK allocates nothing in the hot path; buffers are package-level arrays.
- I8.4: neither language is privileged: the same fixture file produces the same verdict on both builds.

**Risks.**
- TinyGo runtime size. Mitigation: measured at 890 bytes for lifecycle; documented ceiling for body policies.
- Go has no macros, so export boilerplate cannot be generated. Mitigation: SDK-provided static buffers and a
  ten-line export block, shown in the template so nobody writes it by hand.
- Reproducibility: local rebuilds of some Rust guests differ from the committed bytes even on the base commit.
  Mitigation: CI is the source of truth for artifacts; the move was verified to change nothing.

**Acceptance.**
- A56: a Go guest loads and answers after `_initialize`; a module without the export is unaffected.
- A57: `ipguard.wasm` (Go) is ≤ 4 KiB and has zero imports.
- A58: Rust and Go `ipguard` return identical verdicts on every conformance fixture.
- A59: the SDK's hot path performs zero allocations, proven by a native benchmark.
- A60: `wasmgate plugin new --lang go` produces a project that builds with TinyGo and passes one fixture.

---

### Follow-up after P6 (not in this release)

**Routing rung 3: per-exchange routing.** Each request on a connection may select a different pool. Requires connection-per-request semantics, re-dial per request, no keep-alive reuse across pools, one upstream per exchange, and its own invariants, tests and issue. Until it ships, `route_pools` with `head_policy: each` is refused.

---

## 5. Dependency graph

```
P0 ──┬── P1  (budget default, lifetime, accept rate, metrics)
     │
     ├── P2a (framer) ── P2b (session, each, state scopes, body adapter seam)
     │                        ├── P2c (headers on session, delete Exchange) ── P3 (chunked, SSE phase 6) ── P4a ── P4b ── P4c ── P4d
     │                        └── P2d (buffered body) ── (P4d not applicable: buffering replaces it)
     │
     └── P5 (ConnInfo, counters, rung 2) ── P6 (ALPN, h2)

P7 (SDK, local runner, template) runs in parallel from P2b onwards; every phase that adds a kind adds a primitive.
P8a (plugin tree split by language) is a pure move and blocks P8b (Go SDK and cross-language conformance).
P7c (lifecycle in the Rust SDK) and P8b touch disjoint directories and can run together.
```

- Blocking: P0 blocks everything. P2a blocks P2b. P1 blocks P2b (budget decorator). P2b blocks P2c and P2d. P2c
  blocks P3. P3 blocks P4a; P4a blocks P4b; P4b blocks P4c and P4d.
- P2d branches from P2b and does not need P3: buffered bodies are Content-Length only.
- P4d applies to framed listeners. A buffered listener does not need it (I2d.3), so the two are alternatives, not
  a sequence.
- Parallel after P0: P1, P2a, P5.
- Shared-file conflicts: `conn/handler.go` is touched by P1, P2b, P2c, P5 and P6. Merge order: P1, P5, P2b,
  P2c, P2d, P6.
- Critical path: P0 -> P2a -> P2b -> P2c -> P3 -> P4a -> P4b -> P4c.
- Follow-up after P6: routing rung 3.

---

## 6. Invariants that hold after every phase

1. The L4 path (no plugin; `once`; `headers` or `http` with `head_policy: first` and no body policy, after the head; `idle_timeout: 0`) uses `io.Copy` and splice on Linux. The data path adds one `switch` case (P2b); the no-plugin path gains no allocation and no call (the handler already branches on `exchange != nil`, `handler.go:331`).
2. Deny, parse error or unsupported framing never results in forwarded bytes after the failing unit.
3. Guests see and change only declared windows. Spans and header ops are applied by the kernel after validation.
4. Every guest call has a deadline (`plugin.timeout`). Every plugin listener has a per-connection hook budget whose resolved value is greater than zero. Lifetime and accept rate are optional.
5. Config is validated before any state changes (`config.Validate`, `build.go:55-89`).
6. Metric label sets are enumerated in code; no label comes from plugin output.
7. Capability bits and phase numbers are never reused.

---

## 7. Compatibility and rollback

### 7.1 Compatibility contract for `data_mode: headers`

| ID | Behaviour | Code |
|---|---|---|
| C1 | Only the first request head is inspected. Later messages are relayed. Without `body_policy`, splice after the head | `handler.go:218-226, 331-335` |
| C2 | Deny closes with no response | `handler.go:227-236` |
| C3 | Route verdict `2+n` selects `route_pools[n]` before dial | `dial.go:18-27`; `handler.go:238-244` |
| C4 | HTTP/2 preface refused | `headers.go:52-55` |
| C5 | Head larger than `max_header_bytes`, or incomplete after `inspect_timeout`, refused | `headers.go:32-85`; `handler.go:205-215` |
| C6 | `body_policy` makes the connection one framed exchange; both sockets close after the first final response | `exchange.go:49-52`; `docs/en/plugins.md:40-44` |
| C7 | Config refusals: SNI passthrough with headers; `route_pools` with `stream`; `body_policy` without `headers`; `mutation_policy: replace` without `body_policy` | `listener_config.go:261-263, 267-269, 270-278, 279-287` |
| C8 | Metric names and meanings: `wasmgate_plugin_header_incomplete_total`, `wasmgate_connections_plugin_rejected_total` | `docs/en/metrics.md:53-55` |
| C9 | Reference guests `http_guard` and `http_body_guard` give the same verdicts and bytes | `plugins/rust/examples/` |
| C10 | `headers` valid in every phase; no new key required | section 3.8 |

Changes the release introduces for `headers` (not neutral, all documented):

- `hook_budget_per_conn` is required on `headers` listeners (Q4). A `headers` listener whose guest exceeds the
  configured per-connection time is cut off. This is the intended bound on hostile guests.
- `headers` moves onto Session in P2c. Its behaviour is pinned by the golden corpus and the ported tests, not by a runtime switch.

### 7.2 Mechanism

- No runtime feature flag and no fallback path. A listener's mode resolves once per snapshot (`registry.go:68-115`).
- Before P2c, `headers` runs on `httpinspect` and `http` runs on Session. P2c removes `httpinspect` in one change-set. After it there is one HTTP/1 path.
- Rollback at listener level is a config change plus redeploy (section 7.4).

### 7.3 Golden transcripts

- Recorded on commit `2ff37ac` with the old binary, in a SEPARATE worktree (`git worktree add`), driven by an
  untracked recorder (`golden_record_test.go` lives only in that worktree) so it never reaches a branch.
- Stored under `internal/proxy/framer/testdata/golden/` (moves there in P2a; `httpinspect` dies in P2c).
- Each transcript is JSON: request bytes, bytes received by the backend, bytes received by the client, and the
  observed close (EOF / RST / data). The old code has no close reason of its own (`exchange.go:18`), so the
  reason is observed on the socket.
- Deterministic schedule: the scripted client writes per a fixed pattern (whole or byte-by-byte) and waits for
  the response before the next step; deadlines, not sleeps. Recorded twice on one stand; cases whose
  transcripts differ between the two runs are excluded or made deterministic.
- New builds replay them. Any difference fails the build.

### 7.4 Rollback order (Q7)

1. **Redeploy config and binary together.** `KnownFields(true)` (`config.go:73`) makes an old binary refuse
   unknown keys, and the new binary refuses a plugin listener without a positive `hook_budget_per_conn`.
   Rolling back means redeploying the previous config+binary pair. There is no supported mixed state.
2. **All new keys are optional except the budget.** A config without the other new keys loads on the new
   binary; `hook_budget_per_conn` is the one required key. `KnownFields(true)` is not relaxed.
3. **Guests before kernels** when a guest emits OUT kinds 9 or 10, or phase 6. An old kernel denies those
   events (`output.go:88-89`).
4. P2c removes `httpinspect`. Rolling back past P2c means rolling back the binary; step 1 still applies.

---

## 8. Measurement protocol

### 8.1 Stand

- Acceptance stand: the dedicated Yandex VM of `docs/en/benchmarks.md:92-107` (2 vCPU, `GOMAXPROCS` pinned),
  the same host and the same load generator for base and candidate. A/A runs precede every comparison series
  on a preemptible VM.
- CPU governor fixed, `GOMAXPROCS` fixed, no other load during a run, loopback networking.
- Same Go toolchain and `-trimpath` for both binaries. Binaries are built as test binaries (`go test -c`), so that build differences do not enter the run.
- Container and WSL runs are trend checks only. They are not used to decide a regression.
- Stand description is recorded in `benchmarks/measurement-log.md` (P0).

### 8.2 Baseline and runs

- The baseline for a phase is the build immediately before that phase, measured in the same session on the same stand. Published results from earlier sessions are context, not a reference.
- Procedure: base and candidate test binaries run interleaved, base then candidate, for a fixed number of rounds (at least 10). Each invocation runs the benchmark set of section 8.4 with `-benchmem`.
- Outputs of each binary go to separate files. `benchstat` compares them.
- Raw output and the `benchstat` text are committed under `benchmarks/<phase>/`. The numbers are also appended to `benchmarks/measurement-log.md`.

### 8.3 Noise band

- Before the first comparison on a stand, an A/A run (base against base, same binary, same procedure) gives a noise band for every row.
- The band for a row is the wider of the observed run-to-run spread and the benchstat confidence interval.
- The band is recorded in the log per stand and per row. It is re-measured when the stand changes.
- The minimum detectable effect per row is recorded from the A/A run: on a shared stand, 4 KiB rows hide
  effects up to ~20% (`benchmarks/linux-current-results.txt`: `zero_copy/4KiB` spans 174.6-218.0 MB/s).
- No row has a fixed percentage threshold. A difference is judged against that row's measured band.

### 8.4 L4 regression rule

Rows: the no-plugin splice path (`zero_copy`, 4 KiB, 64 KiB, and the large size), the idle-watchdog path, `direct`, `RelayLatency/through_proxy`, `ConnHotPath`, and `ConnHotPathParallel`.

A regression on any of these rows is declared only when all three hold:

1. benchstat reports a statistically significant difference between base and candidate (p below 0.05 over the interleaved rounds);
2. the candidate/base ratio lies outside the noise band of the row (section 8.3);
3. the same difference is reproduced in a second session on the same stand.

A difference that meets (1) and (2) in one session and not in a second is recorded as unconfirmed. It does not block the phase, but it is reported with its numbers and the next session re-tests it. A confirmed regression blocks the phase until it is fixed or the phase owner accepts it in writing with the ratio recorded.

Allocation rule: no new allocations on the no-plugin relay path (AGENTS.md hot-path rule). An increase in allocations per operation on `zero_copy`, `idle_watchdog`, or `ConnHotPath` is reported as a regression regardless of throughput.

Errors rule: a benchmark run with any relay error, failed dial or leaked connection is not a performance result. It is a failed run and is repeated after the cause is found.

### 8.5 Capability cost ratios

Each capability states its cost as the ratio of candidate to baseline, measured on the same stand in the same session with the procedure of section 8.2. The plan does not state a target for any ratio. The ratio, its noise band and its basis are reported in the phase PR, in `benchmarks/measurement-log.md`, and in the docs (en and ru). The reviewer judges the ratio against the cost stated in the PR description.

| Capability | Denominator (the baseline it builds on) | Numerator | Reported as |
|---|---|---|---|
| `data_mode: http`, `head_policy: each` (C3) | `data_mode: headers`, one request per connection (today's per-request cost) | `http`, `each`, many requests per keep-alive connection | per-request time ratio; connection setup reported separately |
| `data_mode: http`, `head_policy: first` (C3, C8) | `data_mode: headers` | same request shape | time to first byte; throughput with body |
| Chunked decode (C4) | identity Content-Length body of the same size under `http` | chunked body under `http` with `chunked: decode` | throughput; time to first byte |
| SSE events (C5) | SSE under `sse: body` | SSE under `sse: events` | time to first event; events per second |
| Same-length mutation (C7) | same route, `body_policy` on, `mutation_policy: none` | same route, `mutation_policy: replace` | throughput |
| Span redaction (C1) | same route, `mutation_policy: none` | same route, `mutation_policy: redact` | throughput |
| Overlap (C13) | same route, `overlap_bytes: 0` | `overlap_bytes` at its maximum | throughput |
| Header ops (C2) | same route, no header ops | same route with header ops | per-head time |
| State (C8) | same route, no state | state `message` and `connection` | throughput |
| Budget accounting (C9, P1) | the pre-P1 build on the same guest | the P1 build | throughput on `once` and `stream` |
| Counters (C10) | `rate_counters: false` | `rate_counters: true` | per-connection pre-dial time |
| ConnInfo routing (C6, rung 2) | rung 1 route | rung 2 route | per-connection pre-dial time |
| Per-phase metrics (C11) | build without per-phase metrics | build with them | throughput on `stream` |
| Opaque stream (C12) | copy without plugin on the same route (`idle_watchdog` shape) | `stream` with a noop guest | throughput ratio |
| Transparent h2 relay (P6) | same listener on http/1.1 | h2 negotiated and relayed | throughput; handshake time |

### 8.6 Directional sanity check against reference proxies

- On the same stand and the same load, the proxy is compared with the reference proxies the repository already drives (HAProxy TCP and nginx stream, `BenchmarkProxyComparison`, `internal/proxy/proxy_l4_test.go:396`). Envoy is added only on request (D13).
- For throughput and latency, the ratio proxy/reference is recorded per row in the measurement log.
- The result is a qualitative note in the log: "same class" or "different class", with the ratios.
- This check is not a gate. A "different class" result opens an investigation; it does not block a phase by itself.

### 8.7 Reporting

- Each phase PR contains: the L4 comparison table with its noise bands, the capability ratios it introduces, and links to the raw files.
- A confirmed regression is reported as a regression. An unconfirmed difference is reported as unconfirmed, with its numbers.
- A flaky result is recorded separately from a product regression (AGENTS.md).

---

## 9. Open questions and risks (ranked)

"Decide by" is the last phase that can start without the answer.

| Rank | Item | Status | Proposed resolution | Decide by |
|---|---|---|---|---|
| 1 | N1. The per-connection budget bounds the volume inspected per connection. With a default applied to existing listeners, long stream connections may be cut after a bounded volume | Closed by Q14 | The required key is the ceiling of cumulative guest time per connection for `stream` and `each`; documented as behaviour; the recommended example value is derived in P0 | P1 |
| 2 | Q4 reconciliation. "Set and greater than zero" (Q4) conflicts with "all new keys optional" (Q7) for `hook_budget_per_conn` | Decided | Required and > 0 for every plugin listener. No default, no startup warning. Backward compatibility is not a goal (no users yet). P0 fixes the recommended value for examples | P1 |
| 3 | N4. Fixture and example churn for Q4 | Open, sized | Roughly 50 Go literals with `PluginConfig` across `internal/proxy/*_test.go`, `internal/proxy/conn/handler_test.go`, `internal/proxy/runtime/*_test.go`, `internal/config/headers_config_test.go`; 9 plugin listeners in `configs/showcase.yaml`; the examples in `docs/en/plugins.md` and `docs/ru/plugins.md`. Mitigation: a test helper that applies the default; one PR | P1 |
| 4 | N2. Per-connection budget alone does not bound many connections | Known limit | `accept_rate` and `max_conns` bound the connection count; `hook_budget_per_second` bounds per-listener guest time. All optional and off by default. The docs recommend enabling them for production plugin listeners | P1 |
| 5 | Q5. HTTP/1 pipelining | Decided | Remainder held only for `head_policy: each`, bounded by MaxHead+MaxUnit inside the request Framer. `first` with body_policy keeps deny-on-extra-bytes (`flow.go:20-22`). Golden matrix gains three pipelining cases (Б8) | P2b |
| 6 | Q6. `unsupported_framing: opaque` degrades to uninspected relay | Rejected | Removed from the plan: it contradicts invariant 6.2 and the no-second-fallback rule. Unsupported framing denies. A bounded fallback is a separate issue if a use case appears | P2b |
| 7 | N5. SSE phase 6 is an ABI addition with a new phase number | Open | Accept as the only new phase; cap-gated; plan refused at load without the cap | P3 |
| 8 | Q8. ConnInfo and counters are visible to guests that scan the blob | Decided | ConnInfo only on pre-dial events; cap-gated (I5.1). SDK exposes `payload_len` so blob-scanning guests skip metadata. SNI/ALPN documented as untrusted | P5 |
| 9 | N3. Counters are not available on `on_accept` | Known limit | Counters only on pre-dial event phases. An `on_accept` envelope would change the export signature, which is out of scope | Documented |
| 10 | Q3. Exchange deletion | Decided | Single PR (P2c) after Session passes the ported tests and the golden corpus. No dual path | P2c |
| 11 | Q1. Routing on keep-alive heads | Decided | `route_pools` refused with `head_policy: each`; rung 3 is follow-up | P2b |
| 12 | Q2. Overlap detection-only versus holdback | Revised (supersedes the detection-only decision) | Detection-only stays the default (`holdback_bytes: 0`, C13). Holdback is added as C14 for redacting listeners (P4d), because detection without masking does not deliver the guarantee the feature exists for. The earlier cost model ("delays every byte") was wrong: only the tail of each unit is delayed, and only until the next read. Full-body buffering (P2d) is the alternative for small messages; both are opt-in and mutually exclusive per listener | P4a, P2d, P4d |
| 13 | Q7. Rollback | Decided | No compatibility requirement (no users yet): redeploy config+binary together; all new keys optional except the budget (section 7.4) | P1 |
| 14 | Q9. Name `session` collides with `internal/controlplane/session` | Decided | Keep `internal/proxy/session`. Import paths disambiguate the packages; no technical collision | P2b |
| 15 | Q10. Measurement stand | Decided | Acceptance on the dedicated Yandex VM (`docs/en/benchmarks.md:92-107`); containers are trend-only; A/A before each comparison series | P0 |
| 16 | Q12. Chunk extensions and trailers refused in v1 | Decided | Refuse (fail-closed). Differential test against `net/http` is one-sided: our refusals must cover net/http's. Trailers documented as forbidden | P3 |
| 17 | Q13. SSE close-delimited responses | Decided | Out of scope. `sse: events` requires Content-Length or chunked; close-delimited responses are already refused (`body.go:162-166`) | P3 |
| 18 | Q14. Wall-time budget accuracy | Decided with correction | Charge the call span only (borrow excluded). The required key is the ceiling of cumulative guest time per connection for `stream` and `each`; documented as behaviour, not "Closed". Recommended value = event cost x expected events per connection (P0) | P1 |
| 19 | Q16. Event size assumption for stream mode | Closed | Structural: the relay read buffer is 32 KiB (`relay.go:26`), so a stream event is <= 32 KiB by construction. A5 stays for the cost model | P0 |
| 20 | D1, D12. Brief's absolute figures and absolute gates | Resolved by policy | Not used. Replaced by the noise-bounded L4 rule (section 8.4) and the per-capability ratios (section 8.5) | Done |
| 21 | D13. Envoy is not in the comparison harness | Decided | Not added in this release. The directional check uses the harnessed proxies, HAProxy TCP and nginx stream (section 8.6) | Done |
| 22 | N6. New config keys need docs and examples in both languages | Open | Same-commit rule (AGENTS.md) | Every phase |
| 23 | D2. Duplicated logic must collapse into one place | Open, tracked | Known sites: header-index construction in `abi4/engine/adapters.go:53` vs `proxy/budget/budget.go:338`; `httpinspect.contentLength` is a pass-through wrapper; `httpinspect` and `conn/handler.go` both build head indexes. Rule: one implementation, the second caller delegates. Re-scan after P2c, when `Exchange` is deleted | After P2c |

---

## 10. First 30 days checklist

Week 1: P0.

1. Choose the stand: one dedicated Linux host. Record kernel, CPU model, governor and `GOMAXPROCS` in `benchmarks/measurement-log.md`.
2. Record baseline `2ff37ac` and HEAD `040d98b`. Confirm the data path is identical: `git diff --stat 2ff37ac HEAD -- internal/proxy internal/plugin internal/tlspeek internal/ratelimit cmd`.
3. Add `BenchmarkOnEventNoop` to `internal/plugin/abi4/engine/engine_bench_test.go`.
4. Make `benchBodyWithMode` (`internal/proxy/proxy_http_test.go:482-483`) take the body size; add a small and a large variant.
5. Write `scripts/bench-ab.sh` (section 8.2). Run base against base for 10 interleaved rounds to produce the noise bands (section 8.3; A1).
6. Attribute allocations at `pool.go:21` and `dispatch.go:90` (A2, A4).
7. Record the read-size histogram of `copyInspected` (`relay.go:125-163`) on loopback (A5, Q16).
8. Commit the baseline output under `benchmarks/` and the medians into the log.
9. Write the decision on Q10 (stand) into the log.

Week 2: P1 and P5 start in parallel.

10. P1: `internal/proxy/budget/` with `ConnBudget` and `Listener`, and their tests (A7, A8).
11. P1: pick the recommended `hook_budget_per_conn` value for examples from the P0 log; apply it to every
    fixture (N4). The key is required, there is no default.
12. P1: `internal/ratelimit/accept.go` and its wiring in `internal/proxy/server/accept.go:46-64` (A8).
13. P1: `max_conn_lifetime` (A9). Docs in `docs/en` and `docs/ru` in the same commit.
14. P1: fixture and example churn for Q4 (N4), one PR; every plugin listener validates (A10). Run the L4 no-regression comparison (A11).
15. P5: `ParseClientHelloALPN` with fuzz test in `internal/tlspeek/` (A36).
16. P5: `crypto/tls` handshake matrix (A35).

Week 3: P2a.

17. Record the golden corpus on `2ff37ac`; store under `internal/proxy/httpinspect/testdata/golden/` (section 7.3).
18. Create `internal/proxy/framer/` with `http1.go`; move Content-Length framing out of `httpinspect/body.go`.
19. Replay the corpus; zero byte differences required (A12). Run the L4 comparison (A14).

Week 4: P2b.

20. Decide Q5, Q6 and Q9 in writing before the first session commit.
21. Create `internal/proxy/session/` with `Config`, `Engine`, `Run`. Write the fake-engine tests for I2b.1-I2b.8 first.
22. Add `data_mode: http`, `head_policy`, `unsupported_framing`, `state_scope` to `internal/config/listener_config.go`, with the rule table of section 3.8.
23. Add `PluginHTTP` to `internal/proxy/runtime/registry.go` and the `plan_test.go` rows.
24. Schedule P2c (single PR, Exchange deleted) with its gate from section 4 (P2c), and the rollback note from section 7.4 for the next release.

Done when: the stand and noise bands are recorded (P0); P1 is merged or its default is decided with the N1 analysis; P2a golden replay is green; the P2b fake-engine suite passes. Report to the user in Russian, with the file list, the L4 comparison with its noise bands, and the capability ratios, marking each result as confirmed, unconfirmed or not yet measured.
