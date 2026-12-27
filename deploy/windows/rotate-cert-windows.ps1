#requires -Version 7
# Rotate the bridge's TLS cert (e.g. after a customEndpoints edit so the
# SANs cover the new endpoints) and restart via the scheduled task.
#
# WARNING: rotating the cert changes its SHA-256 fingerprint, so EVERY
# paired iOS device must re-pair. Only run this deliberately — a routine
# binary update must NOT rotate the cert (see setup-bridge-windows.ps1,
# which preserves the cert on an existing install).
#
# SSH-safe: restarts via the `1-bit-bridge (home-pc)` scheduled task, NOT
# `Start-Process -RedirectStandardOutput` — the latter makes the bridge a
# child of the SSH-launched pwsh and it dies on disconnect (the documented
# footgun in ops/deployment-runbook.md).

$ErrorActionPreference = 'Stop'
$root     = if ($env:BRIDGE_ROOT) { $env:BRIDGE_ROOT } else { 'C:\1-bit-bridge' }
$exe      = Join-Path $root 'bin\bridge.exe'
$cfg      = Join-Path $root 'data\bridge.yaml'
$taskName = '1-bit-bridge (home-pc)'

# Ends the script here: read through a pipe, PowerShell goes on after an error.
function Fail([string]$message) {
  [Console]::Error.WriteLine("ERROR: $message")
  exit 1
}

function Invoke-Rotation {
  trap { Fail "$_" }
  $failed = @()   # the task is started again, whatever fails

  Write-Host "--- 1. Stop the bridge (scheduled task + any orphan) ---"
  try { Stop-ScheduledTask -TaskName $taskName } catch { Write-Host "  (task was not running)" }
  try {
    $orphans = Get-Process -Name bridge -ErrorAction SilentlyContinue
    if ($orphans) {
      Write-Host "  killing $($orphans.Count) orphan bridge process(es)"
      $orphans | Stop-Process -Force
    }
    Start-Sleep -Seconds 1

    # $ErrorActionPreference does not look at a program's exit code.
    Write-Host "`n--- 2. Rotate cert (picks up current customEndpoints in the SANs) ---"
    & $exe cert rotate --config $cfg --yes
    if ($LASTEXITCODE -eq 0) {
      Write-Host "`nNOTE: cert fingerprint changed -- re-pair every iOS device."
    } else {
      $failed += "cert rotate failed (exit code $LASTEXITCODE): compare the cert's fingerprint with your devices' before pairing anything again"
    }

    Write-Host "`n--- 3. Cert info ---"
    & $exe cert info --config $cfg
    if ($LASTEXITCODE -ne 0) { $failed += "cert info failed (exit code $LASTEXITCODE)" }
  } catch { $failed += "$_" }

  Write-Host "`n--- 4. Restart via scheduled task (SSH-safe, detached at the OS level) ---"
  try { Start-ScheduledTask -TaskName $taskName -ErrorAction Stop } catch {
    $failed += "the scheduled task could not be started ($_)"
  }
  Start-Sleep -Seconds 3

  $proc = Get-Process -Name bridge -ErrorAction SilentlyContinue
  if ($proc) {
    Write-Host "bridge running:"
    $proc | Format-Table -AutoSize Id, ProcessName, StartTime
  } else {
    $failed += 'no bridge is running -- check Task Scheduler history'
    Get-ScheduledTaskInfo -TaskName $taskName -ErrorAction SilentlyContinue | Format-List LastRunTime, LastTaskResult
  }
  if ($failed) { Fail ($failed -join '; ') }
}

Invoke-Rotation

# The call stands last, so a script cut off on its way through a pipe runs
# nothing. Keep the empty line above: PowerShell can wait for it there.
