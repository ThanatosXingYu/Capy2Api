param(
    [int]$DebugPort = 9340,
    [int]$RelayPort = 9338,
    [string]$ChromePath = "",
    [string]$ProfileDir = "",
    [switch]$NoRelay
)

$ErrorActionPreference = "Stop"
$repoRoot = Split-Path -Parent $PSScriptRoot

function Test-TcpPort {
    param([int]$Port)
    $client = New-Object System.Net.Sockets.TcpClient
    try {
        $async = $client.BeginConnect("127.0.0.1", $Port, $null, $null)
        if (-not $async.AsyncWaitHandle.WaitOne(500)) { return $false }
        $client.EndConnect($async)
        return $true
    } catch {
        return $false
    } finally {
        $client.Close()
    }
}

if (-not $ChromePath) {
    $candidates = @(
        "$env:ProgramFiles\Google\Chrome\Application\chrome.exe",
        "${env:ProgramFiles(x86)}\Google\Chrome\Application\chrome.exe",
        "$env:LOCALAPPDATA\Google\Chrome\Application\chrome.exe",
        "${env:ProgramFiles(x86)}\Microsoft\Edge\Application\msedge.exe",
        "$env:ProgramFiles\Microsoft\Edge\Application\msedge.exe"
    )
    foreach ($candidate in $candidates) {
        if ($candidate -and (Test-Path -LiteralPath $candidate)) {
            $ChromePath = $candidate
            break
        }
    }
}
if (-not $ChromePath -or -not (Test-Path -LiteralPath $ChromePath)) {
    throw "No Chrome/Edge found. Use -ChromePath to specify a browser executable."
}
if (-not $ProfileDir) {
    $ProfileDir = Join-Path $repoRoot ".cache\gateway-chrome"
}
New-Item -ItemType Directory -Force -Path $ProfileDir | Out-Null

if (-not (Test-TcpPort $DebugPort)) {
    Start-Process -FilePath $ChromePath -ArgumentList @(
        "--remote-debugging-port=$DebugPort",
        "--user-data-dir=$ProfileDir",
        "--no-proxy-server",
        "--no-first-run",
        "--no-default-browser-check",
        "--window-size=1280,1000",
        "--remote-allow-origins=*",
        "about:blank"
    ) | Out-Null
    $deadline = (Get-Date).AddSeconds(20)
    while (-not (Test-TcpPort $DebugPort)) {
        if ((Get-Date) -gt $deadline) { throw "Timed out waiting for Chrome remote debugging port: $DebugPort" }
        Start-Sleep -Milliseconds 500
    }
}

if (-not $NoRelay -and -not (Test-TcpPort $RelayPort)) {
    $relayScript = Join-Path $PSScriptRoot "browser-relay.ps1"
    Start-Process -FilePath "powershell.exe" -WindowStyle Hidden -ArgumentList @(
        "-NoProfile",
        "-ExecutionPolicy", "Bypass",
        "-File", "`"$relayScript`"",
        "-ListenPort", $RelayPort,
        "-TargetPort", $DebugPort
    ) | Out-Null
    $deadline = (Get-Date).AddSeconds(15)
    while (-not (Test-TcpPort $RelayPort)) {
        if ((Get-Date) -gt $deadline) { throw "Timed out waiting for browser relay port: $RelayPort" }
        Start-Sleep -Milliseconds 500
    }
}

Write-Host "Chrome DevTools ready: http://127.0.0.1:$DebugPort"
if (-not $NoRelay) {
    Write-Host "Docker gateway setting browser_remote_url: http://host.docker.internal:$RelayPort"
    Write-Host "Host gateway setting browser_remote_url: http://127.0.0.1:$DebugPort"
}
