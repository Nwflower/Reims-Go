<#
.SYNOPSIS
Packages a self-contained FyRun runtime archive for Reims-Go (Windows x64),
bundling bin/fyrun.exe, bin/reims_vgpu_c.dll, share/ReimsGraphics.rom, share/x86/ (graphics kexts),
bin/reims-restore.exe, share/arm64/ (ReimsGraphics.elf + ARM64e kexts), and
share/rootstock.bin (+ share/rootstock/ license/version/source metadata) so
x86-64 Q35, ARM64 vmapple macOS, and ARM64 Monitor work out of the box with
zero environment variables.

.DESCRIPTION
Wraps FyRun's tools/release/package_runtime.py. Packaging for windows-x86_64
requires -RootstockBin, -RootstockLicense, -RootstockVersion, and
-RootstockSource so official releases cannot silently omit ARM64 Monitor.
#>
[CmdletBinding()]
param(
    [Parameter(Mandatory = $true)]
    [string]$FyRunExe,

    [Parameter(Mandatory = $true)]
    [string]$OutDir,

    [string]$FyRunRepo = '',
    [string]$GpuDll = '',
    [string]$GpuRom = '',
    [string]$VGpuRepo = '',
    [string]$VGpuCommit = '',
    [string]$Arm64RestoreExe = '',
    [string]$Arm64AssetsDir = '',
    [string]$Arm64GraphicsElf = '',
    [string]$RootstockBin = '',
    [string]$RootstockLicense = '',
    [string]$RootstockVersion = '',
    [string]$RootstockSource = '',
    [string]$Platform = 'windows-x86_64',

    [ValidateSet('zip', 'tar.zst')]
    [string]$Format = 'zip',

    [ValidateSet('alpha', 'stable')]
    [string]$Channel = 'alpha',

    [switch]$NoSource
)

$ErrorActionPreference = 'Stop'

$hasRootstockBin = -not [string]::IsNullOrWhiteSpace($RootstockBin)
$hasRootstockMeta = (-not [string]::IsNullOrWhiteSpace($RootstockLicense)) -or
    (-not [string]::IsNullOrWhiteSpace($RootstockVersion)) -or
    (-not [string]::IsNullOrWhiteSpace($RootstockSource))
if (-not $hasRootstockBin -and $hasRootstockMeta) {
    throw '-RootstockLicense, -RootstockVersion, and -RootstockSource require -RootstockBin.'
}
if ($Platform -eq 'windows-x86_64') {
    $missing = @()
    if (-not $hasRootstockBin) { $missing += '-RootstockBin' }
    if ([string]::IsNullOrWhiteSpace($RootstockLicense)) { $missing += '-RootstockLicense' }
    if ([string]::IsNullOrWhiteSpace($RootstockVersion)) { $missing += '-RootstockVersion' }
    if ([string]::IsNullOrWhiteSpace($RootstockSource)) { $missing += '-RootstockSource' }
    if ($missing.Count -gt 0) {
        throw "Packaging windows-x86_64 FyRun runtime requires ARM64 Monitor inputs ($($missing -join ', ')) to avoid omitting share/rootstock.bin."
    }
} elseif ($hasRootstockBin) {
    $missing = @()
    if ([string]::IsNullOrWhiteSpace($RootstockLicense)) { $missing += '-RootstockLicense' }
    if ([string]::IsNullOrWhiteSpace($RootstockVersion)) { $missing += '-RootstockVersion' }
    if ([string]::IsNullOrWhiteSpace($RootstockSource)) { $missing += '-RootstockSource' }
    if ($missing.Count -gt 0) {
        throw "-RootstockBin requires $($missing -join ', ')."
    }
}

$repoRoot = Split-Path -Parent $PSScriptRoot
if ([string]::IsNullOrWhiteSpace($FyRunRepo)) {
    $sibling = Join-Path (Split-Path -Parent $repoRoot) 'fyrun'
    if (Test-Path -LiteralPath (Join-Path $sibling 'tools/release/package_runtime.py')) {
        $FyRunRepo = $sibling
    } else {
        throw 'Cannot locate FyRun repository; pass -FyRunRepo <path-to-fyrun>.'
    }
}

$packager = Join-Path $FyRunRepo 'tools/release/package_runtime.py'
if (-not (Test-Path -LiteralPath $packager)) {
    throw "Missing FyRun runtime packager: $packager"
}

$argsList = @(
    '-B', $packager,
    '--binary', (Resolve-Path -LiteralPath $FyRunExe).Path,
    '--out-dir', $OutDir,
    '--kind', 'fyrun',
    '--format', $Format,
    '--channel', $Channel,
    '--platform', $Platform
)

if ($Platform -eq 'windows-x86_64' -and (!$GpuRom -or !$GpuDll)) {
    throw 'Packaging x86 macOS requires -GpuRom and -GpuDll.'
}
if ($GpuRom) {
    if (!$VGpuRepo -or !$VGpuCommit) {
        throw 'Pass -VGpuRepo and -VGpuCommit (full clean DLL build commit) for matching x86 guest drivers.'
    }
    $argsList += @('--vgpu-repo', (Resolve-Path -LiteralPath $VGpuRepo).Path, '--vgpu-commit', $VGpuCommit)
}
if (-not [string]::IsNullOrWhiteSpace($GpuDll)) {
    $argsList += @('--gpu-dll', (Resolve-Path -LiteralPath $GpuDll).Path)
}
if (-not [string]::IsNullOrWhiteSpace($GpuRom)) {
    $argsList += @('--gpu-rom', (Resolve-Path -LiteralPath $GpuRom).Path)
}
if (-not [string]::IsNullOrWhiteSpace($Arm64RestoreExe)) {
    $argsList += @('--arm64-restore-exe', (Resolve-Path -LiteralPath $Arm64RestoreExe).Path)
}
if (-not [string]::IsNullOrWhiteSpace($Arm64AssetsDir)) {
    $argsList += @('--arm64-assets-dir', (Resolve-Path -LiteralPath $Arm64AssetsDir).Path)
}
if (-not [string]::IsNullOrWhiteSpace($Arm64GraphicsElf)) {
    $argsList += @('--arm64-graphics-elf', (Resolve-Path -LiteralPath $Arm64GraphicsElf).Path)
}
if ($hasRootstockBin) {
    $argsList += @('--rootstock-bin', (Resolve-Path -LiteralPath $RootstockBin).Path)
    $argsList += @('--rootstock-license', (Resolve-Path -LiteralPath $RootstockLicense).Path)
    $argsList += @('--rootstock-version', (Resolve-Path -LiteralPath $RootstockVersion).Path)
    $argsList += @('--rootstock-source', $RootstockSource.Trim())
}
if ($NoSource) {
    $argsList += '--no-source'
}

& python @argsList
if ($LASTEXITCODE -ne 0) {
    exit $LASTEXITCODE
}
