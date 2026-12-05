param(
    [Parameter(Mandatory = $true)]
    [string]$SlotName,
    [string]$InstallDir = "C:\Aplikasi\KeepLink",
    [string]$ConfigFile = ""
)

$ErrorActionPreference = "Stop"

if (-not $ConfigFile) {
    $ConfigFile = "$InstallDir\relay-$SlotName.json"
}
if (-not (Test-Path $ConfigFile)) {
    throw "Config file not found: $ConfigFile"
}

$taskName = "KeepLink_Relay_$SlotName"
$act = New-ScheduledTaskAction -Execute "$InstallDir\keeplink-relay.exe" -Argument "-config `"$ConfigFile`" -no-browser" -WorkingDirectory $InstallDir
$trg = New-ScheduledTaskTrigger -AtStartup
$pri = New-ScheduledTaskPrincipal -UserId "SYSTEM" -LogonType ServiceAccount -RunLevel Highest
$set = New-ScheduledTaskSettingsSet `
    -AllowStartIfOnBatteries `
    -DontStopIfGoingOnBatteries `
    -StartWhenAvailable `
    -ExecutionTimeLimit ([TimeSpan]::Zero) `
    -RestartCount 999 `
    -RestartInterval (New-TimeSpan -Minutes 1)

Register-ScheduledTask -TaskName $taskName `
    -Action $act `
    -Trigger $trg `
    -Principal $pri `
    -Settings $set `
    -Description "KeepLink Relay ($SlotName)" `
    -Force | Out-Null

Start-ScheduledTask -TaskName $taskName
Write-Host "Registered & started Windows daemon task: $taskName (config=$ConfigFile)"
