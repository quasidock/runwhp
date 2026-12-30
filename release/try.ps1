# Tries a release on a clean Windows, as the release workflow has a runner do:
# installs it with install.ps1 from a server of its own, runs a container if
# the machine has a hypervisor, installs again with runwhp-setup.exe, and
# removes it. It changes the user's PATH and Windows's features for real, so it
# runs only on GitHub's machines.
#
#   try.ps1 -Release DIR [-PowerShell powershell|pwsh]
#
# DIR has runwhp-windows-amd64.zip, runwhp-setup.exe, install.ps1 and
# SHA256SUMS.
param([Parameter(Mandatory)][string]$Release, [string]$PowerShell = 'powershell')
$ErrorActionPreference = 'Stop'
if (-not $env:GITHUB_ACTIONS) { throw 'This changes the machine it runs on: it is for GitHub Actions alone.' }

$root = Join-Path $env:LOCALAPPDATA 'Programs\runwhp'
$exe = Join-Path $root 'current\runwhp.exe'
$listed = 'HKCU:\Software\Microsoft\Windows\CurrentVersion\Uninstall\runwhp'
function UserPath { (Get-Item HKCU:\Environment).GetValue('Path', $null, 'DoNotExpandEnvironmentNames') }
function Must($ok, $what) { if (-not $ok) { throw "FAILED: $what" }; "ok: $what" }
function Run { # a program, whose output is shown; returns nothing, and sets $code
    param([string]$Program, [string[]]$Arguments)
    "> $Program $Arguments"
    # Windows PowerShell makes errors of what a program writes to stderr.
    $ErrorActionPreference = 'Continue'
    & $Program @Arguments 2>&1 | ForEach-Object { "  $_" }
    $script:code = $LASTEXITCODE
}

$before = UserPath
$www = Join-Path $env:RUNNER_TEMP ('www-' + $PowerShell)
New-Item -ItemType Directory -Force "$www\latest\download" | Out-Null
Copy-Item "$Release\*" "$www\latest\download" -Recurse
$server = Start-Process python -ArgumentList '-m', 'http.server', '8765', '--bind', '127.0.0.1', '--directory', $www -PassThru -WindowStyle Hidden
try {
    for ($i = 0; $i -lt 50; $i++) { try { Invoke-WebRequest -UseBasicParsing http://127.0.0.1:8765/ | Out-Null; break } catch { Start-Sleep -Milliseconds 200 } }
    $env:RUNWHP_RELEASES = 'http://127.0.0.1:8765'

    '--- install.ps1, as the README has it, in ' + $PowerShell
    Run $PowerShell @('-NoProfile', '-Command', "irm $env:RUNWHP_RELEASES/latest/download/install.ps1 | iex; runwhp version")
    Must ($code -eq 0) 'install.ps1 installs, and its session finds runwhp'
    Must ((UserPath) -like "*$root\current*") 'runwhp is on the user''s PATH'
    Must (Test-Path $listed) 'runwhp is among Installed apps'

    '--- check'
    Run $exe @('check')
    $usable = $code -eq 0
    if (-not $usable) {
        '--- without a hypervisor: a run says so'
        Run $exe @('run', '--rm', 'alpine:3.20', 'true')
        Must ($code -ne 0) 'a run fails'
        Must (-not (Test-Path "$env:LOCALAPPDATA\runwhp\layers")) 'and downloads nothing'
        Run $exe @('check', '--enable')
        "exit $code"
        Run $exe @('check')
        $usable = $code -eq 0
    }
    if ($usable) {
        '--- a container'
        Run $exe @('run', '--rm', 'alpine:3.20', 'sh', '-c', 'uname -a; wget -qO- http://example.com | grep -o "<title>.*</title>"')
        Must ($code -eq 0) 'a container runs, and reaches the network'
        Run $exe @('run', '-d', '--name', 'web', 'alpine:3.20', 'sleep', '3600')
        Must ($code -eq 0) 'a container runs in the background'
        $web = (& $exe state web | ConvertFrom-Json).pid
    } else {
        '::warning::This runner has no hypervisor: no container was run.'
    }

    '--- runwhp-setup.exe, over it'
    $log = Join-Path $env:RUNNER_TEMP 'setup.log'
    $p = Start-Process "$Release\runwhp-setup.exe" -ArgumentList '/VERYSILENT', '/SUPPRESSMSGBOXES', '/NORESTART', "/LOG=$log" -PassThru -Wait
    Get-Content $log | Select-String 'runwhp' | ForEach-Object { "  $_" }
    Must ($p.ExitCode -eq 0) 'runwhp-setup.exe installs'
    Must (@(Get-ChildItem "$root\versions").Count -eq 1) 'the release is there once'
    if ($usable) {
        Must ((& $exe state web | ConvertFrom-Json).pid -eq $web) 'the container goes on'
        Run $PowerShell @('-NoProfile', '-ExecutionPolicy', 'Bypass', '-File', "$root\current\uninstall.ps1")
        Must ($code -eq 3) 'a removal is refused while it runs'
    }

    '--- uninstall.ps1'
    Run $PowerShell @('-NoProfile', '-ExecutionPolicy', 'Bypass', '-File', "$root\current\uninstall.ps1", '-Stop')
    Must ($code -eq 0) 'it removes runwhp'
    Must (-not (Test-Path $root)) 'the folder is gone'
    Must (-not (Test-Path $listed)) 'so is the entry in Installed apps'
    Must ((UserPath) -ceq $before) 'the user''s PATH is as it was'
} finally {
    Stop-Process -Id $server.Id -ErrorAction SilentlyContinue
}
"All of it passed in $PowerShell."
