# Configuration

WasmGate reads one YAML document. The same document is used by `-validate`, the
initial load and every hot reload, so a configuration that passes validation will
load identically at runtime.

```bash
wasmgate -config /etc/wasmgate/wasmgate.yaml -validate
wasmgate -config /etc/wasmgate/wasmgate.yaml
kill -HUP $(pidof wasmgate)          # or: curl -X POST http://127.0.0.1:9099/reload
```

Annotated example: [`configs/wasmgate.yaml`](../../configs/wasmgate.yaml).
Showcase with every plugin: [`configs/showcase.yaml`](../../configs/showcase.yaml).

## Top level

| Key | Type | Default | Meaning |
|---|---|---|---|
| `version` | int | — | Schema version; must be `1` |
| `admin_addr` | string | empty (disabled) | `host:port` for `/metrics`, `/healthz`, `/reload`, optional pprof |
| `admin_token_file` | string | empty | File with a bearer token required by the admin endpoint (or `WASMGATE_ADMIN_TOKEN`) |
| `admin_pprof` | bool | `false` | Enable `/debug/pprof/` (local debugging only) |
| `admin_allow_remote` | bool | `false` | Allow a non-loopback `admin_addr` |
| `accept_rate` | object | off | Global new-connection admission limit, see below |
| `listeners` | list | — | Front-facing TCP listeners, see below |
| `pools` | map | — | Backend groups keyed by name |

Unknown keys are rejected (`KnownFields(true)`), duplicate listener names,
duplicate addresses and references to missing pools fail validation.

### `accept_rate`

| Key | Default | Meaning |
|---|---|---|
| `per_second` | — | Sustained admissions per second across all listeners |
| `burst` | — | Maximum instantaneous admissions after an idle interval |

The block is optional and disabled when omitted. When present, both keys are
required and must be positive. A socket refused by this limiter is closed
before a handler goroutine is created; it is counted by
`wasmgate_connections_accept_rejected_total`. The limiter is updated in place
on reload, so a reload does not reset its balance.

## Listeners

| Key | Type | Default | Meaning |
|---|---|---|---|
| `name` | string | — | Unique name used in logs, metrics and errors |
| `addr` | string | — | Listen address, e.g. `0.0.0.0:443` |
| `upstream_pool` | string | — | Pool that receives the connection |
| `max_conns` | int | `0` (unlimited) | Concurrent connection cap; excess is rejected and counted |
| `dial_timeout` | duration | `5s` | Upstream dial timeout |
| `idle_timeout` | duration | `0` (off) | Idle deadline refreshed by activity in either direction; `0` keeps `splice(2)` |
| `max_conn_lifetime` | duration | `0` (off) | Hard connection lifetime measured from the accepted `on_accept` verdict; the deadline closes both sides through the relay context |
| `rate_limit` | object | off | Per-IP/subnet sliding window, see below |
| `plugin` | object | off | WASM plugin for this listener |
| `sni_routes` | map | empty | `host` or `*.domain` → pool, for TLS passthrough |
| `tls` | object | off | TLS termination (disables `splice` and `sni_routes` for this listener) |

### `rate_limit`

| Key | Default | Meaning |
|---|---:|---|
| `max` | `0` (off) | New connections per IP per window |
| `subnet_max` | `0` (off) | New connections per subnet per window |
| `max_concurrent` | `0` (off) | Concurrent connections per IP |
| `subnet_max_concurrent` | `0` (off) | Concurrent connections per subnet |
| `window` | `1s` | Sliding window length (minimum 10 ms) |
| `ban_duration` | `0` (off) | Base ban on violation; doubles up to 16× |
| `allow_cidrs` | empty | CIDRs that bypass counting |
| `ipv6_host_prefix` | `64` | IPv6 grouping for the per-IP limit |
| `ipv6_subnet_prefix` | `56` | IPv6 grouping for the per-subnet limit |

### `plugin`

| Key | Default | Meaning |
|---|---|---|
| `path` | — | `.wasm` file; empty disables the plugin |
| `max_memory_pages` | `17` | Linear-memory cap per instance (17 × 64 KiB = 1.06 MiB; a ceiling, not an initial size) |
| `max_instances` | `64` | Maximum concurrent guest instances per listener (hard cap `1024`); requests beyond it wait for a slot or fail on their deadline |
| `timeout` | `1s` | Per-hook timeout; omitted or `0` selects the safe 1s default. Required (`> 0`) for `data_mode: headers` and `http` |
| `data_mode` | required | `once` inspects the first client packet and keeps `splice` when `idle_timeout` is `0`; `headers` gathers one complete HTTP/1 request header block and keeps `splice` for the body only without `body_policy` (and with `idle_timeout: 0`); `http` inspects every request and response of a keep-alive HTTP/1 connection; `stream` inspects every chunk. All four are ABI v4 `on_event` paths. Required when the module exports an L7 hook |
| `max_header_bytes` | `16384` | `headers` and `http`: maximum size of one request or response head; hard cap `16389`. The v4 header index accepts at most 512 headers; more fail closed |
| `inspect_timeout` | `3s` | `headers` and `http`: total deadline for one head. In `http` mode it starts at the head's first byte, so an idle keep-alive connection is not cut by it |
| `route_pools` | empty | Pools selectable by a v4 `on_event` return value `2..N`; supported for `once`, `headers`, and `http` with `head_policy: first`; rejected for `stream` and for `head_policy: each` |
| `body_policy` | empty | `request`, `response` or `both`; frames `headers` mode as one HTTP/1 exchange and `http` mode per message ([rules](plugins.md#http-body-policy)) |
| `max_body_bytes` | `1048576` | Largest declared `Content-Length` accepted in either direction when `body_policy` is set; in `http` mode it bounds every framed message, whether or not a body policy inspects it, and for chunked bodies it bounds the decoded total; it is checked before the body is read. SSE events use the per-event unit bound instead of a cumulative limit |
| `mutation_policy` | `none` | `none`, `replace` or `redact`; `replace` and `redact` require `body_policy`. `replace` allows same-length body replacement and requires a guest with `CapMutation`. `redact` lets a guest with `CapSpans` name fresh body ranges that the kernel masks in place with `*`, preserving the body length |
| `body_mode` | `framed` | `framed` streams bounded body units and forwards each after its own verdict. `buffered` holds one complete message body, dispatches one body event and applies one effect: with `mutation_policy: redact` the guest returns section 9 spans and the kernel masks in place; otherwise an optional whole-body replacement is accepted with a kernel-recomputed `Content-Length` and requires a guest with `CapBodyReplace`. Requires `body_policy` |
| `max_buffered_body` | `32768` | Buffered only: largest complete message body in either direction. The kernel also sizes the IN and OUT windows from it; a value that does not fit `max_memory_pages` is refused and the error names both numbers |
| `overlap_bytes` | `0` | `0..64`: keep the last N fresh body bytes of each direction and prepend them to the next body event. Requires `body_policy` and a guest with `CapOverlap`; refused with `body_mode: buffered`. Detection only; see [cross-unit detection](plugins.md#cross-unit-detection-overlap) |
| `holdback_bytes` | `0` | `0..256`: framed identity only. Withhold the last N bytes of each unit until the next read and prepend them to the next unit. Requires `body_policy`, `head_policy: each`, and `mutation_policy: redact` or `overlap_bytes > 0`; see [holdback](plugins.md#holdback-for-framed-redaction) |
| `chunked` | `reject` | `http` only: `reject` refuses `Transfer-Encoding: chunked`; `decode` accepts it, inspects the decoded payload and forwards the original wire bytes |
| `sse` | `body` | `http` only: `body` treats a `text/event-stream` response as ordinary body bytes; `events` dispatches one phase 6 event per event and requires a guest with `CapSSEEvents`. Refused with `body_mode: buffered` and `mutation_policy: replace` or `redact` |
| `head_policy` | `first` | `http` only: `first` inspects one head and, without `body_policy`, hands the connection to the relay; `each` inspects every request head of the connection |
| `header_ops` | false | `http` only with `head_policy: each`: allow a guest declaring `CapHeaderOps` to mask or drop indexed headers of an inspected request or response head through OUT section 10; see [header operations](plugins.md#header-operations) |
| `state_scope` | `message` | `http` only: `message` resets a direction's state at each head; `connection` keeps it until the connection closes |
| `state_model` | `envelope` | `http` only: `envelope` carries state in the ABI sections and returns the guest instance to the pool after every call; `pinned` keeps one guest instance per connection and requires `state_scope: connection` |
| `hook_budget_per_conn` | — (required) | Total guest execution time allowed on one connection; must be greater than zero for every listener with a plugin |
| `hook_budget_per_second` | `0` (off) | Listener-wide guest time refill rate in guest time per second; the bucket capacity is one second of credit |

`hook_budget_per_conn` is the one required plugin key. A plugin listener
without a positive value fails validation, whatever its `data_mode`; there is
no default and no warning. The budget charges the measured guest call span of
every hook, not the time spent waiting for an instance or doing host I/O. See
[plugins](plugins.md#execution-budgets-and-connection-lifetime).

`data_mode: http` inspects a keep-alive HTTP/1 connection message by message.
It does not use `splice` after the first head: every request and response head
is parsed, bodies are framed, and the connection runs through one session with
at most one request in flight. Without `body_policy` the bodies are forwarded
uninspected but still framed, so the next message starts at the correct byte.
Exact `Content-Length` framing is required; `Transfer-Encoding: chunked` is
accepted only with `chunked: decode`. Upgrades, CONNECT, `Expect`,
informational responses and close-delimited response bodies are refused and
close the connection. Pipelined request bytes are held until the previous
response is forwarded. `head_policy: first` without `body_policy` inspects one
head and then hands the connection to the opaque relay, so the splice fast path
remains available; `sse: events` is the exception and runs the per-message
session because it inspects the response direction. `route_pools` is refused
with `head_policy: each`; `state_model: pinned` requires
`state_scope: connection`.

`header_ops` is accepted only with `data_mode: http` and `head_policy: each`.
It is refused with `data_mode: headers` and with `head_policy: first`: the
one-head compatibility path has no per-message head rebuild. Enabling it
requires a guest declaring `CapHeaderOps`; a module without the bit is refused
at load. With the key enabled, a guest may return OUT section 10 records for
each request or response head it sees: `{op u8, reserved u8, index u16}`, at
most 128 records per event, where `op` 1 masks the named header value with `*`
and `op` 2 drops the whole header line. The index addresses the header index of
that event's head. Masking keeps the head length; dropping shortens it, and the
kernel re-parses the rebuilt head before forwarding it. `Content-Length`,
`Transfer-Encoding`, `Connection`, `Upgrade`, `Expect`, `Keep-Alive`, `TE`,
`Trailer` and `Proxy-Connection` cannot be dropped; `Content-Length` and
`Transfer-Encoding` cannot be masked. Names compare case-insensitively. An
invalid record, an out-of-range index, a protected name or a rebuilt head that
does not re-parse closes the connection with nothing of that head forwarded.
Header ops do not require `body_policy`; section 10 and the body sections 9 and
11 never travel in the same event. Response heads are dispatched only when the
plan selects them, for example with `body_policy: response` or `both`. See
[header operations](plugins.md#header-operations).

`body_mode: buffered` requires `body_policy` and is refused with
`mutation_policy: replace`. It is also exclusive with `chunked: decode`,
`sse: events`, `overlap_bytes > 0` and `holdback_bytes > 0`.
`mutation_policy: redact` is allowed with
`buffered`: the guest returns section 9 spans instead of a replacement body,
the kernel masks fresh bytes in place, and the listener neither requires
`CapBodyReplace` nor sets `InspectBodyReplace`. On the replacement path (any
other mutation policy) the listener requires a guest with `CapBodyReplace`.
`max_buffered_body` is accepted only with `buffered` and defaults to 32 KiB.
The guest must export windows large enough for the derived IN and OUT envelopes
(`wg_buf_len >= inCap + outCap`,
`wg_out_len >= outCap`); use the Rust SDK's `wg_v4_plugin_window!` for a
buffered guest. A buffered response waits for the whole body, so SSE and long
streams stay on `framed`. See [buffered whole-message
bodies](plugins.md#buffered-whole-message-bodies).

`mutation_policy: redact` requires `body_policy` and a guest declaring
`CapSpans`; a module without the bit is refused at load. The guest returns OUT
section 9 records, at most 128 per event, each 1..1024 bytes, with `off + len`
inside the fresh payload. The kernel masks the named bytes with `*` in place, so
the body length and `Content-Length` never change. Spans cover fresh body bytes,
not event units, so `sse: events` is refused with `redact`. In framed mode the
mask is applied per unit: without holdback, a match that touches the overlap
prefix must be denied by the guest because the kernel cannot rewrite bytes
already forwarded. `holdback_bytes` withholds the tail of each unit so the
guest can name spans there before those bytes are forwarded; see
[holdback](plugins.md#holdback-for-framed-redaction).

`overlap_bytes` is accepted from 0 to 64 and defaults to 0. A positive value
requires `body_policy` and a guest declaring `CapOverlap`; the module is
refused at load instead of receiving no prefix at run time. It is refused with
`body_mode: buffered`, which has no unit boundary. The kernel stores at most
`2 * overlap_bytes` per connection (one window per direction), resets it at
message boundaries, and forwards only fresh bytes. `mutation_policy: redact` can
be combined with a positive value: span records still address only the fresh
tail. Overlap by itself is detection-only: without holdback, a match that
touches the prefix must be denied by the guest, because the kernel cannot
rewrite bytes that were already forwarded. See
[cross-unit detection](plugins.md#cross-unit-detection-overlap).

`holdback_bytes` is accepted from 0 to 256 and defaults to 0. A positive value
requires `data_mode: http`, `body_policy`, `head_policy: each`,
`body_mode: framed`, and either `mutation_policy: redact` or
`overlap_bytes > 0`. It is refused with `body_mode: buffered`,
`chunked: decode`, `sse: events` and `head_policy: first`. Holdback applies
only to identity-framed body units: the kernel withholds the last N bytes of
each unit from the peer, prepends them to the next unit as fresh bytes (no ABI
section changes), and releases the tail when the `Last` unit arrives. A deny on
that unit forwards no tail byte. The tail is a fixed buffer of at most 256 bytes
per direction per connection; it does not grow with the body. For a pattern of
length L, `N >= L - 1` gives the full guarantee: every occurrence is presented
whole to the guest in some event before any of its bytes are forwarded. With
`redact` the guest can name spans for it; with overlap-only detection it can
deny the unit. A smaller N gives only partial protection: the head of a longer
occurrence may already be forwarded, and the kernel cannot mask it
retroactively. The added latency is tail latency, not per-byte latency: only
the last N bytes of a non-final unit wait for the next read. See
[holdback for framed redaction](plugins.md#holdback-for-framed-redaction).

For every `data_mode` the module must export the ABI v4 surface
(`on_event`, `wg_abi`, `wg_caps`, `wg_buf_ptr`, `wg_buf_len`). L4-only modules
(omitted `data_mode`) must export `wg_abi`, `wg_caps` and at least one of
`on_accept`/`on_close`/`on_close_ex`. Legacy ABI v3 modules are rejected at
snapshot load.

The proxy supports unambiguous `Content-Length` framing and, with
`chunked: decode`, strict chunked framing. `Transfer-Encoding` together with
`Content-Length`, and duplicate or invalid `Content-Length`, are rejected before
the upstream is used.
A declared length above `max_body_bytes` is rejected before the body is read.

See [plugins](plugins.md) for the ABI and sandbox limits.

### `tls`

| Key | Default | Meaning |
|---|---|---|
| `cert_file` | — | PEM certificate chain |
| `key_file` | — | PEM private key |
| `min_version` | `1.2` | `1.2` or `1.3` |
| `handshake_timeout` | `10s` | Handshake deadline |
| `alpn` | empty | Protocols advertised in the handshake: `h2`, `http/1.1`, or both in preference order; empty sends no ALPN extension |

Certificates are hot-reloaded with the rest of the document.

`alpn` accepts only `h2` and `http/1.1`; an unknown value or a duplicate is
rejected at load. `h2` is refused when `plugin.data_mode` is `headers` or `http`,
because both modes parse HTTP/1. On a listener without HTTP/1 inspection, HTTP/2
is relayed as opaque bytes: `once` and `stream` see binary frames, not requests.
Without `alpn`, the ServerHello carries no ALPN extension.

## Pools

| Key | Default | Meaning |
|---|---|---|
| `balance` | `round_robin` | `round_robin` or `least_conn` |
| `servers` | — | `host:port` list |
| `dial_retries` | `0` | Extra attempts on other healthy members |
| `health_check` | off | Active TCP probes |
| `circuit_breaker` | off | Three-state passive breaker |

`health_check`:

| Key | Default | Meaning |
|---|---|---|
| `interval` | `0` (off) | Probe period |
| `timeout` | `1s` | Per-probe dial timeout |

`circuit_breaker`:

| Key | Default | Meaning |
|---|---|---|
| `error_threshold` | `0` | Consecutive failures to open; `0` opens after the first |
| `open_duration` | `10s` | Time in Open before a half-open probe |
| `half_open_requests` | `1` | Consecutive successes to close |

## Semantics

- **Relative paths.** Plugin and TLS paths are resolved against the directory of
  the configuration file, not the process working directory. A configuration
  applied by the control plane therefore works with artifacts stored next to it.
- **Atomic reload.** A new document is validated completely, then swapped into a
  new snapshot; in-flight connections finish on the old one.
- **Fail fast.** Invalid YAML, unknown fields, missing pools, broken TLS material
  or a plugin that violates the ABI/memory limits abort the reload with the old
  configuration still serving.
- **Admin endpoint.** Keep `admin_addr` on loopback. A non-loopback address
  requires `admin_allow_remote: true` **and** a token; otherwise startup fails.
