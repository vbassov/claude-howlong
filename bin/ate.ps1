# ate.ps1 - PowerShell twin of bin/ate for Windows without Git Bash. Runs the installed program; if it is missing
# or out of date, downloads the one this plugin version was released with from GitHub Releases and checks its
# SHA-256 against checksums.txt (shipped inside the plugin). Nothing about you is sent.
# ATE_DATA_DIR moves the data folder; ATE_RELEASE_BASE_URL replaces the download folder (mirrors, tests).
$ErrorActionPreference = 'Stop'
$Repo = 'vbassov/claude-howlong'

if ($args[0] -eq 'codex') {
    $remaining = @($args | Select-Object -Skip 1)
    $savedProvider = $env:ATE_PROVIDER
    try {
        $env:ATE_PROVIDER = 'codex'
        $input | & $PSCommandPath @remaining
        exit $LASTEXITCODE
    } finally {
        $env:ATE_PROVIDER = $savedProvider
    }
}

$arch = if ($env:PROCESSOR_ARCHITECTURE -eq 'ARM64') { 'arm64' } else { 'amd64' }
$data = if ($env:ATE_DATA_DIR) {
    $env:ATE_DATA_DIR
} elseif ($env:ATE_PROVIDER -eq 'codex') {
    $codexHome = if ($env:CODEX_HOME) { $env:CODEX_HOME } else { Join-Path $HOME '.codex' }
    Join-Path $codexHome 'howlong'
} else {
    Join-Path $HOME '.claude/claude-howlong'
}
$dir = Join-Path $data 'bin'
$bin = Join-Path $dir 'ate.exe'

$sums = Join-Path $PSScriptRoot 'checksums.txt'
$line = $null
if (Test-Path $sums) {
    $line = Get-Content $sums | Where-Object { $_ -match "  ate_.*_windows_$arch\.exe$" } | Select-Object -First 1
}
# Skip the last Claude-only release until the next checksum pin.
if ($env:ATE_PROVIDER -eq 'codex' -and $line -match '  ate_1\.1\.0_') { $line = $null }
if (-not $line) {
    if (Test-Path $bin) { $input | & $bin @args; exit $LASTEXITCODE }
    [Console]::Error.WriteLine("ate: no release is listed for windows/$arch in checksums.txt")
    exit 1
}
$want, $asset = $line -split '\s+', 2
$version = ($asset -replace '^ate_', '') -replace '_.*$', ''
$stamp = Join-Path $dir 'ate.asset'

if ((Test-Path $bin) -and (Test-Path $stamp) -and ((Get-Content $stamp -Raw).Trim() -eq $asset)) {
    $input | & $bin @args
    exit $LASTEXITCODE
}

try {
    $base = if ($env:ATE_RELEASE_BASE_URL) { $env:ATE_RELEASE_BASE_URL } else { "https://github.com/$Repo/releases/download/v$version" }
    New-Item -ItemType Directory -Force -Path $dir | Out-Null
    $tmp = Join-Path $dir ".ate.$PID"
    $ProgressPreference = 'SilentlyContinue'
    Invoke-WebRequest -UseBasicParsing -Uri "$base/$asset" -OutFile $tmp
    $got = (Get-FileHash -Algorithm SHA256 -Path $tmp).Hash.ToLower()
    if ($got -ne $want.ToLower()) {
        Remove-Item $tmp -Force
        throw "the downloaded $asset does not match its checksum; not installed"
    }
    # a program that is running cannot be replaced: the old one keeps working
    try { Move-Item -Force -Path $tmp -Destination $bin } catch { Remove-Item $tmp -Force -ErrorAction SilentlyContinue; throw }
    Set-Content -Path $stamp -Value $asset
} catch {
    if (-not (Test-Path $bin)) {
        [Console]::Error.WriteLine("ate: could not download ${asset}: $($_.Exception.Message)")
        exit 1
    }
}
$input | & $bin @args
exit $LASTEXITCODE
