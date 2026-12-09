# Measurement log

Per-phase measurement record for the harness/proxy migration
(`docs/plans/harness-proxy-migration.md`). The protocol is section 8: baseline
and candidate are measured interleaved in one session on one stand (8.2), every
row carries a measured A/A noise band (8.3), and the L4 regression rule (8.4)
is judged against that band, not against a fixed percentage.

No threshold is set in P0 (section 4, acceptance A6). The rows below are
context and a starting point, not a gate.

## Stand

The numbers already in this repository were produced on a container. That stand
is kept here for the trend, but it cannot decide a regression (section 8.1: the
acceptance stand is the dedicated Yandex VM of `docs/en/benchmarks.md:92-107`).

| Field | Recorded value | Source |
|---|---|---|
| OS | Linux container; distribution and kernel `not recorded` | `benchmarks/README.md` |
| CPU | AMD Ryzen 5 3550H with Radeon Vega Mobile Gfx, 4 vCPU | `benchmarks/linux-current-results.txt` |
| Environment | Docker Desktop / WSL2 on a Windows host, not bare metal | `benchmarks/README.md` |
| Networking | loopback; interface, MTU and queue settings `not recorded` | plan section 8.1 |
| Go toolchain | go1.27.4 linux/amd64 | `benchmarks/linux-current-results.txt` |
| Date | 2026-11-19 | `benchmarks/README.md` |
| Commit | `2ff37ac` (stable) | `benchmarks/README.md` |
| CPU governor | `not recorded` (container; the host setting is not visible) | — |
| Other load during the run | `not recorded` | — |

The acceptance stand, once measured, gets its own copy of this table (2 vCPU
Intel Ice Lake, Ubuntu 24.04, `GOMAXPROCS` pinned, CPU governor fixed, loopback).

**Container and WSL2 numbers are trend only.** They are affected by the host
scheduler and by other workloads on the same machine, so their absolute values
are not comparable with bare metal or with another container host. Use them to
see direction, never to declare a regression.

## Record schema

Every comparison row is recorded with these columns. `baseline median` is the
median of the baseline runs in the same session; `noise band (A/A)` and `MDE`
come from the A/A run on the same stand (8.3); `ratio to baseline` is the
candidate/baseline ratio of the medians, reported with its band.

| row | baseline median | noise band (A/A) | MDE | ratio to baseline | run date | commit |
|---|---|---|---|---|---|---|
| `BenchmarkThroughput/zero_copy/4KiB` | pending | pending | pending | pending | 2026-11-19 | `2ff37ac` |

## Baseline medians

Transcribed from `benchmarks/linux-current-results.txt` (median of three
`go test -bench` runs, Linux container, 2026-11-19, `2ff37ac`). The `once`,
`headers` and `stream` rows predate the body-size suffixes added in P0: they
were measured at 64 KiB only, so they map to the `64KiB` rows of the current
benchmark names.

| row | median ns/op | MB/s | allocs/op | path |
|---|---:|---:|---:|---|
| `BenchmarkThroughput/zero_copy/4KiB` | 19414 | 210.98 | 0 | splice, no plugin |
| `BenchmarkThroughput/zero_copy/64KiB` | 142437 | 460.11 | 0 | splice, no plugin |
| `BenchmarkThroughput/zero_copy/1MiB` | 1733925 | 604.74 | 0 | splice, no plugin |
| `BenchmarkThroughput/idle_watchdog/4KiB` | 16543 | 247.60 | 0 | buffered copy, no plugin |
| `BenchmarkThroughput/idle_watchdog/64KiB` | 273051 | 240.01 | 0 | buffered copy, no plugin |
| `BenchmarkThroughput/idle_watchdog/1MiB` | 4509057 | 232.55 | 0 | buffered copy, no plugin |
| `BenchmarkThroughput/direct/4KiB` | 26518 | 154.46 | 0 | no proxy |
| `BenchmarkThroughput/direct/64KiB` | 112768 | 581.16 | 0 | no proxy |
| `BenchmarkThroughput/direct/1MiB` | 1274321 | 822.85 | 0 | no proxy |
| `BenchmarkHeadersBody/once` (64 KiB) | 146653 | 446.88 | 0 | HTTP body, headers decision then splice |
| `BenchmarkHeadersBody/headers` (64 KiB) | 155154 | 422.39 | 0 | HTTP body, headers decision then splice |
| `BenchmarkHeadersBody/stream` (64 KiB) | 330037 | 198.57 | 52 | HTTP body, hook per chunk (≈3.8 KiB/op) |
| `BenchmarkRelayLatency/through_proxy` | 55966 | — | 0 | 1-byte round trip |
| `BenchmarkConnHotPath` | 191.8 | — | 0 | per-connection work, serial |
| `BenchmarkConnHotPathParallel` | 143.4 | — | 0 | per-connection work, parallel |
| `BenchmarkHeadersBody/once/4KiB`, `/1MiB` | not recorded | — | — | new P0 rows, no published baseline |
| `BenchmarkHeadersBody/headers/4KiB`, `/1MiB` | not recorded | — | — | new P0 rows, no published baseline |
| `BenchmarkHeadersBody/stream/4KiB`, `/1MiB` | not recorded | — | — | new P0 rows, no published baseline |
| `BenchmarkHeadersBody/headers_request/*` | not recorded | — | — | new P0 rows (Exchange, `body_policy: request`) |
| `BenchmarkHeadersBody/headers_response/*` | not recorded | — | — | new P0 rows (Exchange, `body_policy: response`) |
| `BenchmarkOnEventNoop` | not recorded | — | — | new P0 row (per-event kernel cost) |
| `BenchmarkReadSizes` | not recorded | — | — | new P0 row (A5 histogram) |
| `stream_guard` | not recorded | — | — | no benchmark row exists |
| `http_body_guard` | not recorded | — | — | no benchmark row exists |

`stream_guard` and `http_body_guard` are shipped example Wasm modules
(`plugins/rust/examples/`), not benchmark rows. No results file contains numbers for
them. Measuring them means wiring the example `.wasm` into a benchmark of the
`stream` and `headers` paths; that is not part of the P0 scaffolding as
accepted and is left as a follow-up.

## A/A noise bands

A/A is the baseline against itself with the same procedure and at least 10
interleaved rounds (8.1, 8.3). The band of a row is the wider of the observed
run-to-run spread and the benchstat confidence interval. These numbers can only
be produced on the stand that will run the comparison, so this table stays
empty until then.

| row | noise band (A/A) | MDE | runs | date | commit |
|---|---|---|---|---|---|
| `BenchmarkThroughput/zero_copy/4KiB` | pending | pending | 0 | — | — |
| `BenchmarkThroughput/zero_copy/64KiB` | pending | pending | 0 | — | — |
| `BenchmarkThroughput/zero_copy/1MiB` | pending | pending | 0 | — | — |
| `BenchmarkThroughput/idle_watchdog/*` | pending | pending | 0 | — | — |
| `BenchmarkHeadersBody/once/*` | pending | pending | 0 | — | — |
| `BenchmarkHeadersBody/headers/*` | pending | pending | 0 | — | — |
| `BenchmarkHeadersBody/stream/*` | pending | pending | 0 | — | — |
| `BenchmarkHeadersBody/headers_request/*` | pending | pending | 0 | — | — |
| `BenchmarkHeadersBody/headers_response/*` | pending | pending | 0 | — | — |
| `BenchmarkRelayLatency/through_proxy` | pending | pending | 0 | — | — |
| `BenchmarkConnHotPath` | pending | pending | 0 | — | — |
| `BenchmarkConnHotPathParallel` | pending | pending | 0 | — | — |
| `BenchmarkOnEventNoop` | pending | pending | 0 | — | — |
| `BenchmarkReadSizes/*` | pending | pending | 0 | — | — |

Run the A/A series with the interleaved runner: pass the same worktree as both
sides, or two labels, so that both halves measure the same code:
`scripts/bench-ab.sh --baseline <commit-or-label> --candidate <commit-or-label> --rounds 10`.
The container spread is known to be wide: on
`BenchmarkThroughput/zero_copy/4KiB` the three published runs span
174.63-218.04 MB/s, so effects up to roughly 20% hide in that row on this stand
(section 8.3). Re-measure the band when the stand changes.

## Read-size histogram (A5)

A5 sizes the P1 budget default and the per-event model. The histogram is
produced without touching the production path: `BenchmarkReadSizes`
(`internal/proxy/relay/readsize_bench_test.go`) wraps the relay's source
connection in a counting `net.Conn`, drives `copyInspected` over a real loopback
TCP pair and logs the read-size distribution. No counter or branch was added to
`relay.go`.

```sh
go test ./internal/proxy/relay/ -run '^$' -bench BenchmarkReadSizes -v
```

What it measures and what it does not:

- The inspector allows immediately, so the distribution has no guest time in
  the loop. A real guest delays the next read, which can only make reads larger
  (more data queued), never smaller. Treat the result as the lower edge of the
  distribution.
- Read sizes are bounded by the relay buffer (`relay.IdleBufferSize`, 32 KiB),
  which matches Q16: a stream event is at most 32 KiB by construction.
- The writer side simulates the load generator, so the client write size shapes
  the reads: chunked writers produce one event per chunk, bulk writers produce
  32 KiB events.

Recorded distribution: `pending` (needs the stand run; the values above the
line are not a measurement on any acceptable stand).

## Recommended hook budget

P1 makes `hook_budget_per_conn` required and derives the recommended example
value from this log (Q14, section 9):

```text
hook_budget_per_conn = per-event cost x expected events per connection
```

Measured inputs:

| Input | Value | Source |
|---|---|---|
| per-event kernel cost | pending | `BenchmarkOnEventNoop` (A2) |
| per-event size distribution | pending | `BenchmarkReadSizes` (A5) |
| expected events per connection | pending | read sizes + the example configs |
| recommended `hook_budget_per_conn` | pending | product decision after the stand run |

No value is chosen in P0, and no threshold is set in P0.

## P0 acceptance status

| Item | Status | Where |
|---|---|---|
| A1: A/A band per L4 row, 10 interleaved rounds | pending, needs the stand | table above; `scripts/bench-ab.sh` |
| A2: `BenchmarkOnEventNoop` cost and allocations | benchmark exists, number pending | `internal/plugin/abi4/engine/engine_bench_test.go` |
| A3: header-mode cost at the large body size vs splice | rows exist for 4 KiB, 64 KiB, 1 MiB, with and without `body_policy`, numbers pending | `internal/proxy/proxy_http_test.go` |
| A4: stream-mode per-event allocations attributed | allocations per op are published (52 at 64 KiB); per-event attribution pending | `BenchmarkHeadersBody/stream` |
| A5: read-size histogram recorded | instrumentation exists, distribution pending | `internal/proxy/relay/readsize_bench_test.go` |
| A6: stand and schema committed, no threshold | done | this file |
