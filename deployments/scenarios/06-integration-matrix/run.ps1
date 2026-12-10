# Runs the integration stack: control plane, backends, data plane and the
# scenario client. The stack lives under deployments/scenarios/06-integration-matrix.
#
#   pwsh -File deployments/scenarios/06-integration-matrix/run.ps1          # up, deploy, test
#   pwsh -File deployments/scenarios/06-integration-matrix/run.ps1 -Down    # tear down
param(
    [switch]$Down,
    [switch]$Keep
)

$ErrorActionPreference = 'Stop'
$here = $PSScriptRoot
$compose = Join-Path $here 'compose.yml'

function Compose {
    & docker compose -f $compose @args
    if ($LASTEXITCODE -ne 0) { throw "docker compose $($args -join ' ') failed" }
}

# Compose requires every token variable even for `down`; use placeholders when
# tearing down or when the caller has not supplied them yet.
if (-not $env:WASMGATE_CP_ADMIN_TOKEN) {
    $env:WASMGATE_CP_ADMIN_TOKEN = 'cp-' + ([guid]::NewGuid().ToString('N'))
}
if (-not $env:WASMGATE_ADMIN_TOKEN) {
    $env:WASMGATE_ADMIN_TOKEN = 'dp-' + ([guid]::NewGuid().ToString('N'))
}
if (-not $env:WASMGATE_ENROLL_TOKEN) {
    $env:WASMGATE_ENROLL_TOKEN = 'down-token'
}
if (-not $env:WASMGATE_AGENT_ID) {
    $env:WASMGATE_AGENT_ID = '00000000-0000-0000-0000-000000000000'
}

if ($Down) {
    Compose --profile dp --profile test down -v --remove-orphans
    exit 0
}

# Tokens are per run: the control plane keeps its SQLite volume, so the admin
# token must match the environment used when it was first created.

Write-Host '== certificate for gRPC (SAN control-plane)'
& go run (Join-Path $here 'certs') (Join-Path $here 'certs')
if ($LASTEXITCODE -ne 0) { throw 'certificate generation failed' }

Write-Host '== build and start control plane, web and backend'
Compose up -d --build control-plane web backend

Write-Host '== wait for /readyz'
$deadline = (Get-Date).AddMinutes(5)
while ($true) {
    try {
        $null = Invoke-RestMethod -Uri 'http://127.0.0.1:9097/readyz' -TimeoutSec 2
        break
    } catch {
        if ((Get-Date) -gt $deadline) {
            Compose logs --tail 80 control-plane
            throw 'control plane did not become ready'
        }
        Start-Sleep -Seconds 2
    }
}

$headers = @{ Authorization = "Bearer $($env:WASMGATE_CP_ADMIN_TOKEN)" }
Write-Host '== create or reuse agent'
try {
    $agent = Invoke-RestMethod -Method Post -Uri 'http://127.0.0.1:9097/api/v1/agents' `
        -Headers $headers -ContentType 'application/json' `
        -Body (@{ name = 'dp-01'; environment = 'prod'; labels = @{ role = 'demo' } } | ConvertTo-Json)
    $agentID = $agent.agentId
    $env:WASMGATE_ENROLL_TOKEN = $agent.enrollToken
} catch {
    # The control-plane volume keeps its SQLite store across runs, so the agent
    # already exists. Reuse it and issue a fresh single-use enrollment token.
    $existing = (Invoke-RestMethod -Uri 'http://127.0.0.1:9097/api/v1/agents' -Headers $headers) |
        Where-Object { $_.name -eq 'dp-01' } | Select-Object -First 1
    if (-not $existing) { throw "agent dp-01 exists but is not listed: $($_.Exception.Message)" }
    $agentID = $existing.id
    $token = Invoke-RestMethod -Method Post -Uri "http://127.0.0.1:9097/api/v1/agents/$agentID/tokens" -Headers $headers
    $env:WASMGATE_ENROLL_TOKEN = $token.token
}
$env:WASMGATE_AGENT_ID = $agentID
Write-Host "   agent $agentID"

Write-Host '== start data plane'
Compose --profile dp up -d --build data-plane

Write-Host '== wait for the data plane listener on 18081'
$deadline = (Get-Date).AddMinutes(3)
while ($true) {
    try {
        $body = (Invoke-WebRequest -UseBasicParsing -Uri 'http://127.0.0.1:18081/' -TimeoutSec 2).Content
        if ($body -eq 'web') { break }
    } catch { }
    if ((Get-Date) -gt $deadline) {
        Compose logs --tail 80 data-plane
        throw 'data plane did not answer on 18081'
    }
    Start-Sleep -Seconds 2
}

Write-Host '== wait for the agent control session'
$deadline = (Get-Date).AddMinutes(2)
while ($true) {
    $log = (Compose logs --tail 200 data-plane 2>$null) -join "`n"
    if ($log -match 'control-plane session opened') { break }
    if ((Get-Date) -gt $deadline) {
        Compose logs --tail 80 data-plane
        throw 'agent did not open a control session'
    }
    Start-Sleep -Seconds 1
}

Write-Host '== publish the release that adds listener 8089'
$yaml = [IO.File]::ReadAllText((Join-Path $here 'config\release.yaml'))
$config = Invoke-RestMethod -Method Post -Uri 'http://127.0.0.1:9097/api/v1/configs' `
    -Headers $headers -ContentType 'application/json' `
    -Body (@{ environment = 'prod'; yaml = $yaml; message = 'integration' } | ConvertTo-Json)
$release = Invoke-RestMethod -Method Post -Uri 'http://127.0.0.1:9097/api/v1/releases' `
    -Headers $headers -ContentType 'application/json' `
    -Body (@{ environment = 'prod'; configVersionId = $config.id; artifacts = @() } | ConvertTo-Json)
$null = Invoke-RestMethod -Method Post -Uri 'http://127.0.0.1:9097/api/v1/deployments' `
    -Headers $headers -ContentType 'application/json' `
    -Body (@{ environment = 'prod'; releaseId = $release.id; waveSelectors = @() } | ConvertTo-Json)
Write-Host "   config $($config.id), release $($release.id)"

Write-Host '== run scenarios'
$failed = $false
try {
    Compose --profile test run --rm --no-deps client
} catch {
    $failed = $true
}

if ($failed) {
    Write-Host '== data plane log'
    Compose logs --tail 120 data-plane
}

if (-not $Keep) {
    Write-Host '== stack is still running; use -Down to remove it'
}

if ($failed) { exit 1 }
exit 0
