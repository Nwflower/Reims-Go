#Requires -Version 5.1
param([Parameter(Mandatory)] [string]$Executable)

$ErrorActionPreference = 'Stop'
if (!$env:REIMS_TMP_DIR) { throw 'Run with node scripts/test.mjs webview2 <windows-executable>' }
Add-Type -AssemblyName UIAutomationClient, UIAutomationTypes

$labels = Get-Content -Raw -Encoding UTF8 -LiteralPath (Join-Path $PSScriptRoot '../locales/en-US/wizard.json') | ConvertFrom-Json
$scratch = $env:REIMS_TMP_DIR
$dataRoot = Join-Path $scratch 'data'
$location = Join-Path $scratch 'location.json'
$start = [Diagnostics.ProcessStartInfo]::new((Get-Item -LiteralPath $Executable).FullName)
$start.WorkingDirectory = $scratch
$start.UseShellExecute = $false
$start.RedirectStandardOutput = $true
$start.RedirectStandardError = $true
$settings = @{
    REIMS_GO_FIRST_RUN = '1'
    REIMS_GO_LOCATION_FILE = $location
    REIMS_GO_DATA_ROOT = $dataRoot
    REIMS_GO_LANG = 'en-US'
    REIMS_GO_PLUGIN_MARKET_URL = 'off'
    # Refuse external requests while exercising the offline wizard.
    HTTP_PROXY = 'http://127.0.0.1:0'
    HTTPS_PROXY = 'http://127.0.0.1:0'
    NO_PROXY = ''
    # Isolate both AppData roots; REIMS_GO_FIRST_RUN places its WebView2 profile next to REIMS_GO_LOCATION_FILE.
    APPDATA = (Join-Path $scratch 'roaming')
    LOCALAPPDATA = (Join-Path $scratch 'local')
}
New-Item -ItemType Directory -Path $settings.APPDATA, $settings.LOCALAPPDATA | Out-Null
foreach ($name in $settings.Keys) { $start.EnvironmentVariables[$name] = $settings[$name] }

function Get-AppWindowHandle {
    if ($app.MainWindowHandle -ne [IntPtr]::Zero) { return $app.MainWindowHandle }
    $children = Get-CimInstance Win32_Process -Filter "ParentProcessId = $($app.Id)"
    foreach ($child in $children) {
        if ($child.ParentProcessId -ne $app.Id -or $child.ExecutablePath -ne $start.FileName -or
            $child.CommandLine -notmatch '\s--desktop-ui\s*$') { continue }
        $view = Get-Process -Id $child.ProcessId -ErrorAction SilentlyContinue
        if ($view -and !$view.HasExited -and $view.MainWindowHandle -ne [IntPtr]::Zero) {
            return $view.MainWindowHandle
        }
    }
    return [IntPtr]::Zero
}

function Wait-Element {
    param([string]$Name, [System.Windows.Automation.ControlType]$Type, [int]$Seconds = 10, [switch]$Enabled)

    $ae = [System.Windows.Automation.AutomationElement]
    $conditions = @([System.Windows.Automation.PropertyCondition]::new($ae::NameProperty, $Name))
    if ($Type) { $conditions += [System.Windows.Automation.PropertyCondition]::new($ae::ControlTypeProperty, $Type) }
    if ($Enabled) { $conditions += [System.Windows.Automation.PropertyCondition]::new($ae::IsEnabledProperty, $true) }
    $condition = if ($conditions.Count -eq 1) { $conditions[0] } else {
        [System.Windows.Automation.AndCondition]::new([System.Windows.Automation.Condition[]]$conditions)
    }
    $watch = [Diagnostics.Stopwatch]::StartNew()
    while ($watch.Elapsed.TotalSeconds -lt $Seconds) {
        $app.Refresh()
        if ($app.HasExited) { throw "Reims-Go exited before '$Name' (exit $($app.ExitCode))" }
        $handle = Get-AppWindowHandle
        if ($handle -ne [IntPtr]::Zero) {
            $window = $ae::FromHandle($handle)
            $element = $window.FindFirst([System.Windows.Automation.TreeScope]::Descendants, $condition)
            if ($element) { return $element }
        }
        Start-Sleep -Milliseconds 150
    }
    throw "Timed out waiting for '$Name' in Reims-Go (PID $($app.Id))"
}

function Get-SelectedRadioState {
    $ae = [System.Windows.Automation.AutomationElement]
    $sip = [System.Windows.Automation.SelectionItemPattern]
    $app.Refresh()
    if ($app.HasExited) { throw "Reims-Go exited while checking radio selection (exit $($app.ExitCode))" }
    $handle = Get-AppWindowHandle
    if ($handle -eq [IntPtr]::Zero) { return $null }
    $cond = [System.Windows.Automation.AndCondition]::new(
        [System.Windows.Automation.PropertyCondition]::new($ae::ControlTypeProperty, [System.Windows.Automation.ControlType]::RadioButton),
        [System.Windows.Automation.PropertyCondition]::new($sip::IsSelectedProperty, $true)
    )
    try {
        return $null -ne $ae::FromHandle($handle).FindFirst([System.Windows.Automation.TreeScope]::Descendants, $cond)
    } catch {
        $cause = if ($_.Exception.InnerException) { $_.Exception.InnerException } else { $_.Exception }
        if ($cause -is [System.Windows.Automation.ElementNotAvailableException]) { return $null }
        throw
    }
}

function Wait-CustomSelection {
    param(
        [System.Windows.Automation.AutomationElement]$Field,
        [string]$ExpectedValue,
        [bool]$HadSelectedRadio,
        [int]$Seconds = 10
    )

    $editType = [System.Windows.Automation.ControlType]::Edit
    $valuePattern = [System.Windows.Automation.ValuePattern]::Pattern
    $watch = [Diagnostics.Stopwatch]::StartNew()
    $current = $Field
    while ($watch.Elapsed.TotalSeconds -lt $Seconds) {
        $app.Refresh()
        if ($app.HasExited) { throw "Reims-Go exited before custom folder value committed (exit $($app.ExitCode))" }
        $valueMatches = $false
        try {
            $valueMatches = $current.GetCurrentPattern($valuePattern).Current.Value -ceq $ExpectedValue
        } catch {
            $cause = if ($_.Exception.InnerException) { $_.Exception.InnerException } else { $_.Exception }
            if ($cause -is [System.Windows.Automation.ElementNotAvailableException]) {
                $remaining = $Seconds - $watch.Elapsed.TotalSeconds
                if ($remaining -le 0) { break }
                $current = Wait-Element -Name $labels.setupOther -Type $editType -Seconds ([int][Math]::Ceiling($remaining)) -Enabled
                continue
            }
            throw
        }
        if ($valueMatches) {
            if (-not $HadSelectedRadio) {
                Start-Sleep -Milliseconds 250
                return
            }
            if ((Get-SelectedRadioState) -eq $false) {
                return
            }
        }
        Start-Sleep -Milliseconds 150
    }
    throw "Timed out waiting for custom folder selection in Reims-Go (PID $($app.Id))"
}

function Invoke-Button {
    param([string]$Name, [int]$Seconds = 10)

    $buttonType = [System.Windows.Automation.ControlType]::Button
    $invokePattern = [System.Windows.Automation.InvokePattern]::Pattern
    $watch = [Diagnostics.Stopwatch]::StartNew()
    while ($watch.Elapsed.TotalSeconds -lt $Seconds) {
        $remaining = $Seconds - $watch.Elapsed.TotalSeconds
        if ($remaining -le 0) { break }
        $target = Wait-Element -Name $Name -Type $buttonType -Seconds ([int][Math]::Ceiling($remaining)) -Enabled
        try {
            $target.GetCurrentPattern($invokePattern).Invoke()
            return
        } catch {
            $cause = if ($_.Exception.InnerException) { $_.Exception.InnerException } else { $_.Exception }
            if (
                $cause -is [System.Windows.Automation.ElementNotEnabledException] -or
                $cause -is [System.Windows.Automation.ElementNotAvailableException]
            ) {
                Start-Sleep -Milliseconds 150
                continue
            }
            throw
        }
    }
    throw "Timed out invoking button '$Name' in Reims-Go (PID $($app.Id))"
}

$app = [Diagnostics.Process]::Start($start)
$stdout = $app.StandardOutput.ReadToEndAsync()
$stderr = $app.StandardError.ReadToEndAsync()
$passed = $false
try {
    $button = [System.Windows.Automation.ControlType]::Button
    $value = [System.Windows.Automation.ValuePattern]::Pattern

    Wait-Element -Name $labels.setupTitle -Seconds 45 | Out-Null
    # A suggested drive can be read-only. Invoke-Button checks that Continue
    # is enabled after selecting the isolated custom folder below.
    Wait-Element -Name $labels.setupContinue -Type $button | Out-Null
    if (Test-Path -LiteralPath $location) { throw 'Setup persisted a location before confirmation' }
    $hadSelectedRadio = $null
    $radioWatch = [Diagnostics.Stopwatch]::StartNew()
    while ($radioWatch.Elapsed.TotalSeconds -lt 10) {
        $hadSelectedRadio = Get-SelectedRadioState
        if ($null -ne $hadSelectedRadio) { break }
        Start-Sleep -Milliseconds 150
    }
    if ($null -eq $hadSelectedRadio) {
        throw "Timed out waiting for main window handle before reading radio selection in Reims-Go (PID $($app.Id))"
    }

    Invoke-Button -Name $labels.setupOther
    $field = Wait-Element -Name $labels.setupOther -Type ([System.Windows.Automation.ControlType]::Edit) -Enabled
    $field.GetCurrentPattern($value).SetValue($dataRoot)
    Wait-CustomSelection -Field $field -ExpectedValue $dataRoot -HadSelectedRadio $hadSelectedRadio
    Invoke-Button -Name $labels.setupContinue

    Wait-Element -Name $labels.setupRuntimeTitle | Out-Null
    foreach ($file in @($location, (Join-Path $dataRoot 'reims-go.json'))) {
        $saved = Get-Content -Raw -Encoding UTF8 -LiteralPath $file | ConvertFrom-Json
        if ($saved.data_root -cne $dataRoot) { throw "Unexpected data folder in $file" }
    }
    $isolatedWebview = Join-Path $scratch 'webview2\EBWebView'
    if (!(Test-Path -LiteralPath $isolatedWebview)) {
        throw "Expected isolated WebView2 profile at $isolatedWebview"
    }
    $legacyRoamingProfile = Join-Path $settings.APPDATA (Split-Path -Leaf $Executable)
    if (Test-Path -LiteralPath $legacyRoamingProfile) {
        throw "Unexpected legacy per-executable WebView2 folder in APPDATA: $legacyRoamingProfile"
    }
    $passed = $true
} finally {
    try {
        if (!$app.HasExited) {
            & taskkill.exe /PID $app.Id /T /F | Out-Null
            if (!$app.WaitForExit(10000)) { throw "Could not stop Reims-Go smoke process $($app.Id)" }
        }
        $log = $stdout.GetAwaiter().GetResult() + $stderr.GetAwaiter().GetResult()
        [IO.File]::WriteAllText((Join-Path $scratch 'app.log'), $log)
        if (!$passed -and $log) { Write-Host $log }
    } finally {
        $app.Dispose()
    }
}
Write-Host 'PASS WebView2 first launch, custom folder persisted, runtime setup rendered'
