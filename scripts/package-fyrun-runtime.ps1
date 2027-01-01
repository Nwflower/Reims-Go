<#
.SYNOPSIS
Packages a self-contained FyRun runtime archive for Reims-Go (Windows x64),
bundling bin/fyrun.exe, bin/reims_vgpu_c.dll, share/ReimsGraphics.rom,
bin/reims-restore.exe, and share/arm64/ (ReimsGraphics.elf + ARM64e kexts) so
both x86-64 Q35 and ARM64 vmapple macOS work out of the box with zero
environment variables.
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
    [string]$Arm64RestoreExe = '',
    [string]$Arm64AssetsDir = '',
    [string]$Arm64GraphicsElf = '',

    [ValidateSet('zip', 'tar.zst')]
    [string]$Format = 'zip',

    [ValidateSet('alpha', 'stable')]
    [string]$Channel = 'alpha',

    [switch]$NoSource
)

$ErrorActionPreference = 'Stop'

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
    '--platform', 'windows-x86_64'
)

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
if ($NoSource) {
    $argsList += '--no-source'
}

& python @argsList
if ($LASTEXITCODE -ne 0) {
    exit $LASTEXITCODE
}
