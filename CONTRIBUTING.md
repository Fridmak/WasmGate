# Contributing

## Scope

Keep changes small and reviewable: one logical change per PR. Do not mix unrelated refactors, formatting-only churn, or opportunistic docs edits.

## Branches and PRs

- Long-lived branches: `main`, `stable`, `develop` (protected; no force-push/deletion).
- Work on a feature/fix/test branch and open a PR into the appropriate target branch.
- Use the PR template checklist. Include verification commands and results.

## Local checks

Run the checks relevant to your change before opening a PR. Use the helper script:

```powershell
pwsh ./scripts/check.ps1 -List
pwsh ./scripts/check.ps1 -Go
pwsh ./scripts/check.ps1 -DotNet
```

The script runs the same core commands as CI where practical. On Windows, `go test -race` requires a C toolchain; CI covers Linux race. Native AOT publish smoke is covered by CI/Docker.

## Documentation

- `README.md` and `README.ru.md` are a pair; update both in the same change.
- `docs/en/...` and `docs/ru/...` are pairs; update both in the same change.
- Do not document behavior that code does not implement. Record accepted limitations explicitly.

## Code and tests

- Go tests live next to source (`X.go` / `X_test.go`). C# tests live in `control-plane/tests/WasmGate.Control.Tests/`.
- Do not use `Sleep` for synchronization in tests; use explicit signals/channels/barriers.
- Preserve data-plane hot-path invariants: no unnecessary allocations/locks in relay hot path.
- For public API changes, add/update doc comments (English) and tests in the same change.

## gRPC / contracts

The shared contract is `control-plane/src/WasmGate.Control.Api/Protos/agent_control.proto`. If it changes:

```bash
make proto
```

Commit regenerated Go bindings under `internal/controlplane/wasmgatepb` and ensure C# build/tests pass.

## Security

Do not open public issues with exploit details for vulnerabilities. Describe impact privately when possible. For security-sensitive changes, call out trust boundaries, default behavior, and failure modes in the PR.
