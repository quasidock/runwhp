# Removes an installed runwhp: its programs, its daemon's task, its place on
# your PATH and in Installed apps. The store, %LOCALAPPDATA%\runwhp, with your
# images, containers and volumes, stays unless told.
#
#   -Stop    stop the containers that run, rather than refuse
#   -Purge   delete the store too, after asking
#   -Ask     ask before anything, as Installed apps has it do
#
# It is in the folder of the version it removes.
param([switch]$Stop, [switch]$Purge, [switch]$Ask)
$ErrorActionPreference = 'Stop'

$root = Split-Path -Parent (Split-Path -Parent $MyInvocation.MyCommand.Path)
if ((Split-Path -Leaf $root) -eq 'versions') { $root = Split-Path -Parent $root }
$current = Join-Path $root 'current'
$versions = Join-Path $root 'versions'

function Finish($code) {
    if ($Ask) { Read-Host 'Press Enter to close' | Out-Null }
    exit $code
}

if ($Ask -and (Read-Host "Remove runwhp from $root? Your images, containers and volumes stay. [y/N]") -notmatch '^\s*y') { exit 1 }

# Nothing may stay in the folders that go.
Set-Location -LiteralPath ([IO.Path]::GetTempPath())
[Environment]::CurrentDirectory = [IO.Path]::GetTempPath()

$exe = Join-Path $current 'runwhp.exe'
if (Test-Path -LiteralPath $exe) {
    $flags = @('setup', '--remove', '--dir', $root)
    if ($Purge) { $flags += '--purge' }
    if ($Stop) { $flags += '--stop' }
    & $exe @flags
    if ($LASTEXITCODE -eq 3 -and $Ask -and (Read-Host 'Stop the containers, and go on? [y/N]') -match '^\s*y') {
        & $exe @flags --stop
    }
    if ($LASTEXITCODE -ne 0) { Finish $LASTEXITCODE }
} else {
    # An antivirus may have taken it. What Windows has of runwhp goes anyway.
    Write-Warning "runwhp.exe is missing from $current. If its daemon was enabled, remove the task runwhp\daemon in Task Scheduler."
    $key = if ($env:RUNWHP_SETUP_KEY) { $env:RUNWHP_SETUP_KEY } else { $null }
    $environment = if ($key) { "$key\Environment" } else { 'Environment' }
    $env1 = [Microsoft.Win32.Registry]::CurrentUser.OpenSubKey($environment, $true)
    if ($env1 -and $env1.GetValueNames() -contains 'Path') {
        $path = $env1.GetValue('Path', '', 'DoNotExpandEnvironmentNames')
        $kept = ($path -split ';' | Where-Object { $_.Trim('"').TrimEnd('\') -ne $current }) -join ';'
        if ($kept -ne $path) { $env1.SetValue('Path', $kept, $env1.GetValueKind('Path')) }
    }
    $uninstall = if ($key) { "$key\Uninstall" } else { 'Software\Microsoft\Windows\CurrentVersion\Uninstall' }
    [Microsoft.Win32.Registry]::CurrentUser.DeleteSubKeyTree("$uninstall\runwhp", $false)
    # The junction alone, not what it leads to.
    if (Test-Path -LiteralPath $current) { [IO.Directory]::Delete($current, $false) }
}

# The runwhp that did the rest ran from here. An antivirus may still be
# reading what it closed.
for ($i = 0; (Test-Path -LiteralPath $versions) -and $i -lt 50; $i++) {
    try { [IO.Directory]::Delete($versions, $true) } catch { Start-Sleep -Milliseconds 200 }
}
if (Test-Path -LiteralPath $versions) {
    Write-Warning "$versions could not be deleted: a program still uses it. Delete it yourself."
    Finish 1
}
# Only if nothing else is in it.
if (-not (Get-ChildItem -LiteralPath $root -Force)) { [IO.Directory]::Delete($root, $false) }
Finish 0
