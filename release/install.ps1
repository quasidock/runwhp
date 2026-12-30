# Installs runwhp for you alone, with no administrator's rights, or upgrades
# it, containers running or not:
#
#   irm https://github.com/quasidock/runwhp/releases/latest/download/install.ps1 | iex
#
# It downloads the release's zip, checks it against the release's SHA256SUMS,
# and has the runwhp in it install itself: see "runwhp setup -h". With options:
#
#   & ([scriptblock]::Create((irm https://github.com/quasidock/runwhp/releases/latest/download/install.ps1))) -Version 0.63.0
#
#   -Version V   that release, rather than the latest (or RUNWHP_VERSION)
#   -Dir DIR     where to install it (default where it is installed, or
#                %LOCALAPPDATA%\Programs\runwhp)
#   -NoPath      do not put runwhp on your PATH
#   -Enable      turn the Windows Hypervisor Platform on if it is off, without
#                asking first; Windows asks for an administrator's consent
#   -NoEnable    leave it as it is, without asking
#
# It works in Windows PowerShell 5.1 and in PowerShell 7.
param(
    [string]$Version = $env:RUNWHP_VERSION,
    [string]$Dir,
    [switch]$NoPath,
    [switch]$Enable,
    [switch]$NoEnable
)

# In a scope of its own, as iex runs this in the caller's.
& {
    $ErrorActionPreference = 'Stop'
    $ProgressPreference = 'SilentlyContinue' # Windows PowerShell's bar takes most of a download's time
    [Net.ServicePointManager]::SecurityProtocol = [Net.ServicePointManager]::SecurityProtocol -bor [Net.SecurityProtocolType]::Tls12

    $arch = [Runtime.InteropServices.RuntimeInformation]::OSArchitecture
    if ($arch -ne 'X64') { throw "runwhp runs on x64 Windows, and this one is for $arch." }

    # Tests name a server of their own.
    $from = $env:RUNWHP_RELEASES
    if (-not $from) { $from = 'https://github.com/quasidock/runwhp/releases' }
    $from = if ($Version) { "$from/download/v$($Version.TrimStart('v'))" } else { "$from/latest/download" }
    $zipName = 'runwhp-windows-amd64.zip'

    $tmp = Join-Path ([IO.Path]::GetTempPath()) ('runwhp-install-' + [IO.Path]::GetRandomFileName())
    New-Item -ItemType Directory -Path $tmp | Out-Null
    try {
        Write-Host "Downloading runwhp from $from ..."
        $zip = Join-Path $tmp $zipName
        $sums = Join-Path $tmp 'SHA256SUMS'
        Invoke-WebRequest -UseBasicParsing -Uri "$from/SHA256SUMS" -OutFile $sums
        Invoke-WebRequest -UseBasicParsing -Uri "$from/$zipName" -OutFile $zip

        $line = @(Get-Content -LiteralPath $sums | Where-Object { $_ -match "^[0-9a-fA-F]{64} [ *]$([regex]::Escape($zipName))$" })
        if ($line.Count -ne 1) { throw "The release's SHA256SUMS does not list $zipName." }
        $got = (Get-FileHash -Algorithm SHA256 -LiteralPath $zip).Hash
        if ($got -ne $line[0].Substring(0, 64)) { throw "$zipName is not what the release's SHA256SUMS says. Try again; if it stays so, do not install it." }

        Add-Type -AssemblyName System.IO.Compression.FileSystem
        [IO.Compression.ZipFile]::ExtractToDirectory($zip, (Join-Path $tmp 'zip'))
        $exe = Join-Path $tmp 'zip\runwhp\runwhp.exe'
        if (-not (Test-Path -LiteralPath $exe)) { throw "runwhp.exe was in the zip, and is gone: an antivirus may have taken it. See https://github.com/quasidock/runwhp#windows-defender" }

        $setup = @('setup')
        if ($Dir) { $setup += '--dir', $ExecutionContext.SessionState.Path.GetUnresolvedProviderPathFromPSPath($Dir) }
        if ($NoPath) { $setup += '--no-path' }
        if ($Enable) { $setup += '--enable' }
        if ($NoEnable) { $setup += '--no-enable' }
        & $exe @setup
        if ($LASTEXITCODE -ne 0) { throw "runwhp's setup ended with exit code $LASTEXITCODE." }

        # This session finds it too, and those started from it.
        if (-not $NoPath) {
            $keys = if ($env:RUNWHP_SETUP_KEY) { "HKCU:\$env:RUNWHP_SETUP_KEY\Uninstall\runwhp" } else { 'HKCU:\Software\Microsoft\Windows\CurrentVersion\Uninstall\runwhp' }
            $current = Join-Path (Get-ItemProperty -LiteralPath $keys).InstallLocation 'current'
            if (($env:Path -split ';') -notcontains $current) { $env:Path = $env:Path.TrimEnd(';') + ';' + $current }
        }
    } finally {
        Remove-Item -LiteralPath $tmp -Recurse -Force -ErrorAction SilentlyContinue
    }
}
