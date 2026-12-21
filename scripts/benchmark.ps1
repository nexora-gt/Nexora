<#
.SYNOPSIS
Samples process memory/CPU and /healthz latency for a locally running Nexora
or Nexora Relay process.

.DESCRIPTION
This is a lightweight, reproducible baseline helper, not a full load generator.
Run it on the same host as the target process and report the environment
(CPU, RAM, OS, Git/PostgreSQL versions, dataset size) alongside the numbers.

.EXAMPLE
powershell -ExecutionPolicy Bypass -File .\scripts\benchmark.ps1 `
  -ProcessName nexora -DurationSeconds 30

.EXAMPLE
powershell -ExecutionPolicy Bypass -File .\scripts\benchmark.ps1 `
  -BaseUrl http://127.0.0.1:19090 -ProcessName nexora-relay
#>
[CmdletBinding()]
param(
    [string]$BaseUrl = "http://127.0.0.1:18080",
    [string]$HealthPath = "/healthz",
    [string]$ProcessName = "nexora",
    [int]$DurationSeconds = 30,
    [int]$IntervalMilliseconds = 1000,
    [int]$TimeoutSeconds = 5
)

$ErrorActionPreference = "Stop"
if ($DurationSeconds -lt 1) { throw "DurationSeconds must be at least 1" }
if ($IntervalMilliseconds -lt 100) { throw "IntervalMilliseconds must be at least 100" }

$url = $BaseUrl.TrimEnd('/') + $HealthPath

function Get-ProcessStats {
    $procs = @(Get-Process -Name $ProcessName -ErrorAction SilentlyContinue)
    if ($procs.Count -eq 0) {
        return $null
    }
    $workingSet = 0.0
    $privateBytes = 0.0
    $cpuSeconds = 0.0
    foreach ($proc in $procs) {
        $workingSet += $proc.WorkingSet64
        $privateBytes += $proc.PrivateMemorySize64
        if ($null -ne $proc.CPU) {
            $cpuSeconds += [double]$proc.CPU
        }
    }
    return [pscustomobject]@{
        Count        = $procs.Count
        WorkingSetMB = [math]::Round($workingSet / 1MB, 1)
        PrivateMB    = [math]::Round($privateBytes / 1MB, 1)
        CpuSeconds   = [math]::Round($cpuSeconds, 3)
    }
}

function Get-Summary {
    param([System.Collections.Generic.List[double]]$Values)
    if ($Values.Count -eq 0) {
        return [pscustomobject]@{ Min = 0.0; Avg = 0.0; Max = 0.0 }
    }
    $min = $Values[0]
    $max = $Values[0]
    $sum = 0.0
    foreach ($value in $Values) {
        $sum += $value
        if ($value -lt $min) { $min = $value }
        if ($value -gt $max) { $max = $value }
    }
    return [pscustomobject]@{
        Min = [math]::Round($min, 2)
        Avg = [math]::Round($sum / $Values.Count, 2)
        Max = [math]::Round($max, 2)
    }
}

$initial = Get-ProcessStats
if ($null -eq $initial) {
    Write-Error "No process named '$ProcessName' was found. Use -ProcessName to select the target process (for example nexora-relay or postgres)."
    exit 1
}

$latencies = New-Object System.Collections.Generic.List[double]
$workingSets = New-Object System.Collections.Generic.List[double]
$privates = New-Object System.Collections.Generic.List[double]
$ok = 0
$failed = 0
$samples = 0
$started = Get-Date
$deadline = $started.AddSeconds($DurationSeconds)

while ((Get-Date) -lt $deadline) {
    $watch = [System.Diagnostics.Stopwatch]::StartNew()
    $httpStatus = 0
    try {
        $response = Invoke-WebRequest -Uri $url -UseBasicParsing -TimeoutSec $TimeoutSeconds -ErrorAction Stop
        $httpStatus = [int]$response.StatusCode
    }
    catch {
        $httpStatus = 0
    }
    $watch.Stop()
    $elapsed = $watch.Elapsed.TotalMilliseconds
    if ($httpStatus -ge 200 -and $httpStatus -lt 400) {
        $ok++
        $latencies.Add($elapsed)
    }
    else {
        $failed++
    }

    $stats = Get-ProcessStats
    if ($null -ne $stats) {
        $workingSets.Add([double]$stats.WorkingSetMB)
        $privates.Add([double]$stats.PrivateMB)
        $samples++
    }

    $remaining = ($deadline - (Get-Date)).TotalMilliseconds
    if ($remaining -gt 0) {
        $sleepMillis = [Math]::Min($IntervalMilliseconds, [int][Math]::Ceiling($remaining))
        if ($sleepMillis -gt 0) { Start-Sleep -Milliseconds $sleepMillis }
    }
}

$final = Get-ProcessStats
if ($null -eq $final) {
    Write-Error "Process '$ProcessName' exited before the benchmark finished."
    exit 1
}
$wallSeconds = ((Get-Date) - $started).TotalSeconds
$cpuDelta = [math]::Round($final.CpuSeconds - $initial.CpuSeconds, 3)
if ($cpuDelta -lt 0) { $cpuDelta = 0.0 }
$cpuPerSecond = if ($wallSeconds -gt 0) { [math]::Round($cpuDelta / $wallSeconds, 4) } else { 0.0 }

$latencySummary = Get-Summary $latencies
$workingSummary = Get-Summary $workingSets
$privateSummary = Get-Summary $privates

Write-Output "Nexora benchmark (local process sample)"
Write-Output ("URL: {0}" -f $url)
Write-Output ("Process: {0} (matched {1} initially, {2} at end)" -f $ProcessName, $initial.Count, $final.Count)
Write-Output ("Duration: {0:N1}s, samples: {1}" -f $wallSeconds, $samples)
Write-Output ("Health requests: {0} ok, {1} failed" -f $ok, $failed)
Write-Output ("Health latency ms (client-side, includes PowerShell HTTP overhead): min={0} avg={1} max={2}" -f $latencySummary.Min, $latencySummary.Avg, $latencySummary.Max)
Write-Output ("Working set MB: min={0} avg={1} max={2}" -f $workingSummary.Min, $workingSummary.Avg, $workingSummary.Max)
Write-Output ("Private memory MB: min={0} avg={1} max={2}" -f $privateSummary.Min, $privateSummary.Avg, $privateSummary.Max)
Write-Output ("CPU seconds: delta={0} avg_cores={1}" -f $cpuDelta, $cpuPerSecond)
Write-Output ""
Write-Output "Note: this script measures idle/light health traffic only. For load results, record the load generator, concurrency, dataset and hardware."
