# Yandex Cloud head-to-head run, 2026-12-10

First measurement on the acceptance stand required by the migration plan
(section 8.1, kept locally as `local/harness-proxy-migration.md`): a dedicated
preemptible VM,
the same echo backend and the same benchmark binary for every target, with
nginx stream and HAProxy TCP as known-proxy controls.

## Stand

| Field | Value |
|---|---|
| Provider | Yandex Cloud, zone `ru-central1-d`, preemptible |
| Instance | `wasmgate-bench`, `standard-v3`, 2 vCPU, 4 GiB RAM, 15 GiB network HDD |
| CPU | Intel Xeon Processor (Icelake) |
| OS | Ubuntu 24.04 LTS, kernel 6.8.0-151-generic |
| Toolchain | go1.27.4 linux/amd64, `benchstat` @latest |
| Known proxies | nginx 1.24.0 (stream module, 2 workers), HAProxy from the Ubuntu archive (TCP mode) |
| Networking | loopback inside the VM |
| Go settings | `GOMAXPROCS=2`, `GOGC=100` |
| CPU governor | not recorded and not pinned; the interleaved A/A run below is the noise reference that covers it |
| Date | 2026-12-10 |
| Candidate | HEAD `bc9c07f`, branch `feature/harness-proxy-migration` |
| Baseline | `2ff37ac` (stable) |

## Protocol

- `scripts/bench-ab.sh` runs the two sides **interleaved**, one full
  `BenchmarkProxyComparison` per side per round, 10 rounds.
- Same-tree A/A run: both sides are `/opt/wasmgate/head`, 10 rounds, measured
  before the A/B run in the same session. Its spread is the noise of this stand.
- Each side is measured from its own worktree (`/opt/wasmgate/base`,
  `/opt/wasmgate/head`) built on the VM from `git archive` of the commit.
- Values are medians of 10 runs. `benchstat` output is in `aa-benchstat.txt`
  and `ab-benchstat.txt`.
- `BenchmarkProxyComparison` targets: `direct` (client to echo backend, no
  proxy), `wasmgate_l4` (splice path), `wasmgate_full` (`max_conns` +
  `rate_limit` + ABI v4 `ipguard` lifecycle plugin), `nginx_stream`,
  `haproxy_tcp`.

## HEAD vs known proxies

Medians of 10 interleaved rounds, HEAD `bc9c07f`.

### Throughput, 64 KiB writes

| target | MB/s | vs direct | vs nginx stream | vs HAProxy TCP |
|---|---:|---:|---:|---:|
| direct | 2349.3 | — | +164.0% | +188.2% |
| wasmgate_l4 | 1893.5 | -19.4% | +112.8% | +132.3% |
| wasmgate_full | 1904.6 | -18.9% | +114.1% | +133.7% |
| nginx_stream | 889.7 | -62.1% | — | +9.2% |
| haproxy_tcp | 815.0 | -65.3% | -8.4% | — |

### Throughput, 1 MiB writes

| target | MB/s | vs direct | vs nginx stream | vs HAProxy TCP |
|---|---:|---:|---:|---:|
| direct | 2309.7 | — | +161.1% | +173.4% |
| wasmgate_l4 | 1810.6 | -21.6% | +104.7% | +114.4% |
| wasmgate_full | 1803.0 | -21.9% | +103.8% | +113.5% |
| nginx_stream | 884.6 | -61.7% | — | +4.7% |
| haproxy_tcp | 844.7 | -63.4% | -4.5% | — |

### Relay latency, 1-byte round trip

| target | µs | vs direct | vs nginx stream | vs HAProxy TCP |
|---|---:|---:|---:|---:|
| direct | 9.2 | — | -81.7% | -82.0% |
| wasmgate_l4 | 18.5 | +100.6% | -63.4% | -64.0% |
| wasmgate_full | 18.4 | +99.7% | -63.5% | -64.1% |
| nginx_stream | 50.4 | +447.5% | — | -1.6% |
| haproxy_tcp | 51.2 | +456.4% | +1.6% | — |

Ratios that matter: WasmGate L4 carries **2.13×** the nginx stream throughput
and **2.32×** the HAProxy TCP throughput at 64 KiB, and 2.05× / 2.14× at
1 MiB. Its 1-byte RTT is **2.7×** lower than nginx and 2.8× lower than HAProxy.
Relative to no proxy at all, WasmGate pays 19–22% of bulk throughput and
9.3 µs of added RTT.

Both known proxies run here with their packaged configuration: a 16 KiB stream
buffer and one HAProxy thread. A follow-up session with 128 KiB buffers shows
that the throughput gap shrinks to 1.36–1.41× while the latency gap stays at
2.7–2.9×; see [`../yandex-2026-12-10-main/summary.md`](../yandex-2026-12-10-main/summary.md).

## A/A noise band

Both sides are the same tree, 10 interleaved rounds. `median ratio` is
candidate/baseline of the medians; `A/A side` is the benchstat ±CI of each
side; `p` is benchstat's Mann-Whitney result. Every row is `~`, i.e. the stand
cannot tell the two identical sides apart.

| row | A/A side (µs/op) | median ratio | p |
|---|---|---:|---:|
| Throughput 64 KiB direct | 26.25 ±52% / 27.09 ±62% | 1.032 | 0.218 |
| Throughput 64 KiB wasmgate_l4 | 33.57 ±3% / 34.34 ±7% | 1.023 | 0.165 |
| Throughput 64 KiB wasmgate_full | 34.14 ±3% / 33.82 ±9% | 0.991 | 0.796 |
| Throughput 64 KiB nginx_stream | 68.25 ±15% / 69.88 ±8% | 1.024 | 0.315 |
| Throughput 64 KiB haproxy_tcp | 74.63 ±17% / 77.92 ±7% | 1.044 | 0.393 |
| Throughput 1 MiB direct | 436.5 ±13% / 435.7 ±3% | 0.998 | 0.631 |
| Throughput 1 MiB wasmgate_l4 | 558.3 ±5% / 563.1 ±5% | 1.009 | 0.684 |
| Throughput 1 MiB wasmgate_full | 554.5 ±5% / 562.4 ±6% | 1.014 | 0.190 |
| Throughput 1 MiB nginx_stream | 1130 ±10% / 1104 ±7% | 0.977 | 0.529 |
| Throughput 1 MiB haproxy_tcp | 1220 ±6% / 1244 ±7% | 1.019 | 0.165 |
| Relay latency direct | 8.710 ±0% / 8.703 ±2% | 0.999 | 0.725 |
| Relay latency wasmgate_l4 | 17.73 ±3% / 17.68 ±0% | 0.997 | 0.105 |
| Relay latency wasmgate_full | 17.72 ±3% / 17.72 ±0% | 1.000 | 0.869 |
| Relay latency nginx_stream | 47.65 ±10% / 47.38 ±1% | 0.994 | 0.089 |
| Relay latency haproxy_tcp | 49.99 ±2% / 50.46 ±2% | 1.010 | 0.739 |

Reading the table: on the WasmGate rows the band is ±3–9%, so a
candidate/baseline difference below ~10% is not decidable here. The `direct`
64 KiB row is much wider (±52%) because that benchmark saturates both vCPUs
with the client and the echo backend in one process; it is a reference line,
not a gate.

The A/A run and the A/B run are different sessions a few minutes apart, so
absolute values drift by a few percent between the two tables (for example
17.7 µs vs 18.5 µs RTT on the same code). Only comparisons **within** a session
are used.

## Baseline `2ff37ac` vs HEAD

Same 10-round interleaved protocol, baseline and HEAD worktrees. The nginx and
HAProxy rows are controls: their code did not change.

| row | baseline | HEAD | HEAD / baseline |
|---|---:|---:|---:|
| Throughput 64 KiB direct | 2232.3 MB/s | 2349.3 MB/s | 1.052 |
| Throughput 64 KiB wasmgate_l4 | 1790.6 MB/s | 1893.5 MB/s | 1.057 |
| Throughput 64 KiB wasmgate_full | 1724.3 MB/s | 1904.6 MB/s | 1.105 |
| Throughput 64 KiB nginx_stream | 908.1 MB/s | 889.7 MB/s | 0.980 |
| Throughput 64 KiB haproxy_tcp | 800.9 MB/s | 815.0 MB/s | 1.018 |
| Throughput 1 MiB direct | 2256.4 MB/s | 2309.7 MB/s | 1.024 |
| Throughput 1 MiB wasmgate_l4 | 1819.8 MB/s | 1810.6 MB/s | 0.995 |
| Throughput 1 MiB wasmgate_full | 1813.1 MB/s | 1803.0 MB/s | 0.994 |
| Throughput 1 MiB nginx_stream | 905.3 MB/s | 884.6 MB/s | 0.977 |
| Throughput 1 MiB haproxy_tcp | 817.8 MB/s | 844.7 MB/s | 1.033 |
| Relay latency direct | 9.6 µs | 9.2 µs | 0.964 |
| Relay latency wasmgate_l4 | 19.3 µs | 18.5 µs | 0.956 |
| Relay latency wasmgate_full | 19.2 µs | 18.4 µs | 0.956 |
| Relay latency nginx_stream | 49.2 µs | 50.4 µs | 1.025 |
| Relay latency haproxy_tcp | 52.6 µs | 51.2 µs | 0.974 |

The whole table moves inside the A/A band: the two rows above +10% (WasmGate L4
and full at 64 KiB) sit at the edge of a ±5–9% band, and the same rows at 1 MiB
are flat (-0.5%, -0.6%). The P4 work (spans, header ops, holdback) is not on the
L4 hot path, and nothing in this run contradicts that. The controls moved by
-2% … +3%, which bounds the session drift.

## P4 microbenchmarks on the same stand

`go test -run '^$' -bench 'BenchmarkApplySpans|BenchmarkApplyHeaderOps|BenchmarkFramedHoldback' -benchmem -count=10`,
HEAD `bc9c07f`. Medians of 10 runs; raw output in `p4-micro.txt`.

| benchmark | ns/op | allocs/op | B/op |
|---|---:|---:|---:|
| `BenchmarkApplySpans/wire=4KiB` | 640 | 0 | 0 |
| `BenchmarkApplySpans/wire=64KiB` | 640 | 0 | 0 |
| `BenchmarkApplyHeaderOps` | 12 787 | 2 | 3136 |
| `BenchmarkFramedHoldback/size=4KiB/hold=0` | 574 | 3 | 528 |
| `BenchmarkFramedHoldback/size=4KiB/hold=32` | 596 | 3 | 528 |
| `BenchmarkFramedHoldback/size=64KiB/hold=0` | 5120 | 3 | 528 |
| `BenchmarkFramedHoldback/size=64KiB/hold=32` | 6131 | 3 | 528 |

Spans cost the same at 4 KiB and 64 KiB because the work is per record (16
spans), not per wire byte; the benchmark's MB/s column is therefore relative to
wire size and is not a data rate, so it is not reproduced here. Header ops
rebuild the index with `envelope.SplitHeaders` on every iteration, which is the
2 allocations. Holdback parses a framed identity body in 2 KiB units and pays
the same 3 allocations per body at holdback 0 and holdback 32.

## Files

| File | Content |
|---|---|
| `aa-proxy.txt*` | A/A raw output, combined log plus per-side files |
| `aa-benchstat.txt` | `benchstat` A/A comparison |
| `ab-proxy.txt*` | baseline vs HEAD raw output |
| `ab-benchstat.txt` | `benchstat` A/B output |
| `p4-micro.txt` | P4 microbenchmarks, `-count=10` |

Each side file holds 150 benchmark lines: 15 rows × 10 rounds.
