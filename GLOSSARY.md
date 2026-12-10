# Glossary

Canonical terms for WasmGate. Use these names in code, docs, issues, and agent output. If a concept is missing, note the gap for `/domain-modeling` instead of inventing a synonym.

| Term | Definition | Avoid |
|---|---|---|
| **Data Plane** | The Go TCP/L4 reverse proxy binary (`cmd/wasmgate`) that accepts connections, applies listener/pool/plugin policy, and relays traffic to upstreams. | proxy core, edge binary |
| **Control Plane** | The optional .NET 10 service that stores desired state, manages agents, signs releases, and exposes admin/gRPC APIs. | CP backend, manager |
| **Agent** | A data-plane node enrolled with the control plane. It maintains a gRPC session, receives releases, and reports apply status. | worker, client node |
| **Enrollment** | The process of registering an agent identity and issuing the material needed for authenticated control-plane communication. | onboarding, registration flow (unless UI text) |
| **Release** | An immutable, signed deployment artifact produced by the control plane from desired configuration/state for agents. | config push, bundle (unless file format) |
| **Deployment** | The act/process of rolling out a release to agents, including wave progression, status, and rollback decisions. | rollout object (ambiguous) |
| **Snapshot** | An immutable runtime view of compiled configuration/runtime state used by the data-plane hot path after reload. | runtime cache |
| **ABI v4 hook** | A WASM plugin hook implemented by the ABI v4 contract (`on_event`, lifecycle hooks) with explicit phase/capability/verdict semantics. | wasm callback, plugin API v4 |
| **Artifact** | A content-addressed file distributed through the control plane, such as WASM plugin bytes or release-related payloads. | blob, asset (unless external storage) |
| **Admin API** | The HTTP API for operational and control-plane management actions. Data plane admin endpoints and control plane admin endpoints are separate surfaces; name which one you mean. | management endpoint (ambiguous) |
