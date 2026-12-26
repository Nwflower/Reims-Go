#Requires -Version 5.1
<#
.SYNOPSIS
    Capture and diff Windows PhysicalDisk raw performance counters (locale-independent via CIM).
.EXAMPLE
    .\collect-host-disk.ps1 -Mode snapshot -Path D:\Data\reims-go -OutFile before.json
    .\collect-host-disk.ps1 -Mode diff -Before before.json -After after.json
#>
[CmdletBinding()]
param(
    [Parameter(Mandatory = $true)]
    [ValidateSet('snapshot', 'diff')]
    [string]$Mode,

    [string]$Path,
    [string]$DriveLetter,
    [string]$Before,
    [string]$After,
    [string]$OutFile
)

Set-StrictMode -Version Latest
$ErrorActionPreference = 'Stop'

function Write-JsonOutput {
    param([Parameter(Mandatory = $true)]$Object, [string]$FilePath)
    $json = $Object | ConvertTo-Json -Depth 6
    if ($FilePath) {
        $dir = Split-Path -Parent $FilePath
        if ($dir -and -not (Test-Path $dir)) {
            New-Item -ItemType Directory -Path $dir -Force | Out-Null
        }
        [System.IO.File]::WriteAllText($FilePath, $json + "`n", (New-Object System.Text.UTF8Encoding($false)))
    } else {
        Write-Output $json
    }
}

function Resolve-DriveLetter {
    param([string]$InputPath, [string]$InputLetter)
    if ($InputLetter) {
        return ($InputLetter.Trim().TrimEnd(':').ToUpperInvariant())
    }
    if ($InputPath) {
        $full = [System.IO.Path]::GetFullPath($InputPath)
        $root = [System.IO.Path]::GetPathRoot($full)
        if ($root -match '^([A-Za-z]):') {
            return $Matches[1].ToUpperInvariant()
        }
    }
    throw "Could not resolve drive letter; provide -Path or -DriveLetter."
}

function Get-DiskHardwareInfo {
    param([string]$Letter)
    try {
        $part = Get-Partition -DriveLetter $Letter -ErrorAction Stop | Select-Object -First 1
        $disk = Get-Disk -Number $part.DiskNumber -ErrorAction Stop
        $phys = Get-PhysicalDisk -ErrorAction SilentlyContinue | Where-Object { $_.DeviceId -eq [string]$disk.Number } | Select-Object -First 1
        return [ordered]@{
            disk_number   = [int]$disk.Number
            friendly_name = [string]$disk.FriendlyName
            bus_type      = [string]$disk.BusType
            media_type    = if ($phys) { [string]$phys.MediaType } else { '' }
            size_bytes    = [uint64]$disk.Size
        }
    } catch {
        return [ordered]@{
            disk_number   = -1
            friendly_name = ''
            bus_type      = ''
            media_type    = ''
            size_bytes    = 0
            probe_error   = $_.Exception.Message
        }
    }
}

if ($Mode -eq 'snapshot') {
    $letter = Resolve-DriveLetter -InputPath $Path -InputLetter $DriveLetter
    $pattern = "(^|\s)${letter}:(\s|$)"
    $raw = Get-CimInstance -ClassName Win32_PerfRawData_PerfDisk_PhysicalDisk |
        Where-Object { $_.Name -match $pattern } |
        Select-Object -First 1
    if (-not $raw) {
        throw "PhysicalDisk instance for drive ${letter}: not found in Win32_PerfRawData_PerfDisk_PhysicalDisk."
    }
    $snap = [ordered]@{
        timestamp                   = (Get-Date).ToUniversalTime().ToString('o')
        drive_letter                = "${letter}:"
        instance                    = [string]$raw.Name
        hardware                    = Get-DiskHardwareInfo -Letter $letter
        avg_disk_sec_per_read       = [uint64]$raw.AvgDisksecPerRead
        avg_disk_sec_per_read_base  = [uint64]$raw.AvgDisksecPerRead_Base
        avg_disk_sec_per_write      = [uint64]$raw.AvgDisksecPerWrite
        avg_disk_sec_per_write_base = [uint64]$raw.AvgDisksecPerWrite_Base
        avg_disk_sec_per_xfer       = [uint64]$raw.AvgDisksecPerTransfer
        avg_disk_sec_per_xfer_base  = [uint64]$raw.AvgDisksecPerTransfer_Base
        avg_disk_queue_length       = [uint64]$raw.AvgDiskQueueLength
        current_disk_queue_length   = [uint64]$raw.CurrentDiskQueueLength
        disk_reads                  = [uint64]$raw.DiskReadsPersec
        disk_writes                 = [uint64]$raw.DiskWritesPersec
        disk_read_bytes             = [uint64]$raw.DiskReadBytesPersec
        disk_write_bytes            = [uint64]$raw.DiskWriteBytesPersec
        frequency_perf_time         = [uint64]$raw.Frequency_PerfTime
        timestamp_perf_time         = [uint64]$raw.Timestamp_PerfTime
        frequency_sys100ns          = [uint64]$raw.Frequency_Sys100NS
        timestamp_sys100ns          = [uint64]$raw.Timestamp_Sys100NS
    }
    Write-JsonOutput -Object $snap -FilePath $OutFile
    exit 0
}

if (-not $Before -or -not $After) {
    throw "-Before and -After are required for -Mode diff."
}

$b = Get-Content -Raw -Encoding UTF8 -Path $Before | ConvertFrom-Json
$a = Get-Content -Raw -Encoding UTF8 -Path $After | ConvertFrom-Json

function Safe-Sub {
    param([double]$AVal, [double]$BVal)
    if ($AVal -lt $BVal) { return 0.0 }
    return ($AVal - $BVal)
}

function Round3 {
    param([double]$V)
    return [Math]::Round($V, 3)
}

$freqPerf = [double]$a.frequency_perf_time
if ($freqPerf -le 0) { $freqPerf = 10000000.0 }
$freq100 = [double]$a.frequency_sys100ns
if ($freq100 -le 0) { $freq100 = 10000000.0 }

$dt100 = Safe-Sub ([double]$a.timestamp_sys100ns) ([double]$b.timestamp_sys100ns)
$elapsedSec = if ($dt100 -gt 0) { $dt100 / $freq100 } else { 0.0 }

$dReadTicks = Safe-Sub ([double]$a.avg_disk_sec_per_read) ([double]$b.avg_disk_sec_per_read)
$dReadBase  = Safe-Sub ([double]$a.avg_disk_sec_per_read_base) ([double]$b.avg_disk_sec_per_read_base)
$dWriteTicks = Safe-Sub ([double]$a.avg_disk_sec_per_write) ([double]$b.avg_disk_sec_per_write)
$dWriteBase  = Safe-Sub ([double]$a.avg_disk_sec_per_write_base) ([double]$b.avg_disk_sec_per_write_base)
$dXferTicks = Safe-Sub ([double]$a.avg_disk_sec_per_xfer) ([double]$b.avg_disk_sec_per_xfer)
$dXferBase  = Safe-Sub ([double]$a.avg_disk_sec_per_xfer_base) ([double]$b.avg_disk_sec_per_xfer_base)

$rdOps = Safe-Sub ([double]$a.disk_reads) ([double]$b.disk_reads)
$wrOps = Safe-Sub ([double]$a.disk_writes) ([double]$b.disk_writes)
$rdBytes = Safe-Sub ([double]$a.disk_read_bytes) ([double]$b.disk_read_bytes)
$wrBytes = Safe-Sub ([double]$a.disk_write_bytes) ([double]$b.disk_write_bytes)
$dQueue = Safe-Sub ([double]$a.avg_disk_queue_length) ([double]$b.avg_disk_queue_length)

$rdAvgUS = if ($dReadBase -gt 0) { ($dReadTicks / $freqPerf) * 1e6 / $dReadBase } else { 0.0 }
$wrAvgUS = if ($dWriteBase -gt 0) { ($dWriteTicks / $freqPerf) * 1e6 / $dWriteBase } else { 0.0 }
$xferAvgUS = if ($dXferBase -gt 0) { ($dXferTicks / $freqPerf) * 1e6 / $dXferBase } else { 0.0 }
$avgQueue = if ($dt100 -gt 0) { $dQueue / $dt100 } else { 0.0 }

$rdIops = if ($elapsedSec -gt 0) { $rdOps / $elapsedSec } else { 0.0 }
$wrIops = if ($elapsedSec -gt 0) { $wrOps / $elapsedSec } else { 0.0 }
$rdMiBs = if ($elapsedSec -gt 0) { ($rdBytes / 1048576.0) / $elapsedSec } else { 0.0 }
$wrMiBs = if ($elapsedSec -gt 0) { ($wrBytes / 1048576.0) / $elapsedSec } else { 0.0 }

$diff = [ordered]@{
    drive_letter        = [string]$a.drive_letter
    instance            = [string]$a.instance
    before_time         = [string]$b.timestamp
    after_time          = [string]$a.timestamp
    elapsed_sec         = Round3 $elapsedSec
    rd_ops              = [uint64]$rdOps
    wr_ops              = [uint64]$wrOps
    rd_bytes            = [uint64]$rdBytes
    wr_bytes            = [uint64]$wrBytes
    rd_iops             = Round3 $rdIops
    wr_iops             = Round3 $wrIops
    rd_mib_s            = Round3 $rdMiBs
    wr_mib_s            = Round3 $wrMiBs
    rd_avg_us           = Round3 $rdAvgUS
    wr_avg_us           = Round3 $wrAvgUS
    transfer_avg_us     = Round3 $xferAvgUS
    avg_queue_depth     = Round3 $avgQueue
    current_queue_after = [uint64]$a.current_disk_queue_length
}

Write-JsonOutput -Object $diff -FilePath $OutFile
