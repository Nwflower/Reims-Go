& {
    $ErrorActionPreference = 'Stop'
    $system = @(Get-Partition | Where-Object { $_.IsSystem })
    if ($system.Count -ne 1) { throw 'Ambiguous system partition' }
    $part = $system[0]
    if ([guid]$part.GptType -ne [guid]'c12a7328-f81f-11d2-ba4b-00a0c93ec93b') { throw 'System partition is not an ESP' }
    $disk = Get-Disk -Number $part.DiskNumber
    $sector = $disk.LogicalSectorSize
    if ($disk.PartitionStyle -ne 'GPT' -or !$sector -or ($part.Offset % $sector) -or ($part.Size % $sector)) { throw 'Invalid ESP geometry' }
    [pscustomobject]@{
        GUID = ([guid]$part.Guid).ToString('D')
        Number = $part.PartitionNumber
        Start = [uint64]($part.Offset / $sector)
        Blocks = [uint64]($part.Size / $sector)
    } | ConvertTo-Json -Compress
}
