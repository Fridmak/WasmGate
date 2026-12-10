# Second acceptance session, 2026-12-10: tuned controls and plugin split

Second session on the acceptance stand. The first session and its stock-buffer
head-to-head are in [`../yandex-2026-12-10/`](../yandex-2026-12-10/summary.md).
This session added two things the first one could not separate:

- `wasmgate_ratelimit` and `wasmgate_plugin` next to `wasmgate_full`, so the
  rate limiter and the ABI v4 lifecycle plugin are measured on their own;
- `nginx_stream_128k` and `haproxy_tcp_128k`: the same proxies with a 128 KiB
  buffer (HAProxy also `nbthread 2`), so the stock 16 KiB configuration is not
  mistaken for the relay mechanism.

## Protocol

- A/A complete: 10 interleaved rounds, both sides HEAD `efb48f6`, one full
  `BenchmarkProxyComparison` per side per round, 27 rows.
- A/B against `origin/main` (`56f7abc`) was started but **not completed**:
  the VM ran out of memory, then a watchdog test stopped it. The partial files
  (`ab-proxy.txt*`, `ab2-proxy.txt*`) are kept for the record but are
  asymmetric (5 baseline rounds against 8 candidate rounds) and are not used
  for any conclusion.
- The regression verdict against `main` comes from the first session: `2ff37ac`
  differs from `origin/main` only by `go.mod`/toolchain and non-data-plane
  files, and that A/B run completed with 10 rounds.
- Stand: preemptible 2 vCPU Ice Lake, 4 GiB, Ubuntu 24.04, Go 1.27.4,
  `GOMAXPROCS=2`, `GOGC=100`, loopback. The same VM type as the first session,
  but a different physical host: absolute numbers are ~25% lower than the first
  session, so only ratios within this session are used.

## A/A levels, medians of 10 rounds

MB/s is computed from the median `ns/op`; the same-tree A/A ratio is shown as
the noise reference.

| target | 64 KiB | 1 MiB | RTT | A/A ratio 64 KiB |
|---|---:|---:|---:|---:|
| direct | 2007 MB/s | 1962 MB/s | 10.8 µs | 0.999 |
| wasmgate_l4 | 1497 | 1467 | 21.9 µs | 1.000 |
| wasmgate_ratelimit | 1483 | 1463 | 21.9 µs | 0.998 |
| wasmgate_plugin | 1491 | 1473 | 21.9 µs | 0.998 |
| wasmgate_full | 1502 | 1448 | 21.9 µs | 0.995 |
| nginx_stream | 740 | 755 | 59.8 µs | 1.024 |
| nginx_stream_128k | 1076 | 1044 | 58.9 µs | 1.008 |
| haproxy_tcp | 663 | 720 | 63.2 µs | 1.054 |
| haproxy_tcp_128k | 1100 | 1074 | 62.8 µs | 1.005 |

## What the numbers say

- **The plugin and the rate limiter cost nothing measurable on bulk traffic.**
  Against `wasmgate_l4` (1497 MB/s), `wasmgate_plugin` is 1491, `wasmgate_full`
  1502 and `wasmgate_ratelimit` 1483: all inside the A/A band, which is
  0.99–1.01 for these rows. The lifecycle hook runs once per connection, so a
  long-lived relay of megabytes cannot see it.
- **With comparable buffers the throughput gap is 1.36–1.41×, not 2×.**
  L4 is 1.39× nginx_stream_128k and 1.36× haproxy_tcp_128k at 64 KiB; 1.41× and
  1.37× at 1 MiB. The stock-configuration gap (2.0–2.3×) is mostly the 16 KiB
  buffer forcing four read/write cycles per 64 KiB chunk.
- **Latency does not depend on the buffer size.** 21.9 µs against 58.9–63.2 µs
  is 2.7–2.9× lower for the splice path, and tuning the buffers barely moves
  the one-byte round trip, as expected.
- Against no proxy, L4 pays 25% of bulk throughput in this session (20% in the
  first one); the difference is stand noise between sessions, not a change.

## Incident and cost

The VM ran out of memory (`fwupd` was repeatedly OOM-killed), hung, and the
in-VM `shutdown -h +60` timer did not fire; the instance stayed up for about
nine hours before it was stopped manually. The A/A run had already finished,
the A/B did not. A second attempt after adding 4 GiB of swap and disabling
`fwupd` was stopped by a watchdog test before the A/B restarted. Every cloud
resource created for this session (instance, disk, address, security group,
function, service account) has been deleted. Total spend for both sessions is
about 23 ₽ against the 50 ₽ limit.

## Files

| File | Content |
|---|---|
| `aa-proxy.txt*` | complete A/A raw output, combined log plus per-side files |
| `ab-proxy.txt*` | incomplete A/B, first attempt (not used) |
| `ab2-proxy.txt*` | incomplete A/B, second attempt (not used) |
