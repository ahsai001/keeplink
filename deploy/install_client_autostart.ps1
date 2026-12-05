param(
    [string]$InstallDir = "C:\Aplikasi\KeepLink",
    [string]$ConfigFile = ""
)

$ErrorActionPreference = "Stop"

if (-not $ConfigFile) {
    $ConfigFile = "$InstallDir\client.json"
}
if (-not (Test-Path "$InstallDir\keeplink-client.exe")) {
    throw "keeplink-client.exe not found in $InstallDir"
}
if (-not (Test-Path $ConfigFile)) {
    throw "client.json not found: $ConfigFile"
}

$user = (Get-CimInstance Win32_ComputerSystem).UserName
if (-not $user) {
    $user = "$env:USERDOMAIN\$env:USERNAME"
}

$taskName = "KeepLink_Client_Tray"
$act = New-ScheduledTaskAction -Execute "$InstallDir\keeplink-client.exe" -Argument "-config `"$ConfigFile`"" -WorkingDirectory $InstallDir
$trg = New-ScheduledTaskTrigger -AtLogOn -User $user
$pri = New-ScheduledTaskPrincipal -UserId $user -LogonType Interactive -RunLevel Limited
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
    -Description "KeepLink Client Tray Auto-Start" `
    -Force | Out-Null

Start-ScheduledTask -TaskName $taskName
Write-Host "Registered & started client tray task: $taskName for user $user"
