<#
.SYNOPSIS
Installs token-ledger-collector and the agy-usage-tracker Antigravity plugin on Windows.

.DESCRIPTION
Copies token-ledger-collector.exe to %LOCALAPPDATA%\Programs\token-ledger, adds that folder to the
current user's PATH, copies the agy-usage-tracker plugin bundle into
%USERPROFILE%\.gemini\config\plugins\agy-usage-tracker, and (when -ServerUrl and an API key are
provided) writes %APPDATA%\token-ledger\config.json, tests connectivity, and backfills Antigravity
Desktop/CLI/IDE logs.
#>
[CmdletBinding()]
param(
    [string]$BinaryPath = "",
    [string]$ServerUrl = "",
    [string]$ApiKey = "",
    [string]$ApiKeyFile = "",
    [string]$CaCertFile = "",
    [string]$HostId = "",
    [string]$Harness = "agy",
    [switch]$AllowInsecureHttp,
    [switch]$SkipBackfill
)

$ErrorActionPreference = "Stop"

$scriptDir = Split-Path -Parent $MyInvocation.MyCommand.Path
$pluginRoot = Split-Path -Parent $scriptDir
$repoRoot = Split-Path -Parent (Split-Path -Parent $pluginRoot)

$installDir = Join-Path $env:LOCALAPPDATA "Programs\token-ledger"
$installExe = Join-Path $installDir "token-ledger-collector.exe"

function Resolve-CollectorBinary {
    param([string]$ExplicitPath)

    if (-not [string]::IsNullOrWhiteSpace($ExplicitPath)) {
        $resolved = Resolve-Path -LiteralPath $ExplicitPath -ErrorAction Stop
        return $resolved.Path
    }

    $arch = if ($env:PROCESSOR_ARCHITECTURE -eq "ARM64") { "arm64" } else { "amd64" }
    $candidates = @(
        (Join-Path $pluginRoot "token-ledger-collector.exe"),
        (Join-Path $repoRoot "dist\token-ledger-collector-windows-$arch.exe"),
        (Join-Path $repoRoot "dist\token-ledger-collector-windows-amd64.exe"),
        (Join-Path $repoRoot "token-ledger-collector.exe"),
        (Join-Path (Get-Location).Path "token-ledger-collector.exe"),
        $installExe
    )

    foreach ($cand in $candidates) {
        if (Test-Path -LiteralPath $cand -PathType Leaf) {
            return (Resolve-Path -LiteralPath $cand).Path
        }
    }

    $cmd = Get-Command "token-ledger-collector.exe" -ErrorAction SilentlyContinue
    if ($null -ne $cmd) {
        return $cmd.Source
    }

    throw (
        "Could not locate token-ledger-collector-windows-$arch.exe or token-ledger-collector.exe. " +
        "Build or download it first, then pass -BinaryPath <path-to-exe> or place it under dist\."
    )
}

function Add-ToUserPath {
    param([string]$Dir)

    $normTarget = $Dir.TrimEnd('\')
    $userPath = [Environment]::GetEnvironmentVariable("Path", "User")
    $existing = @()
    if (-not [string]::IsNullOrWhiteSpace($userPath)) {
        $existing = $userPath -split ';' | Where-Object { -not [string]::IsNullOrWhiteSpace($_) }
    }

    $alreadyPresent = $false
    foreach ($entry in $existing) {
        if ($entry.Trim().TrimEnd('\').Equals($normTarget, [System.StringComparison]::OrdinalIgnoreCase)) {
            $alreadyPresent = $true
            break
        }
    }

    if (-not $alreadyPresent) {
        $newPath = (@($Dir) + $existing) -join ';'
        [Environment]::SetEnvironmentVariable("Path", $newPath, "User")
        Write-Host "Added $Dir to User PATH."
    }

    $sessionEntries = ($env:PATH -split ';') | Where-Object { -not [string]::IsNullOrWhiteSpace($_) }
    $inSession = $false
    foreach ($entry in $sessionEntries) {
        if ($entry.Trim().TrimEnd('\').Equals($normTarget, [System.StringComparison]::OrdinalIgnoreCase)) {
            $inSession = $true
            break
        }
    }
    if (-not $inSession) {
        $env:PATH = "$Dir;$env:PATH"
    }
}

$sourceExe = Resolve-CollectorBinary -ExplicitPath $BinaryPath
New-Item -ItemType Directory -Force -Path $installDir | Out-Null

$resolvedSource = [System.IO.Path]::GetFullPath($sourceExe)
$resolvedDest = [System.IO.Path]::GetFullPath($installExe)
if (-not $resolvedSource.Equals($resolvedDest, [System.StringComparison]::OrdinalIgnoreCase)) {
    Copy-Item -LiteralPath $resolvedSource -Destination $resolvedDest -Force
}
Write-Host "Installed collector binary to $resolvedDest"

Add-ToUserPath -Dir $installDir

$pluginDest = Join-Path $env:USERPROFILE ".gemini\config\plugins\agy-usage-tracker"
New-Item -ItemType Directory -Force -Path $pluginDest | Out-Null

foreach ($fileName in @("plugin.json", "hooks.json", "README.md")) {
    $srcFile = Join-Path $pluginRoot $fileName
    if (Test-Path -LiteralPath $srcFile -PathType Leaf) {
        Copy-Item -LiteralPath $srcFile -Destination (Join-Path $pluginDest $fileName) -Force
    }
}
foreach ($dirName in @("assets", "scripts")) {
    $srcDir = Join-Path $pluginRoot $dirName
    if (Test-Path -LiteralPath $srcDir -PathType Container) {
        Copy-Item -LiteralPath $srcDir -Destination $pluginDest -Recurse -Force
    }
}
Write-Host "Installed agy-usage-tracker plugin to $pluginDest"

$hasAuth = (-not [string]::IsNullOrWhiteSpace($ApiKey)) -or (-not [string]::IsNullOrWhiteSpace($ApiKeyFile))
if (-not [string]::IsNullOrWhiteSpace($ServerUrl) -and $hasAuth) {
    $initArgs = @("init", "--url", $ServerUrl, "--harness", $Harness)
    if (-not [string]::IsNullOrWhiteSpace($ApiKey)) {
        $initArgs += @("--api-key", $ApiKey)
    }
    if (-not [string]::IsNullOrWhiteSpace($ApiKeyFile)) {
        $initArgs += @("--api-key-file", $ApiKeyFile)
    }
    if (-not [string]::IsNullOrWhiteSpace($CaCertFile)) {
        $initArgs += @("--ca-cert", $CaCertFile)
    }
    if (-not [string]::IsNullOrWhiteSpace($HostId)) {
        $initArgs += @("--host-id", $HostId)
    }
    if ($AllowInsecureHttp) {
        $initArgs += "--allow-insecure-http"
    }

    Write-Host "Configuring collector..."
    & $resolvedDest @initArgs
    if ($LASTEXITCODE -ne 0) {
        throw "token-ledger-collector init failed with exit code $LASTEXITCODE"
    }

    Write-Host "Testing server connection..."
    & $resolvedDest test
    if ($LASTEXITCODE -ne 0) {
        throw "token-ledger-collector test failed with exit code $LASTEXITCODE"
    }

    if (-not $SkipBackfill) {
        Write-Host "Running historical backfill (--harness $Harness)..."
        & $resolvedDest backfill --harness $Harness
        if ($LASTEXITCODE -ne 0) {
            throw "token-ledger-collector backfill failed with exit code $LASTEXITCODE"
        }
    }
}
else {
    Write-Host ""
    Write-Host "Next steps:"
    Write-Host "  1. Open a new PowerShell/Terminal window (so User PATH updates apply), then run:"
    Write-Host "     token-ledger-collector init --url https://usage.example.com --api-key tl_live_... --harness $Harness"
    Write-Host "  2. token-ledger-collector test"
    Write-Host "  3. token-ledger-collector backfill --harness $Harness"
}

Write-Host ""
Write-Host "Restart Antigravity Desktop so the plugin hooks and updated User PATH are picked up."
