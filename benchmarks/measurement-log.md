# Measurement log

Per-phase measurement record for the harness/proxy migration. The protocol is
the working plan's section 8, kept locally as
`local/harness-proxy-migration.md`: baseline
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

The acceptance stand (2 vCPU Intel Ice Lake, Ubuntu 24.04, `GOMAXPROCS`
pinned, loopback) was measured on 2026-12-10; its copy of this table is in
[Acceptance stand run](#acceptance-stand-run-2026-12-10). The CPU governor was
not pinned, which is recorded there as a limitation of that session.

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
run-to-run spread and the benchstat confidence interval. The
`BenchmarkProxyComparison` family was measured on the acceptance stand on
2026-12-10 and its bands are in
[Acceptance stand run](#acceptance-stand-run-2026-12-10); the rows below belong
to other benchmark families and stay pending.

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
| A1: A/A band per L4 row, 10 interleaved rounds | done on the acceptance stand 2026-12-10; cost rows only (`BenchmarkProxyComparison`), governor not pinned | [Acceptance stand run](#acceptance-stand-run-2026-12-10) |
| A2: `BenchmarkOnEventNoop` cost and allocations | benchmark exists, number pending | `internal/plugin/abi4/engine/engine_bench_test.go` |
| A3: header-mode cost at the large body size vs splice | rows exist for 4 KiB, 64 KiB, 1 MiB, with and without `body_policy`, numbers pending | `internal/proxy/proxy_http_test.go` |
| A4: stream-mode per-event allocations attributed | allocations per op are published (52 at 64 KiB); per-event attribution pending | `BenchmarkHeadersBody/stream` |
| A5: read-size histogram recorded | instrumentation exists, distribution pending | `internal/proxy/relay/readsize_bench_test.go` |
| A6: stand and schema committed, no threshold | done | this file |

## Post-P4 local trend (not acceptance)

One local session after P4: the new `redact` benchmarks and a repeat of the
`FramedHoldback` harness. This is a trend snapshot only. The acceptance stand
(the dedicated Yandex VM, section 8.1) was not available, no A/A band was
measured, and none of these rows may decide a regression or fill a pending row
above.

| Field | Value |
|---|---|
| Date | 2026-12-10 |
| Commit | HEAD `d6adca8` (`feature/harness-proxy-migration`) plus the new `redact/bench_test.go` and this section, uncommitted |
| Host | HP Pavilion Gaming 15-ec0xxx laptop |
| OS | Microsoft Windows 11 Pro 10.0.26300, 64-bit; OneDrive-backed working tree |
| CPU | AMD Ryzen 5 3550H with Radeon Vega Mobile Gfx, 4 cores / 8 logical processors, 2.1 GHz base; `GOMAXPROCS` 8 (benchmark suffix `-8`) |
| Go | go1.27.4 windows/amd64, `GOAMD64=v1` |
| Stand | local developer host, no container and no WSL, not the acceptance VM |
| Other load | agent harness and browser active, sampled CPU load 100% during the run; normal process priority |
| Build cache | `GOCACHE` and `GOTMPDIR` redirected to `C:\Users\apbat\AppData\Local\Temp\opencode` because the configured `E:\dev\go-build` cache was unavailable |

The two commands below ran separately, each with `-count=3`. The table reports
the median and the full range of the three runs.

```sh
go test -run '^$' -bench 'BenchmarkApply(Spans|HeaderOps)$' -benchmem -count=3 ./internal/proxy/redact
go test -run '^$' -bench 'BenchmarkFramedHoldback' -benchmem -count=3 ./internal/proxy/session
```

| Benchmark | ns/op median | ns/op range | MB/s median | MB/s range | allocs/op | B/op |
|---|---:|---:|---:|---:|---:|---:|
| `BenchmarkApplySpans/wire=4KiB` | 1012 | 994.9-1154 | 4047.6 | 3550.7-4117.0 | 0 | 0 |
| `BenchmarkApplySpans/wire=64KiB` | 1491 | 1272-2706 | 43963.0 | 24217.9-51533.8 | 0 | 0 |
| `BenchmarkApplyHeaderOps` | 55620 | 28416-75553 | 73.64 | 54.21-144.15 | 2 | 3136 |
| `BenchmarkFramedHoldback/size=4KiB/hold=0` | 1624 | 1599-5510 | 2522.5 | 743.4-2561.6 | 3 | 528 |
| `BenchmarkFramedHoldback/size=4KiB/hold=32` | 1111 | 1047-1245 | 3687.7 | 3290.2-3911.5 | 3 | 528 |
| `BenchmarkFramedHoldback/size=64KiB/hold=0` | 25249 | 16655-29257 | 2595.6 | 2240.0-3934.9 | 3 | 528 |
| `BenchmarkFramedHoldback/size=64KiB/hold=32` | 27321 | 17039-32843 | 2398.7 | 1995.4-3846.2 | 3 | 528 |

What the rows measure:

- `BenchmarkApplySpans` (`internal/proxy/redact/bench_test.go`) masks 16 spans
  of 32 bytes on a framed wire of 4 KiB and 64 KiB; the payload is carried in
  four runs with eight framing bytes between them. After the first iteration
  the wire is already masked; `ApplySpans` never reads a wire byte and stores
  `MaskByte` unconditionally, so each iteration performs the same validation
  and stores. No per-iteration buffer copy is charged because production does
  not copy the wire before redaction. The zero allocations match the
  documented contract.
- `BenchmarkApplyHeaderOps` (same file) applies eight masks and eight drops to
  a 4 KiB request head with 32 headers. The index is rebuilt with
  `envelope.SplitHeaders` on every iteration because `ApplyHeaderOps` reuses it
  as scratch; that caller-side parse and the rebuilt head allocation are part
  of the row, hence 2 allocs/op and 3136 B/op.
- `BenchmarkFramedHoldback` (existing A50 harness) is repeated for context: 4
  KiB and 64 KiB identity bodies in 2 KiB units, holdback 0 and 32. It measures
  per-byte throughput only. Tail latency and memory were not measured.

Status of the acceptance items:

- Acceptance stand Yandex: not run.
- A/A noise band: not measured. The spread in the table is host contention and
  is not the band required by section 8.3: in a separate 200-iteration
  diagnostic on the same host one of five samples averaged 588 us/op against
  19-40 us/op in the other four.
- Regression decision: impossible from this section. There is no interleaved
  candidate/baseline pair, and the host was shared and loaded.
- A30: the span benchmark exists, but the ratio against the non-mutating body
  path was not measured in the same session. A30 remains pending.
- A33: the header-ops benchmark exists, but the ratio against the pass-through
  head was not measured in the same session. A33 remains pending.
- A50: only a throughput repeat at 4 KiB and 64 KiB was taken; added latency
  and memory for three body sizes were not measured. A50 remains pending.

The pending rows in the tables above stay pending. No value in this section is
an acceptance result.

## Acceptance stand run (2026-12-10)

First session on the stand required by section 8.1: a dedicated preemptible VM,
interleaved baseline/candidate, and an A/A band measured in the same session.
Curated summary, raw output and `benchstat` files:
[`benchmarks/yandex-2026-12-10/summary.md`](yandex-2026-12-10/summary.md).

### Stand

| Field | Recorded value | Source |
|---|---|---|
| OS | Ubuntu 24.04 LTS, kernel 6.8.0-151-generic | `yc compute instance`, `uname -a` |
| CPU | Intel Xeon Processor (Icelake), 2 vCPU | `/proc/cpuinfo` via benchmark header |
| Environment | Yandex Cloud, zone `ru-central1-d`, preemptible, bare VM (no container) | `yc compute instance get` |
| Networking | loopback inside the VM; MTU and queue settings not recorded | — |
| Go toolchain | go1.27.4 linux/amd64 | `go version` |
| Date | 2026-12-10 | — |
| Candidate | `bc9c07f`, branch `feature/harness-proxy-migration` | `ab-proxy.txt.candidate.txt` |
| Baseline | `2ff37ac` (stable) | `ab-proxy.txt.baseline.txt` |
| CPU governor | not recorded, not pinned | limitation below |
| Other load | none during the run; nginx and HAProxy started per benchmark | — |

Both sides were measured from separate worktrees on the same VM, built from
`git archive` of the commit. `scripts/bench-ab.sh` alternated one full
`BenchmarkProxyComparison` per side per round, 10 rounds.

### A/A noise band

Both sides are HEAD `bc9c07f`. `A/A side` is the benchstat ±CI of each side,
`ratio` is candidate/baseline of the medians, `p` is the Mann-Whitney result.
Raw: `aa-proxy.txt`, `aa-benchstat.txt`.

| row | A/A side (µs/op) | ratio | p |
|---|---|---:|---:|
| `BenchmarkProxyComparison/Throughput/64KiB/direct` | 26.25 ±52% / 27.09 ±62% | 1.032 | 0.218 |
| `BenchmarkProxyComparison/Throughput/64KiB/wasmgate_l4` | 33.57 ±3% / 34.34 ±7% | 1.023 | 0.165 |
| `BenchmarkProxyComparison/Throughput/64KiB/wasmgate_full` | 34.14 ±3% / 33.82 ±9% | 0.991 | 0.796 |
| `BenchmarkProxyComparison/Throughput/64KiB/nginx_stream` | 68.25 ±15% / 69.88 ±8% | 1.024 | 0.315 |
| `BenchmarkProxyComparison/Throughput/64KiB/haproxy_tcp` | 74.63 ±17% / 77.92 ±7% | 1.044 | 0.393 |
| `BenchmarkProxyComparison/Throughput/1MiB/direct` | 436.5 ±13% / 435.7 ±3% | 0.998 | 0.631 |
| `BenchmarkProxyComparison/Throughput/1MiB/wasmgate_l4` | 558.3 ±5% / 563.1 ±5% | 1.009 | 0.684 |
| `BenchmarkProxyComparison/Throughput/1MiB/wasmgate_full` | 554.5 ±5% / 562.4 ±6% | 1.014 | 0.190 |
| `BenchmarkProxyComparison/Throughput/1MiB/nginx_stream` | 1130 ±10% / 1104 ±7% | 0.977 | 0.529 |
| `BenchmarkProxyComparison/Throughput/1MiB/haproxy_tcp` | 1220 ±6% / 1244 ±7% | 1.019 | 0.165 |
| `BenchmarkProxyComparison/RelayLatency/direct` | 8.710 ±0% / 8.703 ±2% | 0.999 | 0.725 |
| `BenchmarkProxyComparison/RelayLatency/wasmgate_l4` | 17.73 ±3% / 17.68 ±0% | 0.997 | 0.105 |
| `BenchmarkProxyComparison/RelayLatency/wasmgate_full` | 17.72 ±3% / 17.72 ±0% | 1.000 | 0.869 |
| `BenchmarkProxyComparison/RelayLatency/nginx_stream` | 47.65 ±10% / 47.38 ±1% | 0.994 | 0.089 |
| `BenchmarkProxyComparison/RelayLatency/haproxy_tcp` | 49.99 ±2% / 50.46 ±2% | 1.010 | 0.739 |

The WasmGate rows carry an A/A CI of ±3–9%, so a difference smaller than that
is not decidable on this stand. The `direct` 64 KiB row has no usable band from
this session (±52%) because that benchmark saturates both vCPUs with the client
and the echo backend in one process.

### Baseline `2ff37ac` vs HEAD `bc9c07f`

Raw: `ab-proxy.txt`, `ab-benchstat.txt`. The nginx and HAProxy rows are
controls.

| row | baseline | HEAD | ratio | inside A/A band |
|---|---:|---:|---:|---|
| `Throughput/64KiB/direct` | 2232.3 MB/s | 2349.3 MB/s | 1.052 | yes |
| `Throughput/64KiB/wasmgate_l4` | 1790.6 MB/s | 1893.5 MB/s | 1.057 | yes, at the edge |
| `Throughput/64KiB/wasmgate_full` | 1724.3 MB/s | 1904.6 MB/s | 1.105 | at the edge (±9%) |
| `Throughput/64KiB/nginx_stream` | 908.1 MB/s | 889.7 MB/s | 0.980 | yes |
| `Throughput/64KiB/haproxy_tcp` | 800.9 MB/s | 815.0 MB/s | 1.018 | yes |
| `Throughput/1MiB/direct` | 2256.4 MB/s | 2309.7 MB/s | 1.024 | yes |
| `Throughput/1MiB/wasmgate_l4` | 1819.8 MB/s | 1810.6 MB/s | 0.995 | yes |
| `Throughput/1MiB/wasmgate_full` | 1813.1 MB/s | 1803.0 MB/s | 0.994 | yes |
| `Throughput/1MiB/nginx_stream` | 905.3 MB/s | 884.6 MB/s | 0.977 | yes |
| `Throughput/1MiB/haproxy_tcp` | 817.8 MB/s | 844.7 MB/s | 1.033 | yes |
| `RelayLatency/direct` | 9.6 µs | 9.2 µs | 0.964 | yes |
| `RelayLatency/wasmgate_l4` | 19.3 µs | 18.5 µs | 0.956 | yes |
| `RelayLatency/wasmgate_full` | 19.2 µs | 18.4 µs | 0.956 | yes |
| `RelayLatency/nginx_stream` | 49.2 µs | 50.4 µs | 1.025 | yes |
| `RelayLatency/haproxy_tcp` | 52.6 µs | 51.2 µs | 0.974 | yes |

No row shows a regression outside the band. The two +10% rows are 64 KiB
WasmGate throughput: the same rows at 1 MiB are flat, the controls moved by
-2% … +3%, and the P4 change set has no code on the L4 hot path, so the run
does not attribute those two rows to the candidate.

### P4 microbenchmarks

`go test -run '^$' -bench 'BenchmarkApplySpans|BenchmarkApplyHeaderOps|BenchmarkFramedHoldback' -benchmem -count=10`,
HEAD `bc9c07f`. Raw: `p4-micro.txt`.

| benchmark | median ns/op | allocs/op | B/op |
|---|---:|---:|---:|
| `BenchmarkApplySpans/wire=4KiB` | 640 | 0 | 0 |
| `BenchmarkApplySpans/wire=64KiB` | 640 | 0 | 0 |
| `BenchmarkApplyHeaderOps` | 12 787 | 2 | 3136 |
| `BenchmarkFramedHoldback/size=4KiB/hold=0` | 574 | 3 | 528 |
| `BenchmarkFramedHoldback/size=4KiB/hold=32` | 596 | 3 | 528 |
| `BenchmarkFramedHoldback/size=64KiB/hold=0` | 5120 | 3 | 528 |
| `BenchmarkFramedHoldback/size=64KiB/hold=32` | 6131 | 3 | 528 |

### Acceptance items touched by this run

| Item | Status |
|---|---|
| A1 | done for the `BenchmarkProxyComparison` rows: 10 interleaved rounds, A/A band recorded above |
| A30 | still pending: span cost measured (640 ns, 0 allocs), but no same-session ratio against the non-mutating body path |
| A33 | still pending: header-ops cost measured (12.8 µs, 2 allocs), but no same-session ratio against the pass-through head |
| A50 | still partial: adapter cost measured at 4 KiB and 64 KiB, holdback 0 and 32; tail latency and memory for three body sizes not measured |

### Limitations

- The CPU governor was not pinned and not recorded. Values inside one session
  are comparable because the two sides were interleaved; absolute numbers may
  shift between sessions (the A/A and A/B runs differ by ~4% on RTT for the
  same code).
- The `direct` 64 KiB throughput row has a ±52% A/A CI. It is a reference line,
  not a gate.
- Only cost rows were measured. `BenchmarkThroughput/*`, `BenchmarkHeadersBody/*`,
  `BenchmarkOnEventNoop` and `BenchmarkReadSizes` still need their own session.

## Second acceptance session (2026-12-10): tuned controls

A second session on the same stand type separated the plugin cost and added
comparable-buffer controls for the known proxies. Raw output and the full table:
[`benchmarks/yandex-2026-12-10-main/summary.md`](yandex-2026-12-10-main/summary.md).

- A/A complete: 10 interleaved rounds, both sides HEAD `efb48f6`, 27 rows.
- A/B against `origin/main` was not completed. The VM ran out of memory
  (`fwupd`), hung for about nine hours, and the in-VM shutdown timer did not
  fire. The partial files are kept for the record and are not used. The
  regression verdict stays with the first session: its baseline `2ff37ac`
  differs from `origin/main` only in `go.mod`/toolchain and non-data-plane
  files.
- The A/A ratio in this session is 0.98-1.05 per row, and 0.99-1.01 on the
  WasmGate rows.

| row | 64 KiB | 1 MiB | RTT | A/A ratio |
|---|---:|---:|---:|---:|
| `direct` | 2007 MB/s | 1962 MB/s | 10.8 µs | 0.999 |
| `wasmgate_l4` | 1497 | 1467 | 21.9 µs | 1.000 |
| `wasmgate_ratelimit` | 1483 | 1463 | 21.9 µs | 0.998 |
| `wasmgate_plugin` | 1491 | 1473 | 21.9 µs | 0.998 |
| `wasmgate_full` | 1502 | 1448 | 21.9 µs | 0.995 |
| `nginx_stream` | 740 | 755 | 59.8 µs | 1.024 |
| `nginx_stream_128k` | 1076 | 1044 | 58.9 µs | 1.008 |
| `haproxy_tcp` | 663 | 720 | 63.2 µs | 1.054 |
| `haproxy_tcp_128k` | 1100 | 1074 | 62.8 µs | 1.005 |

Findings:

- The rate limiter and the lifecycle plugin are inside the A/A band on bulk
  traffic: `wasmgate_plugin` 1491, `wasmgate_full` 1502 and
  `wasmgate_ratelimit` 1483 against `wasmgate_l4` 1497 MB/s at 64 KiB. The hook
  runs once per connection, so a long-lived relay cannot see it.
- With comparable buffers the throughput gap to the known proxies is 1.36-1.41x,
  not the 2.0-2.3x of the stock configuration. The latency gap stays at
  2.7-2.9x, because a one-byte round trip does not depend on the buffer size.
- The absolute level is about 25% lower than the first session (different
  physical host); only ratios within a session are used.

Both sessions together cost about 23 RUB against the 50 RUB limit.
