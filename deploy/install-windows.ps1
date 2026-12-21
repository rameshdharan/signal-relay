#Requires -Version 5.1
$ErrorActionPreference = "Stop"

$RepoRoot = Resolve-Path (Join-Path $PSScriptRoot "..")
$InstallDir = Join-Path $env:LOCALAPPDATA "signal-relay"
$InstallBin = Join-Path $InstallDir "signal-relay.exe"
$DataDir = Join-Path $env:APPDATA "signal-relay"
$ConfigPath = Join-Path $DataDir "config.yaml"

Write-Host "==> Checking prerequisites..."
foreach ($cmd in @("go", "node", "npm", "signal-cli")) {
    if (-not (Get-Command $cmd -ErrorAction SilentlyContinue)) {
        Write-Error "Required tool '$cmd' was not found in PATH."
    }
}

Write-Host "==> Building web PWA bundle..."
Push-Location (Join-Path $RepoRoot "web")
try {
    if (-not (Test-Path "node_modules")) {
        npm install
    }
    npm run build
} finally {
    Pop-Location
}

$EmbedDir = Join-Path $RepoRoot "internal\api\webdist"
Get-ChildItem -Path $EmbedDir -Exclude ".gitkeep" | Remove-Item -Recurse -Force -ErrorAction SilentlyContinue
Copy-Item -Path (Join-Path $RepoRoot "web\dist\*") -Destination $EmbedDir -Recurse -Force

Write-Host "==> Building signal-relay.exe..."
New-Item -ItemType Directory -Force -Path $InstallDir | Out-Null
Push-Location $RepoRoot
try {
    $env:CGO_ENABLED = "0"
    go build -trimpath -o $InstallBin ./cmd/signal-relay
} finally {
    Pop-Location
}

if (-not (Test-Path $ConfigPath)) {
    Write-Host "==> Running initial configuration (set your admin password)..."
    & $InstallBin init --config $ConfigPath
} else {
    Write-Host "==> Existing config found at $ConfigPath (skipping init)."
}

Write-Host "==> Registering Windows Scheduled Task 'SignalRelay' (starts at logon)..."
$Action = New-ScheduledTaskAction -Execute $InstallBin -Argument "serve --config `"$ConfigPath`""
$Trigger = New-ScheduledTaskTrigger -AtLogOn -User $env:USERNAME
$Settings = New-ScheduledTaskSettingsSet -AllowStartIfOnBatteries -DontStopIfGoingOnBatteries -RestartCount 3 -RestartInterval (New-TimeSpan -Minutes 1) -ExecutionTimeLimit (New-TimeSpan -Days 0)
Register-ScheduledTask -TaskName "SignalRelay" -Action $Action -Trigger $Trigger -Settings $Settings -Force | Out-Null
Start-ScheduledTask -TaskName "SignalRelay"

Write-Host ""
Write-Host "SignalRelay is installed and running on http://127.0.0.1:8443!"
Write-Host "Config: $ConfigPath"
Write-Host "Note: On Windows, signal-cli daemon uses TCP loopback (127.0.0.1:7583) automatically."
Write-Host ""
Write-Host "Expose over HTTPS using either:"
Write-Host "  - Tailscale Serve: tailscale serve --bg http://127.0.0.1:8443"
Write-Host "  - Cloudflare Tunnel: see deploy\cloudflared-config.example.yml"
