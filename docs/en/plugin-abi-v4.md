# WasmGate ABI v4 wire contract

The guest has one call at a time per instance. `i32` pointers are byte offsets
in Wasm linear memory. Use `wg_sdk::plugin!` for a Rust event guest and
`wg_sdk::lifecycle!` for a Rust lifecycle guest; the raw `wg-common` macros
`wg_v4_plugin!` and `wg_v4_metadata!` remain the low-level surface.

## Exports and capabilities

| Export | Signature | Purpose |
|---|---|---|
| `wg_abi` | `() -> i32` | `0x0400`; high byte is the ABI major |
| `wg_caps` | `() -> i64` | Capability bits below |
| `wg_buf_ptr`, `wg_buf_len` | `() -> i32` | IN window location and capacity for event guests |
| `wg_out_ptr`, `wg_out_len` | `() -> i32` | Separate OUT window for event guests declaring OUT capabilities |
| `on_event` | `(i64, i32, i32, i32, i32) -> i64` | `conn_id, phase, flags, in_ptr, in_len` |
| `on_accept` | `(i64, i64, i32) -> i32` | `ip_hi, ip_lo, port`; nonzero denies |
| `on_close` | `(i64, i64, i64, i64) -> ()` | `ip_hi, ip_lo, rx_bytes, tx_bytes` |
| `on_close_ex` | `(i64, i64, i64, i64, i64) -> ()` | `conn_id, ip_hi, ip_lo, rx_bytes, tx_bytes`; preferred over `on_close` |

IP words are big-endian and IPv4 is encoded as `::ffff:a.b.c.d`. Events use
the low 32 bits of the return value: `0` allow, `1` deny, `2 + index` route
before dial in `once` or request headers. Negative and out-of-range values
are invalid. Route and deny verdicts never apply OUT effects.

The Rust SDK maps the lifecycle hooks to one macro and one policy type:
`wg_sdk::lifecycle!(policy)` exports `on_accept` and `on_close_ex` and declares
`CapLifecycle`. The policy has the signature `fn(LifecycleCtx) -> Verdict`.
`LifecycleCtx::peer` is a `PeerAddr` decoded from `ip_hi`/`ip_lo`: the
IPv4-mapped prefix becomes `PeerAddr::V4`, everything else stays
`PeerAddr::V6`, and `Display` prints the compressed form. `LifecycleCtx::phase`
is `Hook::Accept` or `Hook::Close`; `rx_bytes` and `tx_bytes` are meaningful on
close. `on_accept` carries no connection id, so `conn_id` is `0` on
`Hook::Accept`, and the source port is not part of `LifecycleCtx`. The SDK
exports the `_ex` close hook because it is the only form that yields `conn_id`;
the kernel calls `on_close_ex` when exported and `on_close` otherwise, never
both.

A reactor module built by TinyGo exports `_initialize`, and every exported
function traps until it has been called once. The engine calls `_initialize`
once per instance, before `wg_abi`, under the same load deadline as
instantiation, and fails the load when the call traps. Modules without the
export (the Rust guests) load unchanged. `_initialize` runs once per instance,
never per event.

| Bit | Capability | Use |
|---|---|---|
| 0 | `CapBlob` | All events |
| 1 | `CapHeaderIndex` | HTTP header phases |
| 2 | `CapStartLine` | HTTP header phases |
| 3 | `CapConnInfo` | Connection metadata on pre-dial events |
| 4 | `CapStateIn` | Accept state in IN |
| 5 | `CapStateOut` | Produce next state in OUT |
| 6 | `CapOpaque` | Opaque stream phase |
| 7 | `CapMutation` | Produce a replacement in OUT; the listener must also opt in |
| 8 | `CapLifecycle` | Lifecycle plan with at least one lifecycle hook |
| 9 | `CapSpans` | OUT section 9: fresh body ranges the kernel masks in place; the listener must set `mutation_policy: redact` |
| 10 | `CapHeaderOps` | OUT section 10: mask or drop indexed headers of a head; the listener must set `header_ops: true` |
| 11 | `CapOverlap` | IN section 7: the already-inspected prefix of a body event |
| 12 | `CapRateCounters` | Kernel rate-limit snapshot on pre-dial events |
| 13 | `CapSSEEvents` | Phase 6 events on `text/event-stream` responses |
| 14 | `CapBodyReplace` | Produce OUT section 11, the complete replacement body of a buffered message |

Body phases do not require state or mutation. Spans are not a plan bit: a
listener opts into them with `mutation_policy: redact`, and the guest declares
bit 9. A kernel that does not define bit 9 rejects it at load as an unknown
capability in this release; a kernel that predates that check rejects OUT
section 9 as an unknown section. Either way a new guest fails closed on an old
kernel. Header ops follow the same opt-in rule: they are not a plan bit, and a
listener enables them with `header_ops: true` while the guest declares bit 10.
A kernel that does not define bit 10 rejects it at load as an unknown
capability; a kernel that predates that check rejects OUT section 10 as an
unknown section. Either way a new guest fails closed on an old kernel. Header
ops require `data_mode: http` with `head_policy: each`: the one-head
compatibility path cannot rebuild a head. With the default engine, reserve at
least 44 KiB at `wg_buf_ptr` (first 40 KiB used for IN); an OUT-capable guest
also needs 4 KiB at `wg_out_ptr` that does not overlap the active IN region.
The engine clears OUT before a call. All zero bytes or a valid zero-section
OUT means no effects. A valid section can be explicitly present with length
zero. The proxy stores state only for guests that opt into both state bits.
An omitted state leaves it unchanged; an empty state clears its bytes but
remains present in the next IN. Proxy replacements use chunks up to 2 KiB;
the state slot then allows 1,984 bytes so both effects can fit in one OUT.

A buffered listener sizes the windows from `max_buffered_body`: IN is the
larger of 40 KiB (the framed header minimum) and `max_buffered_body + 4224`;
OUT is `max_buffered_body + 4224`. The guest must export
`wg_buf_len >= inCap + outCap` and `wg_out_len >= outCap`, and both windows
must fit `max_memory_pages`. The Rust
SDK's `wg_v4_plugin_window!(caps, handler, in_len, out_len)` macro declares
explicit windows; `wg_v4_plugin!` keeps the 44 KiB / 4 KiB pair for framed
guests, which is too small for the windows a buffered listener derives.
`Event::whole_body()` returns the complete body of a buffered event.
`Output::body_replace(body)` writes section 11, the replacement mechanism of a
buffered listener whose mutation policy is not `redact`; `Output::spans(spans)`
writes section 9. With `mutation_policy: redact` the kernel masks the named
fresh ranges in place, keeps the body length, and neither sets
`InspectBodyReplace` nor requires `CapBodyReplace`; the guest declares
`CapSpans` instead. Overlap is not available in buffered mode: a buffered body
has no unit boundary, so `overlap_bytes` is refused with `body_mode: buffered`.

With `chunked: decode`, a chunked body is decoded for inspection but forwarded
as the original wire bytes: chunk-size lines, CRLF and the terminating chunk are
never rewritten. One chunk piece is one body event, and a same-length
replacement edits only payload bytes. A chunked body ends with a zero-length
`Last` event carrying the terminating chunk. Chunk extensions and trailers are
framing errors.

With `sse: events`, a `text/event-stream` response is split at empty lines and
each complete event is one phase 6 event. An event may span chunk boundaries and
is reassembled before dispatch; its payload never crosses an event boundary. An
event above the unit bound (32 KiB) is a framing error. A chunked stream ends
with a zero-length `Last` event carrying the terminating chunk; a
`Content-Length` body marks its final event `Last`. An incomplete trailing event
is forwarded but not dispatched.

## Phases and flags

| Phase | ID |
|---|---|
| Request headers | 1 |
| Request body | 2 |
| Response headers | 3 |
| Response body | 4 |
| Opaque stream | 5 |
| SSE event | 6 |

Flags: `First = 1`, `Last = 2`, `Truncated = 4`, `ClientToServer = 8`,
`ServerToClient = 16`. A complete head carries `First | Last`. A body event
carries `First` on the first block and `Last` on the final block. No body event
is emitted for a zero-length identity body. A chunked body always ends with a
zero-length `Last` event carrying the terminating chunk, including an otherwise
empty chunked body. A short transport read can emit a terminal
`Last | Truncated` event with an empty blob and `First` if no body event
preceded it. Truncated events never commit effects or forward their bytes.
Phase 6 events use the same flags; each complete SSE event is one unit.
Direction flags are for opaque events; both bits cannot be set.

## Inspection plan bits

The plan is the kernel-side set of inspected phases. A capability is required
only when a plan bit needs it; a guest never declares the plan itself.

| Bit | Name | Meaning |
|---|---|---|
| 1 | `InspectRequestHeaders` | Dispatch request-header events |
| 2 | `InspectRequestBody` | Dispatch request-body events |
| 4 | `InspectResponseHeaders` | Dispatch response-header events |
| 8 | `InspectResponseBody` | Dispatch response-body events |
| 16 | `InspectOpaqueStream` | Dispatch opaque-stream events |
| 32 | `InspectLifecycle` | Run lifecycle hooks |
| 64 | `InspectSSEEvents` | Dispatch one event per `text/event-stream` event |
| 128 | `InspectBodyReplace` | Accept OUT section 11 for a complete buffered body |

`InspectBodyReplace` requires `InspectRequestBody` or `InspectResponseBody`.
It is set only for a listener with `body_mode: buffered` that does not select
`mutation_policy: redact`, and it requires `CapBodyReplace` from the guest. A
buffered listener with `redact` uses section 9 spans instead: the listener
policy requires `CapSpans`, no plan bit is added, and `Content-Length` is never
rewritten. There is no spans plan bit. `InspectBodyReplace` excludes an
SSE-events plan.

`InspectSSEEvents` requires `InspectResponseHeaders`, excludes
`InspectResponseBody` and `InspectBodyReplace`, and requires `CapSSEEvents`
from the guest. It is set only for a listener with `sse: events`. Bit 128 fills
the last bit of the `uint8` plan; a future plan bit requires widening the field.

## Envelope layout

All integers are little-endian and offsets are from the envelope base, not
the blob. The 24-byte header has `magic:u32, version:u16=1, header_len:u16=24,
total_len:u32, section_count:u16, stride:u16=16, arena_off:u32, arena_len:u32`.
Magic is numeric `0x57473445` for IN and `0x5747344f` for OUT. `total_len` and
`arena_off` are 8-byte aligned. The table follows the header; at most 8
sections are allowed. Each entry is `type:u16, reserved:u16=0, offset:u32,
length:u32, count:u32`. Types are strictly increasing. Section offsets are
4-byte aligned and lie past the table; nonempty sections do not overlap. The
header index is capped at 512 entries by the engine.

| ID | Section | Location |
|---|---|---|
| 1 | Blob (required in IN) | Starts at `arena_off` |
| 2 | Header index | Outside the arena, after it |
| 3 | Start line | Outside the arena, after it |
| 4 | Connection info | Outside the arena, after it |
| 5 | State | In the arena, after the blob in IN; optional in OUT |
| 6 | Replacement | OUT arena only |
| 7 | Overlap | IN arena, after state: `u32` length plus the repeated prefix |
| 8 | Counters | Outside the arena, after it |
| 9 | Spans | OUT arena only |
| 10 | Header ops | OUT arena only |
| 11 | Body replacement | OUT arena only |

`count` is zero on known sections other than the header index. The IN blob may
start with an overlap prefix; see the section 7 contract below. Mutation
(section 6), spans (section 9) and body replacement (section 11) are mutually
exclusive in one event; header ops (section 10) cannot be combined with any of
them. When present, the OUT table lists state (5), mutation (6), spans (9),
header ops (10) and body replacement (11) in increasing type order. Section 9
carries consecutive little-endian `{off u32, len u32}` records of eight bytes.
An event carries at most 128 records; each record has `1 <= len <= 1024`, and
`off + len` must lie inside the fresh payload, never inside the overlap prefix.
The kernel writes `*` over every named byte, so the body length and
`Content-Length` are preserved and the head is not rewritten. Spans are accepted
only on phase 2 and phase 4 body events: an SSE unit (phase 6), an opaque chunk
(phase 5) and the overlap prefix are never addressable. Section 10 carries
consecutive little-endian `{op u8, reserved u8, index u16}` records of four
bytes. An event carries at most 128 records; `reserved` is 0; `op` is 1 (mask)
or 2 (drop); `index` addresses the header index of the same head event. A mask
writes `*` over the value bytes of the indexed header and leaves the head length
unchanged. A drop removes the complete header line, name through value and
CRLF, and keeps the order of the remaining headers. The kernel rebuilds the
head, re-parses it with the request or response grammar, and only then forwards
it; framing is derived from the original head. `Content-Length`,
`Transfer-Encoding`, `Connection`, `Upgrade`, `Expect`, `Keep-Alive`, `TE`,
`Trailer` and `Proxy-Connection` cannot be dropped; `Content-Length` and
`Transfer-Encoding` cannot be masked. Names compare case-insensitively.
Section 10 is accepted only on phase 1 and phase 3 head events; a body event
(2, 4), an opaque chunk (5) or an SSE event (6) cannot carry it, and it is
mutually exclusive with sections 6, 9 and 11 in one event. An out-of-range
index, an index entry that does not describe a header line, a forbidden name or
a rebuilt head that does not re-parse is refused, and the kernel forwards
nothing of that head.

Body replacement carries the complete message body of a `buffered` listener;
the kernel validates it against `max_buffered_body`, recomputes
`Content-Length`, and forwards every other head byte unchanged. It requires the `InspectBodyReplace` plan bit and a
guest declaring bit 14; a buffered listener with `mutation_policy: redact` uses
section 9 instead. Each index entry is `name_off:u32, value_off:u32,
name_len:u16, value_len:u16, aux:u32`; the host emits `aux=0`. Name and value
lie inside the blob and duplicate names remain separate. Start line is 24 bytes:
three `u32` offsets followed by three `u16` lengths, then target form (`u8`),
flags (`u8`), and four reserved bytes. Request fields are method, target, version; response fields at the
same positions are reason phrase, three-digit status, version.

Connection info is an optional [80-byte struct](../../internal/plugin/abi4/envelope/envelope.go)
emitted only on pre-dial events (`once` and request-header modes) and only to
guests declaring bit 3. Its SNI and ALPN views point into the blob after the
payload. SNI and ALPN are attacker-controlled bytes and must be treated as
untrusted. In passthrough mode ALPN is the client's raw ALPN extension body: a
two-byte list length followed by one-byte-length protocol entries. When the
listener terminates TLS, ALPN is the single negotiated protocol instead.
Because the views are appended after the payload, the Rust SDK's `payload_len()`
returns the shorter of the two offsets and lets a guest that scans the blob skip
the metadata. Flags: bit 0 SNI present, bit 1 ALPN present, bit 2 TLS
terminated, bit 3 upstream address present. Pre-dial events always carry zero
upstream fields and a clear bit 3.

The counters section is an optional 24-byte struct outside the arena with six
little-endian `u32` fields: `ip_window_count`, `subnet_window_count`,
`ip_concurrent`, `subnet_concurrent`, `ban_strikes`, `window_ms`. It is sent
only on pre-dial events and only to guests declaring bit 12. The values are a
kernel snapshot taken after the rate limiter and the concurrency guard admitted
the connection. The kernel checks run before the plugin, so a verdict can only
be stricter than the configured limits; a zero component means that limiter is
not configured. Unknown IN sections may be skipped after structural validation.
Unknown OUT sections are rejected. OUT is copied to host memory before the
instance is reused.

## Cross-unit overlap (section 7)

A listener with `overlap_bytes: N` (1..64) keeps the last `N` fresh body bytes
of each direction and prepends them to the next body event. This is how a guest
matches a pattern that crosses a unit or chunk boundary without maintaining its
own prefix state. The guest must declare bit 11 (`CapOverlap`); a listener with
`overlap_bytes > 0` refuses a module without the bit at load time, and a guest
that receives section 7 without the bit is refused at run time.

The overlap is carried over the whole direction, not only over the previous
unit. After a unit larger than `N`, only its tail survives, and the next unit
appends to that tail. The window is reset at every message boundary, so bytes
from one request or response are never presented to another.

For a body event the IN blob is **one contiguous payload**: its first
`overlap_len` bytes are the already-inspected prefix and the remaining bytes
are fresh. The window is the tail of the inspected stream, exactly the bytes the
guest saw at the end of the previous unit. A replacement or a span applied to an
earlier unit changes what the peer receives, never these bytes: detection must
not depend on the guest's own effects. Section 7 repeats the boundary
explicitly: its payload is a little-endian `u32 overlap_len` followed by the
same `overlap_len` bytes. It is written only when `overlap_len > 0`, after state
(kind 5) and before counters (kind 8), and lives in the arena. `count` is zero.
The parser rejects `overlap_len > 64`, `overlap_len > len(blob)`, a section size
other than `4 + overlap_len`, and a section prefix that differs from the blob
prefix.

The fresh tail is `blob[overlap_len..]`. The proxy forwards only the fresh
bytes: the overlap prefix is not sent a second time, so bytes that already left
the proxy are never repeated (I13.1). With holdback, part of the prefix can
still be unforwarded; it is carried in the fresh payload, so the same bytes can
appear in both places in one event. A same-length mutation applies to the fresh
tail only, so a replacement has `len(blob) - overlap_len` bytes. The Rust SDK
exposes `Event::overlap_len()`, `Event::overlap()`, `Event::fresh()` and the
`wg-sdk` `Ctx::payload()` view, which searches across the boundary.

Overlap by itself is detection-only. The kernel does not mask a match that
touches the overlap and cannot rewrite bytes that already left the proxy. A
guest that finds such a match must return `DENY` (I13.3), closing the
connection before the fresh bytes are forwarded. Holdback, which withholds the
tail so a match can be masked, is a separate opt-in mechanism and is not part
of `overlap_bytes`. A secret longer than the configured window can be missed;
the maximum is 64 bytes, so detection is complete for secrets up to that length
only when `overlap_bytes >= len(secret) - 1`.

Holdback (`holdback_bytes`) is kernel-only: it has no ABI section and no
capability bit of its own. With a positive value the kernel withholds the last
N bytes of a framed identity unit, prepends them to the next unit's fresh
payload, and forwards them only after the guest has decided on that next unit.
The guest sees the held tail in the fresh payload, not as a separate section.
Fresh here means the block after the overlap prefix, not bytes the guest has
never seen. A span over the tail is applied in place before the tail is
forwarded. A holdback listener requires bit 9 (`CapSpans`) for
`mutation_policy: redact` and bit 11 (`CapOverlap`) for `overlap_bytes > 0`; a
listener with both requires both. No plan bit is added.

The overlap window stores the tail of the inspected stream, not the confirmed
prefix, so with holdback it can include bytes that have not reached the peer
yet. When both mechanisms are configured, all or part of the held tail can
therefore appear twice in one event, once in the overlap prefix and again in
the fresh payload. A guest that scans across the boundary must account for the
duplicate.
