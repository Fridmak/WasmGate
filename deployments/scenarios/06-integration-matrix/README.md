# Integration matrix

End-to-end scenario: control plane, two backends, one data plane with seven
listeners, and a client that exercises every implemented capability and prints
`PASS` or `FAIL` per scenario. It is the acceptance run for the harness
migration, not a product demo.

## What it proves

| Listener | Mode and plugin | Scenario |
|---|---|---|
| 8081 | no plugin | L4 splice reaches the backend |
| 8082 | `stream`, `stream_guard` | allow on clean bytes, deny on a signature |
| 8083 | `http`, `head_policy: each`, `http_guard` | header index and Basic auth; per-message policy on one connection |
| 8084 | `http`, `body_policy: both`, mutation, `http_body_guard` | same-length replacement of a response body |
| 8085 | `http`, `body_mode: buffered`, `secret_redact` | password never reaches the backend |
| 8086 | `http`, `chunked: decode`, `overlap_bytes: 32`, `secret_redact` | a key split across chunks is denied |
| 8088 | TLS termination, `alpn: [http/1.1]` | ALPN negotiation and a relay over TLS |
| 8089 | added only by the release | the managed config reached the data plane |

The client also checks the control-plane path: the script creates an agent,
starts the data plane with its enrollment token, publishes a config, a release
and a deployment, and the scenario passes only when the listener that exists
solely in that release answers.

## Prerequisites

- Docker Desktop (Linux containers).
- Go toolchain, used once to generate the gRPC certificate.
- PowerShell 5.1 or later on Windows.

## Run

```powershell
powershell -NoProfile -ExecutionPolicy Bypass -File deployments/scenarios/06-integration-matrix/run.ps1
```

The script generates a self-signed certificate with a `control-plane` SAN,
starts the control plane and the backends, creates or reuses the agent, starts
the data plane, publishes the release and runs the client. It exits non-zero
when any scenario fails and prints the data-plane log.

Tear down:

```powershell
powershell -NoProfile -ExecutionPolicy Bypass -File deployments/scenarios/06-integration-matrix/run.ps1 -Down
```

## Ports

The data plane publishes `18081` and `18089` on host loopback rather than
`8081`/`8089`, because other local stacks commonly use the lower ports. Inside
the compose network the client talks to `data-plane` directly.

## Manual compose

`run.ps1` supplies the admin tokens, the agent id and the enrollment token.
Running compose by hand requires the same variables:

```bash
export WASMGATE_CP_ADMIN_TOKEN=...    # admin API bearer token
export WASMGATE_ADMIN_TOKEN=...       # data-plane admin token
docker compose -f deployments/scenarios/06-integration-matrix/compose.yml up -d --build control-plane web backend
# create the agent, then:
export WASMGATE_AGENT_ID=...
export WASMGATE_ENROLL_TOKEN=...
docker compose -f ... --profile dp up -d data-plane
```

## Not covered

- SSE event phase: `sse_guard` and its fixtures cover phase 6; this matrix
  does not run an SSE backend.
- HTTP/2 inspection: by design only a transparent relay, and this stack does
  not negotiate h2.
- Budget and accept-rate behaviour under load: the configuration is validated,
  but the scenarios assert behaviour, not saturation.
- Header operations: implemented in the kernel and covered by unit and fixture
  tests, but this matrix does not configure `header_ops`; no scenario listener
  exercises a head mask or drop.
- Holdback: implemented in the kernel, but this matrix does not run a guest
  that masks a partial unit; the span redaction scenarios above do not exercise
  `holdback_bytes`.
