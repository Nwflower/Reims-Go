& {
    $ErrorActionPreference = 'Stop'
    $rows = @(foreach ($volume in Get-WmiObject -Namespace 'root\CIMV2\Security\MicrosoftVolumeEncryption' -Class Win32_EncryptableVolume) {
        $protection = $volume.GetProtectionStatus()
        $conversion = $volume.GetConversionStatus()
        if ($protection.ReturnValue -ne 0 -or $conversion.ReturnValue -ne 0) { throw 'BitLocker status unavailable' }
        $types = @()
        if ($conversion.ConversionStatus -eq 1) {
            foreach ($type in 3, 8) {
                $keys = $volume.GetKeyProtectors($type)
                if ($keys.ReturnValue -ne 0) { throw 'BitLocker protector status unavailable' }
                if ($keys.VolumeKeyProtectorID) { $types += $type }
            }
        }
        [pscustomobject]@{
            ID = $volume.DeviceID
            Protection = $protection.ProtectionStatus
            Conversion = $conversion.ConversionStatus
            Types = $types
        }
    })
    ConvertTo-Json -InputObject $rows -Compress
}
