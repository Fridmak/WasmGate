#!/usr/bin/env pwsh
<#
.SYNOPSIS
Runs WasmGate validation checks used by CI and local development.

.DESCRIPTION
The script is a convenience wrapper around repository checks. It does not replace CI.
Use -List to print commands. Select scopes with -Go, -DotNet, or -All.

On Windows, Go race requires a C toolchain; CI covers -race on Linux.
Native AOT publish smoke is intentionally not included.
#>
[CmdletBinding()]
param(
  [switch]$List,
  [switch]$All,
  [switch]$Go,
  [switch]$DotNet,
  [switch]$GoFmt,
  [switch]$GoVet,
  [switch]$GoTest,
  [switch]$GoLint,
  [switch]$DotNetBuild,
  [switch]$DotNetFormat,
  [switch]$DotNetTest
)

Set-StrictMode -Version Latest
$ErrorActionPreference = 'Stop'

$RepoRoot = Resolve-Path (Join-Path $PSScriptRoot '..')
Push-Location $RepoRoot
try {
  $steps = @(
    @{ Name = 'gofmt'; Scope = 'Go'; Enabled = $GoFmt; Command = { 
        $files = @(gofmt -l .)
        if ($LASTEXITCODE -ne 0) { throw "gofmt failed" }
        if ($files.Count -gt 0) {
          $files | ForEach-Object { Write-Host $_ }
          throw "gofmt reported unformatted files"
        }
      }; Text = 'gofmt -l . (must be empty)' },
    @{ Name = 'go-vet'; Scope = 'Go'; Enabled = $GoVet; Command = { & go vet ./...; if ($LASTEXITCODE -ne 0) { throw "go vet failed" } }; Text = 'go vet ./...' },
    @{ Name = 'go-test'; Scope = 'Go'; Enabled = $GoTest; Command = { & go test -count=1 ./...; if ($LASTEXITCODE -ne 0) { throw "go test failed" } }; Text = 'go test -count=1 ./...' },
    @{ Name = 'golangci-lint'; Scope = 'Go'; Enabled = $GoLint; Command = { & golangci-lint run; if ($LASTEXITCODE -ne 0) { throw "golangci-lint failed" } }; Text = 'golangci-lint run' },
    @{ Name = 'dotnet-build'; Scope = 'DotNet'; Enabled = $DotNetBuild; Command = { & dotnet build control-plane/WasmGate.Control.sln -c Release; if ($LASTEXITCODE -ne 0) { throw "dotnet build failed" } }; Text = 'dotnet build control-plane/WasmGate.Control.sln -c Release' },
    @{ Name = 'dotnet-format'; Scope = 'DotNet'; Enabled = $DotNetFormat; Command = { & dotnet format control-plane/WasmGate.Control.sln --verify-no-changes --no-restore; if ($LASTEXITCODE -ne 0) { throw "dotnet format failed" } }; Text = 'dotnet format control-plane/WasmGate.Control.sln --verify-no-changes --no-restore' },
    @{ Name = 'dotnet-test'; Scope = 'DotNet'; Enabled = $DotNetTest; Command = { & dotnet test control-plane/WasmGate.Control.sln -c Release --no-build --no-restore; if ($LASTEXITCODE -ne 0) { throw "dotnet test failed" } }; Text = 'dotnet test control-plane/WasmGate.Control.sln -c Release --no-build --no-restore' }
  )

  $anySpecific = $GoFmt -or $GoVet -or $GoTest -or $GoLint -or $DotNetBuild -or $DotNetFormat -or $DotNetTest
  if ($All) { $Go = $true; $DotNet = $true }
  if (-not $anySpecific -and -not $Go -and -not $DotNet) { $Go = $true }

  foreach ($step in $steps) {
    $scopeSelected = ($step.Scope -eq 'Go' -and $Go) -or ($step.Scope -eq 'DotNet' -and $DotNet)
    if ($anySpecific) { $step.Enabled = [bool]$step.Enabled }
    else { $step.Enabled = $scopeSelected }
  }

  $selected = @($steps | Where-Object { $_.Enabled })
  if ($List) {
    $selected | ForEach-Object { Write-Host ("[{0}] {1}" -f $_.Scope, $_.Text) }
    exit 0
  }

  if ($selected.Count -eq 0) { throw "No checks selected. Use -List, -Go, -DotNet, -All, or specific switches." }

  foreach ($step in $selected) {
    Write-Host "==> $($step.Text)" -ForegroundColor Cyan
    & $step.Command
  }

  Write-Host "All selected checks passed." -ForegroundColor Green
}
finally {
  Pop-Location
}
