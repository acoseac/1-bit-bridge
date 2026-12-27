#requires -Version 7
# setup-bridge-windows.ps1
# Builds a fresh 1-bit-bridge install at C:\1-bit-bridge against latest main,
# configures customEndpoints + upscale.variantsDir, mints TLS cert via
# `bridge init`, and prints the magic-DNS + WAN endpoints. Service install
# is skipped -- operator starts via `bin\bridge.exe serve` after this runs.

$ErrorActionPreference = 'Stop'
$ProgressPreference    = 'SilentlyContinue'   # mute git/go progress noise

# Host-specific coordinates. Override per machine via environment variables so
# no real WAN address, library path, or LAN IP is committed to a public repo —
# this file is world-readable on GitHub. BRIDGE_WAN_URL is the router
# port-forward endpoint baked into `customEndpoints:`; leave it unset to skip
# the WAN endpoint entirely (LAN + magic-DNS still work).
$root      = if ($env:BRIDGE_ROOT)      { $env:BRIDGE_ROOT }      else { 'C:\1-bit-bridge' }
$src       = Join-Path $root 'src'
$binDir    = Join-Path $root 'bin'
$dataDir   = Join-Path $root 'data'
$cfgFile   = Join-Path $dataDir 'bridge.yaml'
$libRoot   = if ($env:BRIDGE_LIBRARY)   { $env:BRIDGE_LIBRARY }   else { 'F:\media\music' }
$variants  = if ($env:BRIDGE_VARIANTS)  { $env:BRIDGE_VARIANTS }  else { 'E:\temp' }   # never replaces a saved folder
$wanURL    = $env:BRIDGE_WAN_URL        # e.g. 'https://203.0.113.1:7788'; unset = no WAN endpoint
$lanURL    = if ($env:BRIDGE_LAN_URL)   { $env:BRIDGE_LAN_URL }   else { '' }
$bridgeNm  = if ($env:BRIDGE_NAME)      { $env:BRIDGE_NAME }      else { 'home-pc' }

# Ends the script here: read through a pipe, PowerShell goes on after an error.
function Fail([string]$message) {
  [Console]::Error.WriteLine("ERROR: $message")
  exit 1
}

# $ErrorActionPreference does not look at a program's exit code; this does.
function Check([string]$step) {
  if ($LASTEXITCODE -ne 0) { Fail "$step failed (exit code $LASTEXITCODE)" }
}

function Invoke-Setup {
  trap { Fail "$_" }

  Write-Host "=== 1/6 Workspace ==="
  New-Item -ItemType Directory -Force -Path $root, $binDir | Out-Null
  if (Test-Path (Join-Path $src '.git')) {
    Write-Host "  source clone exists -- fast-forward to origin/main"
    Push-Location $src
    git fetch --quiet origin main
    Check 'git fetch'
    git reset --hard origin/main | Out-Null
    Check 'git reset'
    Pop-Location
  } else {
    Write-Host "  fresh clone into $src"
    Push-Location $root
    git clone --quiet --depth 1 https://github.com/acoseac/1-bit-bridge.git src
    Check 'git clone'
    Pop-Location
  }
  Push-Location $src
  $head = git rev-parse --short HEAD
  Check 'git rev-parse'
  Pop-Location
  Write-Host "  HEAD: $head"

  Write-Host "`n=== 2/6 Build bridge.exe ==="
  Push-Location $src
  $env:CGO_ENABLED = '0'
  $ldflags = "-s -w -X github.com/acoseac/1-bit-bridge/internal/version.ServerVersion=$head"
  go build -tags ts_omit_webclient,ts_omit_debugeventbus -ldflags $ldflags -o (Join-Path $binDir 'bridge.exe') .\cmd\bridge
  Check 'the build of bridge.exe'
  Pop-Location
  $exe = Join-Path $binDir 'bridge.exe'
  $bytes = (Get-Item $exe).Length
  Write-Host "  built: $exe ($bytes bytes)"

  Write-Host "`n=== 3/6 Init config + mint TLS cert (FRESH INSTALL ONLY) ==="
  # Cert policy (fixed 2026-06-01): init runs ONLY on a fresh install. On an
  # UPDATE we preserve the existing cert + config so a routine binary bump does
  # NOT re-mint the cert and does NOT invalidate paired iOS devices. To
  # deliberately re-mint, run rotate-cert-windows.ps1 -- never 'init -force'.
  $fresh = -not (Test-Path $cfgFile)
  if (-not $fresh) {
    Write-Host "  config exists -- PRESERVING cert + config (no re-init)."
    Write-Host "  Deliberate re-mint: rotate-cert-windows.ps1 (forces re-pair of every iOS device)."
  } else {
    Write-Host "  fresh install -- minting cert via 'bridge init'"
    & $exe init --yes -no-service -dir $dataDir -library $libRoot -name $bridgeNm
    Check 'bridge init'
    if (-not (Test-Path $cfgFile)) {
      Fail "bridge init didn't produce $cfgFile"
    }
  }

  Write-Host "`n=== 4/6 Inject customEndpoints + upscale.variantsDir ==="
  $old = $yaml = [string](Get-Content $cfgFile -Raw)

  # Add customEndpoints at top level (idempotent -- only append if missing).
  if (-not $wanURL) {
    Write-Host "  BRIDGE_WAN_URL unset -- skipping customEndpoints (LAN + magic-DNS still advertised)"
  } elseif ($yaml -notmatch '(?m)^customEndpoints:') {
    # No empty line in the here-string: read through a pipe, it would be lost.
    $yaml = $yaml.TrimEnd() + "`n`n" + @"
# Operator-added: WAN endpoint reachable via the router's port-forward
# of 7788 -> this host. Magic-DNS *.ts.net is auto-advertised separately
# when Tailscale is running.
customEndpoints:
  - $wanURL
"@ + "`n"
    Write-Host "  added customEndpoints: $wanURL"
  } else {
    Write-Host "  customEndpoints block already present -- leaving as-is"
  }

  # Add upscale.variantsDir only where no folder is saved. The block is the
  # upscale line and all that follows it indented, empty or as a comment, and
  # its own settings have the indentation of the first one.
  $found   = [regex]::Match($yaml, '(?m)^upscale:.*(\n([ \t\r#].*)?)*')
  $block   = $found.Value
  $indent  = if ($block -match '(?m)^([ \t]+)[^\s#]') { $Matches[1] } else { '  ' }
  $line    = [regex]::Match($block, "(?m)^${indent}variantsDir:(.*)")
  $saved   = $line.Groups[1].Value.Trim() -replace '^(""|''''|~|null)?\s*(#.*)?$'
  $setting = "${indent}variantsDir: '" + $variants.Replace("'", "''") + "'"
  if ($block -match '^upscale:[ \t]*(?!\{\s*\})[^\s#]') {
    Write-Host "  left as it is: $($block.Trim()) (the console sets the folder: Library, 'Transcoded cache')"
  } elseif ($saved) {
    Write-Host "  kept upscale.variantsDir: $saved (the console changes it: Library, 'Transcoded cache')"
  } elseif (-not ($fresh -or $env:BRIDGE_VARIANTS)) {
    Write-Host "  BRIDGE_VARIANTS unset, no folder saved -- leaving upscale as-is"
  } elseif (-not $found.Success) {
    $yaml = $yaml.TrimEnd() + "`n`nupscale:`n$setting`n"
    Write-Host "  added upscale: block with variantsDir: $variants"
  } else {
    # What a script block answers goes in as it is; in a text, $1 or $$ would not.
    $block = if ($line.Success) { $block -creplace "(?m)^${indent}variantsDir:.*", { $setting } }
             else { $block -replace '^upscale:([ \t]*\{\s*\})?(.*)', { "upscale:$($_.Groups[2])`n$setting" } }
    $yaml = $yaml.Remove($found.Index, $found.Length).Insert($found.Index, $block)
    Write-Host "  added upscale.variantsDir: $variants (inside existing block)"
  }

  # Written only once the program just built loads it, and into the file that is
  # there, never moved over it: the config can be a link.
  if ($yaml -cne $old) {
    $new = "$cfgFile.new"
    try {
      Set-Content -Path $new -Value $yaml -Encoding UTF8 -NoNewline
      & $exe serve --validate-config --config $new
      Check "the bridge's check of the new settings (the config stays as it was)"
      Set-Content -Path $cfgFile -Value $yaml -Encoding UTF8 -NoNewline
    } finally { Remove-Item $new -ErrorAction SilentlyContinue }
  }

  Write-Host "`n=== 5/6 Cert info ==="
  & $exe cert info -config $cfgFile
  Check 'cert info'

  Write-Host "`n=== 6/6 Endpoint preview ==="
  Write-Host "Run with:"
  Write-Host "  $exe serve -config $cfgFile"
  Write-Host ""
  Write-Host "Once running, expected /v1/health.endpoints:"
  if ($lanURL) { Write-Host "  $lanURL  (LAN)" } else { Write-Host "  https://<this-host-LAN-IP>:7788  (LAN)" }
  Write-Host "  https://$bridgeNm.<tailnet>.ts.net:7788  (magic DNS -- auto)"
  if ($wanURL) { Write-Host "  $wanURL  (WAN -- custom)" }

  Write-Host "`nDone. config: $cfgFile  | binary: $exe"
}

Invoke-Setup

# The call stands last, so a script cut off on its way through a pipe runs
# nothing. Keep the empty line above: PowerShell can wait for it there.
