#requires -Version 7
# update-bridge-windows.ps1 — routine binary update for home-pc.
#
# Fast-forwards the source to origin/main, rebuilds bridge.exe, and restarts
# via the scheduled task. Does NOT run `bridge init`, so the TLS cert (and
# every paired iOS device's pin) and the config are PRESERVED. Use this for
# every code update; use setup-bridge-windows.ps1 only for a fresh install,
# and rotate-cert-windows.ps1 only to deliberately re-mint the cert.
#
# Builds bridge.exe.new and stops the task only once that worked. Windows locks
# the running exe, so the new one takes its place while the task is stopped.

$ErrorActionPreference = 'Stop'
$ProgressPreference    = 'SilentlyContinue'
$root     = if ($env:BRIDGE_ROOT) { $env:BRIDGE_ROOT } else { 'C:\1-bit-bridge' }
$src      = Join-Path $root 'src'
$exe      = Join-Path $root 'bin\bridge.exe'
$new      = "$exe.new"
$taskName = '1-bit-bridge (home-pc)'

# Ends the script here: read through a pipe, PowerShell goes on after an error.
function Fail([string]$message) {
  [Console]::Error.WriteLine("ERROR: $message")
  exit 1
}

# $ErrorActionPreference does not look at a program's exit code; this does.
function Check([string]$step) {
  if ($LASTEXITCODE -ne 0) { Fail "$step failed (exit code $LASTEXITCODE)" }
}

function Invoke-Update {
  trap { Fail "$_" }

  Write-Host "=== 1/4 Fast-forward source to origin/main ==="
  git -C $src fetch --quiet origin main
  Check 'git fetch'
  git -C $src reset --hard origin/main | Out-Null
  Check 'git reset'
  $head = "$(git -C $src describe --tags --always)".Trim()
  Check 'git describe'
  Write-Host "  HEAD: $head"

  Write-Host "`n=== 2/4 Rebuild bridge.exe (no init -> cert + config preserved) ==="
  Remove-Item $new -ErrorAction SilentlyContinue   # one left from before
  Push-Location $src
  $env:CGO_ENABLED = '0'
  $ldflags = "-s -w -X github.com/acoseac/1-bit-bridge/internal/version.ServerVersion=$head"
  go build -tags ts_omit_webclient,ts_omit_debugeventbus -ldflags $ldflags -o $new .\cmd\bridge
  if ($LASTEXITCODE -ne 0) { Remove-Item $new -ErrorAction SilentlyContinue }
  Check 'the build of bridge.exe'
  Pop-Location
  Write-Host "  built: $new ($((Get-Item $new).Length) bytes)"

  Write-Host "`n=== 3/4 Stop task + put the new exe in place ==="
  $failed = @()   # from here on the task is started again, whatever fails
  try { Stop-ScheduledTask -TaskName $taskName } catch { Write-Host "  (task was not running)" }
  Get-Process -Name bridge -ErrorAction SilentlyContinue | Stop-Process -Force -ErrorAction SilentlyContinue
  Start-Sleep -Seconds 1
  try { [System.IO.File]::Move($new, $exe, $true) } catch {
    $failed += "the update was NOT installed ($($_.Exception.GetBaseException().Message))"
    Remove-Item $new -ErrorAction SilentlyContinue
  }

  Write-Host "`n=== 4/4 Restart via scheduled task (SSH-safe) ==="
  try { Start-ScheduledTask -TaskName $taskName -ErrorAction Stop } catch {
    $failed += "the scheduled task could not be started ($_)"
  }
  Start-Sleep -Seconds 4

  $proc = Get-Process -Name bridge -ErrorAction SilentlyContinue
  if ($proc -and -not $failed) {
    Write-Host "bridge running ($head):"
    $proc | Format-Table -AutoSize Id, ProcessName, StartTime
  } elseif ($proc) {
    $failed += 'a bridge is running'
  } else {
    $failed += 'no bridge is running -- check Task Scheduler history'
    Get-ScheduledTaskInfo -TaskName $taskName -ErrorAction SilentlyContinue | Format-List LastRunTime, LastTaskResult
  }
  if ($failed) { Fail ($failed -join '; ') }
}

Invoke-Update

# The call stands last, so a script cut off on its way through a pipe runs
# nothing. Keep the empty line above: PowerShell can wait for it there.
